// Package proc supervises detached host processes by pid and proc start time.
package proc

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/venatiodecorus/hurdbox/internal/state"
)

type Info struct {
	State     string
	StartTime uint64
}

func Read(pid int) (Info, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return Info{}, err
	}
	text := string(data)
	index := strings.LastIndex(text, ") ")
	if index < 0 {
		return Info{}, fmt.Errorf("invalid /proc/%d/stat", pid)
	}
	fields := strings.Fields(text[index+2:])
	if len(fields) <= 19 {
		return Info{}, fmt.Errorf("short /proc/%d/stat", pid)
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return Info{}, err
	}
	return Info{State: fields[0], StartTime: start}, nil
}

func Alive(ref state.ProcessRef) bool {
	if ref.PID <= 0 || ref.StartTime == 0 {
		return false
	}
	info, err := Read(ref.PID)
	return err == nil && info.StartTime == ref.StartTime && info.State != "Z"
}

func Ref(pid int) (state.ProcessRef, error) {
	info, err := Read(pid)
	if err != nil {
		return state.ProcessRef{}, err
	}
	return state.ProcessRef{PID: pid, StartTime: info.StartTime}, nil
}

// Stop terminates exactly the process identified by ref, escalating TERM to KILL.
func Stop(ref state.ProcessRef, grace time.Duration) error {
	if !Alive(ref) {
		return nil
	}
	if grace <= 0 {
		grace = 5 * time.Second
	}
	if err := syscall.Kill(ref.PID, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
		return err
	}
	// A stopped QEMU cannot handle SIGTERM until it is continued.
	_ = syscall.Kill(ref.PID, syscall.SIGCONT)
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		if !Alive(ref) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !Alive(ref) {
		return nil
	}
	if err := syscall.Kill(ref.PID, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return err
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !Alive(ref) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	if Alive(ref) {
		return fmt.Errorf("process %d did not stop", ref.PID)
	}
	return nil
}
