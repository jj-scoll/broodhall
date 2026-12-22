#!/bin/bash
# rehearse-install.sh <dist> [root]
# Installs the archives in <dist> (the eight archives and checksums.txt a release is about to
# publish) the way a user's machine does, for the platform it runs on, and uses them once. The
# release workflow runs it on each platform before it creates the release.
#   guardrails  `run.sh install` through GUARDRAILS_RELEASE_URL, then `ls` must pass the guard
#               and a force push must be blocked (hook JSON on stdin; nothing is executed).
#   memory      `run.sh install` through MEMORY_RELEASE_URL, then the daemon must load the
#               shipped DuckDB extensions (Quack up) and answer a search, and the same archive
#               with four bytes added must not install.
# The plugins run from a copy of [root] (default: this repository) whose checksums.txt pins the
# <dist> sums, as the release commits them. State, config and sockets all go to a temporary
# directory. The daemon listens on its real loopback ports: run it where no other daemon does.
# REHEARSE_WAIT: seconds to wait for the daemon (default 60).
# shellcheck disable=SC2015 # `a && b || die`: die when either fails, which is intended
set -u
usage() { echo "usage: rehearse-install.sh <dist> [root]" >&2; exit 2; }
[ "$#" -ge 1 ] || usage
here=$(cd "$(dirname "$0")" && pwd)
dist=$(cd "$1" && pwd) || usage
src=$(cd "${2:-$here/../..}" && pwd) || usage

# A short path: the daemon's unix socket lives under it, and macOS's $TMPDIR is long.
tmp=$(mktemp -d /tmp/rehearse.XXXXXX) || exit 1
daemon=
cleanup() {
	[ -z "$daemon" ] || { kill "$daemon" 2>/dev/null; wait "$daemon" 2>/dev/null; }
	rm -rf "$tmp"
}
trap cleanup EXIT
die() {
	echo "rehearsal FAILED: $1" >&2
	for f in "$tmp"/*.log "$tmp"/memory-data/memory.log "$tmp"/state/memory.log; do
		[ -s "$f" ] && { echo "--- ${f##*/}" >&2; tail -n 30 "$f" >&2; }
	done
	exit 1
}

# Nothing from the caller's own plugin setup may steer the launchers or the binaries.
for v in $(compgen -e); do
	case $v in CLAUDE_PLUGIN_* | GUARDRAILS_* | CLAUDE_TOOLS_* | MEMORY_* | HANDOFF_*) unset "$v" ;; esac
done

