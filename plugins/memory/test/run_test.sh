#!/bin/bash
# Fail-open tests for plugins/memory/scripts/run.sh. No dependencies beyond sh, tar, curl,
# sha256sum or shasum. Run: bash plugins/memory/test/run_test.sh
#
# Contract under test: whatever goes wrong (no binary, failed download, checksum mismatch,
# unsupported platform, crashing binary, hung binary, daemon down), the launcher exits 0 and
# writes nothing to stdout, and an unverified binary is never executed.
set -u
here=$(cd "$(dirname "$0")" && pwd)
src=$(cd "$here/.." && pwd)

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# The launcher runs from a copy of the plugin that has no checksums.txt: the file in the
# checkout pins the real release archives, and these cases install fake ones. The cases about
# the pin write their own.
root=$tmp/plugin
mkdir -p "$root" && cp -R "$src/scripts" "$src/.claude-plugin" "$src/hooks" "$root/"
run_sh=$root/scripts/run.sh
ver=$(sed -n 's/^ *"version": *"\([^"]*\)".*/\1/p' "$root/.claude-plugin/plugin.json")
pass=0 fail=0

ok() { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL %s: %s\n' "$1" "$2"; }

if command -v sha256sum >/dev/null; then sum=sha256sum; else sum='shasum -a 256'; fi
os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $(uname -m) in x86_64 | amd64) arch=amd64 ;; *) arch=arm64 ;; esac
asset=memory_${os}_$arch.tar.xz

# A stub binary. STUB_MODE picks the behaviour; STUB_MARK records every execution.
mkstub() {
	cat >"$1" <<'EOF'
#!/bin/sh
[ -n "${STUB_MARK-}" ] && echo "$* dir=${MEMORY_DIR-} ext=${MEMORY_EXT_DIR-}" >>"$STUB_MARK"
[ "$1" = version ] && exit 0
if [ "$1" = handover ]; then
	case "${STUB_HANDOVER-}" in
	crash) echo "boom" >&2; exit 5 ;;
	hang) echo $$ >"$STUB_PIDFILE.handover"; exec sleep 30 ;;
	legacy) echo "an older memory daemon is still running; run pkill"; exit 3 ;;
	esac
	exit 0
fi
case "${STUB_MODE-ok}" in
ok)
	case "$1" in
	context) cat >/dev/null; echo '{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"stub memory"}}' ;;
	lookup) cat >/dev/null; echo '{"hookSpecificOutput":{"hookEventName":"PreToolUse","additionalContext":"stub lookup"}}' ;;
	serve) exit 0 ;;
	cost) sleep "${STUB_SLEEP-0}"; echo "stub cost $*" ;;
	resume) echo "stub resume $*" ;;
	import) echo "stub import $*" ;;
	*) cat >/dev/null ;;
	esac ;;
crash) echo '{"decision":"block","reason":"partial"}'; echo "boom" >&2; exit 3 ;;
hang) echo $$ >"$STUB_PIDFILE"; exec sleep 30 ;;
daemon-down) cat >/dev/null; echo "memory: cannot reach daemon" >&2; exit 1 ;;
serve-hangs) case "$1" in serve) echo $$ >"$STUB_PIDFILE.serve"; exec sleep 30 ;; context) cat >/dev/null; echo '{"ctx":1}' ;; esac ;;
esac
EOF
	chmod +x "$1"
}

# A fake release dir for tag v$ver with a good tarball (the binary plus the DuckDB
# extensions it loads, in ext/, and the licence files) and matching checksums. NO_EXT=1 leaves ext/ out.
exts="fts httpfs quack"
mkrelease() {
	rel=$1
	mkdir -p "$rel/v$ver" "$rel/work"
	mkstub "$rel/work/memory"
	mkdir -p "$rel/work/LICENSES"
	for f in LICENSE NOTICE LICENSES/Apache-2.0.txt; do echo text >"$rel/work/$f"; done
	if [ -n "${NO_EXT-}" ]; then
		tar -cJf "$rel/v$ver/$asset" -C "$rel/work" memory LICENSE NOTICE LICENSES
	else
		mkdir -p "$rel/work/ext"
		for e in $exts; do echo "$e" >"$rel/work/ext/$e.duckdb_extension"; done
		tar -cJf "$rel/v$ver/$asset" -C "$rel/work" memory ext LICENSE NOTICE LICENSES
	fi
	(cd "$rel/v$ver" && $sum "$asset" >checksums.txt)
}

# case <name>: fresh sandbox dirs and a clean environment.
newcase() {
	c=$tmp/$1
	mkdir -p "$c/data" "$c/path"
	: >"$c/mark"
	unset MEMORY_BIN STUB_MODE STUB_HANDOVER MEMORY_HANDOVER_TIMEOUT MEMORY_NO_DAEMON MEMORY_DIR MEMORY_EXT_DIR XDG_DATA_HOME NO_EXT
	export CLAUDE_PLUGIN_ROOT=$root CLAUDE_PLUGIN_DATA=$c/data HOME=$c/home
	export STUB_MARK=$c/mark STUB_PIDFILE=$c/pid MEMORY_HOOK_TIMEOUT=2
	export MEMORY_RELEASE_URL=file://$c/no-such-release
}

# hook <case> <args...>: run the launcher the way Claude Code does, capture stdout/rc/seconds.
hook() {
	c=$tmp/$1
	shift
	local t0 t1
	t0=$(date +%s)
	out=$(printf '{"cwd":"/tmp","source":"startup"}' | sh "$run_sh" "$@" 2>"$c/stderr")
	rc=$?
	t1=$(date +%s)
	secs=$((t1 - t0))
}

# settle <case>: wait (up to 15 s) for a background install to release its lock.
settle() {
	local i=0
	while [ -d "$tmp/$1/data/bin/.install-lock" ] && [ $i -lt 30 ]; do sleep 0.5; i=$((i + 1)); done
}

expect_open() { # <name> : exit 0 and empty stdout
	if [ "$rc" -ne 0 ]; then
		bad "$1" "exit $rc, want 0"
	elif [ -n "$out" ]; then
		bad "$1" "stdout not empty: $out"
	else
		ok "$1"
	fi
}

# --- 1. binary missing, download unavailable
newcase t1
hook t1 session-start
expect_open "binary missing and download fails (session-start)"
settle t1
hook t1 context
expect_open "binary missing (context)"
hook t1 mcp
expect_open "binary missing (mcp)"

# --- 2. positive control: the first session-start installs in the background and prints
# nothing; the installer starts the daemon; the next session-start passes context through
newcase t2
mkrelease "$tmp/t2/rel"
export MEMORY_RELEASE_URL=file://$tmp/t2/rel
hook t2 session-start
expect_open "first session-start returns at once while installing"
settle t2
if [ -x "$tmp/t2/data/bin/$ver/memory" ]; then ok "background install puts the binary in place"; else bad "background install puts the binary in place" "no binary; log: $(cat "$tmp/t2/data/memory.log" 2>/dev/null)"; fi
if grep -q '^serve ' "$tmp/t2/mark"; then ok "background install starts the daemon"; else bad "background install starts the daemon" "mark: $(cat "$tmp/t2/mark")"; fi
hook t2 session-start
if [ "$rc" -eq 0 ] && printf %s "$out" | grep -q 'stub memory'; then
	ok "next session-start passes context through"
else
	bad "next session-start passes context through" "rc=$rc out=$out"
