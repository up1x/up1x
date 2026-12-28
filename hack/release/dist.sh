#!/bin/sh
# dist.sh builds what the release of up1x at VERSION has, into dist/: an archive
# for each system, with the licenses of what is in the program, and the checksums
# of them. make dist starts it. The same commit and version of Go give the same
# files on every machine.
set -eu

fail() {
	echo "dist: $*" >&2
	exit 1
}
cd "$(dirname "$0")/../.."
[ -n "${VERSION:-}" ] || fail "usage: make dist VERSION=<version>"
printf '%s' "$VERSION" | grep -Eqx '[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?' || fail "$VERSION is not a version such as 0.1.0-alpha.1"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
dist=$PWD/dist
mkdir -p "$dist"
rm -f "$dist/up1x_${VERSION}_"*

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

# shellcheck disable=SC2086 # each system is an argument
go run ./hack/release licenses cmd/up1x $systems >"$tmp/THIRD_PARTY_LICENSES"
for system in $systems; do
	os=${system%/*} arch=${system#*/}
	GOOS=$os GOARCH=$arch go build -ldflags "$strip -X main.version=$VERSION -X main.commit=$commit" -o "$tmp/up1x" ./cmd/up1x
	go run ./hack/release archive "$dist/up1x_${VERSION}_${os}_$arch.tar.gz" "$tmp/up1x" LICENSE README.md "$tmp/THIRD_PARTY_LICENSES"
done
cd "$dist"
shasum -a 256 "up1x_${VERSION}_"*.tar.gz >"up1x_${VERSION}_checksums.txt"
