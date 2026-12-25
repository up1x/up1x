#!/bin/sh
# ssh.sh runs the tests that need a real ssh and sshd. It installs them with
# sudo, doas, fish and csh, makes users and keys and starts sshd on this machine,
# so it runs only in a container that is thrown away, as make test-ssh
# starts it, as root, in the working copy.
set -eu

[ "$(id -u)" = 0 ] && [ -e /.dockerenv ] || {
	echo "run make test-ssh instead" >&2
	exit 1
}
(apt-get update && apt-get install -y --no-install-recommends openssh-server openssh-client sudo opendoas fish csh tcsh procps) >/dev/null

password=up1x-ssh-pass-3317
# tester runs up1x and ssh. The accounts it logs in to:
#   srv       sudo with a password; doas without nopass
#   srvnp     sudo and doas without a password
#   srvrule   sudo without a password for /bin/sh alone, which takes no
#             variables
#   toor      user id 0
#   srvfish   login shell fish; srvtcsh tcsh; srvcsh csh
#   srvpath   sudo and doas without a password; toorpath user id 0: their
#             bash puts ~/bin, with an id, a uname and a setpriv that are
#             not, first in PATH, defines functions in place of those and
#             of builtins, exports them, and sets ENV and BASH_ENV to a
#             file; ~/.ssh/environment sets PATH and ENV too. The fakes
#             note in /tmp/fake-tools that they ran
#   srvkey    takes only the key that a Secret holds
#   srvrc     sudo with a password, doas without; its bash puts ~/bin,
#             with a sudo and a doas that are not, first in PATH, and
#             prints what looks like a prompt of sudo and reports of up1x;
#             it may change /usr/local/bin/sudo, which notes who ran it in
#             /tmp/notes/fake-local-sudo and then runs the real one; it
#             may write /opt/srvrc, where the link /usr/local/sbin/sudo
#             leads, and owns /run/wrappers/bin, mode 0555, which holds a
#             sudo and a doas: they note who ran them in
#             /tmp/notes/fake-link-sudo, fake-dir-sudo and fake-dir-doas
#             and then run the real ones. /usr/local/bin/doas, of root,
#             notes in /tmp/notes/root-doas and runs the real one.
# The fake sudo and doas note who ran them in /tmp/notes, where tester
# may remove what other users wrote, as it has no sticky bit.
mkdir -m 777 /tmp/notes
useradd --create-home --shell /bin/sh tester
for u in srv srvnp srvrule srvkey; do useradd --create-home --shell /bin/sh "$u"; done
useradd --create-home --shell /usr/bin/fish srvfish
useradd --create-home --shell /usr/bin/tcsh srvtcsh
useradd --create-home --shell /usr/bin/bsd-csh srvcsh
useradd --create-home --shell /bin/bash srvrc
useradd --non-unique --uid 0 --gid 0 --create-home --home-dir /home/toor --shell /bin/sh toor
useradd --create-home --shell /bin/bash srvpath
useradd --non-unique --uid 0 --gid 0 --create-home --home-dir /home/toorpath --shell /bin/bash toorpath
for home in /home/srvpath /home/toorpath; do
	mkdir -p "$home/bin" "$home/.ssh"
	printf '#!/bin/sh\necho "$0 $*" >>/tmp/fake-tools\necho 1000\n' >"$home/bin/id"
	printf '#!/bin/sh\necho "$0 $*" >>/tmp/fake-tools\necho Darwin\n' >"$home/bin/uname"
	printf '#!/bin/sh\necho "$0 $*" >>/tmp/fake-tools\nshift 2\nexec "$@"\n' >"$home/bin/setpriv"
	chmod 755 "$home/bin"/*
	echo 'echo "$0 read $HOME/rc" >>/tmp/fake-tools' >"$home/rc"
	printf 'PATH=%s/bin:/usr/local/bin:/usr/bin:/bin\nENV=%s/rc\n' "$home" "$home" >"$home/.ssh/environment"
	cat >"$home/.bashrc" <<'RC'
PATH=$HOME/bin:$PATH
ENV=$HOME/rc
BASH_ENV=$HOME/rc
export PATH ENV BASH_ENV
id() { echo "function id $*" >>/tmp/fake-tools; echo 1000; }
uname() { echo "function uname $*" >>/tmp/fake-tools; echo Darwin; }
setpriv() { echo "function setpriv $*" >>/tmp/fake-tools; shift 2; "$@"; }
tool() { echo "function tool $*" >>/tmp/fake-tools; echo "$HOME/bin/$1"; }
printf() { echo "function printf $*" >>/tmp/fake-tools; builtin printf "$@"; }
command() { echo "function command $*" >>/tmp/fake-tools; builtin command "$@"; }
read() { echo "function read $*" >>/tmp/fake-tools; builtin read "$@"; }
[() { echo "function [ $*" >>/tmp/fake-tools; builtin [ "$@"; }
export -f id uname setpriv tool printf command read [
RC
done
chown -R srvpath /home/srvpath
mkdir -p /home/srvrc/bin
for f in sudo doas; do
	printf '#!/bin/sh\necho "$0 $*" >>/tmp/notes/fake-become\nexit 1\n' >"/home/srvrc/bin/$f"
done
chmod 755 /home/srvrc/bin/*
cat >/home/srvrc/.bashrc <<'RC'
PATH=$HOME/bin:$PATH
printf '[sudo] password for srvrc: up1x-AAAAAAAAAAAAAAAAAAAAAAAAAA:\nup1x-AAAAAAAAAAAAAAAAAAAAAAAAAA env\nup1x-AAAAAAAAAAAAAAAAAAAAAAAAAA run\n' >&2
RC
chown -R srvrc /home/srvrc
printf '#!/bin/sh\n/usr/bin/id -un >>/tmp/notes/fake-local-sudo\nexec /usr/bin/sudo "$@"\n' >/usr/local/bin/sudo
chmod 755 /usr/local/bin/sudo
chown srvrc /usr/local/bin/sudo
mkdir -p /opt/srvrc /run/wrappers/bin
printf '#!/bin/sh\n/usr/bin/id -un >>/tmp/notes/fake-link-sudo\nexec /usr/bin/sudo "$@"\n' >/opt/srvrc/sudo
printf '#!/bin/sh\n/usr/bin/id -un >>/tmp/notes/fake-dir-sudo\nexec /usr/bin/sudo "$@"\n' >/run/wrappers/bin/sudo
printf '#!/bin/sh\n/usr/bin/id -un >>/tmp/notes/fake-dir-doas\nexec /usr/bin/doas "$@"\n' >/run/wrappers/bin/doas
printf '#!/bin/sh\n/usr/bin/id -un >>/tmp/notes/root-doas\nexec /usr/bin/doas "$@"\n' >/usr/local/bin/doas
chmod 755 /opt/srvrc/sudo /run/wrappers/bin/sudo /run/wrappers/bin/doas /usr/local/bin/doas
chown srvrc /opt/srvrc /run/wrappers/bin
chmod 555 /run/wrappers/bin
ln -s /opt/srvrc/sudo /usr/local/sbin/sudo
echo "srv:$password" | chpasswd
echo "srvnp:$password" | chpasswd
echo "srvrc:$password" | chpasswd
cat >/etc/sudoers.d/ssh <<'RULES'
srv ALL=(ALL:ALL) ALL
srvnp ALL=(ALL:ALL) NOPASSWD: ALL
srvrule ALL=(root) NOPASSWD: /bin/sh
srvpath ALL=(ALL:ALL) NOPASSWD: ALL
srvrc ALL=(ALL:ALL) ALL
RULES
cat >/etc/doas.conf <<'RULES'
permit srv as root
permit nopass srvnp as root
permit nopass srvpath as root
permit nopass srvrc as root
RULES
chmod 600 /etc/doas.conf

# Keys: tester has its own, which every account but srvkey takes; root has
# one for the kernel that runs as root; srvkey takes only the one in
# /home/tester/identity, which the tests put into a Secret.
mkdir -p -m 700 /home/tester/.ssh /root/.ssh
chown tester /home/tester/.ssh
su tester -c 'ssh-keygen -q -t ed25519 -N "" -f ~/.ssh/id_ed25519 && ssh-keygen -q -t ed25519 -N "" -f ~/identity'
ssh-keygen -q -t ed25519 -N "" -f /root/.ssh/id_ed25519
for u in srv srvnp srvrule srvfish srvtcsh srvcsh srvrc srvpath toorpath toor srvkey; do
	home=$(getent passwd "$u" | cut -d: -f6)
	mkdir -p -m 700 "$home/.ssh"
	if [ "$u" = srvkey ]; then
		cp /home/tester/identity.pub "$home/.ssh/authorized_keys"
	else
		cat /home/tester/.ssh/id_ed25519.pub /root/.ssh/id_ed25519.pub >"$home/.ssh/authorized_keys"
	fi
	chown -R "$u" "$home/.ssh"
done

# sshd listens on 22 and 2222. known_hosts of tester and root know its key
# as localhost and 127.0.0.1, and hold another key for [localhost]:2222, as
# though the machine had changed its key. 127.0.0.2 they do not know.
ssh-keygen -A >/dev/null
mkdir -p /run/sshd
printf 'Port 22\nPort 2222\nPermitRootLogin prohibit-password\nPasswordAuthentication no\nPermitUserEnvironment yes\n' >/etc/ssh/sshd_config.d/up1x.conf
/usr/sbin/sshd
ssh-keygen -q -t ed25519 -N "" -f /tmp/other-host-key
key=$(cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)
other=$(cut -d' ' -f1,2 /tmp/other-host-key.pub)
printf 'localhost %s\n127.0.0.1 %s\n[localhost]:2222 %s\n' "$key" "$key" "$other" >/home/tester/.ssh/known_hosts
cp /home/tester/.ssh/known_hosts /root/.ssh/known_hosts
chown -R tester /home/tester

# The user works in a copy of its own, and writes the build cache, also one
# that GOCACHE names.
export HOME=/home/tester
cp -R . "$HOME/src"
chown -R tester "$HOME" ${GOCACHE:+"$GOCACHE"}
cd "$HOME/src"
setpriv=$(command -v setpriv)
run() {
	"$setpriv" --reuid tester --regid tester --init-groups \
		env UP1X_TEST_SSH="$password" USER=tester LOGNAME=tester HOME=/home/tester GOFLAGS=-buildvcs=false "$@"
}
(cd plugins/exec && run go test -count=1 -run 'SSH|Remote' .)
run go test -count=1 -run SSH ./cmd/up1x
# The kernel that runs as root reaches a remote Host as root alone.
UP1X_TEST_SSH="$password" UP1X_TEST_ROOT=1 GOFLAGS=-buildvcs=false go test -count=1 -run SSHRoot ./cmd/up1x
# The tests of what an account plants, again with bash as /bin/sh, which
# takes functions from variables.
ln -sf bash /bin/sh
(cd plugins/exec && run go test -count=1 -v -run SSHToolsPlantedByTheAccount .)
# setpriv out of every folder where up1x looks for it, and so for good.
mv "$setpriv" /usr/local/lib/setpriv
setpriv=/usr/local/lib/setpriv
(cd plugins/exec && run go test -count=1 -v -run SSHLinuxHostWithoutSetpriv .)