ver=$(sed -n 's/^ *"version": *"\([^"]*\)".*/\1/p' "$src/plugins/guardrails/.claude-plugin/plugin.json")
[ -n "$ver" ] || die "no version in $src/plugins/guardrails/.claude-plugin/plugin.json"
mkdir -p "$tmp/root/plugins" "$tmp/release/v$ver" "$tmp/tampered/v$ver" "$tmp/run" "$tmp/config" || die "cannot set up $tmp"
chmod 700 "$tmp/run"
cp -R "$src/plugins/guardrails" "$src/plugins/memory" "$tmp/root/plugins/" || die "cannot copy the plugins"
rm -f "$tmp"/root/plugins/*/checksums.txt
"$here/pin-checksums.sh" write "$dist/checksums.txt" "$ver" "$tmp/root" || die "cannot pin checksums.txt"
cp "$dist"/* "$tmp/release/v$ver/" || die "cannot copy $dist"

export CLAUDE_CONFIG_DIR=$tmp/config MEMORY_CONFIG_DIRS=$tmp/config MEMORY_DIR=$tmp/state
export XDG_RUNTIME_DIR=$tmp/run XDG_CONFIG_HOME=$tmp/xdg-config XDG_DATA_HOME=$tmp/xdg-data

# guardrails
export CLAUDE_PLUGIN_ROOT=$tmp/root/plugins/guardrails CLAUDE_PLUGIN_DATA=$tmp/guardrails-data
export GUARDRAILS_RELEASE_URL=file://$tmp/release
run_sh=$CLAUDE_PLUGIN_ROOT/scripts/run.sh
out=$(sh "$run_sh" install </dev/null 2>&1) # exits 0 whatever happens: look for the binary
[ -x "$CLAUDE_PLUGIN_DATA/bin/$ver/guardrails" ] || die "guardrails did not install: $out"
echo "guardrails $ver installed"

# guard <command>: one Bash PreToolUse call through the launcher; sets rc and out.
guard() {
	out=$(printf '{"session_id":"rehearsal","cwd":"%s","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"%s"}}' "$tmp" "$1" |
		sh "$run_sh" pre-tool-use 2>&1)
	rc=$?
}
guard 'ls'
case $rc:$out in
*'"permissionDecision":"deny"'* | *'"permissionDecision":"ask"'*) die "ls did not pass (exit $rc): $out" ;;
0:*) echo "guardrails: ls passed" ;;
*) die "ls did not pass (exit $rc): $out" ;;
esac
guard 'git push --force origin main'
# Exit 2 with BLOCKED is also what the launcher says when it has no binary.
case $rc:$out in
*"is not installed"*) die "the force push was blocked by the launcher, not the binary: $out" ;;
2:*BLOCKED*) echo "guardrails: force push blocked" ;;
*) die "the force push was not blocked (exit $rc): $out" ;;
esac

# memory
export CLAUDE_PLUGIN_ROOT=$tmp/root/plugins/memory CLAUDE_PLUGIN_DATA=$tmp/memory-data
export MEMORY_RELEASE_URL=file://$tmp/release
run_sh=$CLAUDE_PLUGIN_ROOT/scripts/run.sh
sh "$run_sh" install </dev/null >"$tmp/install.log" 2>&1
mbin=$CLAUDE_PLUGIN_DATA/bin/$ver/memory
[ -x "$mbin" ] || die "memory did not install"
echo "memory $ver installed"

MEMORY_EXT_DIR=${mbin%/*}/ext "$mbin" serve </dev/null >"$tmp/serve.log" 2>&1 &
daemon=$!
left=${REHEARSE_WAIT:-60}
answered='' quack=''
while :; do
	printf '%s\n' \
		'{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"rehearsal","version":"1"}}}' \
		'{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"query":"rehearsal"}}}' |
		sh "$run_sh" mcp >"$tmp/mcp.log" 2>>"$tmp/install.log"
	grep '"id":2[,}]' "$tmp/mcp.log" | grep -q '"isError":false' && answered=1
	grep -q 'memory quack: serving' "$MEMORY_DIR/memory.log" 2>/dev/null && quack=1
	[ -n "$answered" ] && [ -n "$quack" ] && break
	left=$((left - 1))
	[ "$left" -gt 0 ] && kill -0 "$daemon" 2>/dev/null || break
	sleep 1
done
[ -n "$answered" ] || die "the memory daemon did not answer a search"
[ -n "$quack" ] || die "Quack did not start, so the shipped DuckDB extensions are not proven to load"
echo "memory: daemon answered a search with Quack up"

case $(uname -m) in x86_64 | amd64) arch=amd64 ;; *) arch=arm64 ;; esac
asset=memory_$(uname -s | tr '[:upper:]' '[:lower:]')_$arch.tar.xz
# Four zero bytes are valid xz stream padding: the archive still unpacks, only its sum differs.
cp "$tmp/release/v$ver/$asset" "$tmp/tampered/v$ver/" && head -c 4 /dev/zero >>"$tmp/tampered/v$ver/$asset" || die "cannot tamper with $asset"
CLAUDE_PLUGIN_DATA=$tmp/tampered-data MEMORY_RELEASE_URL=file://$tmp/tampered \
	sh "$run_sh" install </dev/null >>"$tmp/install.log" 2>&1
[ ! -e "$tmp/tampered-data/bin/$ver/memory" ] || die "a tampered archive was installed"
echo "memory: tampered archive refused"
echo "rehearsal passed for $ver"
