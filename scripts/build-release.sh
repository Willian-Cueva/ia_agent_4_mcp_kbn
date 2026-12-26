#!/bin/sh
# Build the Linux release archives for one version.
#
# Usage: build-release.sh <version> <outdir>
#
# Writes sortie_<version>_linux_<arch>.tar.gz for amd64 and arm64 plus
# checksums.txt (sha256sum format) into <outdir>. Each archive holds
# sortie, LICENSE, README.md, and NOTICE when present.

set -eu

script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
repo_root=$(CDPATH='' cd -- "${script_dir}/.." && pwd)

version=${1:?usage: build-release.sh <version> <outdir>}
version=${version#[vV]}
case "$version" in
'' | *[!0-9A-Za-z.-]*)
	printf 'build-release.sh: invalid version %s\n' "$1" >&2
	exit 1
	;;
esac

outdir=${2:?usage: build-release.sh <version> <outdir>}
mkdir -p "$outdir"
outdir=$(CDPATH='' cd -- "$outdir" && pwd)

commit=${COMMIT:-$(git -C "$repo_root" rev-parse HEAD 2>/dev/null || echo unknown)}
date=${DATE:-$(date -u +%Y-%m-%d)}

tmp=$(mktemp -d "${TMPDIR:-/tmp}/sortie-build-release.XXXXXX")
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

for arch in amd64 arm64; do
	stage="$tmp/stage-$arch"
	mkdir -p "$stage"
	(
		cd "$repo_root"
		CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build \
			-trimpath \
			-tags osusergo,netgo \
			-ldflags "-s -w -X main.Version=$version -X main.Commit=$commit -X main.Date=$date" \
			-o "$stage/sortie" \
			./cmd/sortie
	)
	cp "$repo_root/LICENSE" "$repo_root/README.md" "$stage/"
	if [ -f "$repo_root/NOTICE" ]; then
		cp "$repo_root/NOTICE" "$stage/"
	fi
	chmod 755 "$stage/sortie"
	tar -C "$stage" -czf "$outdir/sortie_${version}_linux_${arch}.tar.gz" .
done

(
	cd "$outdir"
	sha256sum "sortie_${version}_linux_amd64.tar.gz" "sortie_${version}_linux_arm64.tar.gz" >checksums.txt
)

printf 'built sortie %s archives in %s\n' "$version" "$outdir"
