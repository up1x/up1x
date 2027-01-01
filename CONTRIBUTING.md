# Contributing to up1x

## License of contributions

up1x is licensed under the [Apache License 2.0](LICENSE). Under section 5 of
the license, a contribution you intentionally submit for inclusion is
licensed under the same terms, without any additional terms or conditions,
unless you explicitly state otherwise.

## Checks

Run `make check` before you send a change. It verifies that modules are
tidy, then runs golangci-lint (which also checks formatting), `go vet`, the
tests with the race detector, and govulncheck. golangci-lint and govulncheck
read the code for both Linux and macOS. CI does the same on Linux for every
branch, and runs `go vet` and the tests on macOS for `main`, `next` and pull
requests. It also builds the files of a release.
`make fmt` rewrites files with the configured formatters.

Some tests run in a container, which needs Docker: `make test-sudo` with the real sudo,
`make test-root` where up1x runs as root, `make test-ssh` with the real ssh and sshd, and
`make test-systemd`. In the others, what needs Docker or the service manager of your user
is skipped where there is none. The tests of launchd make a LaunchAgent of their own, and
remove it.

## Plugins

The Packages in `plugins/` are part of the program: `go build ./cmd/up1x` makes an up1x
that has those of the working copy, in every workspace. The kernel starts the plugin of each
as a process of its own, `up1x __plugin <name>`; `flow` has none. A plugin imports `sdk` and nothing of
`kernel/`, and `kernel/` knows none of them by name.

## Releases

The tag `v<version>` releases up1x with its plugins, which have its version. The
tag must be on a commit of `main`. CI then builds the archives with `make dist` and publishes them with
notes from the changelog, which `make -s notes` prints. A published version is
never replaced: fix it with the next one. That holds too when the workflow fails
after the tag was pushed: release the next version, and never move the tag or use
it again. Until that version is out, a new install that chooses the tag fails.

The tag `sdk/v<version>` releases the SDK, when `sdk/` changed. Its release has no files, only the
notes that `make -s notes VERSION=sdk/v<version>` prints.

A change that users notice goes into `CHANGELOG.md` in the same commit: under `## Unreleased`, in one of the
sections Upgrade notes, Added, Changed, Fixed and Security, as one line that
says what it means for them, and starts with the name of the plugin if it is
about one alone. Write one sentence of at most about 25 words, and a second one only
for what they have to do or watch out for. How it was before, how it works inside and
rare cases belong in the commit message, `docs/` or `spec/`. Put changes that belong
together in one line, and leave out the fix of what no release had. One sentence under the
title of the version sums it up. What the authors of plugins notice in the SDK goes into `sdk/CHANGELOG.md` in the same way.
The release replaces `Unreleased` with the version.
Refactoring, tests and CI do not go in.

## Commits and pull requests

- Write commit messages as
  [Conventional Commits](https://www.conventionalcommits.org/):
  `<type>(<scope>): <summary>`, for example
  `feat(kernel/store): add append-only audit table`. Types are `feat`,
  `fix`, `refactor`, `test`, `docs`, `build`, `ci`, and `chore`. The summary
  is lowercase and imperative, without a final period.
- Explain in the commit body why the change is needed.
- Keep behavior changes and refactoring in separate commits.
- The name and email in your commits become public.
- Describe in the pull request what changed, why, which tests you added,
  and the result of `make check`.
