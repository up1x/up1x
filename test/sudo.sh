#!/bin/sh
# sudo.sh runs the tests that need the real sudo. It installs sudo, makes a
# user and writes sudoers, so it runs only in a container that is thrown
# away, as make test-sudo starts it, as root, in the working copy.
set -eu

[ "$(id -u)" = 0 ] && [ -e /.dockerenv ] || {
	echo "run make test-sudo instead" >&2
	exit 1
}
(apt-get update && apt-get install -y --no-install-recommends sudo) >/dev/null

password=up1x-sudo-pass-8841
useradd --create-home tester
echo "tester:$password" | chpasswd
# print-prompt writes on standard error the prompt that sudo was given,
# from the arguments of the sudo above it, then copies its input.
printf '#!/bin/sh\ntr "\\0" "\\n" </proc/$PPID/cmdline | sed -n 5p | tr -d "\\n" >&2\ncat\n' >/usr/local/bin/print-prompt
chmod 755 /usr/local/bin/print-prompt
# A script of root that finds its interpreter in PATH.
printf '#!/usr/bin/env sh\necho env-script\n' >/usr/local/bin/up1x-env-script
chmod 755 /usr/local/bin/up1x-env-script
# The last rule that matches counts: the user may run all with the
# password, some programs without it, and one not at all.
cat >/etc/sudoers.d/tester <<'RULES'
tester ALL=(ALL:ALL) ALL
tester ALL=(root) NOPASSWD: /usr/bin/id -un, /usr/bin/cat, /usr/local/bin/print-prompt
tester ALL=(root) !/usr/bin/false
RULES

# The user works in a copy of its own, and writes the build cache, also one
# that GOCACHE names.
export HOME=/home/tester
cp -R . "$HOME/src"
chown -R tester "$HOME" ${GOCACHE:+"$GOCACHE"}
cd "$HOME/src"
run() {
	setpriv --reuid tester --regid tester --init-groups \
		env UP1X_TEST_SUDO_PASSWORD="$password" USER=tester LOGNAME=tester GOFLAGS=-buildvcs=false "$@"
}
for pty in '!use_pty' use_pty; do
	echo "== Defaults $pty"
	echo "Defaults $pty" >/etc/sudoers.d/pty
	(cd sdk && run go test -count=1 .)
	(cd plugins/exec && run go test -count=1 -run Sudo .)
	run go test -count=1 -run Sudo ./cmd/up1x
done
# The user no longer sees the processes of root.
echo "== hidepid=2"
mount -o remount,hidepid=2 /proc
(cd plugins/exec && run env UP1X_TEST_HIDEPID=1 go test -count=1 -run HiddenProcesses .)
