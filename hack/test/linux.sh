#!/bin/sh
# linux.sh runs the command in TEST as a user without rights, as CI does. It
# makes that user, so it runs only in a container that is thrown away, as make
# test-linux starts it, as root, in the working copy.
set -eu

[ "$(id -u)" = 0 ] && [ -e /.dockerenv ] || {
	echo "run make test-linux instead" >&2
	exit 1
}
useradd --create-home tester

# The user works in a copy of its own. Only the caches of Go outlive it.
export HOME=/home/tester
cp -R . "$HOME/src"
mkdir -p /cache/mod /cache/build
chown tester /cache/mod /cache/build
chown -R tester "$HOME"
cd "$HOME/src"
exec setpriv --reuid tester --regid tester --init-groups \
	env USER=tester LOGNAME=tester GOWORK=off GOFLAGS=-buildvcs=false \
	GOMODCACHE=/cache/mod GOCACHE=/cache/build sh -c "$TEST"
