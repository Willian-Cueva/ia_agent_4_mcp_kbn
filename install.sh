#!/bin/sh
# Installer for sortie, installed from this project's own releases.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/Willian-Cueva/ia_agent_4_mcp_kbn/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/Willian-Cueva/ia_agent_4_mcp_kbn/main/install.sh | sh -s -- --help
#
# Environment (each has an equivalent flag, see --help):
#   SORTIE_VERSION      Pin a specific release, with or without the leading
#                       "v" (e.g. 0.1.0 or v0.1.0).
#   SORTIE_INSTALL_DIR  Override install directory
#                       (default: /usr/local/bin as root, ~/.local/bin otherwise).
#   SORTIE_BASE_URL     Override the release page (default:
#                       https://github.com/Willian-Cueva/ia_agent_4_mcp_kbn).
#   SORTIE_NO_VERIFY    Set to 1 to skip checksum verification.
#
# Sortie is built from the Sortie project by its original authors; this
# fork installs its own releases of that program.

set -eu

REPO="Willian-Cueva/ia_agent_4_mcp_kbn"
BASE_URL=${SORTIE_BASE_URL:-"https://github.com/${REPO}"}
BIN="sortie"
BINARY=""
FORCE=0

setup_colors() {
	if [ -t 1 ] && [ "${TERM-}" != "dumb" ]; then
		BOLD='\033[1m'  DIM='\033[2m'
		RED='\033[31m'  GREEN='\033[32m'  YELLOW='\033[33m'  CYAN='\033[36m'
		RESET='\033[0m'
	else
		BOLD=''  DIM=''  RED=''  GREEN=''  YELLOW=''  CYAN=''  RESET=''
	fi
}

info() { printf '%b%s\n' "${BOLD}${CYAN}:: ${RESET}" "$*"; }
ok()   { printf '%b%s\n' "${BOLD}${GREEN}:: ${RESET}" "$*"; }
warn() { printf '%b%s\n' "${BOLD}${YELLOW}warning: ${RESET}" "$*" >&2; }
err()  { printf '%b%s\n' "${BOLD}${RED}error: ${RESET}" "$*" >&2; }
die()  { err "$@"; exit 1; }

usage() {
	cat <<EOF
Installer for ${BIN} - spec-first agent orchestrator.

Usage: install.sh [options]

Options:
  -h, --help                Show this message
  -v, --version <version>   Install a specific release (default: latest)
  -d, --install-dir <dir>   Install into <dir>
  -b, --binary <path>       Install a local binary instead of downloading
  -f, --force               Reinstall even if that version is already present
      --no-verify           Skip checksum verification

Flags override the SORTIE_VERSION, SORTIE_INSTALL_DIR and SORTIE_NO_VERIFY
environment variables.

Examples:
  curl -fsSL https://raw.githubusercontent.com/${REPO}/main/install.sh | sh
  curl -fsSL https://raw.githubusercontent.com/${REPO}/main/install.sh | sh -s -- --version 0.1.0
EOF
}

parse_args() {
	while [ $# -gt 0 ]; do
		case $1 in
			-h|--help)
				usage; exit 0 ;;
			-v|--version)
				[ $# -ge 2 ] || die "$1 requires an argument"
				SORTIE_VERSION=$2; shift 2 ;;
			-d|--install-dir)
				[ $# -ge 2 ] || die "$1 requires an argument"
				SORTIE_INSTALL_DIR=$2; shift 2 ;;
			-b|--binary)
				[ $# -ge 2 ] || die "$1 requires an argument"
				BINARY=$2; shift 2 ;;
			-f|--force)
				FORCE=1; shift ;;
			--no-verify)
				SORTIE_NO_VERIFY=1; shift ;;
			*)
				die "unknown option: $1 (try --help)" ;;
		esac
	done
}

detect_platform() {
	case "$(uname -s)" in
		Linux*) OS=linux ;;
	*) die "sortie is available for Linux only (this system is $(uname -s)); install it on a Linux machine" ;;
	esac

	case "$(uname -m)" in
		x86_64|amd64)  ARCH=amd64 ;;
		aarch64|arm64) ARCH=arm64 ;;
		*)             die "unsupported architecture: $(uname -m)" ;;
	esac
}

# Checking the checksum tool here rather than at its point of use keeps a
# missing sha256sum from surfacing only after the archive has been downloaded.
check_dependencies() {
	_missing=""
	for _cmd in uname tar; do
		command -v "$_cmd" >/dev/null 2>&1 \
			|| _missing="${_missing:+$_missing, }$_cmd"
	done
	command -v curl >/dev/null 2>&1 || command -v wget >/dev/null 2>&1 \
		|| _missing="${_missing:+$_missing, }curl or wget"
	if [ "${SORTIE_NO_VERIFY-}" != "1" ] && [ -z "$(sha256_cmd)" ]; then
		_missing="${_missing:+$_missing, }sha256sum or shasum"
	fi

	[ -z "$_missing" ] || die "required commands not found: ${_missing}"
}