fi
if jq -e '.hooks.SessionStart[0].hooks[0].timeout <= 15' "$root/hooks/hooks.json" >/dev/null 2>&1; then ok "SessionStart hook timeout is at most 15 s"; else bad "SessionStart hook timeout is at most 15 s" "$(jq -c '.hooks.SessionStart' "$root/hooks/hooks.json")"; fi
missing=
for e in $exts; do [ -f "$tmp/t2/data/bin/$ver/ext/$e.duckdb_extension" ] || missing="$missing $e"; done
if [ -z "$missing" ]; then ok "install unpacks the DuckDB extensions next to the binary"; else bad "install unpacks the DuckDB extensions next to the binary" "missing:$missing"; fi
# The launcher leaves MEMORY_DIR to the binary's own default and points it at the extensions
# installed with this version.
if grep -q "^context dir= ext=$tmp/t2/data/bin/$ver/ext\$" "$tmp/t2/mark"; then
	ok "binary runs with its own state dir default and the installed extension dir"
else
	bad "binary runs with its own state dir default and the installed extension dir" "$(cat "$tmp/t2/mark")"
fi

# --- 2b. a tarball without the extensions is a failed install: nothing installed, nothing run
newcase t2b
NO_EXT=1 mkrelease "$tmp/t2b/rel"
export MEMORY_RELEASE_URL=file://$tmp/t2b/rel
hook t2b session-start
expect_open "tarball without extensions (session-start)"
settle t2b
if [ -e "$tmp/t2b/data/bin/$ver/memory" ]; then bad "tarball without extensions installs no binary" "binary present"; else ok "tarball without extensions installs no binary"; fi
if [ -s "$tmp/t2b/mark" ]; then bad "tarball without extensions never executes" "stub ran"; else ok "tarball without extensions never executes"; fi

# --- 2c. PreToolUse lookup: passes context through, and is wired in hooks.json
newcase t2c
mkstub "$tmp/t2c/memory"
export MEMORY_BIN=$tmp/t2c/memory
hook t2c lookup
if [ "$rc" -eq 0 ] && printf %s "$out" | grep -q 'stub lookup'; then ok "lookup passes its context through"; else bad "lookup passes its context through" "rc=$rc out=$out"; fi
export STUB_MODE=crash
hook t2c lookup
expect_open "lookup crash prints nothing"
# A Go panic exits 2, which from a PreToolUse hook would block the edit.
printf '#!/bin/sh\ncat >/dev/null\necho partial\necho "panic: boom" >&2\nexit 2\n' >"$tmp/t2c/panics"
chmod +x "$tmp/t2c/panics"
MEMORY_BIN=$tmp/t2c/panics
hook t2c lookup
expect_open "lookup that panics (exit 2) does not block the edit"
# lookup runs before every edit: no temp dir, no watchdog, no copy of the payload.
export MEMORY_BIN=$tmp/t2c/memory STUB_MODE=ok
mkdir -p "$tmp/t2c/shim"
for t in mktemp sleep cat rm mkdir; do
	printf '#!/bin/sh\necho %s >>"%s"\nexec %s "$@"\n' "$t" "$tmp/t2c/ran" "$(command -v "$t")" >"$tmp/t2c/shim/$t"
	chmod +x "$tmp/t2c/shim/$t"
done
: >"$tmp/t2c/ran"
old_path=$PATH
PATH=$tmp/t2c/shim:$PATH
# With no runtime dir (macOS) every mode first makes a private one, so this case brings its own.
XDG_RUNTIME_DIR=$tmp/t2c hook t2c lookup
PATH=$old_path
# The stub itself runs cat once.
got=$(tr '\n' ' ' <"$tmp/t2c/ran")
if printf %s "$out" | grep -q 'stub lookup' && [ "$got" = "cat " ]; then ok "lookup starts no process but the binary"; else bad "lookup starts no process but the binary" "out=$out ran: $got"; fi
export STUB_MODE=crash
if jq -e '.hooks.PreToolUse[] | select(.matcher == "Edit|Write|NotebookEdit") | .hooks[] | select(.command | endswith("run.sh\" lookup"))' "$root/hooks/hooks.json" >/dev/null 2>&1; then
	ok "hooks.json runs lookup before Edit, Write and NotebookEdit"
else
	bad "hooks.json runs lookup before Edit, Write and NotebookEdit" "no matching PreToolUse entry"
fi

# --- 2d. PostCompact compact-capture: wired in hooks.json, prints nothing whatever the binary
# does, and a payload is never lost: with no binary (or a binary that fails) the raw payload
# is spooled for the daemon to ingest.
if jq -e '.hooks.PostCompact[0].hooks[] | select(.command | endswith("run.sh\" compact-capture"))' "$root/hooks/hooks.json" >/dev/null 2>&1; then
	ok "hooks.json runs compact-capture on PostCompact"
else
	bad "hooks.json runs compact-capture on PostCompact" "no PostCompact entry"
