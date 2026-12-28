# Tool versions. CI runs these targets too, so a version bump here applies
# everywhere. Tools are built with the local Go toolchain, which keeps them
# able to read code that needs the newest Go release.
GOLANGCI_LINT_VERSION := v2.16.0
GOVULNCHECK_VERSION := v1.11.0

GOLANGCI_LINT := github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

# The systems up1x runs on. A tool that reads the code sees the files of one
# of them only, so it runs for each, on any of them.
SYSTEMS := linux darwin

# Directory of every Go module in the repository.
MODULES := . sdk

# each runs a command in every module directory and stops at the first
# failure.
each = for m in $(MODULES); do (cd $$m && $(1)) || exit 1; done

# read runs a tool, which is built for this system, in every module directory
# for each of the SYSTEMS.
read = for os in $(SYSTEMS); do $(call each,go run -exec "env GOOS=$$os" $(1)); done

.PHONY: check tidy lint vet test test-cmd test-kernel test-modules test-linux test-sudo test-root test-ssh test-systemd test-dist dist notes vulncheck fmt mtimes

# check is the gate for every change: tidy modules, lint (including
# formatting), vet, race-enabled tests, and known vulnerabilities.
check: tidy lint vet test vulncheck

tidy:
	@$(call each,go mod tidy -diff)

lint:
	@$(call read,$(GOLANGCI_LINT) run ./...)

vet:
	@$(call each,go vet ./...)

# The tests of kernel/apply take longer than the 10 minutes that Go gives a package, on
# the runners of macOS in CI.
test:
	@$(call each,go test -race -timeout 20m ./...)

# test-cmd, test-kernel and test-modules are the parts of test, which CI runs
# side by side. test-kernel is every package of the main module that test-cmd
# leaves out.
test-cmd:
	go test -race ./cmd/...

test-kernel:
	@all=$$(go list ./...) && cmd=$$(go list ./cmd/...) && go test -race -timeout 20m $$(echo "$$all" | grep -vxF "$$cmd")

test-modules: MODULES := $(filter-out .,$(MODULES))
test-modules:
	@$(call each,go test -race ./...)

# mtimes sets the time of every file from its content, and of every folder to
# the same time, for CI. A checkout gives them the time it ran, by which Go
# takes the files that a test reads for changed, and runs the test again.
mtimes:
	@git ls-files -s | perl -ne 'if (/^10\d+ ([0-9a-f]{7})\S* 0\t(.*)/) { my $$t = 1e9 + hex $$1; utime $$t, $$t, $$2 or die "$$2: $$!\n" }'
	@find . -path './.git/*' -prune -o -type d -exec touch -t 200001010000 {} +

# test-linux runs TEST, which is every test by default, on Linux in a container
# with as many cores as a runner of CI, so that what fails only there is found
# before a push: make test-linux TEST="go test -race ./kernel/run". The volume
# up1x-linux-go-cache keeps the caches of Go.
TEST := make test
export TEST
test-linux:
	docker run --rm --init --cpus=4 --env TEST --volume "$(CURDIR)":/src:ro --volume up1x-linux-go-cache:/cache --workdir /src golang:1.27-bookworm sh hack/test/linux.sh

# test-sudo runs the tests that need the real sudo, in a container that may
# hide the processes of root.
test-sudo:
	docker run --rm --init --cap-add SYS_ADMIN --security-opt apparmor=unconfined --volume "$(CURDIR)":/src:ro --workdir /src golang:1.27-bookworm sh hack/test/sudo.sh

# test-root runs the tests that need up1x to run as root, in a container.
test-root:
	docker run --rm --init --volume "$(CURDIR)":/src:ro --workdir /src golang:1.27-bookworm sh hack/test/root.sh

# test-ssh runs the tests that need the real ssh and sshd, in a container.
test-ssh:
	docker run --rm --init --volume "$(CURDIR)":/src:ro --workdir /src golang:1.27-bookworm sh hack/test/ssh.sh

# test-systemd runs the tests that need a real systemd, in a container whose
# init it is.
test-systemd:
	@id=$$(docker run --detach --rm --privileged --cgroupns=host --volume "$(CURDIR)":/src:ro --workdir /src golang:1.27-bookworm \
		sh -c '(apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv dbus-user-session libpam-systemd sudo) >/dev/null && exec /lib/systemd/systemd') && \
	trap "docker kill $$id >/dev/null" EXIT && docker exec $$id sh hack/test/systemd.sh

# dist builds what a release has, with the licenses of the code in it, into
# dist/, on any of the systems: make dist VERSION=0.1.0. The tag v<version> makes
# CI do it and publish the files.
dist:
	@sh hack/release/dist.sh

# notes prints the notes of a release, from the changelog: make -s notes VERSION=0.1.0,
# or VERSION=sdk/v0.1.0 for those of the SDK, from its own.
notes:
	@go run ./hack/release notes "$$VERSION"

# test-dist builds a release twice, with its notes and those of the SDK, runs up1x from
# its files, and publishes nothing.
test-dist:
	@sh hack/test/dist.sh

vulncheck:
	@$(call read,$(GOVULNCHECK) ./...)

# fmt rewrites files with the configured formatters.
fmt:
	@$(call each,go run $(GOLANGCI_LINT) fmt ./...)
