#!/bin/sh
# dist.sh builds the release of up1x twice with make dist, as make test-dist
# starts it, and leaves the files in dist/.
set -eu

fail() {
	echo "test-dist: $*" >&2
	exit 1
}

rm -rf dist
if VERSION=next make dist; then fail "make dist took the version next"; fi
[ ! -e dist ] || fail "make dist left files for the version next"

# The version is the last one that the changelog has.
version=$(sed -n 's/^## \([0-9].*\)/\1/p' CHANGELOG.md | head -n 1)
first=$(mktemp -d)
home=$(mktemp -d /tmp/up1x-XXXXXX) # short, for the path of a socket
kernel=
trap 'if [ -n "$kernel" ]; then kill "$kernel"; fi; rm -rf "$first" "$home"' EXIT
# The settings of Go of the second build, which must change nothing.
printf 'GOARM64=v9.0\nGOEXPERIMENT=nogreenteagc\n' >"$first/goenv"
VERSION=$version make notes
# The SDK has a changelog of its own, and nothing but notes.
VERSION=sdk/v$(sed -n 's/^## \([0-9].*\)/\1/p' sdk/CHANGELOG.md | head -n 1) make -s notes >"$first/sdk.md"
cat "$first/sdk.md"
grep -q '^go get github.com/up1x/up1x/sdk@v[0-9]' "$first/sdk.md" || fail "the notes of the SDK do not say how to get it"
if grep -E 'install\.sh|\.tar\.gz' "$first/sdk.md"; then fail "the notes of the SDK have what is of the program"; fi
if VERSION=sdk/v0.0.0 make -s notes; then fail "make notes took a version that the SDK does not have"; fi
VERSION=$version make dist
mv dist/up1x_* "$first"
GOAMD64=v3 GOENV=$first/goenv VERSION=$version make dist
for system in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64; do
	echo "up1x_${version}_$system.tar.gz"
done | sort >"$first/want"
sums=up1x_${version}_checksums.txt
sed 's/.*  //' "dist/$sums" | diff "$first/want" - || fail "$sums does not list the archive of each system"
(cd dist && shasum -a 256 -c "$sums") || fail "$sums is wrong"
for f in $(cat "$first/want") "$sums"; do
	cmp "$first/$f" "dist/$f" || fail "$f differs when it is built again"
done

# The program in the archive of this machine tells its version.
mkdir "$first/up1x"
tar -xzf "dist/up1x_${version}_$(go env GOOS)_$(go env GOARCH).tar.gz" -C "$first/up1x"
[ "$(cd "$first/up1x" && echo *)" = "LICENSE README.md THIRD_PARTY_LICENSES up1x" ] || fail "the archive of up1x does not have its files"
for module in modernc.org/sqlite cel.dev/cel-go golang.org/x/crypto Go; do
	grep -q "^$module .*: LICENSE$" "$first/up1x/THIRD_PARTY_LICENSES" || fail "THIRD_PARTY_LICENSES lacks that of $module"
done
said=$("$first/up1x/up1x" version)
case $said in
"up1x $version "*", commit $(git describe --always --dirty --abbrev=40 --exclude='*')") ;;
*) fail "up1x version says $said" ;;
esac

# It runs as a kernel too, built without cgo as no other test has it, for a
# workspace and a user of its own. Without a Secret, nothing reaches the keyring.
up1x() {
	(cd "$home/shop" && env -i HOME="$home" USER="$(id -un)" LOGNAME="$(id -un)" PATH="$PATH" SHELL=/bin/sh TMPDIR="$home" \
		UP1X_HOME="$home/up1x" XDG_RUNTIME_DIR="$home" \
		"$first/up1x/up1x" "$@")
}
mkdir "$home/shop"
echo 'up1x: 1
project: { name: shop }' >"$home/shop/up1x.yaml"
up1x apply
said=$(up1x kernel restart)
kernel=$(echo "$said" | sed -n "s/^kernel $version started (pid \([0-9]*\))\$/\1/p")
[ -n "$kernel" ] || fail "up1x kernel restart says $said"
up1x get projects | grep -q shop || fail "the kernel lost the Project"
kill "$kernel"
for _ in $(seq 60); do
	kill -0 "$kernel" 2>/dev/null || break
	sleep 1
done
if kill -0 "$kernel" 2>/dev/null; then fail "the kernel does not stop"; fi
kernel=

# Its plugins run from the archive, and it archives a plugin that installs.
UP1X_TEST_DIST=$PWD/dist go test -count=1 -run Released ./cmd/up1x ./kernel/daemon
# It installs with the script. The program has nothing that only a debugger reads.
UP1X_TEST_DIST=$PWD/dist go test -count=1 -run WhatMakeDistMade ./hack/release
