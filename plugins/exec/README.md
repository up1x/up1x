# exec

The Package `exec` runs programs: on your machine, as root, or on another machine over
`ssh`. A `Command` is a program with a name, and a `Host` a machine.

```yaml
commands:
  test:
    description: Run the tests, or those that -run names.
    argv: [go, test, ./...]
    env: { CGO_ENABLED: "0" }
    inputs: { properties: { args: { type: array, items: { type: string }, x-up1x-args: true } } }
  greet:
    inputs: { properties: { who: { type: string, default: world } } }
    script: |
      echo "hello $UP1X_INPUT_WHO"
```

```console
$ up1x run greet --with who=siti
hello siti
```

- `argv` is a program with its arguments, which no shell reads. A `script` goes to `sh`,
  or to the `interpreter` that you name.
- An input such as `who` reaches the program as the variable `UP1X_INPUT_WHO`.
  One of `type: string` gets the text as you type it, also `--with who=1.0`.
- With an input that has `x-up1x-args: true`, a Command takes arguments: `up1x run test -- -run TestX`
  runs that test alone. A `script` has them in `$1` and `$@`. A Policy that allows an agent to run
  such a Command allows it with any arguments, and `go test -exec` runs another program.
- On your machine, a Command runs in the folder of the workspace, or in `workdir` under it. On
  another one it runs in the home folder of the user there.
- With `runIn: caller` it runs in the folder where you type `up1x run`, so a command of `up1x -g`
  works on any folder: `format: { argv: [prettier, --write, .], runIn: caller }`. A Trigger has
  no such folder, so its Run fails.
- `timeout` is 5 minutes, unless you write another. A program that runs longer is stopped,
  and the Run fails with `Timeout`. On another machine it may go on, as may a daemon that it
  started, so up1x asks you what became of it.
- A program that ends with another exit code than 0 fails the Run.

`up1x explain command` and `up1x explain host` have every field.

## A value from a program

`host/local` is your machine, and `up1x run host/local -- df -h` runs a program on it without
a `Command`. With `output`, what the program writes becomes the output `value`, which the next
step of a [Workflow](../../docs/workflows.md) reads:

```yaml
workflows:
  tidy:
    steps:
      - name: used
        target: host/local
        action: exec
        with: { argv: [sh, -c, "df -P / | awk 'NR == 2 { print int($5) }'"], output: integer }
      - name: prune
        when: steps.used.outputs.value > 80
        target: host/local
        action: exec
        with: { argv: [docker, system, prune, --force] }
        timeout: 1h
```

- `output` is `string`, `integer`, `number`, `boolean`, `object` or `array`, or a JSON Schema.
  All but a string is read as JSON. What does not fit fails the Run with `InvalidOutput`.
- `env`, `stdin` and `workdir` give the program variables, its input, and a folder of the
  workspace to run in.
- `write` writes a file: `with: { path: out/report.json, content: { ok: true } }`.
- As for a Command, you are not asked about a program that you type yourself. up1x asks
  about one of an agent or a Trigger, and about `exec-root`.
- Programs on one Host run side by side.

## Secrets

`secrets` gives a program the value of a Secret as a variable. The log of the Run shows
`***` in place of one with at least six characters:

```yaml
commands:
  publish:
    argv: [./publish.sh]
    secrets: { TOKEN: { secret: gh, key: value } }
---
apiVersion: up1x.dev/v1alpha1
kind: Secret
metadata: { name: gh }
spec: {}
```

After `up1x apply`, `up1x secret set gh` asks for the value.

An input that you mark `x-up1x-sensitive: true` is a secret too, for one Run:

```yaml
commands:
  login:
    inputs: { properties: { password: { type: string, x-up1x-sensitive: true } } }
    argv: [./login.sh] # It reads UP1X_INPUT_PASSWORD.
```

`up1x run login --inputs login.yaml` reads it from a file. What you write after `--with` may stay in
the history of your shell.

In a kind of your own, a step of `exec` takes
[`secrets`](../../docs/kinds.md#4-skip-a-step-pass-on-a-password-and-clean-up) too.

## As root

With `privileged: true`, a Command runs through sudo. up1x asks for your approval and for
your password, which it keeps for a while.

```yaml
commands:
  flush-dns:
    argv: [/usr/bin/resolvectl, flush-caches]
    privileged: true
```

- `up1x doctor --sudoers` suggests rules of sudoers for Commands that should need no
  password.
- You approve the arguments, not what is in the files that they name. Whoever can change
  a script that runs as root decides what runs.

## On another machine

```yaml
hosts:
  server:
    ssh: { address: server.example.com, user: deploy }
commands:
  uptime:
    argv: [uptime]
    host: host/server
```

`up1x run uptime` runs it there, and `up1x run host/server -- uname -a` any other program.

- up1x uses your `ssh`, with your keys and configuration. Log in once yourself first, as
  up1x never accepts a new host key.
- `ssh.identity` takes a private key from a Secret in place of your own.
- `become` says how a program becomes root there: with `sudo`, whose password is in a Secret
  or is asked for, or with `doas`.
- The account on the server needs a POSIX shell, such as bash or zsh.

> [!NOTE]
> A program that ran in an account can change its `.bashrc`, which the next Run there
> reads, also one as root, and so get the password of sudo. Use an account for `become`
> that runs nothing else, or let root own its dotfiles.

What happens in each case, with every reason why a Run fails, is in
[`spec/official/exec.md`](../../spec/official/exec.md).
