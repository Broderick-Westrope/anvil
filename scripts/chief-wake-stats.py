#!/usr/bin/env python3
"""Count how much the chief writes on wake turns.

A wake turn starts from a job_event notice rather than a message from the
user; the chief's prompt asks it to end most of them with no text. This
reads the sessions database (read-only) and prints, for the chief session
or one named, how many wake turns wrote text and how much, next to the
turns answering the user, so a quiet-wakes change can be checked against
its baseline. With --list it also prints each wake turn that wrote text,
which is where the chief's own questions to the user should show up.

Turns are split the way the TUI folds them: a user's own message always
starts a turn; a notice starts one unless the run before it is still
going (its last assistant message stopped to call tools).

Usage:
  scripts/chief-wake-stats.py [--db PATH] [--session ID] [--since YYYY-MM-DD]
                              [--until YYYY-MM-DD] [--list] [--long N]
"""

import argparse
import datetime
import json
import os
import pathlib
import sqlite3
import sys


def default_db():
    data = os.environ.get("ANVIL_GLOBAL_DATA") or os.path.expanduser("~/.local/share/anvil")
    return os.path.join(data, "anvil.db")


def parse_day(text):
    """Local midnight of an ISO date, in Unix seconds, as messages.created_at
    holds despite its column comment."""
    day = datetime.date.fromisoformat(text)
    return int(datetime.datetime.combine(day, datetime.time()).timestamp())


def parts_of(raw):
    try:
        return json.loads(raw)
    except json.JSONDecodeError:
        return []


def text_of(parts):
    return "".join(p.get("data", {}).get("text", "") for p in parts if p.get("type") == "text")


def finish_of(parts):
    for p in parts:
        if p.get("type") == "finish":
            return p.get("data", {}).get("reason", "")
    return ""


def is_injection(parts):
    return any(p.get("type") == "injection" for p in parts)


def turns(rows):
    """Split rows into turns: dicts of kind, start (Unix seconds), assistant
    texts and whether a person joined the run."""
    out = []
    running = False
    for role, mtype, raw, created in rows:
        parts = parts_of(raw)
        if role == "user":
            notice = mtype == "job_event"
            injected = notice or mtype == "subagent_injection" or is_injection(parts)
            if not injected or not running or not out:
                out.append({"kind": "wake" if notice else "user", "start": created, "texts": [], "person": False})
            elif not notice:
                out[-1]["person"] = True
            running = True
        elif role == "assistant" and out and mtype != "compaction":
            text = text_of(parts).strip()
            if text:
                out[-1]["texts"].append(text)
            running = finish_of(parts) == "tool_use"
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    ap.add_argument("--db", default=default_db())
    ap.add_argument("--session", help="session ID (default: the chief session)")
    ap.add_argument("--since", help="first local day to count, YYYY-MM-DD")
    ap.add_argument("--until", help="first local day not to count, YYYY-MM-DD")
    ap.add_argument("--list", action="store_true", help="print every wake turn that wrote text")
    ap.add_argument("--long", type=int, default=800, help="characters above which a wake counts as long")
    args = ap.parse_args()

    db = sqlite3.connect(pathlib.Path(args.db).resolve().as_uri() + "?mode=ro", uri=True)
    session = args.session
    if not session:
        row = db.execute("SELECT session_id FROM chief_session").fetchone()
        if not row:
            sys.exit("no chief session in " + args.db)
        session = row[0]
    rows = db.execute(
        "SELECT role, message_type, parts, created_at FROM messages WHERE session_id = ? ORDER BY created_at, rowid",
        (session,),
    ).fetchall()

    since = parse_day(args.since) if args.since else None
    until = parse_day(args.until) if args.until else None
    counted = [
        t for t in turns(rows)
        if (since is None or t["start"] >= since) and (until is None or t["start"] < until)
    ]

    wakes = [t for t in counted if t["kind"] == "wake" and not t["person"]]
    replies = [t for t in counted if t["kind"] == "user" or t["person"]]
    wrote = [t for t in wakes if t["texts"]]
    wake_chars = sum(len("\n".join(t["texts"])) for t in wakes)
    reply_chars = sum(len("\n".join(t["texts"])) for t in replies)
    long_wakes = [t for t in wakes if len("\n".join(t["texts"])) > args.long]

    print(f"session {session}")
    print(f"wake turns:        {len(wakes)}")
    print(f"  silent:          {len(wakes) - len(wrote)}")
    print(f"  wrote text:      {len(wrote)}")
    print(f"  over {args.long} chars:  {len(long_wakes)}")
    print(f"  characters:      {wake_chars}")
    print(f"replies to user:   {len(replies)} turns, {reply_chars} characters")

    if args.list:
        for t in wrote:
            when = datetime.datetime.fromtimestamp(t["start"]).strftime("%Y-%m-%d %H:%M")
            text = "\n".join(t["texts"])
            first = " ".join(text.split())[:140]
            print(f"\n{when}  {len(text)} chars\n  {first}")


if __name__ == "__main__":
    main()
