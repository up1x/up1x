package main

import "strings"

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
	reportNoSetpriv = "nosetpriv"
	reportNotFound  = "notfound"
	reportNoBecome  = "nobecome"
)

// becomeDirs are the folders in which sudo and doas are looked for, never
// the PATH of the account, which the account can change.
const becomeDirs = "/usr/local/sbin /usr/local/bin /usr/sbin /usr/bin /sbin /bin"

// scriptCheck sets n to the nonce, and refuses a login shell that is not
// a POSIX shell, as sshd names it in SHELL.
const scriptCheck = `n=$1; shift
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

// scriptUser runs a program with privilege user: never as root, and on
// Linux with no_new_privs, so that it cannot use sudo. Its words are the
// nonce and the program.
const scriptUser = scriptCheck + `u=$(id -u) || u=
case $u in 0) printf '%s root\n' "$n" >&2; exit 1;; ''|*[!0-9]*) printf '%s noid\n' "$n" >&2; exit 1;; esac
s=
if [ "$(uname -s)" = Linux ]; then
s=$(command -v setpriv) || { printf '%s nosetpriv\n' "$n" >&2; exit 1; }
fi
set -- "$n" "$s" "$@"
` + scriptRun

// scriptBecome runs a program as another user through sudo or doas. Its
// words are the nonce, the prompt of sudo, the user, the method,
// scriptBecomeRun and the program.
const scriptBecome = scriptCheck + `m=$1 b=$2 how=$3 r=$4; shift 4
w=
for d in ` + becomeDirs + `; do
if [ -f "$d/$how" ] && [ -x "$d/$how" ]; then w=$d/$how; break; fi
done
[ -n "$w" ] || { printf '%s nobecome\n' "$n" >&2; exit 1; }
if [ "$how" = doas ]; then exec "$w" -n -u "$b" -- /bin/sh -c "$r" up1x "$n" "$@"; fi
LANGUAGE=en
export LANGUAGE
exec "$w" -k -S -p "$m" -u "$b" -- /bin/sh -c "$r" up1x "$n" "$@"
`

// scriptBecomeRun is what sudo or doas runs: its words are the nonce and
// the program.
const scriptBecomeRun = `n=$1; shift
set -- "$n" "" "$@"
` + scriptRun

// scriptProbe prints the system, the machine, the host name and the user,
// one a line.
const scriptProbe = scriptCheck + `printf '%s run\n' "$n" >&2
uname -s && uname -m && uname -n && id -un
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
