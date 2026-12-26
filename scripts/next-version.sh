#!/bin/sh
# Print the next release version for this repository.
#
# Usage: next-version.sh [given-version]
#
# With an argument, prints it without a leading v after checking it is a
# plain release version. Without one, prints the patch bump of the
# latest published release of this repository, or 0.1.0 when it has
# none. Tags of other repositories are never consulted: only releases
# published on this repository count.

set -eu

fail() {
	printf 'next-version.sh: %s\n' "$*" >&2
	exit 1
}

normalize() {
	_v=${1#[vV]}
	case "$_v" in
	*.*.*.* | *[!0-9.]*)
		fail "invalid version: $1 (want e.g. 0.1.0 or v0.1.0)"
		;;
	esac
	_major=${_v%%.*}
	_rest=${_v#*.}
	_minor=${_rest%%.*}
	_patch=${_rest#*.}
	case "$_v" in
	*.*.*)
		;;
	*)
		fail "invalid version: $1 (want e.g. 0.1.0 or v0.1.0)"
		;;
	esac
	case "$_major.$_minor.$_patch" in
	*[!0-9.]* | .* | *..* | *.)
		fail "invalid version: $1 (want e.g. 0.1.0 or v0.1.0)"
		;;
	esac
	printf '%s.%s.%s\n' "$_major" "$_minor" "$_patch"
}

if [ $# -gt 0 ] && [ -n "${1-}" ]; then
	normalize "$1"
	exit 0
fi

repo=${GITHUB_REPOSITORY:-}
if [ -z "$repo" ]; then
	repo=$(git remote get-url origin 2>/dev/null | sed -n 's#.*github\.com[:/]\(.*\)\.git#\1#p')
fi
[ -n "$repo" ] || fail "cannot tell which repository to ask; set GITHUB_REPOSITORY=owner/repo"

latest=""
if command -v gh >/dev/null 2>&1; then
	latest=$(gh release view --repo "$repo" --json tagName --jq .tagName 2>/dev/null || true)
fi
if [ -z "$latest" ]; then
	latest=$(curl -fsSL "https://github.com/${repo}/releases/latest" -o /dev/null -w '%{redirect_url}' | sed -n 's#.*/releases/tag/##p')
fi
if [ -z "$latest" ]; then
	printf '0.1.0\n'
	exit 0
fi

current=$(normalize "$latest")
major=${current%%.*}
rest=${current#*.}
minor=${rest%%.*}
patch=${rest#*.}
printf '%s.%s.%s\n' "$major" "$minor" "$((patch + 1))"
