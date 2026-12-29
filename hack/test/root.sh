#!/bin/sh
# root.sh runs the tests that need up1x to run as root, as in a container
# that has only root. It runs only in a container that is thrown away, as
# make test-root starts it, as root, in the working copy.
set -eu

[ "$(id -u)" = 0 ] && [ -e /.dockerenv ] || {
	echo "run make test-root instead" >&2
	exit 1
}
id nobody >/dev/null

export UP1X_TEST_ROOT=1 GOFLAGS=-buildvcs=false
go test -count=1 -run Root ./kernel/packages ./kernel/plugin ./kernel/principal ./cmd/up1x
# On its own: a test of kernel/plugin opens /tmp to all for a moment, which holds the program here.
go test -count=1 -run RootKernel ./kernel/daemon
(cd sdk && go test -count=1 -run Root .)
