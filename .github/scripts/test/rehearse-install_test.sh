#!/bin/bash
# Tests for .github/scripts/rehearse-install.sh against a fake release directory holding stub
# binaries, with the real launchers (plugins/*/scripts/run.sh). Needs sh, tar, xz, curl,
# sha256sum or shasum. Run: bash .github/scripts/test/rehearse-install_test.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../../.." && pwd)
script=$repo/.github/scripts/rehearse-install.sh

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
pass=0 fail=0
ok() { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad() { fail=$((fail + 1)); printf 'FAIL %s: %s\n' "$1" "$2"; }

if command -v sha256sum >/dev/null; then sum=sha256sum; else sum='shasum -a 256'; fi

# mkguardrails <file> <mode>: good blocks a force push and passes the rest.
mkguardrails() {
	cat >"$1" <<EOF
#!/bin/sh
mode=$2
EOF
	cat >>"$1" <<'EOF'
[ "$mode" != crash ] || exit 134
[ "$1" = pre-tool-use ] || exit 0
in=$(cat)
case $mode:$in in
allow-all:*) exit 0 ;;
block-all:* | good:*--force*) echo "BLOCKED: stub" >&2; exit 2 ;;
esac
exit 0
EOF
	chmod +x "$1"
}

# mkmemory <file> <mode>: good serves, says Quack is up and answers a search. serve records
# its pid in $STUB_PIDS so the test can see that the rehearsal stopped it.
mkmemory() {
	cat >"$1" <<EOF
#!/bin/sh
mode=$2
EOF
	cat >>"$1" <<'EOF'
case $1 in
serve)
	echo $$ >>"$STUB_PIDS"
	mkdir -p "$MEMORY_DIR" # the daemon logs to its state directory, not to stderr
	case $mode in
	no-quack) echo "memory quack: not serving: stub" >>"$MEMORY_DIR/memory.log" ;;
	*) echo "memory quack: serving quack:127.0.0.1:9494 (stub)" >>"$MEMORY_DIR/memory.log" ;;
	esac
	exec sleep 30
	;;
mcp)
	cat >/dev/null
	err=false
	[ "$mode" != unreachable ] || err=true
	echo '{"jsonrpc":"2.0","id":1,"result":{}}'
	echo "{\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"stub\"}],\"isError\":$err}}"
	;;
esac
exit 0
EOF
	chmod +x "$1"
}

# mkdist <dir> <guardrails mode> <memory mode>: the eight archives and checksums.txt.
mkdist() {
	d=$1
	mkdir -p "$d" "$tmp/work/g" "$tmp/work/m/ext"
	mkguardrails "$tmp/work/g/guardrails" "$2"
	mkmemory "$tmp/work/m/memory" "$3"
	for e in fts httpfs quack; do : >"$tmp/work/m/ext/$e.duckdb_extension"; done
	for p in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64; do
		tar -czf "$d/guardrails_$p.tar.gz" -C "$tmp/work/g" guardrails
		tar -cJf "$d/memory_$p.tar.xz" -C "$tmp/work/m" memory ext
	done
	(cd "$d" && $sum -- *.tar.gz *.tar.xz >checksums.txt)
}

# run <name> <dist> [root]: sets out, rc and pids.
run() {
	export STUB_PIDS=$tmp/$1.pids
	: >"$STUB_PIDS"
	out=$(REHEARSE_WAIT=3 bash "$script" "$2" ${3+"$3"} 2>&1)
	rc=$?
	pids=$(cat "$STUB_PIDS")
}

# refused <name> <guardrails mode> <memory mode> <text the output must hold>
refused() {
	mkdist "$tmp/$1" "$2" "$3"
	run "$1" "$tmp/$1"
	case $rc:$out in
	0:*) bad "$1" "passed: $out" ;;
	*"$4"*) ok "$1" ;;
	*) bad "$1" "failed without '$4': $out" ;;
	esac
}

mkdist "$tmp/good" good good
run good "$tmp/good"
if [ "$rc" -eq 0 ]; then ok "a good release passes"; else bad "a good release passes" "rc=$rc: $out"; fi
if [ -z "$pids" ]; then
	bad "the daemon is stopped" "it was never started"
else
	left=
	for p in $pids; do ! kill -0 "$p" 2>/dev/null || left="$left $p"; done
	if [ -z "$left" ]; then ok "the daemon is stopped"; else bad "the daemon is stopped" "still running:$left"; fi
fi

refused "a guard that lets a force push through" allow-all good "force push was not blocked"
refused "a guard that blocks everything" block-all good "ls did not pass"
refused "a guardrails binary that crashes" crash good "the new binary does not run here"
refused "a memory daemon that cannot be reached" good unreachable "did not answer a search"
refused "DuckDB extensions that do not load" good no-quack "Quack"

mkdist "$tmp/swapped" good good
for f in "$tmp"/swapped/guardrails_*; do echo x >>"$f"; done
run swapped "$tmp/swapped"
case $rc:$out in
0:*) bad "an archive that differs from its checksum" "passed: $out" ;;
*"checksum mismatch"*) ok "an archive that differs from its checksum" ;;
*) bad "an archive that differs from its checksum" "$out" ;;
esac

mkdist "$tmp/short" good good
rm "$tmp"/short/memory_*
run short "$tmp/short"
if [ "$rc" -ne 0 ]; then ok "a missing archive"; else bad "a missing archive" "passed: $out"; fi

# A memory launcher that installs whatever it downloads must not get through either.
mkdir -p "$tmp/lax/plugins"
cp -R "$repo/plugins/guardrails" "$repo/plugins/memory" "$tmp/lax/plugins/"
# shellcheck disable=SC2016 # the launcher's own line, matched literally
sed -i.bak 's/\[ "$got" = "$want" \] ||/true ||/' "$tmp/lax/plugins/memory/scripts/run.sh"
mkdist "$tmp/lax-dist" good good
run lax "$tmp/lax-dist" "$tmp/lax"
case $rc:$out in
0:*) bad "a launcher that skips the checksum" "passed: $out" ;;
*"tampered archive was installed"*) ok "a launcher that skips the checksum" ;;
*) bad "a launcher that skips the checksum" "$out" ;;
esac

echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
