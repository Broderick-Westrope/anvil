#!/usr/bin/env bash

set -euo pipefail

# Usage: mutation-check.sh <base-ref>
# Mutation-tests the Go lines changed since <base-ref> with Chimera, which
# builds each changed package once with every mutant in it and runs only
# the tests that reach each mutant. CI runs it as the required `mutation`
# check; it's quick enough to run locally before pushing.
#
# MUTATION_VERIFY re-judges that many mutants by rebuilding the package with
# each one, the slow way, and fails on any disagreement. It defaults to 20
# in CI, where it guards against Chimera itself being wrong, and 0 locally,
# since each re-judged mutant costs a full build. MUTATION_EXEMPT=true
# reports survivors without failing.
base="$1"

chimera_version="v0.3.1"
run_dir="$(mktemp -d)"
trap 'rm -rf "$run_dir"' EXIT
report="$run_dir/report.json"

if ! git rev-parse --verify --quiet "${base}^{commit}" >/dev/null; then
    echo "Base ref '$base' not found. Fetch it first (CI needs fetch-depth: 0)." >&2
    exit 1
fi

# Load only the packages the diff touches; loading the whole module would
# type-check every package for nothing.
packages=$(git diff --merge-base "$base" --name-only --diff-filter=d -- '*.go' ':(exclude)*_test.go' |
    grep -v '/testdata/' | xargs -n1 dirname | sort -u | sed 's|^|./|' || true)
if [ -z "$packages" ]; then
    echo "No changed Go files outside tests since $base; nothing to mutate."
    exit 0
fi

GOBIN="$run_dir/bin" go install "github.com/Broderick-Westrope/chimera/cmd/chimera@${chimera_version}"

# Locally, keep Chimera's last-run cache so `chimera run --mutant` can
# re-check one mutant without tracing every test again.
cache_flag=""
verify="${MUTATION_VERIFY:-0}"
if [ -n "${GITHUB_ACTIONS:-}" ]; then
    cache_flag="--no-cache"
    verify="${MUTATION_VERIFY:-20}"
fi
chimera_status=0
# shellcheck disable=SC2086
"$run_dir/bin/chimera" run --diff "$base" $cache_flag --no-fail \
    --verify "$verify" --json "$report" $packages ||
    chimera_status=$?
# With --no-fail, Chimera exits 1 only when its two engines disagreed and 2
# when it couldn't finish; survivors are read from the report below.
if [ "$chimera_status" -ne 0 ] && [ "$chimera_status" -ne 1 ]; then
    echo "chimera exited with status $chimera_status." >&2
    exit "$chimera_status"
fi
if [ ! -s "$report" ]; then
    echo "chimera wrote no report; the run was probably interrupted." >&2
    exit 1
fi

disagreements=$(jq -r '.disagreements[]?' "$report")
survivors=$(jq -r '
    .mutants[]?
    | select(.status == "LIVED" or .status == "NOT COVERED" or .status == "FLAKY")
    | [.file, .line, .column, .status, .type, .id, (.reason // ""), (.gap // ""), (.hint // "")] | join("\u001f")
' "$report")

if [ -n "$disagreements" ]; then
    echo
    echo "Chimera's fast and slow engines disagreed, so its verdicts can't be trusted:"
    printf '  %s\n' "$disagreements"
fi

if [ -z "$survivors" ] && [ -z "$disagreements" ]; then
    # A change with no mutable operators (a comment, a rename) reports its
    # mutants as null rather than an empty list.
    if [ "$(jq '.mutants | length' "$report")" -eq 0 ]; then
        echo "The changed lines have no mutants."
    else
        echo "Every mutant on changed lines was killed."
    fi
    exit 0
fi

if [ -n "$survivors" ]; then
    count=$(printf '%s\n' "$survivors" | wc -l | tr -d ' ')
    echo
    echo "$count mutant(s) on changed lines were not caught by tests:"
    summary="${GITHUB_STEP_SUMMARY:-/dev/null}"
    {
        echo "## Mutation testing"
        echo
        echo "$count mutant(s) on changed lines were not caught by tests."
        echo
        echo "| Location | Status | Mutation | ID | What's missing |"
        echo "| --- | --- | --- | --- | --- |"
    } >>"$summary"
    while IFS=$'\x1f' read -r file line column status mutation id reason gap hint; do
        case "$status" in
        LIVED) message="A $mutation mutation here survived: no test failed when this line changed." ;;
        "NOT COVERED") message="No test runs this line, so a $mutation mutation here goes unnoticed." ;;
        *) message="The tests couldn't judge a $mutation mutation here: $reason" ;;
        esac
        if [ -n "$hint" ]; then
            message="$message ($gap gap) $hint"
        fi
        echo "  $file:$line:$column  $status  $mutation  $id"
        if [ -n "$hint" ]; then
            echo "      $gap gap: $hint"
        fi
        echo "| \`$file:$line:$column\` | $status | $mutation | \`$id\` | ${hint//|/\\|} |" >>"$summary"
        if [ -n "${GITHUB_ACTIONS:-}" ]; then
            echo "::error file=$file,line=$line,col=$column,title=Mutant $status::$message"
        fi
    done <<<"$survivors"
    echo
    echo "Re-check one after adding a test: go run github.com/Broderick-Westrope/chimera/cmd/chimera@$chimera_version run --mutant '<id>' ./<package>"
fi

echo
if [ "${MUTATION_EXEMPT:-}" = "true" ]; then
    echo "The PR is labelled mutation-exempt, so these are reported without failing."
    exit 0
fi
if [ -n "$survivors" ]; then
    echo "Add or strengthen tests so each of these makes a test fail."
fi
exit 1