fetch() {
	_url=$1 _out=${2:-}
	if command -v curl >/dev/null 2>&1; then
		if [ -n "$_out" ]; then curl -fsSL -o "$_out" "$_url"
		else                     curl -fsSL "$_url"; fi
	elif command -v wget >/dev/null 2>&1; then
		if [ -n "$_out" ]; then wget -qO "$_out" "$_url"
		else                     wget -qO- "$_url"; fi
	else
		die "curl or wget is required"
	fi
}

# The releases/latest page redirects to the tagged release and, unlike the
# GitHub API, is not rate-limited per IP. curl only: wget cannot report a
# Location header portably.
latest_tag_via_redirect() {
	command -v curl >/dev/null 2>&1 || return 1
	_loc=$(curl -fsSI -o /dev/null -w '%{redirect_url}' \
		"${BASE_URL}/releases/latest") || return 1
	case "$_loc" in
		*/releases/tag/?*) printf '%s' "${_loc##*/}" ;;
		*)                 return 1 ;;
	esac
}

resolve_tag() {
	if [ -n "${SORTIE_VERSION-}" ]; then
		printf '%s' "$SORTIE_VERSION"
		return
	fi
	if _redirect_tag=$(latest_tag_via_redirect); then
		printf '%s' "$_redirect_tag"
		return
	fi
	_json=$(fetch "${BASE_URL}/releases/latest" 2>/dev/null || true)
	printf '%s' "$_json" \
		| sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' \
		| head -n1
}

# Version of an already-installed binary; empty when absent or not runnable.
installed_version() {
	[ -x "$1" ] || return 0
	"$1" --version 2>/dev/null | awk 'NR == 1 { print $2 }'
}

# Name of the available SHA-256 tool, empty when neither is installed.
sha256_cmd() {
	if command -v sha256sum >/dev/null 2>&1; then printf 'sha256sum'
	elif command -v shasum >/dev/null 2>&1; then printf 'shasum'
	fi
}

verify_checksum() {
	_file=$1 _sums=$2
	_want=$(awk -v f="$(basename "$_file")" '$2 == f {print $1}' "$_sums")
	[ -n "$_want" ] || die "no checksum entry for $(basename "$_file")"

	case $(sha256_cmd) in
		sha256sum) _got=$(sha256sum "$_file" | awk '{print $1}') ;;
		shasum)    _got=$(shasum -a 256 "$_file" | awk '{print $1}') ;;
		*)         die "sha256sum or shasum is required" ;;
	esac

	[ "$_want" = "$_got" ] \
		|| die "checksum mismatch (expected ${_want}, got ${_got})"
}

# Installs $1 as ${_dir}/${BIN} by renaming a copy staged in the target
# directory, so replacing a running binary never fails with "text file busy".
atomic_install() {
	_src=$1
	mkdir -p "$_dir"
	_tmp=$(mktemp "${_dir}/.sortie-install.XXXXXX") || die "cannot write to ${_dir} (permission denied); choose a writable directory with --install-dir"
	cp "$_src" "$_tmp" || die "cannot write ${_tmp} (permission denied); choose a writable directory with --install-dir"
	chmod 755 "$_tmp" || die "cannot make ${_tmp} executable"
	mv -f "$_tmp" "${_dir}/${BIN}" || die "cannot replace ${_dir}/${BIN}"
}

resolve_install_dir() {
	if [ -n "${SORTIE_INSTALL_DIR-}" ]; then
		printf '%s' "$SORTIE_INSTALL_DIR"
		return
	fi

	# Root (e.g. Docker) -> /usr/local/bin, the FHS standard for local binaries.
	if [ "$(id -u)" -eq 0 ]; then
		printf '%s' "/usr/local/bin"
		return
	fi

	# Non-root -> ~/.local/bin (XDG convention, same as pip, mise, pipx).
	printf '%s' "${HOME}/.local/bin"
}

# Detect rc file for the current shell so PATH hint is copy-pasteable.
shell_rc() {
	case "${SHELL-}" in
		*/zsh)  printf '%s' "${ZDOTDIR:-$HOME}/.zshrc"  ;;
		*/bash) printf '%s' "${HOME}/.bashrc"            ;;
		*/fish) printf '%s' "${HOME}/.config/fish/config.fish" ;;
		*)      printf '%s' "${HOME}/.profile"           ;;
	esac
}

# Physical path of a file, so that two spellings of one location compare equal.
canonical_file() {
	_cf_dir=$(CDPATH='' cd -- "$(dirname -- "$1")" 2>/dev/null && pwd -P) || return 1
	printf '%s/%s' "$_cf_dir" "$(basename -- "$1")"
}

# Paths are compared rather than versions: reading the version means running
# the file a PATH entry resolved to, and that entry may be one the person
# installing does not control. Installing to /usr/local/bin means root.
warn_if_shadowed() {
	_found=$(command -v "$BIN" 2>/dev/null) || return 0
	[ -n "$_found" ] || return 0

	_found_real=$(canonical_file "$_found") || return 0
	_target_real=$(canonical_file "${_dir}/${BIN}") || return 0
	[ "$_found_real" != "$_target_real" ] || return 0

	warn "${BIN} on PATH is ${_found}, not the copy just installed"
	printf '  %bRemove that file, or put %s earlier in PATH.%b\n' \
		"${DIM}" "$_dir" "${RESET}" >&2
}

