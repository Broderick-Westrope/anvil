#!/usr/bin/env python3
"""Print what's new on GitHub for you, once per item, for a chief watch.

Made to run as an `options.chief.watches` command: the chief host runs it
on a schedule and wakes the chief with whatever it prints. It reads only
(`gh api` GET and GraphQL queries, never a mutation) and lists, for each
owner given:

  - review requests made to you by name (team requests are left out), one
    per request, so a re-request shows again;
  - comments and reviews by people (not bots) on your open pull requests;
  - comments and issue or pull request bodies that @-mention you.

Each item prints once: the keys of items printed are kept in the state
file, and nothing created before the state file was first written, or more
than --window-days ago, is ever printed. The first run only seeds the
state and prints nothing. A run prints at most 25 items and about 6,000
bytes, oldest first; the rest wait for the next run. A failed run prints
to stderr, exits non-zero and leaves the state alone, and a run that finds
another still holding the state file's lock prints nothing.

Searches read the 50 most recently updated pull requests (30 for
mentions) and the latest 30 comments and 20 reviews on each, so a burst
past those can be missed.

An owner may name the gh account to read it as (`owner=account`), for when
your pull requests there are opened from another logged-in account; its
token comes from `gh auth token --user` and is passed to gh only.

Usage:
  scripts/chief-watch-github.py --owner tally --owner ferry=ferry-bot
      [--state PATH] [--hours 8-18] [--weekdays] [--tz Australia/Sydney]
      [--window-days 14] [--dry-run]

--hours and --weekdays make runs outside those times print nothing and
change nothing. --dry-run prints what a run would print, seeding or not,
and writes nothing.
"""

import argparse
import datetime
import fcntl
import json
import os
import pathlib
import re
import subprocess
import sys
import tempfile
import zoneinfo

MAX_ITEMS = 25
MAX_BYTES = 6000
SNIPPET = 160

PR_FIELDS = """
  number title url repository { nameWithOwner }
"""

REQUESTS_QUERY = """
query($q: String!) {
  search(query: $q, type: ISSUE, first: 50) {
    nodes {
      ... on PullRequest {
        %s
        author { login }
        timelineItems(itemTypes: [REVIEW_REQUESTED_EVENT], last: 20) {
          nodes {
            ... on ReviewRequestedEvent {
              id createdAt
              actor { login }
              requestedReviewer { ... on User { login } }
            }
          }
        }
      }
    }
  }
}
""" % PR_FIELDS

OWN_PRS_QUERY = """
query($q: String!) {
  search(query: $q, type: ISSUE, first: 50) {
    nodes {
      ... on PullRequest {
        %s
        comments(last: 30) {
          nodes { id url createdAt bodyText author { __typename login } }
        }
        reviews(last: 20) {
          nodes {
            id url state submittedAt bodyText author { __typename login }
            comments(first: 1) { totalCount nodes { bodyText } }
          }
        }
      }
    }
  }
}
""" % PR_FIELDS

MENTIONS_QUERY = """
query($q: String!) {
  search(query: $q, type: ISSUE, first: 30) {
    nodes {
      ... on Issue {
        id number title url createdAt bodyText repository { nameWithOwner }
        author { __typename login }
        comments(last: 30) {
          nodes { id url createdAt bodyText author { __typename login } }
        }
      }
      ... on PullRequest {
        id number title url createdAt bodyText repository { nameWithOwner }
        author { __typename login }
        comments(last: 30) {
          nodes { id url createdAt bodyText author { __typename login } }
        }
      }
    }
  }
}
"""


class GH:
    """Runs read-only gh calls as one account."""

    def __init__(self, account=None):
        self.env = dict(os.environ)
        if account:
            token = run(["gh", "auth", "token", "--user", account], self.env).strip()
            self.env["GH_TOKEN"] = token
        self.login = run(["gh", "api", "user", "--jq", ".login"], self.env).strip()

    def search(self, query, q):
        out = run(["gh", "api", "graphql", "-f", "query=" + query, "-f", "q=" + q], self.env)
        return [n for n in json.loads(out)["data"]["search"]["nodes"] if n]


