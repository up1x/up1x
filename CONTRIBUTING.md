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
branch, and runs `go vet` and the tests on macOS for `main` and pull requests.
`make fmt` rewrites files with the configured formatters.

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
