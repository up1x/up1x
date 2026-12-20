# Tool versions. CI runs these targets too, so a version bump here applies
# everywhere. Tools are built with the local Go toolchain, which keeps them
# able to read code that needs the newest Go release.
GOLANGCI_LINT_VERSION := v2.16.0
GOVULNCHECK_VERSION := v1.11.0

GOLANGCI_LINT := go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
GOVULNCHECK := go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

# Directory of every Go module in the repository.
MODULES := . sdk plugins/exec plugins/http plugins/events plugins/flow plugins/runtime

# each runs a command in every module directory and stops at the first
# failure.
each = for m in $(MODULES); do (cd $$m && $(1)) || exit 1; done

.PHONY: check tidy lint vet test test-sudo test-root test-ssh test-systemd vulncheck fmt

# check is the gate for every change: tidy modules, lint (including
# formatting), vet, race-enabled tests, and known vulnerabilities.
check: tidy lint vet test vulncheck

tidy:
	@$(call each,go mod tidy -diff)

lint:
	@$(call each,$(GOLANGCI_LINT) run ./...)

vet:
	@$(call each,go vet ./...)

test:
	@$(call each,go test -race ./...)

# test-sudo runs the tests that need the real sudo, in a container.
test-sudo:
	docker run --rm --init --volume "$(CURDIR)":/src:ro --workdir /src golang:1.27-bookworm sh test/sudo.sh

# test-root runs the tests that need up1x to run as root, in a container.
test-root:
	docker run --rm --init --volume "$(CURDIR)":/src:ro --workdir /src golang:1.27-bookworm sh test/root.sh

# test-ssh runs the tests that need the real ssh and sshd, in a container.
test-ssh:
	docker run --rm --init --volume "$(CURDIR)":/src:ro --workdir /src golang:1.27-bookworm sh test/ssh.sh

# test-systemd runs the tests that need a real systemd, in a container whose
# init it is.
test-systemd:
	@id=$$(docker run --detach --rm --privileged --cgroupns=host --volume "$(CURDIR)":/src:ro --workdir /src golang:1.27-bookworm \
		sh -c '(apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv dbus-user-session libpam-systemd sudo) >/dev/null && exec /lib/systemd/systemd') && \
	trap "docker kill $$id >/dev/null" EXIT && docker exec $$id sh test/systemd.sh

vulncheck:
	@$(call each,$(GOVULNCHECK) ./...)

# fmt rewrites files with the configured formatters.
fmt:
	@$(call each,$(GOLANGCI_LINT) fmt ./...)
