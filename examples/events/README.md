# events

A command that runs every minute. The Source `every-minute` of the Package
[`events`](../../plugins/events/README.md) emits an event, and the Trigger `note-the-time`
runs the Command `note` for it. The Policy lets that happen without asking, as nobody is
there to answer.

```sh
cd examples/events
up1x apply
```

At a terminal it asks whether to keep the kernel running, as a service of your user. With a
yes the command runs every minute from then on, also after you log in again. A minute later
the first Run is there:

```console
$ up1x get runs
RUN        TARGET         ACTION   PHASE       BY                      WHEN     TOOK
c6a13b64   host/local     probe    Succeeded   user:dev                1m ago   0.0s
fbd8e6c5   command/note   run      Succeeded   trigger/note-the-time   7s ago   0.0s
```

After a no it goes on until 10 minutes after your last command. `up1x kernel install-service`
installs the service later, and with `--uninstall` removes it. `up1x stop --all` stops the
schedule.

For small schedules of your own, use the workspace that belongs to no folder: `up1x -g init`
makes it, and `up1x -g apply` applies it. All of them then need one service.
