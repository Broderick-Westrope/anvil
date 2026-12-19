#!/usr/bin/env bash
# Build Anvil and print the launch command for driving the TUI in a
# throwaway sandbox, so manual testing never touches the real config,
# session database, project state or hosts.
#
# Usage:
#   scripts/tui-test.sh            # build + print launch details (standalone)
#   scripts/tui-test.sh --hosts    # launch as a host client instead
#   scripts/tui-test.sh --reset    # also stop sandbox hosts and wipe the sandbox
#   scripts/tui-test.sh --clean    # stop sandbox hosts, remove the binary and sandbox, then exit
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BINARY="${ANVIL_TUI_BINARY:-/tmp/anvil-tui-test}"
SANDBOX="${ANVIL_TUI_SANDBOX:-/tmp/anvil-tui-sandbox}"

# stop_sandbox_hosts stops every host whose endpoint file is in the
# sandbox's run directory: SIGTERM, so it stops its MCP servers, language
# servers and shell jobs, then SIGKILL for any still up after 15 seconds.
# It checks each pid still runs the test binary's `serve`, since a dead
# host's pid may have been reused. A client starts its host by the binary's
# resolved path (/private/tmp on macOS), so both spellings match.
stop_sandbox_hosts() {
	local run="$SANDBOX/global-data/run" pids=() file pid command resolved
	[ -d "$run" ] || return 0
	resolved="$(cd "$(dirname "$BINARY")" 2>/dev/null && pwd -P)/$(basename "$BINARY")"
	for file in "$run"/*.json; do
		[ -f "$file" ] || continue
		pid="$(grep -o '"pid":[0-9]*' "$file" | head -n1 | cut -d: -f2)"
		[ -n "$pid" ] || continue
		command="$(ps -o command= -p "$pid" 2>/dev/null || true)"
		case "$command" in
		"$BINARY serve"* | "$resolved serve"*) pids+=("$pid") ;;
		esac
	done
	[ "${#pids[@]}" -gt 0 ] || return 0
	echo "Stopping sandbox hosts: ${pids[*]}" >&2
	kill -TERM "${pids[@]}" 2>/dev/null || true
	for _ in $(seq 1 30); do
		kill -0 "${pids[@]}" 2>/dev/null || return 0
		sleep 0.5
	done
	kill -KILL "${pids[@]}" 2>/dev/null || true
}

hosts=false
for arg in "$@"; do
	case "$arg" in
	--clean)
		stop_sandbox_hosts
		rm -rf "$BINARY" "$SANDBOX"
		echo "Removed $BINARY and $SANDBOX"
		exit 0
		;;
	--reset)
		stop_sandbox_hosts
		rm -rf "$SANDBOX"
		;;
	--hosts)
		hosts=true
		;;
	*)
		echo "unknown argument: $arg" >&2
		exit 2
		;;
	esac
done

mkdir -p "$SANDBOX/config" "$SANDBOX/data" "$SANDBOX/global-data"
if [ ! -f "$SANDBOX/config/anvil.json" ]; then
	cat >"$SANDBOX/config/anvil.json" <<'JSON'
{
  "$schema": "https://raw.githubusercontent.com/Broderick-Westrope/anvil/main/schema.json"
}
JSON
fi

echo "Building $BINARY..." >&2
(cd "$REPO_ROOT" && go build -o "$BINARY" .)

env="ANVIL_GLOBAL_CONFIG=$SANDBOX/config ANVIL_GLOBAL_DATA=$SANDBOX/global-data TERM=xterm-256color"
if [ "$hosts" = false ]; then
	env="$env ANVIL_STANDALONE=1"
fi

cat <<EOF
binary:  $BINARY
cwd:     $REPO_ROOT
args:    --cwd $REPO_ROOT --data-dir $SANDBOX/data
env:     $env
EOF
