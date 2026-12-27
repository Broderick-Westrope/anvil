#!/usr/bin/env bash
# Checks scripts/ci-code-changed.sh against fixed `git diff --raw` inputs.
# The classify job runs it before classifying, on the same Ubuntu runner
# and bash that run the classifier, so a broken classifier fails that job
# instead of skipping checks it shouldn't.

set -euo pipefail

classifier="$(dirname "$0")/ci-code-changed.sh"
failed=0

check() {
    local want=$1 name=$2 input=$3 mode=${4:-go} got
    got=$(printf '%b' "$input" | "$classifier" "$mode") || got="exit $?"
    if [ "$got" != "$want" ]; then
        echo "FAIL: $name: want $want, got $got" >&2
        failed=1
    fi
}

mod=':100644 100644 aaaaaaa bbbbbbb M'
add=':000000 100644 0000000 bbbbbbb A'
del=':100644 000000 aaaaaaa 0000000 D'

check false "root markdown" "$mod\tAGENTS.md\n"
check false "plans and docs markdown" "$add\tplans/x.md\n$mod\tdocs/adr/0004-x.md\n$del\tREADME.md\n"
check true "no input" ""
check true "blank line" "\n"
check true "markdown in internal is embedded" "$mod\tAGENTS.md\n$mod\tinternal/agent/tools/bash.md.tpl\n"
check true "builtin skill" "$mod\tinternal/skills/builtin/jq/SKILL.md\n"
check true "go file under docs" "$add\tdocs/probe_test.go\n"
check true "script under docs" "$mod\tdocs/hooks/examples/rtk-rewrite.sh\n"
check true "image under docs" "$add\tdocs/hooks/diagram.png\n"
check true "go module" "$mod\tgo.mod\n"
check true "workflow" "$mod\t.github/workflows/build.yml\n"
check true "root non-markdown" "$mod\tTaskfile.yaml\n"
check true "lookalike directory" "$add\tplansx/a.md\n"
check true "code with prose" "$mod\tinternal/x.go\n$mod\tplans/y.md\n"
check true "executable markdown" ":100644 100755 aaaaaaa aaaaaaa M\tdocs/x.md\n"
check true "symlink markdown" ":000000 120000 0000000 bbbbbbb A\tdocs/x.md\n"
check true "submodule" ":000000 160000 0000000 bbbbbbb A\tdocs/vendor.md\n"
check true "quoted path" "$add\t\"docs/caf\\\\303\\\\251.md\"\n"
check true "directory named like markdown" "$add\tdocs/x.md/y.go\n"
check false "nested plans markdown" "$add\tplans/impl/phase-1.md\n"
check true "uppercase extension" "$add\tdocs/x.MD\n"
check true "markdown-like extension" "$add\tdocs/x.md.txt\n"
check false "root dotfile markdown" "$add\t.notes.md\n"
check true "type change" ":100644 120000 aaaaaaa bbbbbbb T\tdocs/x.md\n"
check true "rename" ":100644 100644 aaaaaaa bbbbbbb R100\tplans/x.go\tdocs/x.md\n"
check true "copy" ":100644 100644 aaaaaaa bbbbbbb C100\tplans/x.go\tdocs/x.md\n"
check true "code on a last line without a newline" "$mod\tdocs/a.md\n$mod\tmain.go"
check false "prose on a last line without a newline" "$mod\tdocs/a.md"
check false "gui only" "$mod\tgui/src/app.rs\n$add\tgui/Cargo.lock\n"
check false "gui and prose" "$mod\tgui/src/app.rs\n$mod\tAGENTS.md\n"
check true "gui with go" "$mod\tgui/src/app.rs\n$mod\tinternal/x.go\n"
check true "executable under gui" ":100644 100755 aaaaaaa aaaaaaa M\tgui/run.sh\n"
check true "symlink under gui" ":000000 120000 0000000 bbbbbbb A\tgui/x\n"
check true "lookalike gui directory" "$add\tguix/a.go\n"
check true "gui workflow" "$mod\t.github/workflows/gui.yml\n"
check false "gui delete" "$del\tgui/src/old.rs\n"
check true "go file under gui" "$add\tgui/sub/x.go\n"
check true "go test under gui" "$add\tgui/x_test.go\n"
check true "go module under gui" "$add\tgui/go.mod\n"

check true "gui: a gui file" "$mod\tinternal/x.go\n$mod\tgui/src/app.rs\n" gui
check true "gui: its workflow" "$mod\t.github/workflows/gui.yml\n" gui
check true "gui: the classifier" "$mod\tscripts/ci-code-changed.sh\n" gui
check true "gui: the open rule it mirrors" "$mod\tinternal/ui/model/file_open.go\n" gui
check true "gui: the lead states it mirrors" "$mod\tinternal/session/chief_leads.go\n" gui
check true "gui: the report text it reads" "$mod\tinternal/jobevents/format.go\n" gui
check true "gui: the start receipt it reads" "$mod\tinternal/agent/subagent_background.go\n" gui
check true "gui: the receipts it reads" "$mod\tinternal/agent/subagent_call.go\n" gui
check true "gui: the message type it reads" "$mod\tinternal/message/content.go\n" gui
check true "gui: the query limit it reads" "$mod\tinternal/db/sql/messages.sql\n" gui
check true "gui: the turn cases it shares" "$mod\tinternal/message/testdata/turn_starts.json\n" gui
check true "gui: the message parts it decodes" "$mod\tinternal/message/message.go\n" gui
check true "gui: the injections it decodes" "$mod\tinternal/message/injection.go\n" gui
check true "gui: the window limits it mirrors" "$mod\tinternal/workspace/apiserver/message_window.go\n" gui
check true "gui: renamed out of gui" ":100644 100644 aaaaaaa bbbbbbb R100\tgui/a.rs\tdocs/a.rs\n" gui
check false "gui: go only" "$mod\tinternal/x.go\n$mod\tgo.mod\n" gui
check false "gui: prose only" "$mod\tAGENTS.md\n" gui
check false "gui: lookalike" "$add\tguix/a.rs\n" gui
check true "gui: no input" "" gui
check true "gui: a deleted gui file" "$del\tgui/src/old.rs\n" gui
check true "gui: a quoted path" "$add\t\"gui/caf\\\\303\\\\251.rs\"\n" gui
check "exit 2" "unknown mode" "$mod\tgui/a.rs\n" gu

# A diff larger than a pipe buffer must be read to the end, or the writer
# dies of SIGPIPE and fails the pipeline under pipefail.
big=$(for i in $(seq 1 4000); do printf '%s\tinternal/f%04d.go\n' "$mod" "$i"; done)
got=$(printf '%s\n' "$big" | "$classifier") || got="exit $?"
if [ "$got" != true ]; then
    echo "FAIL: large code diff: want true, got $got" >&2
    failed=1
fi

if [ "$failed" -ne 0 ]; then
    exit 1
fi
echo "ci-code-changed: all cases pass"