# True when the command is on PATH, or in its usual non-PATH home.
tool_present() {
	command -v "$1" >/dev/null 2>&1 && return 0
	[ -n "${2-}" ] && [ -x "$2" ] && return 0
	return 1
}

# Says which companion tools are missing, as a warning with a short hint.
report_missing_tools() {
	_missing_tools=""
	tool_present git || _missing_tools="${_missing_tools}git|Install git with your package manager (for example: sudo apt install git).\n"
	tool_present gh || _missing_tools="${_missing_tools}gh|Install the GitHub CLI: https://cli.github.com\n"
	tool_present opencode "${HOME}/.opencode/bin/opencode" || _missing_tools="${_missing_tools}opencode|Install OpenCode: https://opencode.ai (it is often in ~/.opencode/bin, which may not be on PATH).\n"
	tool_present gentle-ai || _missing_tools="${_missing_tools}gentle-ai|Install gentle-ai from its releases; see its project page for the command.\n"
	[ -n "$_missing_tools" ] || return 0

	warn "some tools sortie works with are not installed:"
	printf '%b' "$_missing_tools" | while IFS='|' read -r _tool _hint; do
		[ -n "$_tool" ] || continue
		printf '  %b%s not found.%b %s\n' "${YELLOW}" "$_tool" "${RESET}" "$_hint" >&2
	done
}

cleanup() {
	rm -f "${_tmp-}"
	[ -z "${TMPDIR_INSTALL-}" ] || rm -rf "$TMPDIR_INSTALL"
}

install_local() {
	[ -f "$BINARY" ] || die "binary not found: ${BINARY}"
	info "Source:   ${BINARY}"

	atomic_install "$BINARY"

	_version=$(installed_version "${_dir}/${BIN}")
	_tag=${_version:-local}
}

install_release() {
	check_dependencies

	detect_platform
	info "Platform: ${OS}/${ARCH}"

	_resolved=$(resolve_tag)
	[ -n "$_resolved" ] || die "could not determine the latest release (set SORTIE_VERSION to pin one)"
	_version=${_resolved#[vV]}
	_tag=$_version
	info "Release:  ${_version}"

	if [ "$FORCE" != 1 ] && [ "$(installed_version "${_dir}/${BIN}")" = "$_version" ]; then
		_already_installed=1
		return 0
	fi

	_archive="${BIN}_${_version}_${OS}_${ARCH}.tar.gz"

	TMPDIR_INSTALL=$(mktemp -d)

	info "Downloading ${_archive}"
	_base="${BASE_URL}/releases/download/v${_version}"
	fetch "${_base}/${_archive}" "${TMPDIR_INSTALL}/${_archive}" \
		|| die "download failed - verify release ${_version} has an asset for ${OS}/${ARCH}"

	if [ "${SORTIE_NO_VERIFY-}" != "1" ]; then
		fetch "${_base}/checksums.txt" "${TMPDIR_INSTALL}/checksums.txt" \
			|| die "failed to download checksums"
		verify_checksum "${TMPDIR_INSTALL}/${_archive}" "${TMPDIR_INSTALL}/checksums.txt"
		info "Checksum verified"
	fi

	tar -xzf "${TMPDIR_INSTALL}/${_archive}" -C "${TMPDIR_INSTALL}"

	atomic_install "${TMPDIR_INSTALL}/${BIN}"
}

main() {
	setup_colors
	parse_args "$@"

	trap cleanup EXIT
	trap 'exit 1' HUP INT TERM

	_dir=$(resolve_install_dir)
	_already_installed=""

	if [ -n "$BINARY" ]; then
		install_local
	else
		install_release
	fi

	if [ -n "$_already_installed" ]; then
		ok "${BIN} ${_tag} is already installed at ${_dir}/${BIN}"
	else
		ok "Installed ${BIN} ${_tag} to ${_dir}/${BIN}"
	fi

	warn_if_shadowed
	report_missing_tools

	case ":${PATH}:" in
		*":${_dir}:"*) ;;
		*)
			if [ "${GITHUB_ACTIONS-}" = "true" ] && [ -n "${GITHUB_PATH-}" ]; then
				printf '%s\n' "$_dir" >> "$GITHUB_PATH"
				info "Added ${_dir} to \$GITHUB_PATH"
			else
				_rc=$(shell_rc)
				printf '\n'
				info "Add to your PATH to get started:"
				# shellcheck disable=SC2016
				printf '  %becho '\''export PATH="%s:$PATH"'\'' >> %s%b\n\n' \
					"${DIM}" "$_dir" "$_rc" "${RESET}"
			fi
			;;
	esac

	printf '\n'
	printf '  Next step: %bcd your-project && sortie%b\n\n' "${BOLD}" "${RESET}"
	printf '  Turns issue tickets into autonomous sessions.\n'
	printf '  Based on Sortie by its original authors; this fork releases its own builds.\n'
	printf '  GitHub: https://github.com/%s\n\n' "$REPO"
}

main "$@"