fi
payload='{"session_id":"abc-1","cwd":"/tmp","hook_event_name":"PostCompact","trigger":"manual","compact_summary":"we fixed it"}'
cc() { # <case> : run compact-capture with $payload
	c=$tmp/$1
	out=$(printf '%s' "$payload" | sh "$run_sh" compact-capture 2>"$c/stderr")
	rc=$?
}
newcase t2d
export MEMORY_DIR=$tmp/t2d/mem
cc t2d
expect_open "compact-capture with no binary prints nothing"
n=$(ls "$MEMORY_DIR/compactions"/*.json 2>/dev/null | wc -l)
if [ "$n" -eq 1 ] && grep -q 'we fixed it' "$MEMORY_DIR"/compactions/*.json; then ok "compact-capture with no binary spools the raw payload"; else bad "compact-capture with no binary spools the raw payload" "files=$n"; fi
if ls "$MEMORY_DIR/compactions"/.* >/dev/null 2>&1 && [ -n "$(find "$MEMORY_DIR/compactions" -name '.*.tmp' 2>/dev/null)" ]; then bad "no temp files left in the spool" "$(ls -a "$MEMORY_DIR/compactions")"; else ok "no temp files left in the spool"; fi
# The raw spool reaches its final name only by a rename from a dot-tmp file, so the daemon never
# reads a half-written copy: a shim mv records what it is asked to move.
newcase t2d-mv
real_mv=$(command -v mv)
mkdir -p "$tmp/t2d-mv/shim"
printf '#!/bin/sh\necho "$*" >>"%s"\nexec "%s" "$@"\n' "$tmp/t2d-mv/mvlog" "$real_mv" >"$tmp/t2d-mv/shim/mv"
chmod +x "$tmp/t2d-mv/shim/mv"
export MEMORY_DIR=$tmp/t2d-mv/mem
out=$(printf '%s' "$payload" | PATH="$tmp/t2d-mv/shim:$PATH" sh "$run_sh" compact-capture 2>/dev/null)
if grep -q '/\.raw-[^ ]*\.json\.tmp .*/raw-[^ ]*\.json$' "$tmp/t2d-mv/mvlog" 2>/dev/null; then ok "the raw spool is written to a dot-tmp name and renamed"; else bad "the raw spool is written to a dot-tmp name and renamed" "mv log: $(cat "$tmp/t2d-mv/mvlog" 2>&1)"; fi
newcase t2d-stub
mkstub "$tmp/t2d-stub/memory"
export MEMORY_BIN=$tmp/t2d-stub/memory MEMORY_DIR=$tmp/t2d-stub/mem
cc t2d-stub
expect_open "compact-capture with a working binary prints nothing"
if grep -q '^compact-capture ' "$tmp/t2d-stub/mark" && [ ! -d "$MEMORY_DIR/compactions" ]; then ok "compact-capture hands the payload to the binary, no shell spool"; else bad "compact-capture hands the payload to the binary, no shell spool" "mark: $(cat "$tmp/t2d-stub/mark")"; fi
export STUB_MODE=crash
cc t2d-stub
expect_open "compact-capture with a crashing binary prints nothing"
if [ "$(ls "$MEMORY_DIR/compactions"/*.json 2>/dev/null | wc -l)" -eq 1 ]; then ok "a failed compact-capture falls back to the raw spool"; else bad "a failed compact-capture falls back to the raw spool" "$(ls -a "$MEMORY_DIR/compactions" 2>&1)"; fi

# --- 3. checksum mismatch: never execute, never install
newcase t3
mkrelease "$tmp/t3/rel"
echo "0000000000000000000000000000000000000000000000000000000000000000  $asset" >"$tmp/t3/rel/v$ver/checksums.txt"
export MEMORY_RELEASE_URL=file://$tmp/t3/rel
hook t3 session-start
expect_open "checksum mismatch (session-start)"
settle t3
if [ -e "$tmp/t3/data/bin/$ver/memory" ]; then bad "checksum mismatch installs nothing" "binary present"; else ok "checksum mismatch installs nothing"; fi
if [ -s "$tmp/t3/mark" ]; then bad "checksum mismatch never executes the binary" "stub ran: $(cat "$tmp/t3/mark")"; else ok "checksum mismatch never executes the binary"; fi
hook t3 context
expect_open "checksum mismatch (context after failed install)"

# --- 3b. checksums.txt has no line for this asset
newcase t3b
mkrelease "$tmp/t3b/rel"
echo "deadbeef  some_other_asset.tar.gz" >"$tmp/t3b/rel/v$ver/checksums.txt"
export MEMORY_RELEASE_URL=file://$tmp/t3b/rel
hook t3b session-start
expect_open "checksums.txt lacks the asset"
settle t3b
if [ -s "$tmp/t3b/mark" ]; then bad "unlisted asset never executes" "stub ran"; else ok "unlisted asset never executes"; fi

# --- 3c. checksums.txt in the plugin (from the git checkout) is the only source of the expected
# hash when it is there; the release's own checksums.txt is then never read.
# pinned <case> <version> [sum [name]]: after newcase and mkrelease, gives the case its own
# plugin copy whose checksums.txt is for <version> and lists the archive under <name> with
# <sum>. The defaults are the archive's real sum and name.
pinned() {
	c=$tmp/$1
	cp -R "$root" "$c/plugin"
	export CLAUDE_PLUGIN_ROOT=$c/plugin MEMORY_RELEASE_URL=file://$c/rel
	{
		echo "# version $2"
		echo "${3:-$($sum "$c/rel/v$ver/$asset" | cut -d' ' -f1)}  ${4:-$asset}"
	} >"$c/plugin/checksums.txt"
}
# refused <case> <name> <log text>: nothing installed, nothing run, and the log says why
refused() {
	if [ ! -e "$tmp/$1/data/bin/$ver/memory" ] && [ ! -s "$tmp/$1/mark" ] && grep -q "$3" "$tmp/$1/data/memory.log" 2>/dev/null; then
		ok "$2"
	else
		bad "$2" "binary: $(ls "$tmp/$1/data/bin/$ver" 2>&1) mark: $(cat "$tmp/$1/mark") log: $(cat "$tmp/$1/data/memory.log" 2>/dev/null)"
	fi
}
newcase t3c
mkrelease "$tmp/t3c/rel"
pinned t3c "$ver"
rm "$tmp/t3c/rel/v$ver/checksums.txt"
hook t3c install
expect_open "a matching pin (install)"
if [ -x "$tmp/t3c/data/bin/$ver/memory" ]; then ok "a matching pin installs without the release's checksums.txt"; else bad "a matching pin installs without the release's checksums.txt" "log: $(cat "$tmp/t3c/data/memory.log" 2>/dev/null)"; fi

# The archive and the release's checksums.txt were replaced together: the pin refuses it.
newcase t3d
mkrelease "$tmp/t3d/rel"
pinned t3d "$ver" "$(printf '%064d' 1)"
hook t3d install
expect_open "an archive that differs from the pin (install)"
refused t3d "an archive that differs from the pin is refused, whatever the release's checksums.txt says" "checksum mismatch for $asset against the plugin's checksums.txt"

# A pin for another version is refused, not skipped in favour of the release's file.
newcase t3e
mkrelease "$tmp/t3e/rel"
pinned t3e 0.0.0
hook t3e install
expect_open "a pin for another version (install)"
refused t3e "a pin for another version installs nothing and says so" "the plugin's checksums.txt is not for version $ver"

# A pin with no line for the archive is refused, though the release's file lists it.
newcase t3f
mkrelease "$tmp/t3f/rel"
pinned t3f "$ver" "" some_other_asset.tar.gz
hook t3f install
expect_open "a pin without the archive (install)"
refused t3f "a pin without the archive installs nothing and names it" "the plugin's checksums.txt has no entry for $asset"

# With shasum only (no sha256sum on PATH) the pin accepts and refuses the same way. Where the
# machine has no shasum, a stand-in that calls sha256sum takes its place, so the launcher's
# shasum command line still runs.
real256=$(command -v sha256sum || true)
mkdir -p "$tmp/shasum-path"
while IFS= read -r d; do # one PATH entry per line, so entries with spaces stay whole
	[ -n "$d" ] || continue
	for f in "$d"/*; do
		n=${f##*/}
		[ "$n" = sha256sum ] || [ -e "$tmp/shasum-path/$n" ] || ln -s "$f" "$tmp/shasum-path/$n" 2>/dev/null
	done
done < <(printf '%s\n' "$PATH" | tr : '\n')
if [ ! -e "$tmp/shasum-path/shasum" ]; then
	printf '#!/bin/sh\n[ "$1" = -a ] && [ "$2" = 256 ] || exit 64\nshift 2\nexec %s "$@"\n' "$real256" >"$tmp/shasum-path/shasum"
	chmod +x "$tmp/shasum-path/shasum"
fi
newcase t3g
mkrelease "$tmp/t3g/rel"
pinned t3g "$ver"
PATH=$tmp/shasum-path hook t3g install
if [ -x "$tmp/t3g/data/bin/$ver/memory" ]; then ok "shasum: a matching pin installs"; else bad "shasum: a matching pin installs" "log: $(cat "$tmp/t3g/data/memory.log" 2>/dev/null)"; fi
newcase t3h
mkrelease "$tmp/t3h/rel"
pinned t3h "$ver" "$(printf '%064d' 1)"
PATH=$tmp/shasum-path hook t3h install
refused t3h "shasum: a mismatched pin is refused" "checksum mismatch for $asset"

# --- 4. unsupported platform: stub uname, and curl must not be called
newcase t4
mkdir -p "$tmp/t4/path"
cat >"$tmp/t4/path/uname" <<'EOF'
#!/bin/sh
case "$1" in -s) echo Plan9 ;; -m) echo riscv64 ;; *) echo Plan9 ;; esac
EOF
cat >"$tmp/t4/path/curl" <<EOF
#!/bin/sh
echo curl >>"$tmp/t4/curl-called"
exit 1
EOF
chmod +x "$tmp/t4/path/uname" "$tmp/t4/path/curl"
old_path=$PATH
PATH=$tmp/t4/path:$PATH
hook t4 session-start
settle t4
PATH=$old_path
expect_open "unsupported platform"
if [ -e "$tmp/t4/curl-called" ]; then bad "unsupported platform skips the download" "curl was called"; else ok "unsupported platform skips the download"; fi

