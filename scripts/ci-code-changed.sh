#!/usr/bin/env bash
# Usage: ci-code-changed.sh [go|gui] < `git diff --raw --no-renames` output
#
# go (the default) prints "true" when any change can affect the Go build,
# tests or lint, and "false" when every change is a regular Markdown file
# that nothing compiles, embeds or tests, or a regular file under gui/,
# which is the Rust GUI with its own Cargo workspace and no Go.
#
# gui prints "true" when any change touches gui/, the GUI's workflow,
# this classifier or a Go, SQL or test data source the GUI's tests read
# (such as the TUI's open rule it mirrors), and "false" otherwise, so
# Go-only changes skip the Rust job.
#
# Only Markdown at the repo root or under plans/ or docs/ is safe for every
# check, and regular non-Go files under gui/ for the Go checks. Anything
# else counts as code: Go files under docs/ still build and test,
# Markdown inside internal/ is embedded (tool descriptions, prompt templates,
# builtin skills), and a symlink or executable could point anywhere. A new
# kind of file runs the full checks until someone decides otherwise.
#
# No input at all also prints "true", so a broken diff can't skip checks.

set -euo pipefail

regular_or_absent() {
    [ "$1" = 100644 ] || [ "$1" = 000000 ]
}

# Reports whether one `git diff --raw` line is a prose-only change: an
# add, modify or delete of a regular Markdown file. Renames and copies carry
# two paths, so they never count, whatever the caller's diff flags.
is_prose() {
    local meta=$1 path=$2 old_mode new_mode status
    read -r old_mode new_mode _ _ status <<<"${meta#:}"
    case "$status" in
    A | M | D) ;;
    *) return 1 ;;
    esac
    if ! regular_or_absent "$old_mode" || ! regular_or_absent "$new_mode"; then
        return 1
    fi
    # In a case pattern `*` also matches `/`, so these cover nested files.
    case "$path" in
    plans/*.md | docs/*.md) return 0 ;;
    */*) return 1 ;;
    *.md) return 0 ;;
    *) return 1 ;;
    esac
}

# Reports whether a line is an add, modify or delete of a regular file under
# gui/ that no Go package, lint or mutation run reads. Go files and module
# files under gui/ would still build with ./..., so they count as code.
is_gui_file() {
    local meta=$1 path=$2 old_mode new_mode status
    read -r old_mode new_mode _ _ status <<<"${meta#:}"
    case "$status" in
    A | M | D) ;;
    *) return 1 ;;
    esac
    regular_or_absent "$old_mode" && regular_or_absent "$new_mode" || return 1
    case "$path" in
    *.go | */go.mod | */go.sum | */go.work) return 1 ;;
    gui/*) return 0 ;;
    esac
    return 1
}

# Reports whether a line touches what the GUI job builds or how it's gated.
# git quotes unusual paths, which this can't read, so a quoted path counts.
touches_gui() {
    case "$1" in
    \"* | gui/* | .github/workflows/gui.yml | .github/workflows/_changes.yml | scripts/ci-code-changed.sh | internal/ui/model/file_open.go | internal/session/chief_leads.go | internal/jobevents/format.go | internal/agent/subagent_background.go | internal/agent/subagent_call.go | internal/message/content.go | internal/message/message.go | internal/message/injection.go | internal/message/testdata/turn_starts.json | internal/workspace/apiserver/message_window.go | internal/db/sql/messages.sql) return 0 ;;
    esac
    return 1
}

mode=${1:-go}
case "$mode" in
go | gui) ;;
*)
    echo "usage: ci-code-changed.sh [go|gui]" >&2
    exit 2
    ;;
esac
seen=false
# The `|| [ -n "$meta" ]` keeps a last line that has no trailing newline.
while IFS=$'\t' read -r meta path path2 || [ -n "$meta" ]; do
    [ -n "$meta" ] || continue
    seen=true
    if [ "$mode" = gui ]; then
        if touches_gui "$path" || touches_gui "${path2:-}"; then
            cat >/dev/null
            echo true
            exit 0
        fi
        continue
    fi
    if ! is_prose "$meta" "$path" && ! is_gui_file "$meta" "$path"; then
        # Drain the rest so a large diff piped in doesn't die of SIGPIPE.
        cat >/dev/null
        echo true
        exit 0
    fi
done

if [ "$seen" = true ]; then
    echo false
else
    echo true
fi