def run(args, env):
    proc = subprocess.run(args, env=env, capture_output=True, text=True, timeout=60)
    if proc.returncode != 0:
        raise RuntimeError("%s failed: %s" % (" ".join(args[:3]), proc.stderr.strip()[:300]))
    return proc.stdout


def parse_time(value):
    return datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))


def snippet(text):
    text = " ".join((text or "").split())
    return text if len(text) <= SNIPPET else text[: SNIPPET - 1] + "…"


def ref(node):
    return "%s#%d" % (node["repository"]["nameWithOwner"], node["number"])


def is_person(author, me):
    return bool(author) and author.get("__typename") != "Bot" and author["login"].lower() != me.lower()


def review_requests(gh, owner):
    items = []
    q = "is:pr is:open archived:false user-review-requested:@me owner:%s sort:updated-desc" % owner
    for pr in gh.search(REQUESTS_QUERY, q):
        for event in pr["timelineItems"]["nodes"]:
            reviewer = event.get("requestedReviewer") or {}
            if reviewer.get("login", "").lower() != gh.login.lower():
                continue
            who = (event.get("actor") or pr.get("author") or {}).get("login", "someone")
            items.append({
                "key": "request:" + event["id"],
                "created": event["createdAt"],
                "line": '- Review requested by %s: %s "%s" %s' % (who, ref(pr), snippet(pr["title"]), pr["url"]),
            })
    return items


def own_pr_activity(gh, owner):
    items = []
    q = "is:pr is:open archived:false author:@me owner:%s sort:updated-desc" % owner
    for pr in gh.search(OWN_PRS_QUERY, q):
        where = '%s "%s"' % (ref(pr), snippet(pr["title"]))
        for c in pr["comments"]["nodes"]:
            if is_person(c["author"], gh.login):
                items.append({
                    "key": "comment:" + c["id"],
                    "created": c["createdAt"],
                    "line": "- %s commented on your %s: %s %s" % (c["author"]["login"], where, snippet(c["bodyText"]), c["url"]),
                })
        for r in pr["reviews"]["nodes"]:
            if not r.get("submittedAt") or not is_person(r["author"], gh.login):
                continue
            inline = r["comments"]["totalCount"]
            extra = " (%d inline)" % inline if inline else ""
            body = snippet(r["bodyText"] or "".join(c["bodyText"] for c in r["comments"]["nodes"]))
            items.append({
                "key": "review:" + r["id"],
                "created": r["submittedAt"],
                "line": "- %s reviewed your %s: %s%s%s %s" % (
                    r["author"]["login"], where, r["state"].lower().replace("_", " "), extra, ": " + body if body else "", r["url"]),
            })
    return items


def mentions(gh, owner, since):
    items = []
    pattern = re.compile(r"(?<![\w-])@%s(?![\w-])" % re.escape(gh.login), re.IGNORECASE)
    q = "mentions:@me owner:%s updated:>=%s sort:updated-desc" % (owner, since.date().isoformat())
    for node in gh.search(MENTIONS_QUERY, q):
        where = '%s "%s"' % (ref(node), snippet(node["title"]))
        if is_person(node["author"], gh.login) and pattern.search(node["bodyText"] or ""):
            items.append({
                "key": "mention:" + node["id"],
                "created": node["createdAt"],
                "line": "- %s mentioned you in %s: %s %s" % (node["author"]["login"], where, snippet(node["bodyText"]), node["url"]),
            })
        for c in node["comments"]["nodes"]:
            if is_person(c["author"], gh.login) and pattern.search(c["bodyText"] or ""):
                items.append({
                    "key": "comment:" + c["id"],
                    "created": c["createdAt"],
                    "line": "- %s mentioned you on %s: %s %s" % (c["author"]["login"], where, snippet(c["bodyText"]), c["url"]),
                })
    return items


def hours_range(value):
    match = re.fullmatch(r"(\d{1,2})-(\d{1,2})", value)
    if not match or not 0 <= int(match[1]) < int(match[2]) <= 24:
        raise argparse.ArgumentTypeError("--hours takes START-END within a day, such as 8-18")
    return int(match[1]), int(match[2])