# --- 4b. Linux without xz: GNU tar cannot unpack .tar.xz, so the install stops before the
# download and says why. PATH is a farm of links to every program except xz, and uname says
# Linux, so this runs on macOS CI too.
newcase t4b
mkdir -p "$tmp/t4b/path"
old_ifs=$IFS
IFS=:
for d in $PATH; do
	for f in "$d"/*; do
		n=${f##*/}
		[ "$n" = xz ] || [ -e "$tmp/t4b/path/$n" ] || [ ! -x "$f" ] || ln -s "$f" "$tmp/t4b/path/$n"
	done
done
IFS=$old_ifs
rm -f "$tmp/t4b/path/uname" "$tmp/t4b/path/curl"
cat >"$tmp/t4b/path/uname" <<'EOF'
#!/bin/sh
case "$1" in -m) echo x86_64 ;; *) echo Linux ;; esac
EOF
cat >"$tmp/t4b/path/curl" <<EOF
#!/bin/sh
echo curl >>"$tmp/t4b/curl-called"
exit 1
EOF
chmod +x "$tmp/t4b/path/uname" "$tmp/t4b/path/curl"
old_path=$PATH
PATH=$tmp/t4b/path
if command -v xz >/dev/null 2>&1; then xz_hidden=no; else xz_hidden=yes; fi
hook t4b session-start
settle t4b
PATH=$old_path
if [ "$xz_hidden" = yes ]; then ok "test PATH hides xz"; else bad "test PATH hides xz" "xz still found"; fi
expect_open "Linux without xz"
if [ -e "$tmp/t4b/curl-called" ]; then bad "Linux without xz skips the download" "curl was called"; else ok "Linux without xz skips the download"; fi
if grep -q 'xz not found (install xz-utils)' "$tmp/t4b/data/memory.log" 2>/dev/null; then
	ok "Linux without xz logs the fix"
else
	bad "Linux without xz logs the fix" "log: $(cat "$tmp/t4b/data/memory.log" 2>/dev/null)"
fi

# --- 5. binary crashes after printing a block decision
newcase t5
mkstub "$tmp/t5/memory"
export MEMORY_BIN=$tmp/t5/memory STUB_MODE=crash
hook t5 context
expect_open "binary crashes with partial block JSON on stdout (context)"
hook t5 session-start
expect_open "binary crashes (session-start)"

# --- 6. binary hangs: killed at the timeout, no stdout, process gone
newcase t6
mkstub "$tmp/t6/memory"
export MEMORY_BIN=$tmp/t6/memory STUB_MODE=hang MEMORY_HOOK_TIMEOUT=1
hook t6 context
expect_open "binary hangs (context)"
if [ "$secs" -le 4 ]; then ok "hang returns within the timeout (${secs}s)"; else bad "hang returns within the timeout" "took ${secs}s"; fi
sleep 1
if [ -s "$tmp/t6/pid" ] && kill -0 "$(cat "$tmp/t6/pid")" 2>/dev/null; then
	bad "hung binary is killed" "pid $(cat "$tmp/t6/pid") still alive"
	kill -9 "$(cat "$tmp/t6/pid")" 2>/dev/null
else
	ok "hung binary is killed"
fi

# --- 7. daemon down: context client exits 1
newcase t7
mkstub "$tmp/t7/memory"
export MEMORY_BIN=$tmp/t7/memory STUB_MODE=daemon-down
hook t7 context
expect_open "daemon down (context exits 1)"
hook t7 session-start
expect_open "daemon down (session-start)"

# --- 8. the daemon spawn must not block the hook, and must not leak onto stdout
newcase t8
mkstub "$tmp/t8/memory"
export MEMORY_BIN=$tmp/t8/memory STUB_MODE=serve-hangs MEMORY_HOOK_TIMEOUT=2
hook t8 session-start
if [ "$rc" -eq 0 ] && [ "$secs" -le 4 ] && [ "$out" = '{"ctx":1}' ]; then
	ok "a long-running serve is detached and does not block session-start (${secs}s)"
else
	bad "a long-running serve is detached and does not block session-start" "rc=$rc secs=$secs out=$out"
fi
[ -s "$tmp/t8/pid.serve" ] && kill "$(cat "$tmp/t8/pid.serve")" 2>/dev/null

# --- 9. data directory not writable
newcase t9
mkdir -p "$tmp/t9/ro"
chmod 500 "$tmp/t9/ro"
export CLAUDE_PLUGIN_DATA=$tmp/t9/ro/nested
mkrelease "$tmp/t9/rel"
export MEMORY_RELEASE_URL=file://$tmp/t9/rel
hook t9 session-start
settle t9
expect_open "data dir not writable"
chmod 700 "$tmp/t9/ro"

# --- 9b. an existing bin/ it cannot write: the log says so, as for a data dir it cannot create
newcase t9b
if [ "$(id -u)" -eq 0 ]; then
	ok "read-only bin/ logs cannot write (skipped as root)"
else
	mkdir -p "$tmp/t9b/data/bin"
	chmod 555 "$tmp/t9b/data/bin"
	hook t9b session-start
	chmod 755 "$tmp/t9b/data/bin"
	expect_open "read-only bin/"
	if grep -q "cannot write $tmp/t9b/data/bin" "$tmp/t9b/data/memory.log" 2>/dev/null; then
		ok "read-only bin/ logs cannot write"
	else
		bad "read-only bin/ logs cannot write" "log: $(cat "$tmp/t9b/data/memory.log" 2>/dev/null)"
	fi
fi

# --- 10. diagnostics go to a log or stderr, never stdout (covered above); a failure leaves a trace
newcase t10
hook t10 session-start
settle t10
if [ -s "$tmp/t10/stderr" ] || [ -s "$tmp/t10/data/memory.log" ]; then ok "failure leaves a diagnostic in stderr or the log"; else bad "failure leaves a diagnostic in stderr or the log" "nothing written"; fi

# A curl stub for the next cases: records each call, then sleeps CURL_SLEEP seconds and fails.
mkcurl() {
	mkdir -p "$1"
	cat >"$1/curl" <<EOF
#!/bin/sh
echo curl >>"$1/curl-called"
sleep \${CURL_SLEEP:-0}
exit 1
EOF
	chmod +x "$1/curl"
}

# --- 11. a slow download does not hold up session-start
newcase t11
mkcurl "$tmp/t11/path"
old_path=$PATH
PATH=$tmp/t11/path:$PATH CURL_SLEEP=4 hook t11 session-start
PATH=$old_path
expect_open "slow download (session-start)"
if [ "$secs" -le 1 ]; then ok "session-start returns before a slow download finishes (${secs}s)"; else bad "session-start returns before a slow download finishes" "took ${secs}s"; fi
settle t11

# --- 12. an install in progress is not started twice; a stale lock is taken over
newcase t12
mkcurl "$tmp/t12/path"
mkdir -p "$tmp/t12/data/bin/.install-lock"
echo 1 >"$tmp/t12/data/bin/.install-lock/claim"
old_path=$PATH
PATH=$tmp/t12/path:$PATH hook t12 session-start
sleep 1
if [ -e "$tmp/t12/path/curl-called" ]; then bad "a held install lock starts no second download" "curl was called"; else ok "a held install lock starts no second download"; fi
touch -t 202001010000 "$tmp/t12/data/bin/.install-lock"
PATH=$tmp/t12/path:$PATH hook t12 session-start
PATH=$old_path
settle t12
if [ -e "$tmp/t12/path/curl-called" ]; then ok "a stale install lock is taken over"; else bad "a stale install lock is taken over" "curl was never called"; fi
if [ -d "$tmp/t12/data/bin/.install-lock" ]; then bad "the installer releases its lock" "lock still held"; else ok "the installer releases its lock"; fi

