#!/bin/sh
# dist.sh builds what a release of COMPONENT, up1x or the name of a folder in
# plugins/, at VERSION has, into dist/: an archive for each system, the
# checksums of them, and the licenses of what is in the programs: in the archives
# of up1x, and beside those of a plugin. make dist starts it. The same commit and version of Go
# give the same files on every machine.
set -eu

fail() {
	echo "dist: $*" >&2
	exit 1
}
cd "$(dirname "$0")/../.."
[ -n "${COMPONENT:-}" ] && [ -n "${VERSION:-}" ] || fail "usage: make dist COMPONENT=<component> VERSION=<version>"
printf '%s' "$VERSION" | grep -Eqx '[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?' || fail "$VERSION is not a version such as 0.1.0-alpha.1"
package=plugins/$COMPONENT
case $COMPONENT in
up1x) ;;
*[!a-z0-9-]*) fail "unknown component $COMPONENT" ;;
*)
	[ -f "$package/up1x-package.yaml" ] || fail "unknown component $COMPONENT"
	# The program tells the kernel a version of its own.
	grep -qxF "  version: $VERSION" "$package/up1x-package.yaml" || fail "package.version in $package/up1x-package.yaml is not $VERSION"
	grep -qxF "const version = \"$VERSION\"" "$package/main.go" || fail "version in $package/main.go is not $VERSION"
	;;
esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
dist=$PWD/dist
mkdir -p "$dist"
rm -f "$dist/${COMPONENT}_${VERSION}_"*

# A program holds nothing that differs between machines: no path, no version
# that Go makes up from the tags of the working copy, and no setting of Go in
# the environment or the file of go env -w, but for where modules come from.
GOPROXY=$(go env GOPROXY)
export GOPROXY GOENV=off GOWORK=off GOFLAGS="-trimpath -buildvcs=false"
export CGO_ENABLED=0 GOAMD64=v1 GOARM64=v8.0 GOFIPS140=off GOEXPERIMENT=
commit=$(git describe --always --dirty --abbrev=40 --exclude='*')
# Without what only a debugger reads, a download is half as large. A panic still names its
# lines.
strip="-s -w"
systems="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64"

if [ "$COMPONENT" = up1x ]; then
	# shellcheck disable=SC2086 # each system is an argument
	go run ./hack/release licenses cmd/up1x $systems >"$tmp/THIRD_PARTY_LICENSES"
	for system in $systems; do
		os=${system%/*} arch=${system#*/}
		GOOS=$os GOARCH=$arch go build -ldflags "$strip -X main.version=$VERSION -X main.commit=$commit" -o "$tmp/up1x" ./cmd/up1x
		go run ./hack/release archive "$dist/up1x_${VERSION}_${os}_$arch.tar.gz" "$tmp/up1x" LICENSE README.md "$tmp/THIRD_PARTY_LICENSES"
	done
	cd "$dist"
	shasum -a 256 "up1x_${VERSION}_"*.tar.gz >"up1x_${VERSION}_checksums.txt"
	exit
fi

# shellcheck disable=SC2086 # each system is an argument
go run ./hack/release licenses "$package" $systems >"$tmp/licenses"
cat LICENSE "$tmp/licenses" >"$dist/${COMPONENT}_${VERSION}_licenses.txt"

# The Package is built in a copy, so that the program that the working copy
# uses stays. Its group is one that only an official source may have.
go build -o "$tmp/up1x" ./cmd/up1x
cp -R "$package" "$tmp/$COMPONENT"
rm -rf "$tmp/$COMPONENT/bin"
mkdir -p -m 700 "$tmp/home"
echo "dev: { officialSources: [\"$tmp\"] }" >"$tmp/home/config.yaml"
for system in $systems; do
	os=${system%/*} arch=${system#*/}
	(cd "$package" && GOOS=$os GOARCH=$arch go build -ldflags "$strip" -o "$tmp/$COMPONENT/bin/up1x-$COMPONENT" .)
	UP1X_HOME=$tmp/home "$tmp/up1x" package build -C "$tmp/$COMPONENT" --os "$os" --arch "$arch" -o "$dist"
done