def time_zone(value):
    try:
        return zoneinfo.ZoneInfo(value)
    except (zoneinfo.ZoneInfoNotFoundError, ValueError):
        raise argparse.ArgumentTypeError("unknown time zone %r" % value)


def in_hours(now, hours, weekdays):
    if weekdays and now.weekday() >= 5:
        return False
    if hours:
        return hours[0] <= now.hour < hours[1]
    return True


def load_state(path):
    try:
        return json.loads(path.read_text())
    except FileNotFoundError:
        return None


def save_state(path, state):
    fd, tmp = tempfile.mkstemp(dir=path.parent, prefix=".chief-watch-")
    with os.fdopen(fd, "w") as f:
        json.dump(state, f, indent=1, sort_keys=True)
    os.replace(tmp, path)


def default_state():
    base = os.environ.get("XDG_STATE_HOME") or os.path.expanduser("~/.local/state")
    return pathlib.Path(base) / "anvil" / "chief-watch-github.json"


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--owner", action="append", required=True, help="owner to watch, optionally owner=gh-account")
    parser.add_argument("--state", type=pathlib.Path, default=default_state())
    parser.add_argument("--hours", type=hours_range, help="local hours to run in, such as 8-18")
    parser.add_argument("--weekdays", action="store_true", help="run on weekdays only")
    parser.add_argument("--tz", type=time_zone, default=None, help="time zone for --hours and --weekdays (default: local)")
    parser.add_argument("--window-days", type=int, default=14)
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()

    now = datetime.datetime.now(datetime.timezone.utc)
    local = now.astimezone(args.tz) if args.tz else now.astimezone()
    if not args.dry_run and not in_hours(local, args.hours, args.weekdays):
        return 0

    args.state.parent.mkdir(parents=True, exist_ok=True)
    with open(args.state.with_suffix(".lock"), "w") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            return 0
        return watch(args, now)


def watch(args, now):
    state = load_state(args.state)
    seeding = state is None
    if seeding:
        # GitHub times have whole seconds, so the floor does too, a second
        # early: an item from the seeding run's own second is then either
        # found by it, and seen, or printed by the next run.
        seeded = now.replace(microsecond=0) - datetime.timedelta(seconds=1)
        state = {"seeded_at": seeded.isoformat(), "seen": {}}
    floor = max(
        parse_time(state["seeded_at"]),
        parse_time(state.get("pruned_before", state["seeded_at"])),
        now - datetime.timedelta(days=args.window_days),
    )
    if seeding and args.dry_run:
        floor = now - datetime.timedelta(days=1)

    found = []
    accounts = {}
    try:
        for spec in args.owner:
            owner, _, account = spec.partition("=")
            gh = accounts.get(account) or accounts.setdefault(account, GH(account or None))
            found += review_requests(gh, owner) + own_pr_activity(gh, owner) + mentions(gh, owner, floor)
    except (RuntimeError, subprocess.TimeoutExpired, KeyError, ValueError, TypeError) as err:
        print("chief-watch-github: %s" % err, file=sys.stderr)
        return 1

    seen = state["seen"]
    new = {}
    for item in sorted(found, key=lambda i: i["created"]):
        if item["key"] in seen or item["key"] in new:
            continue
        if parse_time(item["created"]) <= floor and not (seeding and not args.dry_run):
            continue
        new[item["key"]] = item

    shown = {}
    if seeding and not args.dry_run:
        shown = new
    else:
        size = 0
        for key, item in new.items():
            size += len(item["line"].encode()) + 1
            if len(shown) == MAX_ITEMS or size > MAX_BYTES:
                break
            shown[key] = item
            print(item["line"])
        if len(new) > len(shown):
            print("- %d more wait for the next run" % (len(new) - len(shown)))

    if args.dry_run:
        return 0
    cutoff = now - datetime.timedelta(days=args.window_days)
    state["seen"] = {k: v for k, v in seen.items() if parse_time(v) > cutoff}
    state["seen"].update({k: i["created"] for k, i in shown.items()})
    state["pruned_before"] = max(cutoff, parse_time(state.get("pruned_before", state["seeded_at"]))).isoformat()
    state["last_run"] = now.isoformat()
    save_state(args.state, state)
    return 0


if __name__ == "__main__":
    sys.exit(main())
