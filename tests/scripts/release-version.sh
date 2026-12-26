#!/bin/sh

set -eu

SCRIPT_DIR=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT_DIR=$(CDPATH='' cd -- "${SCRIPT_DIR}/../.." && pwd)
NEXT="${REPO_ROOT_DIR}/scripts/next-version.sh"
LATEST="${REPO_ROOT_DIR}/scripts/latest-release.sh"
BUILD="${REPO_ROOT_DIR}/scripts/build-release.sh"

fail() {
	printf '%s\n' "$1" >&2
	exit 1
}

tmp=$(mktemp -d "${TMPDIR:-/tmp}/sortie-release-version-test.XXXXXX")
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

mkdir "$tmp/bin"
cat >"$tmp/bin/curl" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >>"$CURL_LOG"
printf '%s' "${FAKE_REDIRECT_URL:-}"
exit "${FAKE_CURL_STATUS:-0}"
EOF
chmod +x "$tmp/bin/curl"

releases=https://github.com/Willian-Cueva/ia_agent_4_mcp_kbn

run_next() {
	: >"$tmp/curl.log"
	PATH="$tmp/bin:$PATH" CURL_LOG="$tmp/curl.log" \
		GITHUB_REPOSITORY=Willian-Cueva/ia_agent_4_mcp_kbn \
		FAKE_REDIRECT_URL="$releases/$redirect" \
		sh "$NEXT" "$@"
}

redirect=releases
[ "$(run_next 0.1.0)" = "0.1.0" ] || fail "given version 0.1.0 was not printed as-is"
[ "$(run_next v0.2.3)" = "0.2.3" ] || fail "given version v0.2.3 did not lose its v"
if run_next 1.2 >/dev/null 2>&1; then
	fail "given version 1.2 was accepted, want rejection"
fi
if run_next v1.2.3-rc.1 >/dev/null 2>&1; then
	fail "given version v1.2.3-rc.1 was accepted, want rejection"
fi

redirect=releases/tag/v0.1.0
[ "$(run_next)" = "0.1.1" ] || fail "latest v0.1.0 did not bump to 0.1.1"

redirect=releases/tag/v0.9.9
[ "$(run_next)" = "0.9.10" ] || fail "latest v0.9.9 did not bump to 0.9.10"

redirect=releases
[ "$(run_next)" = "0.1.0" ] || fail "no published release did not default to 0.1.0"

redirect=login
if run_next >/dev/null 2>&1; then
	fail "an unexpected answer was taken for a repository without releases"
fi
redirect=releases/tag/v0.1.0
if FAKE_CURL_STATUS=22 run_next >/dev/null 2>&1; then
	fail "a failed request was taken for a repository without releases"
fi

# The repository comes from origin outside GitHub Actions, whatever its form.
git init -q "$tmp/clone"
git -C "$tmp/clone" remote add origin placeholder
for url in https://github.com/me/app https://github.com/me/app.git git@github.com:me/app.git; do
	git -C "$tmp/clone" remote set-url origin "$url"
	: >"$tmp/curl.log"
	latest=$(cd "$tmp/clone" && env -u GITHUB_REPOSITORY PATH="$tmp/bin:$PATH" CURL_LOG="$tmp/curl.log" \
		FAKE_REDIRECT_URL="$releases/releases/tag/v0.4.0" sh "$LATEST")
	[ "$latest" = "v0.4.0" ] || fail "latest release for origin $url is $latest, want v0.4.0"
	grep -q 'https://github.com/me/app/releases/latest$' "$tmp/curl.log" || fail "origin $url asked for $(cat "$tmp/curl.log")"
done

[ -x "$BUILD" ] || fail "scripts/build-release.sh is not executable"

printf 'release-version: ok\n'