# --- 13. `cost` is run by a person: it never waits for stdin (a terminal never sends EOF),
# passes its flags through, and is not killed by the hook watchdog
newcase t13
mkrelease "$tmp/t13/rel"
mkdir -p "$tmp/t13/data/bin/$ver"
mkstub "$tmp/t13/data/bin/$ver/memory"
c=$tmp/t13
# No `timeout` on stock macOS: a background run with a stdin that never closes, killed after 6 s.
(sleep 8) | STUB_SLEEP=3 sh "$run_sh" cost --days 3 >"$c/out" 2>"$c/stderr" &
cpid=$!
i=0
while kill -0 "$cpid" 2>/dev/null && [ $i -lt 12 ]; do sleep 0.5; i=$((i + 1)); done
if kill -0 "$cpid" 2>/dev/null; then rc=124; kill "$cpid" 2>/dev/null; else wait "$cpid"; rc=$?; fi
out=$(cat "$c/out")
if [ "$rc" -eq 0 ] && [ "$out" = "stub cost cost --days 3" ]; then
	ok "cost ignores an open stdin, keeps its flags and outlives the 2 s hook limit"
else
	bad "cost ignores an open stdin, keeps its flags and outlives the 2 s hook limit" "rc=$rc out=$out"
fi

# --- 13b. `resume` is run by a person too: it keeps its terminal stdin (the number pick reads
# it), passes its arguments through, and does not hang on an open stdin
newcase t13b
mkrelease "$tmp/t13b/rel"
mkdir -p "$tmp/t13b/data/bin/$ver"
mkstub "$tmp/t13b/data/bin/$ver/memory"
c=$tmp/t13b
(sleep 8) | sh "$run_sh" resume --fork abc >"$c/out" 2>"$c/stderr" &
cpid=$!
i=0
while kill -0 "$cpid" 2>/dev/null && [ $i -lt 8 ]; do sleep 0.5; i=$((i + 1)); done
if kill -0 "$cpid" 2>/dev/null; then rc=124; kill "$cpid" 2>/dev/null; else wait "$cpid"; rc=$?; fi
out=$(cat "$c/out")
if [ "$rc" -eq 0 ] && [ "$out" = "stub resume resume --fork abc" ]; then
	ok "resume ignores an open stdin and keeps its arguments"
else
	bad "resume ignores an open stdin and keeps its arguments" "rc=$rc out=$out"
fi

# --- 13c. `import` is run by a person too: it passes its arguments through and does not wait
# for stdin
newcase t13c
mkrelease "$tmp/t13c/rel"
mkdir -p "$tmp/t13c/data/bin/$ver"
mkstub "$tmp/t13c/data/bin/$ver/memory"
c=$tmp/t13c
(sleep 8) | sh "$run_sh" import --dry-run >"$c/out" 2>"$c/stderr" &
cpid=$!
i=0
while kill -0 "$cpid" 2>/dev/null && [ $i -lt 8 ]; do sleep 0.5; i=$((i + 1)); done
if kill -0 "$cpid" 2>/dev/null; then rc=124; kill "$cpid" 2>/dev/null; else wait "$cpid"; rc=$?; fi
out=$(cat "$c/out")
if [ "$rc" -eq 0 ] && [ "$out" = "stub import import --dry-run" ]; then
	ok "import ignores an open stdin and keeps its arguments"
else
	bad "import ignores an open stdin and keeps its arguments" "rc=$rc out=$out"
fi

# --- 14. `cost` from a terminal (no CLAUDE_PLUGIN_ROOT or CLAUDE_PLUGIN_DATA) finds the data
# dir Claude Code uses: <config>/plugins/data/memory-<marketplace>, where the plugin is cached
# at <config>/plugins/cache/<marketplace>/memory/<version>.
# plugin_copy <dir>: the plugin's launcher and manifest, installed at <dir>.
plugin_copy() {
	mkdir -p "$1"
	cp -R "$root/scripts" "$root/.claude-plugin" "$1/"
}
# terminal_cost <case> <run.sh>: run `cost --days 7` as a person does; sets rc and out.
terminal_cost() {
	(unset CLAUDE_PLUGIN_ROOT CLAUDE_PLUGIN_DATA && sh "$2" cost --days 7 </dev/null >"$tmp/$1/out" 2>"$tmp/$1/stderr")
	rc=$?
	out=$(cat "$tmp/$1/out")
}
want_cost="stub cost cost --days 7"
for cfgcase in home config-dir; do
	newcase "t14-$cfgcase"
	c=$tmp/t14-$cfgcase
	if [ "$cfgcase" = home ]; then
		unset CLAUDE_CONFIG_DIR
		cfg=$HOME/.claude
	else
		export CLAUDE_CONFIG_DIR=$c/cfg
		cfg=$CLAUDE_CONFIG_DIR
	fi
	plugin_copy "$cfg/plugins/cache/broodhall/memory/$ver"
	mkdir -p "$cfg/plugins/data/memory-broodhall/bin/$ver" "$cfg/plugins/data/memory"
	mkstub "$cfg/plugins/data/memory-broodhall/bin/$ver/memory"
	terminal_cost "t14-$cfgcase" "$cfg/plugins/cache/broodhall/memory/$ver/scripts/run.sh"
	if [ "$rc" -eq 0 ] && [ "$out" = "$want_cost" ]; then
		ok "terminal cost finds plugins/data/memory-<marketplace> ($cfgcase)"
	else
		bad "terminal cost finds plugins/data/memory-<marketplace> ($cfgcase)" "rc=$rc out=$out stderr=$(cat "$c/stderr")"
	fi
	unset CLAUDE_CONFIG_DIR
done

# A launcher outside the plugin cache (a checkout) uses the memory-* data dir that holds this
# version's binary, else the plain memory dir, under CLAUDE_CONFIG_DIR.
newcase t14-checkout
c=$tmp/t14-checkout
export CLAUDE_CONFIG_DIR=$c/cfg
cfg=$CLAUDE_CONFIG_DIR
plugin_copy "$c/checkout/plugins/memory"
mkdir -p "$cfg/plugins/data/memory-other" "$cfg/plugins/data/memory-inline/bin/$ver"
mkstub "$cfg/plugins/data/memory-inline/bin/$ver/memory"
terminal_cost t14-checkout "$c/checkout/plugins/memory/scripts/run.sh"
if [ "$rc" -eq 0 ] && [ "$out" = "$want_cost" ]; then ok "terminal cost from a checkout finds the memory-* dir with a binary"; else bad "terminal cost from a checkout finds the memory-* dir with a binary" "rc=$rc out=$out"; fi
rm -rf "$cfg/plugins/data/memory-inline"
mkdir -p "$cfg/plugins/data/memory/bin/$ver"
mkstub "$cfg/plugins/data/memory/bin/$ver/memory"
terminal_cost t14-checkout "$c/checkout/plugins/memory/scripts/run.sh"
if [ "$rc" -eq 0 ] && [ "$out" = "$want_cost" ]; then ok "terminal cost from a checkout falls back to plugins/data/memory"; else bad "terminal cost from a checkout falls back to plugins/data/memory" "rc=$rc out=$out"; fi
unset CLAUDE_CONFIG_DIR

