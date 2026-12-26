# Changelog

What changes in the Package `runtime`.

## 0.1.0-alpha.1

The first version.

### Added

- `Service` keeps a program running in Docker, under launchd or systemd, or as a process while you develop.
- `svc` is short for `service`, as in `up1x stop svc/web`.
- `secrets` gives the program of a Service, in Docker or as a process, values that Secrets hold.
- `Network` and `Volume` make those of Docker, before the Services that use them.
- A Service that is gone, or stopped against its restart policy, runs again, and its condition `Ready` says how it is.
- Removing a Service keeps its volumes; removing a Volume asks first.
- `suspend: true` stops a Service and keeps all that it has, until it is taken away again.
- A Service that an agent wrote or changed runs its program outside a container, or in one that can write to your workspace, only once you approved it. The program gets `UP1X_AGENT=1`, so that up1x takes no approval from it.

up1x watches Services, and those with the backend `process` run, only while the kernel of the workspace does, and it stops after 10 minutes with no client and no Run. `up1x kernel install-service` keeps it running.
