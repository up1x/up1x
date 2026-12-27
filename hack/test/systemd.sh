#!/bin/sh
# systemd.sh runs the tests that need a real systemd, that of the user and
# that of the machine. It makes a user and writes sudoers, so it runs only
# in a container that is thrown away, whose init is systemd, as make
# test-systemd starts it, as root, in the working copy.
set -eu
umask 022

[ "$(id -u)" = 0 ] && [ -e /.dockerenv ] || {
	echo "run make test-systemd instead" >&2
	exit 1
}
# The container installs systemd before it becomes its init.
for _ in $(seq 180); do
	[ "$(cat /proc/1/comm)" = systemd ] && [ -S /run/dbus/system_bus_socket ] && break
	sleep 1
done
useradd --create-home tester
echo 'tester ALL=(ALL:ALL) NOPASSWD: ALL' >/etc/sudoers.d/tester
loginctl enable-linger tester
uid=$(id -u tester)
for _ in $(seq 30); do
	[ -S "/run/user/$uid/systemd/private" ] && break
	sleep 1
done

# The user works in a copy of its own.
export HOME=/home/tester
cp -R . "$HOME/src"
chown -R tester "$HOME"
cd "$HOME/src"
run() {
	setpriv --reuid tester --regid tester --init-groups \
		env UP1X_TEST_SERVICES=1 XDG_RUNTIME_DIR="/run/user/$uid" USER=tester LOGNAME=tester GOFLAGS=-buildvcs=false "$@"
}
(cd plugins/runtime && run go test -count=1 .)
run go test -count=1 -v -run 'AServiceOfThe|AProcessEnds' ./cmd/up1x
# The tests have an up1x folder of their own.
[ ! -e "$HOME/.up1x" ] || {
	echo "the tests wrote to $HOME/.up1x" >&2
	exit 1
}
