#!/bin/sh
# Print the tag of the latest release published on this repository, or nothing
# when it has none. Tags in the clone are never consulted: a fork also carries
# the tags of the repository it comes from.
# Usage: latest-release.sh

set -eu

repo=${GITHUB_REPOSITORY:-}
if [ -z "$repo" ]; then
	repo=$(git remote get-url origin 2>/dev/null | sed -n 's#.*github\.com[:/]\([^/]*/[^/]*\)$#\1#p')
	repo=${repo%.git}
fi
if [ -z "$repo" ]; then
	printf 'latest-release.sh: cannot tell which repository to ask; set GITHUB_REPOSITORY=owner/repo\n' >&2
	exit 1
fi

# With no release the page redirects to the empty list of releases.
target=$(curl -fsS -o /dev/null -w '%{redirect_url}' "https://github.com/${repo}/releases/latest")
case "$target" in
*/releases/tag/*) printf '%s\n' "${target##*/}" ;;
*/releases) ;;
*)
	printf 'latest-release.sh: unexpected answer from the releases of %s: %s\n' "$repo" "$target" >&2
	exit 1
	;;
esac
