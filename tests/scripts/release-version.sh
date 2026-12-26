#!/bin/sh

set -eu

SCRIPT_DIR=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT_DIR=$(CDPATH='' cd -- "${SCRIPT_DIR}/../.." && pwd)
NEXT="${REPO_ROOT_DIR}/scripts/next-version.sh"
BUILD="${REPO_ROOT_DIR}/scripts/build-release.sh"

fail() {
	printf '%s\n' "$1" >&2
	exit 1
}

tmp=$(mktemp -d "${TMPDIR:-/tmp}/sortie-release-version-test.XXXXXX")
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

mkdir "$tmp/bin"
cat >"$tmp/bin/gh" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >>"$GH_LOG"
case "$*" in
'release view --repo '*' --json tagName --jq .tagName')
	printf '%s\n' "${FAKE_LATEST_TAG:-}"
	;;
*)
	printf 'unexpected gh call: %s\n' "$*" >&2
	exit 1
	;;
esac
EOF
chmod +x "$tmp/bin/gh"
cat >"$tmp/bin/curl" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >>"$GH_LOG"
printf '%s\n' "${FAKE_REDIRECT_URL:-}"
EOF
chmod +x "$tmp/bin/curl"

run_next() {
	: >"$tmp/gh.log"
	PATH="$tmp/bin:$PATH" GH_LOG="$tmp/gh.log" \
		GITHUB_REPOSITORY=Willian-Cueva/ia_agent_4_mcp_kbn \
		FAKE_LATEST_TAG="${FAKE_LATEST_TAG:-}" FAKE_REDIRECT_URL="${FAKE_REDIRECT_URL:-}" \
		sh "$NEXT" "$@"
}

[ "$(run_next 0.1.0)" = "0.1.0" ] || fail "given version 0.1.0 was not printed as-is"
[ "$(run_next v0.2.3)" = "0.2.3" ] || fail "given version v0.2.3 did not lose its v"
if run_next 1.2 >/dev/null 2>&1; then
	fail "given version 1.2 was accepted, want rejection"
fi
if run_next v1.2.3-rc.1 >/dev/null 2>&1; then
	fail "given version v1.2.3-rc.1 was accepted, want rejection"
fi

FAKE_LATEST_TAG=v0.1.0
[ "$(run_next)" = "0.1.1" ] || fail "latest v0.1.0 did not bump to 0.1.1"
grep -q 'Willian-Cueva/ia_agent_4_mcp_kbn' "$tmp/gh.log" || fail "gh was not asked about this repository"

FAKE_LATEST_TAG=v0.9.9
[ "$(run_next)" = "0.9.10" ] || fail "latest v0.9.9 did not bump to 0.9.10"

FAKE_LATEST_TAG=
FAKE_REDIRECT_URL='https://github.com/Willian-Cueva/ia_agent_4_mcp_kbn/releases/tag/v0.3.0'
[ "$(run_next)" = "0.3.1" ] || fail "redirect to v0.3.0 did not bump to 0.3.1"

FAKE_REDIRECT_URL=''
[ "$(run_next)" = "0.1.0" ] || fail "no published release did not default to 0.1.0"

[ -x "$BUILD" ] || fail "scripts/build-release.sh is not executable"
grep -q 'GOARCH="$arch"' "$BUILD" || fail "build-release.sh does not mention GOARCH"

printf 'release-version: ok\n'