# With nothing installed yet, a cached launcher still picks memory-<marketplace> (its log
# lands there), not the plain memory dir.
newcase t14-fresh
c=$tmp/t14-fresh
cfg=$HOME/.claude
plugin_copy "$cfg/plugins/cache/broodhall/memory/$ver"
terminal_cost t14-fresh "$cfg/plugins/cache/broodhall/memory/$ver/scripts/run.sh"
if [ -f "$cfg/plugins/data/memory-broodhall/memory.log" ] && [ ! -e "$cfg/plugins/data/memory" ]; then
	ok "a cached launcher with no binary uses plugins/data/memory-<marketplace>"
else
	bad "a cached launcher with no binary uses plugins/data/memory-<marketplace>" "$(ls "$cfg/plugins/data" 2>&1)"
fi

# Inside Claude Code CLAUDE_PLUGIN_DATA still wins over the derived dir.
newcase t14-hook
c=$tmp/t14-hook
cfg=$HOME/.claude
plugin_copy "$cfg/plugins/cache/broodhall/memory/$ver"
mkdir -p "$cfg/plugins/data/memory-broodhall/bin/$ver" "$c/data/bin/$ver"
mkstub "$cfg/plugins/data/memory-broodhall/bin/$ver/memory"
printf '#!/bin/sh\necho from-plugin-data\n' >"$c/data/bin/$ver/memory"
chmod +x "$c/data/bin/$ver/memory"
out=$(CLAUDE_PLUGIN_ROOT=$cfg/plugins/cache/broodhall/memory/$ver sh "$cfg/plugins/cache/broodhall/memory/$ver/scripts/run.sh" cost </dev/null 2>/dev/null)
if [ "$out" = from-plugin-data ]; then ok "CLAUDE_PLUGIN_DATA wins over the derived data dir"; else bad "CLAUDE_PLUGIN_DATA wins over the derived data dir" "out=$out"; fi

# --- 15. a version bump: `run.sh mcp` while this version's binary is not downloaded yet.
# Claude Code caches an MCP server that exits at startup for ~15 minutes, so memory's tools stay
# gone even after the background install lands seconds later. The launcher must give a working
# server: exec the newest binary already installed for another version, or wait for the install.
# (mcp only forwards JSON-RPC to the daemon's socket, one request at a time with no handshake
# or shared state, so an older mcp client talking to a newer daemon, or the reverse, is safe.)
mkslowcurl() { # <dir> <seconds>: a curl on PATH that logs, sleeps, then runs the real one
	realcurl=$(command -v curl)
	mkdir -p "$1"
	cat >"$1/curl" <<EOF
#!/bin/sh
echo "\$*" >>"$1/curl.log"
sleep $2
exec $realcurl "\$@"
EOF
	chmod +x "$1/curl"
}
mcp_ran() { grep -q '^mcp ' "$c/mark"; }

newcase t15-older
mkrelease "$c/rel"
export MEMORY_RELEASE_URL=file://$c/rel
mkdir -p "$c/data/bin/0.0.1" "$c/data/bin/0.9.0" "$c/data/bin/0.10.0"
for v in 0.0.1 0.9.0; do printf '#!/bin/sh\necho "old %s mcp" >>"$STUB_MARK"\n' "$v" >"$c/data/bin/$v/memory"; chmod +x "$c/data/bin/$v/memory"; done
printf '#!/bin/sh\necho "mcp old 0.10.0" >>"$STUB_MARK"\n' >"$c/data/bin/0.10.0/memory"
chmod +x "$c/data/bin/0.10.0/memory"
hook t15-older mcp
if [ "$rc" -eq 0 ] && grep -q '^mcp old 0.10.0$' "$c/mark"; then ok "mcp with no binary for this version execs the newest older one"; else bad "mcp with no binary for this version execs the newest older one" "rc=$rc mark=$(cat "$c/mark") log=$(cat "$c/data/memory.log" 2>/dev/null)"; fi
settle t15-older
if [ -x "$c/data/bin/$ver/memory" ]; then ok "mcp on an older binary also starts this version's install"; else bad "mcp on an older binary also starts this version's install" "no binary; log: $(cat "$c/data/memory.log" 2>/dev/null)"; fi

# Nothing older: an install is in flight (session-start started it) and mcp waits for it.
newcase t15-inflight
mkrelease "$c/rel"
mkslowcurl "$c/path" 2
export MEMORY_RELEASE_URL=file://$c/rel
PATH=$c/path:$PATH hook t15-inflight session-start
PATH=$c/path:$PATH hook t15-inflight mcp
if [ "$rc" -eq 0 ] && mcp_ran; then ok "mcp waits for the in-flight install, then serves"; else bad "mcp waits for the in-flight install, then serves" "rc=$rc mark=$(cat "$c/mark") log=$(cat "$c/data/memory.log" 2>/dev/null)"; fi
settle t15-inflight

# Nothing older and no install running (the reload path): mcp starts one and waits for it.
newcase t15-fresh
mkrelease "$c/rel"
mkslowcurl "$c/path" 1
export MEMORY_RELEASE_URL=file://$c/rel
PATH=$c/path:$PATH hook t15-fresh mcp
if [ "$rc" -eq 0 ] && mcp_ran; then ok "mcp with nothing installed starts the install and serves"; else bad "mcp with nothing installed starts the install and serves" "rc=$rc mark=$(cat "$c/mark") log=$(cat "$c/data/memory.log" 2>/dev/null)"; fi
settle t15-fresh

# A download that cannot work: mcp gives up within the wait, exits 0 and prints nothing.
newcase t15-fails
export MEMORY_MCP_WAIT=20
hook t15-fails mcp
unset MEMORY_MCP_WAIT
expect_open "mcp with a failing install still exits 0 silently"
if [ "$secs" -le 8 ]; then ok "mcp with a failing install gives up promptly"; else bad "mcp with a failing install gives up promptly" "took $secs s"; fi

# MEMORY_BIN (a local build) is never second-guessed by the fallback.
newcase t15-membin
mkdir -p "$c/data/bin/0.0.1"
printf '#!/bin/sh\necho "old mcp" >>"$STUB_MARK"\n' >"$c/data/bin/0.0.1/memory"
chmod +x "$c/data/bin/0.0.1/memory"
export MEMORY_BIN=$c/not-there
hook t15-membin mcp
unset MEMORY_BIN
if [ "$rc" -eq 0 ] && [ ! -s "$c/mark" ]; then ok "mcp with a missing MEMORY_BIN does not fall back"; else bad "mcp with a missing MEMORY_BIN does not fall back" "mark=$(cat "$c/mark")"; fi

# --- 16. uutils mkdir (Ubuntu 25.10 and later) does not reliably fail when another process
# creates the same directory at the same moment, so mkdir cannot be what makes the install lock
# exclusive. This stub never fails on an existing directory, which makes that race happen every
# time: two concurrent first session-starts must still download the release once.
mkloosemkdir() { # <dir>
	realmkdir=$(command -v mkdir)
	cat >"$1/mkdir" <<EOF
#!/bin/sh
for a; do last=\$a; done
$realmkdir "\$@" 2>/dev/null || [ -d "\$last" ]
EOF
	chmod +x "$1/mkdir"
}

