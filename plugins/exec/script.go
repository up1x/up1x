package main

// The commands that run on a remote Host. ssh carries one string, which
// sshd gives to the login shell of the account, so each command is
// "exec /bin/sh -c <script> up1x <words>": the script is fixed code of the
// plugin, and only the words that follow it, each quoted, come from the
// Run. Values never pass that way: variables, a password and the input of
// the program come on standard input.
//
// The first word is shellCheck, which a POSIX shell gives the script as it
// is, four characters long; a shell that reads backslashes in single quotes,
// such as fish, makes it shorter. The second is a nonce. Before the program
// runs, the script reports on standard error in lines "<nonce> <word>";
// "<nonce> run" says the program is about to start, and from then on what
// comes is its own.

// shellCheck is the word that tells a POSIX login shell.
const shellCheck = `a\\b`

// The words of the lines a remote script reports.
const (
	reportRun       = "run"
	reportShell     = "shell"
	reportRoot      = "root"
	reportNoID      = "noid"
	reportNoSetpriv = "nosetpriv"
	reportNotFound  = "notfound"
	reportNoBecome  = "nobecome"
)

// scriptCheck refuses a login shell that changed shellCheck.
const scriptCheck = `[ ${#1} = 4 ] || { printf '%s shell\n' "$2" >&2; exit 1; }
`

// scriptRun runs the program "$@" once its variables have come, as root
// when sudo or doas started it, and with no_new_privs when p is set. $n
// is the nonce.
const scriptRun = `command -v "$1" >/dev/null 2>&1 || { printf '%s notfound\n' "$n" >&2; exit 127; }
printf '%s run\n' "$n" >&2
while IFS= read -r l && [ -n "$l" ]; do v=$(printf "${l#* }x"); export "${l%% *}=${v%x}"; done
if [ -n "$p" ]; then exec setpriv --no-new-privs -- "$@"; fi
exec "$@"
`

// scriptUser runs a program with privilege user: never as root, and on
// Linux with no_new_privs, so that it cannot use sudo. Its words are
// shellCheck, the nonce and the program.
const scriptUser = scriptCheck + `n=$2; shift 2
u=$(id -u) || u=
case $u in 0) printf '%s root\n' "$n" >&2; exit 1;; ''|*[!0-9]*) printf '%s noid\n' "$n" >&2; exit 1;; esac
s=$(uname -s) || s=
p=
if [ "$s" = Linux ]; then
command -v setpriv >/dev/null 2>&1 || { printf '%s nosetpriv\n' "$n" >&2; exit 1; }
p=1
fi
` + scriptRun

// scriptBecome runs a program as another user through sudo or doas. Its
// words are shellCheck, the nonce, the prompt of sudo, the user, the
// method, scriptBecomeRun and the program.
const scriptBecome = scriptCheck + `n=$2 m=$3 b=$4 how=$5 r=$6; shift 6
command -v "$how" >/dev/null 2>&1 || { printf '%s nobecome\n' "$n" >&2; exit 1; }
if [ "$how" = doas ]; then exec doas -n -u "$b" -- /bin/sh -c "$r" up1x "$n" "$@"; fi
LANGUAGE=en
export LANGUAGE
exec sudo -k -S -p "$m" -u "$b" -- /bin/sh -c "$r" up1x "$n" "$@"
`

// scriptBecomeRun is what sudo or doas runs: its words are the nonce and
// the program.
const scriptBecomeRun = `n=$1; shift
p=
` + scriptRun

// scriptProbe prints the system, the machine, the host name and the user,
// one a line.
const scriptProbe = scriptCheck + `printf '%s run\n' "$2" >&2
uname -s && uname -m && uname -n && id -un
`

// command returns the string that runs script on the remote Host with
// args as its words.
func command(script string, args ...string) string {
	return "exec /bin/sh -c " + quote(script) + " up1x " + words(args)
}
