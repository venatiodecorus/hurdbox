package lifecycle

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/venatiodecorus/hurdbox/internal/state"
)

func runStageHook(ctx context.Context, vm *VM, cell *state.Cell) error {
	if cell.StageScript == "" {
		return nil
	}
	info, err := os.Stat(cell.StageScript)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("agent stage script not readable: %s", cell.StageScript)
	}
	stageDir, err := os.MkdirTemp(vm.scratch, "agent-stage-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)
	helper := filepath.Join(stageDir, "vm-helper")
	shim := "#!/bin/sh\nexec " + ShellJoin([]string{vm.env.Binary, "_vm-helper", "--ssh-port", strconv.Itoa(vm.sshPort), "--key", vm.key}) + " \"$@\"\n"
	if err := os.WriteFile(helper, []byte(shim), 0o700); err != nil {
		return err
	}
	var command *exec.Cmd
	if info.Mode()&0o111 != 0 {
		command = exec.CommandContext(ctx, cell.StageScript)
	} else {
		command = exec.CommandContext(ctx, "/bin/sh", cell.StageScript)
	}
	command.Dir = filepath.Dir(cell.StageScript)
	overrides := map[string]string{
		"HURDBOX_CELL_ID": cell.ID, "HURDBOX_BACKEND": string(cell.Backend),
		"HURDBOX_WORKSPACE": cell.Workspace, "HURDBOX_MOUNTPOINT": cell.Mountpoint,
		"HURDBOX_STAGE_DIR": stageDir, "HURDBOX_BIN": vm.env.Binary, "HURDBOX_VM_HELPER": helper,
	}
	if vm.env.SiblingRoot != "" {
		overrides["HURDBOX_ROOT"] = vm.env.SiblingRoot
	}
	command.Env = withEnv(os.Environ(), overrides)
	logFile, err := os.OpenFile(cellLog(vm.scratch, cell.ID, "agent-stage.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	command.Stdout = logFile
	command.Stderr = logFile
	if err := command.Run(); err != nil {
		return fmt.Errorf("agent stage hook failed: %w (see %s)", err, logFile.Name())
	}
	return nil
}