newcase t16
mkrelease "$c/rel"
mkslowcurl "$c/path" 1
mkloosemkdir "$c/path"
export MEMORY_RELEASE_URL=file://$c/rel
printf '{}' | PATH=$c/path:$PATH sh "$run_sh" session-start >"$c/o1" 2>&1 &
p1=$!
printf '{}' | PATH=$c/path:$PATH sh "$run_sh" session-start >"$c/o2" 2>&1 &
p2=$!
wait "$p1" "$p2"
settle t16
n=$(grep -c "$asset" "$c/path/curl.log" 2>/dev/null)
if [ "${n:-0}" = 1 ]; then ok "non-exclusive mkdir: two concurrent session-starts download once"; else bad "non-exclusive mkdir: two concurrent session-starts download once" "downloads: ${n:-0} [curl.log: $(cat "$c/path/curl.log" 2>/dev/null)]"; fi
if [ ! -s "$c/o1" ] && [ ! -s "$c/o2" ] && [ -x "$c/data/bin/$ver/memory" ]; then ok "non-exclusive mkdir: the install lands and both session-starts stay silent"; else bad "non-exclusive mkdir: the install lands and both session-starts stay silent" "o1=$(cat "$c/o1") o2=$(cat "$c/o2") log=$(cat "$c/data/memory.log" 2>/dev/null)"; fi
sleep 2 # let a second installer, if one ran, finish before the sandbox is removed

# --- 17. daemon handover and old-version cleanup. `memory handover` runs before `memory serve`
# (the new binary asks an older daemon to stop); `memory gc` runs after it. Both fail open:
# a crashing, hanging or refusing handover never stops the daemon start or the context.
mark_lines() { tr '\n' '|' <"$1" | sed 's/ dir=[^|]*//g'; } # one-line view of a mark file
waitmark() { # <mark file> <pattern> : wait up to 5 s for a line
	local i=0
	while ! grep -q "$2" "$1" 2>/dev/null && [ $i -lt 50 ]; do sleep 0.1; i=$((i + 1)); done
}
newcase t17a
mkstub "$tmp/t17a/memory"
export MEMORY_BIN=$tmp/t17a/memory
hook t17a session-start
lines=$(mark_lines "$tmp/t17a/mark")
case $lines in
handover\|*serve*) ok "session-start runs handover first, then starts serve" ;;
*) bad "session-start runs handover first, then starts serve" "mark: $lines" ;;
esac
if grep -q '^gc ' "$tmp/t17a/mark"; then bad "a local MEMORY_BIN build never garbage-collects bin/" "$lines"; else ok "a local MEMORY_BIN build never garbage-collects bin/"; fi

newcase t17b
mkstub "$tmp/t17b/memory"
export MEMORY_BIN=$tmp/t17b/memory STUB_HANDOVER=crash
hook t17b session-start
if [ "$rc" -eq 0 ] && printf %s "$out" | grep -q 'stub memory' && grep -q '^serve ' "$tmp/t17b/mark"; then
	ok "a crashing handover still starts the daemon and prints the context"
else
	bad "a crashing handover still starts the daemon and prints the context" "rc=$rc out=$out mark=$(mark_lines "$tmp/t17b/mark")"
fi

newcase t17c
mkstub "$tmp/t17c/memory"
export MEMORY_BIN=$tmp/t17c/memory STUB_HANDOVER=hang MEMORY_HANDOVER_TIMEOUT=1
hook t17c session-start
if [ "$rc" -eq 0 ] && [ "$secs" -le 6 ] && printf %s "$out" | grep -q 'stub memory' && grep -q '^serve ' "$tmp/t17c/mark"; then
	ok "a hung handover is killed at its timeout and the daemon still starts (${secs}s)"
else
	bad "a hung handover is killed at its timeout and the daemon still starts" "rc=$rc secs=$secs out=$out mark=$(mark_lines "$tmp/t17c/mark")"
fi
[ -s "$tmp/t17c/pid.handover" ] && kill "$(cat "$tmp/t17c/pid.handover")" 2>/dev/null

newcase t17d
mkstub "$tmp/t17d/memory"
export MEMORY_BIN=$tmp/t17d/memory STUB_HANDOVER=legacy
hook t17d session-start
if [ "$rc" -eq 0 ] && printf %s "$out" | grep -q 'stub memory' && ! printf %s "$out" | grep -q pkill &&
	grep -q 'still running; run pkill' "$tmp/t17d/stderr" && grep -q 'still running; run pkill' "$tmp/t17d/data/memory.log"; then
	ok "an old daemon that stays running gets one line on stderr and in the log, stdout stays the context"
else
	bad "an old daemon that stays running gets one line on stderr and in the log, stdout stays the context" "rc=$rc out=$out stderr=$(cat "$tmp/t17d/stderr") log=$(cat "$tmp/t17d/data/memory.log" 2>/dev/null)"
fi

newcase t17e
mkstub "$tmp/t17e/memory"
export MEMORY_BIN=$tmp/t17e/memory MEMORY_NO_DAEMON=1
hook t17e session-start
if grep -q -e '^handover' -e '^serve' -e '^gc' "$tmp/t17e/mark"; then bad "MEMORY_NO_DAEMON skips handover, serve and gc" "$(mark_lines "$tmp/t17e/mark")"; else ok "MEMORY_NO_DAEMON skips handover, serve and gc"; fi

# The installed binary (no MEMORY_BIN): after serve, a detached `memory gc <bin dir> <version>`.
newcase t17f
mkrelease "$tmp/t17f/rel"
export MEMORY_RELEASE_URL=file://$tmp/t17f/rel
hook t17f session-start
settle t17f
waitmark "$tmp/t17f/mark" '^gc '; waitmark "$tmp/t17f/mark" '^serve '
if grep -q "^gc $tmp/t17f/data/bin $ver " "$tmp/t17f/mark" && [ "$(grep -v '^version ' "$tmp/t17f/mark" | head -n1 | cut -d' ' -f1)" = handover ] && grep -q '^serve ' "$tmp/t17f/mark"; then
	ok "an installed binary runs handover first, then serve and gc on its bin dir"
else
	bad "an installed binary runs handover first, then serve and gc on its bin dir" "mark: $(mark_lines "$tmp/t17f/mark")"
fi

# --- a binary that cannot run is never installed, and an empty one counts as missing ---------
# badrelease <dir> <crash|empty>: a release whose checksum is right and whose binary is not.
badrelease() {
	mkdir -p "$1/v$ver" "$1/work/ext"
	case $2 in
	crash) printf '#!/bin/sh\necho boom >&2\nexit 2\n' >"$1/work/memory" ;;
	empty) : >"$1/work/memory" ;;
	esac
	chmod +x "$1/work/memory"
	for e in $exts; do echo "$e" >"$1/work/ext/$e.duckdb_extension"; done
	tar -cJf "$1/v$ver/$asset" -C "$1/work" memory ext
	(cd "$1/v$ver" && $sum "$asset" >checksums.txt)
}
for kind in crash empty; do
	newcase "unusable-$kind"
	c=$tmp/unusable-$kind
	badrelease "$c/rel" "$kind"
	mkdir -p "$c/data/bin/0.0.1"
	printf '#!/bin/sh\necho "old $*"\n' >"$c/data/bin/0.0.1/memory"
	chmod +x "$c/data/bin/0.0.1/memory"
	export MEMORY_RELEASE_URL=file://$c/rel
	hook "unusable-$kind" install
	expect_open "$kind release: install fails open"
	[ ! -e "$c/data/bin/$ver/memory" ] && ok "$kind release: nothing is installed" || bad "$kind release: nothing is installed" "$(ls -l "$c/data/bin/$ver")"
	[ -e "$c/data/bin/.fail-$ver" ] && ok "$kind release: leaves the failure stamp" || bad "$kind release: leaves the failure stamp" "none"
	grep -q 'does not run here' "$c/data/memory.log" && ok "$kind release: the log says why" || bad "$kind release: the log says why" "$(cat "$c/data/memory.log")"
	hook "unusable-$kind" mcp
	settle "unusable-$kind"
	case $out in "old mcp") ok "$kind release: mcp serves from the older version" ;; *) bad "$kind release: mcp serves from the older version" "out=$out" ;; esac
