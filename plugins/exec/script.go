package exec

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
// and by what it runs: the variables, the password of sudo and the input of
// the program, each sent only once it is asked for.
//
// The first word is a nonce, which only the standard input carries. Before
// the program runs, the script reports on standard error in lines
// "<nonce> <word>": "<nonce> env" says it reads the variables next, and
// "<nonce> run" that the program is about to start and reads its input; from
// then on what comes is its own.

// A nonce that begins with nonceOut has the script also write it, as a line of its own, on
// standard output before the program runs, which tells the output of the program from what
// came before it.

// nonceOut starts such a nonce.
const nonceOut = "up1x-out-"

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
// tool passes over a program that anyone but root could change: the
// account itself, as a Run with privilege user could have put it there,
// or another user. safe follows the path one name at a time from /, as
// the system does, and checks every folder on the way, every symbolic
// link, which ls reads, and what it leads to, and the file; a .. leads to
// the folder above the real path reached so far. ls -ldn, from a fixed
// folder and checked the same way, must say of each that root owns it,
// that the group and others may not write it, except a folder with the
// sticky bit, and that it has no access control list (+); what cannot be
// read so is refused. Who may write it now is not enough: an owner may
// change the mode back. The ls is run with no variables of the account
// that change what it prints. tool prints the path it checked, which keeps
// the name, as busybox reads it.
const scriptCheck = scriptClean + `n=$1; shift
own() { [ "$1" = 0 ]; }
tool() {
X=
for X in /bin/ls /usr/bin/ls ''; do [ -f "$X" ] && [ -x "$X" ] && break; done
[ -n "$X" ] && safe "$X" || X=
for d in ` + toolDirs + `; do
if safe "$d/$1"; then printf '%s' "$d/$1"; return 0; fi
done
return 1
}
lsn() { (unset CLICOLOR CLICOLOR_FORCE LS_COLORS; LC_ALL=C QUOTING_STYLE=literal TIME_STYLE=locale exec "$X" -ldn -- "$1") 2>/dev/null; }
ok() {
L=$(lsn "$1") || return 1
P=$1 K=$2
set -f; set -- $L; set +f
own "$3" "$P" || return 1
case $K:$1 in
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

// scriptVars reads the variables and exports them. Its first word is the nonce.
// They may name what a script set before, so that it keeps in its words. What
// scriptVars, scriptRun and scriptBecomeRun set themselves begins with up1x_, as it would otherwise
// change a variable of the Run.
const scriptVars = `printf '%s env\n' "$1" >&2
while IFS= read -r up1x_l && [ -n "$up1x_l" ]; do up1x_v=$(printf "${up1x_l#* }x"); export "${up1x_l%% *}=${up1x_v%x}"; done
`

// scriptRun runs the program. Its words are the nonce, the path of setpriv or
// nothing, and the program, which is looked for with the variables in place, as
// exec looks for it.
const scriptRun = `up1x_n=$1 up1x_s=$2; shift 2
command -v "$1" >/dev/null 2>&1 || { printf '%s notfound\n' "$up1x_n" >&2; exit 127; }
case $up1x_n in ` + nonceOut + `*) printf '%s\n' "$up1x_n";; esac
printf '%s run\n' "$up1x_n" >&2
if [ -n "$up1x_s" ]; then exec "$up1x_s" --no-new-privs -- "$@"; fi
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
` + scriptVars + scriptRun

// scriptBecome runs a program as another user through sudo or doas. Its
// words are the nonce, the prompt of sudo, the user, the method,
// scriptBecomeRun, the names of the variables joined by commas, and the program.
// The account exports the variables, so that the sudoers of the Host judge them
// as those of this machine do; doas is given none.
const scriptBecome = scriptCheck + `m=$1 b=$2 how=$3 r=$4 e=$5; shift 5
w=$(tool "$how") || { printf '%s nobecome\n' "$n" >&2; exit 1; }
if [ "$how" = doas ]; then exec "$w" -n -u "$b" -- /bin/sh -c "$r" up1x "$n" "$@"; fi
set -- "$n" "$w" -k -S -p "$m" -u "$b" ${e:+"--preserve-env=$e"} -- /bin/sh -c "$r" up1x "$n" "$@"
` + scriptVars + `shift
exec "$@"
`

// scriptBecomeRun is what sudo or doas runs: its words are the nonce and
// the program.
const scriptBecomeRun = scriptClean + `up1x_n=$1; shift
set -- "$up1x_n" "" "$@"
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
