# hurdbox — sbx-style sandboxes for coding agents on GNU/Hurd subhurds. See PLAN.md.
#
# The VM is only ever booted through scripts/vm.sh (a throwaway overlay; the staged
# hurdkit images are never written to).
HURDKIT ?= $(abspath ../hurdkit)
SCRATCH ?= /tmp/opencode/hurdbox
VM      := scripts/vm.sh

.DEFAULT_GOAL := help
.DELETE_ON_ERROR:
.PHONY: help vm-up vm-down vm-status vm-list vm-run vm-ssh vm-deploy-subhurd test-proxy test-sandbox-egress test-sandbox-crash test-sandbox-wedge test-agent

help: ## show this help
	@sed -n 's/^\([a-zA-Z0-9_-]*\):[^#]*##[[:space:]]*/\1: /p' $(MAKEFILE_LIST) | column -t -s:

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

vm-deploy-subhurd: ## build patched boot and deploy the subhurd stack on a fresh virtio VM
	bash scripts/deploy-subhurd.sh

test-proxy: ## run the credproxy test suite -> results/credproxy-<date>.tap
	@mkdir -p results
	@tests/test-credproxy.sh 2>&1 | tee "results/credproxy-$$(date +%F).tap"
	@scripts/summarize-tap.sh "results/credproxy-$$(date +%F).tap"

test-sandbox-egress: ## verify a fresh CLI sandbox's restricted egress and proxy
	bash tests/test-sandbox-egress.sh

test-agent: ## verify agent launch wiring, same-path workspace, proxy and teardown
	bash tests/test-agent-launch.sh
test-sandbox-crash: ## verify sandbox down cleans up after a dead sandbox VM
	bash tests/test-sandbox-crash.sh

test-sandbox-wedge: ## verify keepalive timeout and cleanup after a frozen sandbox VM
	bash tests/test-sandbox-wedge.sh
