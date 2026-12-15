package main

import (
	"strings"

	"github.com/up1x/up1x/sdk"
)

// The commands that run on a remote Host. ssh carries one string, which
// sshd gives to the login shell of the account, so that string is
// remoteCommand alone: fixed, and with no character that a shell such as
// fish or csh reads otherwise than sh does. The /bin/sh it starts reads
// the rest from its standard input: first a script, which is fixed code of
// the plugin and the words of the Run, each quoted, all in one compound
// command, so that sh reads it whole before it runs any of it and reads
// nothing after it. What follows on standard input is read by the script
// and by what it runs: the password of sudo, the variables and the input of
// the program.
//
// The first word is a nonce, which only the standard input carries. Before
// the program runs, the script reports on standard error in lines
// "<nonce> <word>": "<nonce> env" says it reads the variables next, and
// "<nonce> run" that the program is about to start; from then on what comes
// is its own.

// remoteCommand is the command that ssh gives the login shell.
const remoteCommand = "exec /bin/sh"

// The words of the lines a remote script reports.
const (
	reportEnv       = "env"
	reportRun       = "run"
	reportShell     = "shell"
	reportRoot      = "root"
	reportNoID      = "noid"
	reportNoTool    = "notool "
	reportNoSetpriv = "nosetpriv"
	reportNotFound  = "notfound"
	reportNoBecome  = "nobecome"
)

// toolDirs are the folders in which the script looks for the programs it
// runs itself, such as id, setpriv and sudo: never the PATH of the account,
// which the account, and so a Run with privilege user, can change.
const toolDirs = sdk.SystemDirs

// scriptClean drops the functions that a bash, as /bin/sh, takes from the
// variables of the account in place of the builtins the script uses; the
// special builtins, such as unset and exec, come before functions there.
const scriptClean = "unset -f printf command read [\n"

// scriptCheck sets n to the nonce, defines tool, which prints the path of
// a program in toolDirs, and refuses a login shell that is not a POSIX
// shell, as sshd names it in SHELL.
//
// tool passes over a program that could be changed by the account, as a
// Run with privilege user could have put it there, or, when the account
// is root, by anyone but root. safe follows the path one name at a time
// from /, as the system does, and checks every folder on the way, every
// symbolic link, which ls reads, and what it leads to, and the file; a ..
// leads to the folder above the real path reached so far. The account
// must not be able to write any folder or the file, as test says, which
// also counts access control lists; a link lies in such a folder. An
// account that may write / is root, which test says may write anything:
// then ls -ldn, from a fixed folder and checked the same way, must say
// that root owns each, and that the group and others may not write it,
// except a folder with the sticky bit, with no access control list (+);
// what cannot be read so is refused. The ls is run with no variables of
// the account that change what it prints. tool prints the path it checked,
// which keeps the name, as busybox reads it.
const scriptCheck = scriptClean + `n=$1; shift
nw() { [ ! -w "$1" ]; }
tool() {
R= X=
[ -w / ] && R=1
for X in /bin/ls /usr/bin/ls ''; do [ -f "$X" ] && [ -x "$X" ] && break; done
[ -n "$X" ] && safe "$X" || X=
for d in ` + toolDirs + `; do
if safe "$d/$1"; then printf '%s' "$d/$1"; return 0; fi
done
return 1
}
lsn() { (unset CLICOLOR CLICOLOR_FORCE LS_COLORS; LC_ALL=C QUOTING_STYLE=literal TIME_STYLE=locale exec "$X" -ldn -- "$1") 2>/dev/null; }
ok() {
if [ -z "$R" ]; then [ "$2" = l ] || nw "$1"; return; fi
L=$(lsn "$1") || return 1
set -f; set -- "$2" $L; set +f
[ "$4" = 0 ] || return 1
case $1:$2 in
l:l*|d:d????????[tT]|d:d????????[tT][.@]|d:d????-??-?|d:d????-??-?[.@]|f:-????-??-?|f:-????-??-?[.@]) ;;
*) return 1;;
esac
}
to() {
L=$(lsn "$1") || return 1
t=${L#*" $1 -> "}
case $t in "$L"|''|*'
'*) return 1;; esac
printf '%s' "$t"
}
safe() {
o=/ r=${1#/} h=0
ok / d || return 1
while [ -n "$r" ]; do
c=${r%%/*}
case $r in */*) r=${r#*/};; *) r=;; esac
case $c in ''|.) continue;; ..) o=${o%/*}; o=${o:-/}; continue;; esac
p=${o%/}/$c
if [ -h "$p" ]; then
h=$((h+1)); [ "$h" -le 40 ] && ok "$p" l && t=$(to "$p") || return 1
case $t in /*) o=/ r=${t#/}${r:+/$r};; *) r=$t${r:+/$r};; esac
elif [ -d "$p" ]; then ok "$p" d || return 1; o=$p
elif [ -z "$r" ] && [ -f "$p" ] && [ -x "$p" ]; then ok "$p" f; return
else return 1
fi
done
return 1
}
case ${SHELL##*/} in
sh|ash|bash|dash|ksh|ksh93|lksh|mksh|oksh|pdksh|posh|yash|zsh) ;;
*) printf '%s shell\n' "$n" >&2; exit 1;;
esac
`

