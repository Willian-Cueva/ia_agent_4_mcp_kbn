#!/bin/sh

set -eu

SCRIPT_DIR=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT_DIR=$(CDPATH='' cd -- "${SCRIPT_DIR}/../.." && pwd)
INSTALL="${REPO_ROOT_DIR}/install.sh"

fail() {
	printf '%s\n' "$1" >&2
	exit 1
}

tmp=$(mktemp -d "${TMPDIR:-/tmp}/sortie-install-test.XXXXXX")
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

mkdir -p "$tmp/bin" "$tmp/server" "$tmp/home"

# The installer runs with a PATH holding only the fake tools plus the
# core utilities it needs, so host tools such as git and gh stay absent.
mkdir -p "$tmp/corebin"
for _tool in uname tar gzip sha256sum shasum awk sed head basename dirname id mktemp cp mv chmod rm cat printf seq cut ls grep mkdir rmdir touch ln; do
	_tool_path=$(command -v "$_tool" 2>/dev/null || true)
	[ -n "$_tool_path" ] && ln -s "$_tool_path" "$tmp/corebin/$_tool"
done

# Fake download tools and a fake uname reporting Linux/aarch64, so the
# installer exercises the arm64 asset path on any host.
cat >"$tmp/bin/uname" <<'EOF'
#!/bin/sh
case "$*" in
'-s') printf 'Linux\n' ;;
'-m') printf 'aarch64\n' ;;
'-s -m') printf 'Linux aarch64\n' ;;
*) printf 'unexpected uname call: %s\n' "$*" >&2; exit 1 ;;
esac
EOF
chmod +x "$tmp/bin/uname"

cat >"$tmp/bin/curl" <<'EOF'
#!/bin/sh
# Fake curl: serves files from $FAKE_SERVER_DIR and answers the latest
# redirect like GitHub does.
url=""
out=""
while [ $# -gt 0 ]; do
	case "$1" in
	-o) out=$2; shift 2 ;;
	-w) shift 2 ;;
	-*) shift ;;
	*) url=$1; shift ;;
	esac
done
name=${url##*/}
target="${FAKE_SERVER_DIR}/${name}"
case "$url" in
*/releases/latest)
	printf 'https://github.com/Willian-Cueva/ia_agent_4_mcp_kbn/releases/tag/v0.2.0\n'
	exit 0
	;;
esac
[ -f "$target" ] || { printf 'fake curl: no such asset %s\n' "$target" >&2; exit 22; }
if [ -n "$out" ]; then
	cp "$target" "$out"
else
	cat "$target"
fi
EOF
chmod +x "$tmp/bin/curl"

# Build a fake release archive and its checksums file.
stage="$tmp/stage"
mkdir -p "$stage"
cat >"$stage/sortie" <<'EOF'
#!/bin/sh
if [ "$1" = "--version" ]; then
	echo "sortie 0.2.0 (commit: abc1234, built: 2026-01-01, go1.26.2, linux/arm64)"
	exit 0
fi
echo fake-sortie
EOF
printf 'fake license\n' >"$stage/LICENSE"
printf 'fake readme\n' >"$stage/README.md"
printf 'fake notice\n' >"$stage/NOTICE"
tar -C "$stage" -czf "$tmp/server/sortie_0.2.0_linux_arm64.tar.gz" .
(
	cd "$tmp/server"
	sha256sum sortie_0.2.0_linux_arm64.tar.gz >checksums.txt
)

SH_BIN=$(command -v sh) || fail "sh not found"

run_install() {
	# An empty companion-tool directory stands in for git, gh, opencode
	# and gentle-ai, so the missing-tool report is exercised on any host.
	PATH="$tmp/bin:$tmp/corebin" HOME="$tmp/home" FAKE_SERVER_DIR="$tmp/server" \
		SHELL=/bin/bash TERM=dumb "$SH_BIN" "$INSTALL" "$@"
}

out=$(run_install --install-dir "$tmp/bin-dir" 2>&1) || fail "install failed: $out"
[ -x "$tmp/bin-dir/sortie" ] || fail "sortie was not installed into the given directory"
grep -q '0.2.0' "$tmp/bin-dir/sortie" || fail "installed binary does not carry the release script"
printf '%s\n' "$out" | grep -qi 'warning' || fail "install output carries no missing-tool warning: $out"
printf '%s\n' "$out" | grep -q 'cd your-project && sortie' || fail "install output does not name the next step: $out"
if ls "$tmp/bin-dir"/.sortie-install.* >/dev/null 2>&1; then
	fail "temporary install file left behind: $(ls "$tmp/bin-dir")"
fi

# A second run with the same version reports it is already there.
out=$(run_install --install-dir "$tmp/bin-dir" 2>&1) || fail "second install failed: $out"
printf '%s\n' "$out" | grep -qi 'already' || fail "second install did not say it is current: $out"

# A checksum mismatch leaves the installed binary untouched.
cp "$tmp/server/checksums.txt" "$tmp/checksums-good"
printf '%s  %s\n' "$(printf '0%.0s' $(seq 64))" "sortie_0.2.0_linux_arm64.tar.gz" >"$tmp/server/checksums.txt"
before=$(sha256sum "$tmp/bin-dir/sortie" | cut -d' ' -f1)
if run_install --install-dir "$tmp/bin-dir" --force >"$tmp/mismatch.out" 2>&1; then
	fail "install with a wrong checksum succeeded: $(cat "$tmp/mismatch.out")"
fi
grep -qi 'checksum' "$tmp/mismatch.out" || fail "mismatch output does not name the checksum: $(cat "$tmp/mismatch.out")"
[ "$(sha256sum "$tmp/bin-dir/sortie" | cut -d' ' -f1)" = "$before" ] || fail "binary changed after a checksum mismatch"
cp "$tmp/checksums-good" "$tmp/server/checksums.txt"

# --help documents the fork usage line.
out=$(sh "$INSTALL" --help 2>&1)
printf '%s\n' "$out" | grep -q 'raw.githubusercontent.com/Willian-Cueva/ia_agent_4_mcp_kbn/main/install.sh' \
	|| fail "--help does not show the fork install command: $out"

printf 'install: ok\n'
