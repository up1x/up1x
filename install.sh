#!/bin/sh
# Installs the version UP1X_VERSION of the up1x program, for Linux and macOS:
#
#   curl -fsSL https://raw.githubusercontent.com/up1x/up1x/main/install.sh | UP1X_VERSION=0.1.0-alpha.1 sh
#
# It goes into ~/.local/bin, or into the folder UP1X_INSTALL_DIR, without sudo.
set -eu

fail() {
	echo "install.sh: $*" >&2
	exit 1
}

# All of it is in main, which the last line calls, so a download that was cut off
# runs nothing.
main() {
	repo=https://github.com/up1x/up1x
	version=${UP1X_VERSION:-}
	version=${version#v}
	# Only pre-releases exist, and GitHub calls none of them the latest.
	[ -n "$version" ] || fail "UP1X_VERSION does not say which version to install. Run:
  curl -fsSL https://raw.githubusercontent.com/up1x/up1x/main/install.sh | UP1X_VERSION=0.1.0-alpha.1 sh"
	case $version in
	*[!0-9A-Za-z.-]*) fail "$version is not a version such as 0.1.0-alpha.1" ;;
	esac

	case $(uname -s) in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	MINGW* | MSYS* | CYGWIN* | Windows*) fail "up1x does not run on Windows itself; run this in WSL" ;;
	*) fail "up1x does not run on $(uname -s), only on Linux and macOS" ;;
	esac
	case $(uname -m) in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) fail "up1x has no program for $(uname -m), only for amd64 and arm64" ;;
	esac

	dir=${UP1X_INSTALL_DIR:-$HOME/.local/bin}
	[ ! -d "$dir/up1x" ] || fail "$dir/up1x is a folder"
	archive=up1x_${version}_${os}_$arch.tar.gz
	sums=up1x_${version}_checksums.txt
	new=
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"; [ -z "$new" ] || rm -f "$new"' EXIT
	trap 'exit 1' HUP INT TERM
	for file in "$sums" "$archive"; do
		curl -fsSL -o "$tmp/$file" "$repo/releases/download/v$version/$file" ||
			fail "cannot download $file of up1x $version; the versions are at $repo/releases"
	done

	want=$(awk -v file="$archive" '$2 == file { print $1 }' "$tmp/$sums")
	if command -v sha256sum >/dev/null; then
		got=$(sha256sum "$tmp/$archive")
	else
		got=$(shasum -a 256 "$tmp/$archive")
	fi
	[ -n "$want" ] && [ "${got%% *}" = "$want" ] || fail "the checksum of $archive is not the one in $sums; nothing was installed"

	tar -xzf "$tmp/$archive" -C "$tmp" up1x
	mkdir -p "$dir"
	# A program that runs keeps its file, and nobody ever finds half of the new one.
	new=$(mktemp "$dir/.up1x.XXXXXX")
	cat "$tmp/up1x" >"$new"
	chmod 755 "$new"
	mv -f "$new" "$dir/up1x"
	echo "installed up1x $version as $dir/up1x"

	case :$PATH: in
	*:"$dir":*) ;;
	*) echo "$dir is not in your PATH; add it in the file that your shell reads at its start" ;;
	esac
	command -v git >/dev/null || echo "git is not installed; up1x needs it to fetch Packages"
}

main
