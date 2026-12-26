# Releasing

Releases are published by the Release workflow
(`.github/workflows/release.yml`). It runs on every push to `main`
that changes code, and on manual dispatch.

## How a version is chosen

- Manual dispatch with a version: that version is used (a leading `v`
  is optional).
- Otherwise: the next patch after this repository's latest published
  release, computed by `scripts/next-version.sh`. With no published
  release it is `0.1.0`. Tags from other repositories never count.

## What a release contains

`scripts/build-release.sh <version> <outdir>` builds Linux amd64 and
arm64 binaries (static, stripped, version injected) and packs
`sortie_<version>_linux_<arch>.tar.gz` with the binary, `LICENSE`,
`README.md`, and `NOTICE` when present, plus a `checksums.txt`.

## Publishing

1. Merge the change to `main`. The workflow builds, vets, and tests,
   builds the archives, tags `v<version>`, creates a draft GitHub
   release with the archives and checksums, then publishes it as the
   latest release. The draft step means nobody sees a release without
   its files.
2. To release on demand instead, run the Release workflow from the
   Actions tab and optionally give a version.

To build the same archives locally:

    scripts/build-release.sh 0.1.0 dist

Users install with `install.sh` or update in place with
`sortie update`.