done

# An empty installed binary (a power loss after an install) is replaced, not run.
newcase zero-bin
c=$tmp/zero-bin
mkrelease "$c/rel"
mkdir -p "$c/data/bin/$ver"
: >"$c/data/bin/$ver/memory"
chmod +x "$c/data/bin/$ver/memory"
export MEMORY_RELEASE_URL=file://$c/rel
hook zero-bin install
[ -s "$c/data/bin/$ver/memory" ] && ok "an empty installed binary is installed again" || bad "an empty installed binary is installed again" "$(cat "$c/data/memory.log" 2>/dev/null)"

# A data dir that cannot run programs: found before the download. noexec needs root, so a
# chmod that does nothing under the data dir stands in for it.
newcase noexec
c=$tmp/noexec
mkrelease "$c/rel"
mkdir -p "$c/shim"
printf '#!/bin/sh\ncase "$*" in *"%s"*) exit 0 ;; esac\nexec %s "$@"\n' "$c/data" "$(command -v chmod)" >"$c/shim/chmod"
printf '#!/bin/sh\necho "$*" >>"%s"\nexec %s "$@"\n' "$c/curl.log" "$(command -v curl)" >"$c/shim/curl"
"$(command -v chmod)" +x "$c/shim/chmod" "$c/shim/curl"
export MEMORY_RELEASE_URL=file://$c/rel
old_path=$PATH
PATH=$c/shim:$PATH
hook noexec install
PATH=$old_path
if [ ! -e "$c/curl.log" ] && grep -q 'cannot run programs' "$c/data/memory.log"; then ok "a noexec data dir: no download, and the log says why"; else bad "a noexec data dir: no download, and the log says why" "curl: $(cat "$c/curl.log" 2>/dev/null) log: $(cat "$c/data/memory.log")"; fi

# --- the trial run of a new binary is bounded and leaves nothing behind ---------------------
# trialrelease <dir> <good|crash|hang>: a release with a valid checksum. The hanging binary
# records its pid and sleeps in place.
trialrelease() {
	mkdir -p "$1/v$ver" "$1/work/ext"
	case $2 in
	good) printf '#!/bin/sh\nexit 0\n' ;;
	crash) printf '#!/bin/sh\nexit 2\n' ;;
	hang) printf '#!/bin/sh\necho $$ >"%s"\nexec sleep 30\n' "$1/pid" ;;
	esac >"$1/work/memory"
	chmod +x "$1/work/memory"
	for e in $exts; do echo "$e" >"$1/work/ext/$e.duckdb_extension"; done
	tar -cJf "$1/v$ver/$asset" -C "$1/work" memory ext
	(cd "$1/v$ver" && $sum "$asset" >checksums.txt)
}
# A limit no other process is sleeping for, so a watchdog's sleep left behind can be found.
dogsleep=$((600 + $$ % 300))
for kind in good crash hang; do
	for older in none older; do
		name="trial of a $kind binary, $older version beside it"
		newcase "trial-$kind-$older"
		c=$tmp/trial-$kind-$older
		trialrelease "$c/rel" "$kind"
		[ "$older" = older ] && { mkdir -p "$c/data/bin/0.0.1" && printf '#!/bin/sh\n' >"$c/data/bin/0.0.1/memory" && chmod +x "$c/data/bin/0.0.1/memory"; }
		export MEMORY_RELEASE_URL=file://$c/rel
		limit=$dogsleep
		[ "$kind" != hang ] || limit=2
		t0=$(date +%s)
		MEMORY_TRIAL_WAIT=$limit sh "$run_sh" install </dev/null >"$c/o1" 2>&1
		cat "$c/data/memory.log" >>"$c/o1" 2>/dev/null
		secs=$(($(date +%s) - t0))
		left=$(ls -d "$c/data/bin"/.download.* "$c/data/bin/.install-lock" 2>/dev/null)
		[ -z "$left" ] && ok "$name: no temp dir or lock left" || bad "$name: no temp dir or lock left" "$left"
		! pgrep -f "^sleep $dogsleep\$" >/dev/null && ok "$name: the watchdog does not outlive it" || bad "$name: the watchdog does not outlive it" "sleep $dogsleep still runs"
		case $kind in
		good)
			[ -e "$c/data/bin/$ver/memory" ] && ok "$name: installed" || bad "$name: installed" "$(cat "$c/o1")"
			;;
		*)
			[ ! -e "$c/data/bin/$ver/memory" ] && [ -e "$c/data/bin/.fail-$ver" ] && grep -q 'does not run here' "$c/o1" && ok "$name: a failed install" || bad "$name: a failed install" "$(cat "$c/o1"; ls "$c/data/bin")"
			;;
		esac
		if [ "$kind" = hang ]; then
			[ "$secs" -lt 20 ] && ok "$name: ends at the limit" || bad "$name: ends at the limit" "took ${secs}s"
			! kill -0 "$(cat "$c/rel/pid")" 2>/dev/null && ok "$name: the binary is killed" || bad "$name: the binary is killed" "pid $(cat "$c/rel/pid") still runs"
		fi
	done
done


# --- forget, remask, backup and restore are run by a person: the terminal's stdin, no watchdog --------
# `forget` asks before it deletes, and killing it midway can leave the daemon stopped.
for sub in forget remask backup restore; do
	newcase "user-$sub"
	c=$tmp/user-$sub
	mkdir -p "$c/data/bin/$ver"
	printf '#!/bin/sh\nread -r answer\nsleep 3\necho "stub $* answer=$answer"\n' >"$c/data/bin/$ver/memory"
	chmod +x "$c/data/bin/$ver/memory"
	out=$(echo yes | sh "$run_sh" "$sub" --all 2>"$c/stderr")
	rc=$?
	if [ "$rc" -eq 0 ] && [ "$out" = "stub $sub --all answer=yes" ]; then ok "$sub reads the terminal and outlives the 2 s hook limit"; else bad "$sub reads the terminal and outlives the 2 s hook limit" "rc=$rc out=$out err=$(cat "$c/stderr")"; fi
	rm "$c/data/bin/$ver/memory"
	out=$(sh "$run_sh" "$sub" </dev/null 2>"$c/stderr")
	rc=$?
	if [ "$rc" -eq 0 ] && [ -z "$out" ] && grep -q 'not installed yet' "$c/stderr"; then ok "$sub with no binary says so"; else bad "$sub with no binary says so" "rc=$rc out=$out err=$(cat "$c/stderr")"; fi
done

# --- extraction does not restore the archive's owner -----------------------------------------
# As root, tar otherwise keeps the builder's uid on the binary, and fails where it is unmapped.
newcase tar-owner
c=$tmp/tar-owner
mkrelease "$c/rel"
mkdir -p "$c/shim"
printf '#!/bin/sh\necho "$1" >>"%s"\nexec %s "$@"\n' "$c/tar.log" "$(command -v tar)" >"$c/shim/tar"
chmod +x "$c/shim/tar"
export MEMORY_RELEASE_URL=file://$c/rel
old_path=$PATH
PATH=$c/shim:$PATH
hook tar-owner install
PATH=$old_path
if [ -x "$c/data/bin/$ver/memory" ] && grep -q '^-x.*o' "$c/tar.log"; then ok "extraction does not restore the owner"; else bad "extraction does not restore the owner" "tar $(cat "$c/tar.log")"; fi


printf '\n%d passed, %d failed\n' "$pass" "$fail"
[ "$fail" -eq 0 ]
