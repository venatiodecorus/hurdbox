package proc

import (
	"os/exec"
	"testing"
	"time"
)

func TestRefAliveAndStop(t *testing.T) {
	command := exec.Command("sleep", "30")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = command.Process.Kill()
		_, _ = command.Process.Wait()
	}()
	ref, err := Ref(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if !Alive(ref) {
		t.Fatal("live process not recognized")
	}
	wrong := ref
	wrong.StartTime++
	if Alive(wrong) {
		t.Fatal("start-time mismatch accepted")
	}
	if err := Stop(ref, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	_, _ = command.Process.Wait()
	if Alive(ref) {
		t.Fatal("stopped process still alive")
	}
	if err := Stop(ref, time.Millisecond); err != nil {
		t.Fatal(err)
	}
}