// scriptRun reads the variables, exports them and runs the program. Its
// words are the nonce, the path of setpriv or nothing, and the program.
// They are read again after the variables, which may name n or s; the
// program is looked for with the variables in place, as exec looks for it.
const scriptRun = `printf '%s env\n' "$1" >&2
while IFS= read -r l && [ -n "$l" ]; do v=$(printf "${l#* }x"); export "${l%% *}=${v%x}"; done
n=$1 s=$2; shift 2
command -v "$1" >/dev/null 2>&1 || { printf '%s notfound\n' "$n" >&2; exit 127; }
printf '%s run\n' "$n" >&2
if [ -n "$s" ]; then exec "$s" --no-new-privs -- "$@"; fi
exec "$@"
`

// scriptTools sets i to the path of id and k to that of uname, or reports
// the one that is in no folder of toolDirs.
const scriptTools = `i=$(tool id) || { printf '%s notool id\n' "$n" >&2; exit 1; }
k=$(tool uname) || { printf '%s notool uname\n' "$n" >&2; exit 1; }
`

// scriptUser runs a program with privilege user: never as root, and on
// Linux with no_new_privs, so that it cannot use sudo. Its words are the
// nonce and the program.
const scriptUser = scriptCheck + scriptTools + `u=$("$i" -u) || u=
case $u in 0) printf '%s root\n' "$n" >&2; exit 1;; ''|*[!0-9]*) printf '%s noid\n' "$n" >&2; exit 1;; esac
s=
if [ "$("$k" -s)" = Linux ]; then
s=$(tool setpriv) || { printf '%s nosetpriv\n' "$n" >&2; exit 1; }
fi
set -- "$n" "$s" "$@"
` + scriptRun

// scriptBecome runs a program as another user through sudo or doas. Its
// words are the nonce, the prompt of sudo, the user, the method,
// scriptBecomeRun and the program.
const scriptBecome = scriptCheck + `m=$1 b=$2 how=$3 r=$4; shift 4
w=$(tool "$how") || { printf '%s nobecome\n' "$n" >&2; exit 1; }
if [ "$how" = doas ]; then exec "$w" -n -u "$b" -- /bin/sh -c "$r" up1x "$n" "$@"; fi
LANGUAGE=en
export LANGUAGE
exec "$w" -k -S -p "$m" -u "$b" -- /bin/sh -c "$r" up1x "$n" "$@"
`

// scriptBecomeRun is what sudo or doas runs: its words are the nonce and
// the program.
const scriptBecomeRun = scriptClean + `n=$1; shift
set -- "$n" "" "$@"
` + scriptRun

// scriptProbe prints the system, the machine, the host name and the user,
// one a line.
const scriptProbe = scriptCheck + scriptTools + `printf '%s run\n' "$n" >&2
"$k" -s && "$k" -m && "$k" -n && "$i" -un
`

// remoteScript returns what /bin/sh on the remote Host reads first: script
// with args as its words, as one compound command.
func remoteScript(script string, args ...string) string {
	var b strings.Builder
	b.WriteString("{\nset -- ")
	b.WriteString(words(args))
	b.WriteString("\n")
	b.WriteString(script)
	b.WriteString("}\n")
	return b.String()
}
