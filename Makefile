# hurdbox — sbx-style sandboxes for coding agents on GNU/Hurd subhurds. See PLAN.md.
#
# The VM is only ever booted through scripts/vm.sh (a throwaway overlay; the staged
# hurdkit images are never written to).
HURDKIT ?= $(abspath ../hurdkit)
SCRATCH ?= /tmp/opencode/hurdbox
VM      := scripts/vm.sh

.DEFAULT_GOAL := help
.DELETE_ON_ERROR:
.PHONY: help build test-core test-core-cli test-go-subhurd test-go-podman test-go-agent test-go-tui test-go-matrix test-go-egress test-go-crash test-go-wedge test-go-capacity test-go-agent-pi test-go-agent-crush vm-up vm-down vm-status vm-list vm-run vm-ssh vm-deploy-subhurd agent-image test-proxy test-sandbox-egress test-sandbox-podman-cli test-sandbox-crash test-sandbox-wedge test-agent test-agents test-podman-egress test-podman-cli test-podman-agent test-podman-agents test-podman-crash test-podman-wedge test-podman-capacity test-podman

help: ## show this help
	@sed -n 's/^\([a-zA-Z0-9_-]*\):[^#]*##[[:space:]]*/\1: /p' $(MAKEFILE_LIST) | column -t -s:

build: ## build the Go CLI/daemon as bin/hurdbox-go (legacy CLI remains bin/hurdbox)
	go build -trimpath -o bin/hurdbox-go ./cmd/hurdbox

test-core: ## run Go host-core unit and in-process daemon tests
	go test ./...

test-core-cli: build ## smoke-test the real Go binary, detached auto-start and restart
	bash tests/test-go-core-cli.sh

test-go-subhurd: build ## verify Go subhurd up/run/enter/restart/down on a real VM
	bash tests/test-go-subhurd.sh

test-go-podman: build ## verify Go Podman same-path workspace, tmpfs, TTY and cleanup
	bash tests/test-go-podman.sh

test-go-agent: build ## verify Go agent manifests, proxying, exit status and reattach
	bash tests/test-go-agent.sh

test-go-tui: build ## smoke-test the real Bubble Tea interface
	bash tests/test-go-tui.sh

test-go-egress: build ## verify restricted egress, proxy policy and outside-workspace rejection
	bash tests/test-go-egress.sh

test-go-crash: build ## verify cleanup after a killed subhurd VM
	bash tests/test-go-crash.sh

test-go-wedge: build ## verify keepalive and cleanup after a frozen subhurd VM
	bash tests/test-go-wedge.sh

test-go-capacity: build ## verify Podman preflight, failed-start reset, aux disk and down reset
	bash tests/test-go-podman-capacity.sh

test-go-agent-pi: build ## exercise real Pi against the deterministic fake provider
	bash tests/test-go-agent-request.sh pi

test-go-agent-crush: build ## exercise real Crush against the deterministic fake provider
	bash tests/test-go-agent-request.sh crush

test-go-matrix: test-core test-core-cli test-go-egress test-go-subhurd test-go-podman test-go-agent test-go-tui test-go-crash test-go-wedge test-go-capacity test-go-agent-pi test-go-agent-crush ## run the current Go host-core gate matrix
	@true

vm-up: ## boot a throwaway VM (VM_NAME selects the instance; default hurdkit packages image, MODE=rumpdisk)
	$(VM) up

vm-down: ## shut VM_NAME's VM down and delete its overlay (serial log is kept)
	$(VM) down

vm-status: ## report whether VM_NAME's VM is up
	$(VM) status

vm-list: ## list every VM instance under SCRATCH and whether it is up
	$(VM) list

vm-run: ## run a command in the VM, e.g. make vm-run CMD='ls /'
	$(VM) run $(CMD)

vm-ssh: ## interactive shell in the VM
	$(VM) ssh

vm-deploy-subhurd: ## build boot and deploy the subhurd stack on a fresh virtio VM
	bash scripts/deploy-subhurd.sh

agent-image: ## build and save the Linux agent image for Podman cells (needs docker)
	bash scripts/build-agent-image.sh

test-proxy: ## run the credproxy test suite -> results/credproxy-<date>.tap
	@mkdir -p results
	@tests/test-credproxy.sh 2>&1 | tee "results/credproxy-$$(date +%F).tap"
	@scripts/summarize-tap.sh "results/credproxy-$$(date +%F).tap"

test-sandbox-egress: ## verify a fresh CLI sandbox's restricted egress and proxy
	bash tests/test-sandbox-egress.sh

test-sandbox-podman-cli: ## verify the Podman cell CLI lifecycle (status/list/run/enter/down)
	bash tests/test-sandbox-podman-cli.sh

test-agent: ## verify agent launch wiring, same-path workspace, proxy and teardown
	bash tests/test-agent-launch.sh
test-agents: ## exercise pi and crush end-to-end with a fake provider and isolation checks
	bash tests/test-agent-request.sh
test-sandbox-crash: ## verify sandbox down cleans up after a dead sandbox VM
	bash tests/test-sandbox-crash.sh

test-sandbox-wedge: ## verify keepalive timeout and cleanup after a frozen sandbox VM
	bash tests/test-sandbox-wedge.sh

test-podman-egress: ## verify a Podman cell's restricted egress, proxy and cleanup
	HURDBOX_CELL=podman bash tests/test-sandbox-egress.sh

test-podman-cli: ## verify the Podman cell CLI lifecycle (status/list/run/enter/down)
	bash tests/test-sandbox-podman-cli.sh

test-podman-agent: ## verify agent launch wiring on the Podman backend
	HURDBOX_CELL=podman bash tests/test-agent-launch.sh

test-podman-agents: ## exercise Pi and Crush in Podman cells with a fake provider
	HURDBOX_CELL=podman bash tests/test-agent-request.sh

test-podman-crash: ## verify Podman cell cleanup after a dead sandbox VM
	HURDBOX_CELL=podman bash tests/test-sandbox-crash.sh

test-podman-wedge: ## verify Podman keepalive timeout and cleanup after a frozen VM
	HURDBOX_CELL=podman bash tests/test-sandbox-wedge.sh

test-podman-capacity: ## verify Podman space preflight, orphan cleanup and aux-disk large image
	bash tests/test-sandbox-podman-capacity.sh

test-podman: test-podman-egress test-podman-cli test-podman-agent test-podman-agents test-podman-crash test-podman-wedge ## run the Podman backend matrix
	@true
