# hurdbox — sbx-style sandboxes for coding agents on GNU/Hurd. See PLAN.md.
#
# Cells are managed by the Go binary. scripts/vm.sh remains only as a developer
# wrapper for throwaway debugging VMs; staged hurdkit images are never modified.
HURDKIT ?= $(abspath ../hurdkit)
SCRATCH ?= /tmp/opencode/hurdbox
VM      := scripts/vm.sh

.DEFAULT_GOAL := help
.DELETE_ON_ERROR:
.PHONY: help build test test-core test-core-cli test-proxy test-go-subhurd test-go-podman test-go-agent test-go-cell-agent test-go-podman-cell-agent test-go-tui test-go-tui-create test-go-egress test-go-podman-egress test-go-crash test-go-podman-crash test-go-wedge test-go-podman-wedge test-go-capacity test-go-agent-pi test-go-agent-crush test-go-podman-agent test-go-podman-agent-pi test-go-podman-agent-crush test-go-matrix vm-up vm-down vm-status vm-list vm-run vm-ssh

help: ## show this help
	@sed -n 's/^\([a-zA-Z0-9_-]*\):[^#]*##[[:space:]]*/\1: /p' $(MAKEFILE_LIST) | column -t -s:

build: ## build the Go CLI/daemon/TUI as bin/hurdbox
	@tmp=bin/.hurdbox.tmp.$$$$; \
	go build -trimpath -ldflags "-X main.version=$$(git describe --always --dirty 2>/dev/null || echo dev)" -o "$$tmp" ./cmd/hurdbox && \
	mv -f "$$tmp" bin/hurdbox

test: test-core ## run all fast unit tests

test-core: ## run Go host-core unit and in-process daemon tests
	go test ./...

test-core-cli: build ## smoke-test the real Go binary, detached auto-start and restart
	bash tests/test-go-core-cli.sh

test-proxy: ## run the Go credential proxy tests
	go test ./internal/proxy

test-go-subhurd: build ## verify Go subhurd up/run/enter/restart/down on a real VM
	bash tests/test-go-subhurd.sh

test-go-podman: build ## verify Go Podman same-path workspace, tmpfs, TTY and cleanup
	bash tests/test-go-podman.sh

test-go-agent: build ## verify Go agent manifests, proxying, exit status and reattach (subhurd)
	bash tests/test-go-agent.sh

test-go-podman-agent: build ## verify Go agent manifests, proxying and reattach on Podman
	HURDBOX_CELL=podman bash tests/test-go-agent.sh

test-go-cell-agent: build ## run/relaunch an agent in an existing staged subhurd cell
	bash tests/test-go-cell-agent.sh

test-go-podman-cell-agent: build ## run/relaunch an agent in an existing staged Podman cell
	HURDBOX_CELL=podman bash tests/test-go-cell-agent.sh

test-go-tui: build ## smoke-test the real Bubble Tea interface
	bash tests/test-go-tui.sh

test-go-tui-create: build ## verify real TUI create/down from a linked worktree
	bash tests/test-go-tui-create.sh

test-go-egress: build ## verify subhurd restricted egress, proxy policy and workspace rejection
	bash tests/test-go-egress.sh

test-go-podman-egress: build ## verify Podman restricted egress, proxy policy and workspace rejection
	HURDBOX_CELL=podman bash tests/test-go-egress.sh

test-go-crash: build ## verify cleanup after a killed subhurd VM
	bash tests/test-go-crash.sh

test-go-podman-crash: build ## verify cleanup after a killed Podman VM
	HURDBOX_CELL=podman bash tests/test-go-crash.sh

test-go-wedge: build ## verify keepalive and cleanup after a frozen subhurd VM
	bash tests/test-go-wedge.sh

test-go-podman-wedge: build ## verify keepalive and cleanup after a frozen Podman VM
	HURDBOX_CELL=podman bash tests/test-go-wedge.sh

test-go-capacity: build ## verify Podman preflight, failed-start reset, aux disk and down reset
	bash tests/test-go-podman-capacity.sh

test-go-agent-pi: build ## exercise real Pi in a subhurd against the deterministic fake provider
	bash tests/test-go-agent-request.sh pi

test-go-agent-crush: build ## exercise real Crush in a subhurd against the deterministic fake provider
	bash tests/test-go-agent-request.sh crush

test-go-podman-agent-pi: build ## exercise real Pi in a Podman cell against the fake provider
	HURDBOX_CELL=podman bash tests/test-go-agent-request.sh pi

test-go-podman-agent-crush: build ## exercise real Crush in a Podman cell against the fake provider
	HURDBOX_CELL=podman bash tests/test-go-agent-request.sh crush

test-go-matrix: test-core test-core-cli test-go-egress test-go-podman-egress test-go-subhurd test-go-podman test-go-agent test-go-podman-agent test-go-cell-agent test-go-podman-cell-agent test-go-tui test-go-tui-create test-go-crash test-go-podman-crash test-go-wedge test-go-podman-wedge test-go-capacity test-go-agent-pi test-go-agent-crush test-go-podman-agent-pi test-go-podman-agent-crush ## run the full Go host-core gate matrix on both backends
	@true

vm-up: ## developer only: boot a throwaway debug VM (VM_NAME selects the instance)
	$(VM) up

vm-down: ## developer only: shut VM_NAME's VM down and delete its overlay
	$(VM) down

vm-status: ## developer only: report whether VM_NAME's VM is up
	$(VM) status

vm-list: ## developer only: list every VM instance under SCRATCH
	$(VM) list

vm-run: ## developer only: run a command in the debug VM, e.g. make vm-run CMD='ls /'
	$(VM) run $(CMD)

vm-ssh: ## developer only: interactive shell in the debug VM
	$(VM) ssh
