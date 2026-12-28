#!/bin/sh
# dist.sh builds the release of each of COMPONENTS twice with make dist, as
# make test-dist starts it, and leaves the files in dist/.
set -eu

fail() {
	echo "test-dist: $*" >&2
	exit 1
}
# refused fails when make dist takes COMPONENT and VERSION, or leaves files.
refused() {
	if COMPONENT=$1 VERSION=$2 make dist; then
		fail "make dist took the component $1 at version $2"
	fi
	[ ! -e dist ] || fail "make dist left files for the component $1 at version $2"
}

rm -rf dist
refused nothing 0.1.0
refused ../sdk 0.1.0
refused up1x next
for c in $COMPONENTS; do
	[ "$c" = up1x ] || refused "$c" 99.0.0
done

# The version of up1x is the last one that its changelog has.
up1x=$(sed -n 's/^## \([0-9].*\)/\1/p' CHANGELOG.md | head -n 1)
first=$(mktemp -d)
home=$(mktemp -d /tmp/up1x-XXXXXX) # short, for the path of a socket
kernel=
trap 'if [ -n "$kernel" ]; then kill "$kernel"; fi; rm -rf "$first" "$home"' EXIT
# The settings of Go of the second build, which must change nothing.
printf 'GOARM64=v9.0\nGOEXPERIMENT=nogreenteagc\n' >"$first/goenv"
for c in $COMPONENTS; do
	version=$up1x
	[ "$c" = up1x ] || version=$(sed -n 's/^  version: //p' "plugins/$c/up1x-package.yaml")
	COMPONENT=$c VERSION=$version make notes
	COMPONENT=$c VERSION=$version make dist
	mv "dist/${c}_"* "$first"
	GOAMD64=v3 GOENV=$first/goenv COMPONENT=$c VERSION=$version make dist
	for system in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64; do
		echo "${c}_${version}_$system.tar.gz"
	done | sort >"$first/want"
	sums=${c}_${version}_checksums.txt
	sed 's/.*  //' "dist/$sums" | diff "$first/want" - || fail "$sums does not list the archive of each system"
	(cd dist && shasum -a 256 -c "$sums") || fail "$sums is wrong"
	# A plugin has its licenses beside the archives, after that of up1x.
	licenses=
	if [ "$c" != up1x ]; then
		licenses=${c}_${version}_licenses.txt
		grep -q "Apache License" "dist/$licenses" && grep -q "^Go [0-9.]*: LICENSE$" "dist/$licenses" || fail "$licenses lacks that of up1x or Go"
		case $c in
		exec) module=golang.org/x/crypto ;;
		events | flow) module=cel.dev/cel-go ;;
		*) module=Go ;;
		esac
		grep -q "^$module .*: LICENSE$" "dist/$licenses" || fail "$licenses lacks that of $module"
	fi
	for f in $(cat "$first/want") "$sums" $licenses; do
		cmp "$first/$f" "dist/$f" || fail "$f differs when it is built again"
	done
done

# The program in the archive of this machine tells its version.
mkdir "$first/up1x"
tar -xzf "dist/up1x_${up1x}_$(go env GOOS)_$(go env GOARCH).tar.gz" -C "$first/up1x"
[ "$(cd "$first/up1x" && echo *)" = "LICENSE README.md THIRD_PARTY_LICENSES up1x" ] || fail "the archive of up1x does not have its files"
grep -q "^modernc.org/sqlite .*: LICENSE$" "$first/up1x/THIRD_PARTY_LICENSES" || fail "THIRD_PARTY_LICENSES lacks that of modernc.org/sqlite"
said=$("$first/up1x/up1x" version)
case $said in
"up1x $up1x "*", commit $(git describe --always --dirty --abbrev=40 --exclude='*')") ;;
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
up1x trust
up1x apply
said=$(up1x kernel restart)
kernel=$(echo "$said" | sed -n "s/^kernel $up1x started (pid \([0-9]*\))\$/\1/p")
[ -n "$kernel" ] || fail "up1x kernel restart says $said"
up1x get projects | grep -q shop || fail "the kernel lost the Project"
kill "$kernel"
for _ in $(seq 60); do
	kill -0 "$kernel" 2>/dev/null || break
	sleep 1
done
if kill -0 "$kernel" 2>/dev/null; then fail "the kernel does not stop"; fi
kernel=

# The plugins install from the archives, and run.
UP1X_TEST_DIST=$PWD/dist go test -count=1 -run Released ./kernel/daemon
# So does up1x, with the script. No program has what only a debugger reads.
UP1X_TEST_DIST=$PWD/dist go test -count=1 -run WhatMakeDistMade ./hack/release
