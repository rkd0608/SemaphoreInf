#!/bin/sh
# Install the sema-app CLI.
#
#   curl -fsSL https://<download-origin>/install | bash
#
# Environment:
#   SEMA_VERSION          install this exact version (default: the origin's latest)
#   SEMA_INSTALL_DIR      install directory (default: $HOME/.local/bin)
#   SEMA_NO_MODIFY_PATH=1 do not add the install directory to your shell startup file
#   SEMA_DOWNLOAD_URL     release origin (default: baked in when the release is built)
#
# The origin serves /latest, /<version>/SHA256SUMS and /<version>/sema-app-<version>-<os>-<arch>.
# The binary is verified against SHA256SUMS and asked for its version before it is installed.
# Everything runs inside main, so a partially downloaded script does nothing.

set -eu

SEMA_DEFAULT_DOWNLOAD_URL=""

say() { printf '%s\n' "$*"; }
fail() {
	printf 'sema-app install: %s\n' "$*" >&2
	exit 1
}

detect_os() {
	case "$(uname -s)" in
	Darwin) echo darwin ;;
	Linux) echo linux ;;
	*) fail "unsupported system $(uname -s). sema-app runs on macOS and Linux; on Windows, use WSL2." ;;
	esac
}

detect_arch() {
	case "$(uname -m)" in
	x86_64 | amd64)
		# A shell under Rosetta reports x86_64 on Apple silicon; prefer the native build.
		if [ "$1" = darwin ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || echo 0)" = 1 ]; then
			echo arm64
		else
			echo amd64
		fi
		;;
	arm64 | aarch64) echo arm64 ;;
	*) fail "unsupported architecture $(uname -m). sema-app is built for amd64 and arm64." ;;
	esac
}

check_origin() {
	case "$1" in
	https://*) ;;
	http://127.0.0.1:* | http://127.0.0.1/* | http://localhost:* | http://localhost/*) ;;
	*) fail "the download origin must use https: $1" ;;
	esac
}

fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --retry 2 -o "$2" "$1" || fail "could not download $1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1" || fail "could not download $1"
	else
		fail "curl or wget is required"
	fi
}

sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	else
		fail "sha256sum or shasum is required to verify the download"
	fi
}

valid_version() {
	printf '%s\n' "$1" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*)?(\+[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*)?$'
}

startup_file() {
	case "$(basename "${SHELL:-sh}")" in
	zsh) echo "${ZDOTDIR:-$HOME}/.zshrc" ;;
	bash)
		if [ "$1" = darwin ]; then echo "$HOME/.bash_profile"; else echo "$HOME/.bashrc"; fi
		;;
	fish) echo "$HOME/.config/fish/config.fish" ;;
	*) echo "$HOME/.profile" ;;
	esac
}

add_to_path() {
	dir=$1
	rc=$2
	case ":$PATH:" in *":$dir:"*) return 1 ;; esac
	if [ -f "$rc" ] && grep -Fq "# added by the sema-app installer" "$rc"; then
		return 0
	fi
	mkdir -p "$(dirname "$rc")"
	case "$rc" in
	*.fish) line="fish_add_path \"$dir\" # added by the sema-app installer" ;;
	*) line="export PATH=\"$dir:\$PATH\" # added by the sema-app installer" ;;
	esac
	printf '\n%s\n' "$line" >>"$rc"
}

main() {
	origin=${SEMA_DOWNLOAD_URL:-$SEMA_DEFAULT_DOWNLOAD_URL}
	[ -n "$origin" ] || fail "no download origin is set; set SEMA_DOWNLOAD_URL"
	origin=${origin%/}
	check_origin "$origin"

	os=$(detect_os)
	arch=$(detect_arch "$os")

	tmp=$(mktemp -d "${TMPDIR:-/tmp}/sema-app-install.XXXXXX")
	trap 'rm -rf "$tmp"' EXIT INT TERM

	version=${SEMA_VERSION:-}
	if [ -z "$version" ]; then
		fetch "$origin/latest" "$tmp/latest"
		version=$(tr -d ' \r\n' <"$tmp/latest")
	fi
	valid_version "$version" || fail "the release origin named an invalid version: $version"

	name="sema-app-$version-$os-$arch"
	say "Installing sema-app $version for $os/$arch"
	fetch "$origin/$version/SHA256SUMS" "$tmp/SHA256SUMS"
	want=$(awk -v n="$name" '$2 == n || $2 == "*" n { print $1 }' "$tmp/SHA256SUMS")
	[ -n "$want" ] || fail "release $version has no build for $os/$arch"
	fetch "$origin/$version/$name" "$tmp/sema-app"
	got=$(sha256_of "$tmp/sema-app")
	[ "$got" = "$want" ] || fail "checksum mismatch for $name; nothing was installed"
	chmod 0755 "$tmp/sema-app"
	reported=$("$tmp/sema-app" version 2>/dev/null || true)
	[ "$reported" = "sema-app $version $os/$arch" ] || fail "the downloaded binary did not run correctly (reported: ${reported:-nothing})"

	dir=${SEMA_INSTALL_DIR:-$HOME/.local/bin}
	mkdir -p "$dir" || fail "cannot create $dir"
	cp "$tmp/sema-app" "$dir/.sema-app.new" || fail "cannot write to $dir"
	mv -f "$dir/.sema-app.new" "$dir/sema-app"
	say "Installed $dir/sema-app"

	if [ "${SEMA_NO_MODIFY_PATH:-}" != 1 ]; then
		rc=$(startup_file "$os")
		if add_to_path "$dir" "$rc"; then
			say "Added $dir to your PATH in $rc. Open a new terminal, or run:"
			say "  export PATH=\"$dir:\$PATH\""
		fi
	else
		case ":$PATH:" in *":$dir:"*) ;; *) say "Add $dir to your PATH to run sema-app." ;; esac
	fi

	say ""
	say "Next: sign in with"
	say "  sema-app auth login"
}

main "$@"
