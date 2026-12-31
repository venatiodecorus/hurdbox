package daemon

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/venatiodecorus/hurdbox/internal/lifecycle"
)

type trackingWriteCloser struct{ closed bool }

func (w *trackingWriteCloser) Write([]byte) (int, error) { return 0, nil }
func (w *trackingWriteCloser) Close() error {
	w.closed = true
	return nil
}

func TestCloseStdinBeforePipeCreationIsLatched(t *testing.T) {
	run := &agentRun{}
	run.closeStdin()
	input := &trackingWriteCloser{}
	run.setInput(input)
	if !input.closed {
		t.Fatal("stdin close was not applied to the late-created pipe")
	}
	if run.input != nil {
		t.Fatal("closed input remained attached")
	}
}

var _ io.WriteCloser = (*trackingWriteCloser)(nil)

func TestAgentManifestDirectoryOverride(t *testing.T) {
	root := t.TempDir()
	custom := t.TempDir()
	manifest := "name = \"fixture\"\n[subhurd]\ncmd = [\"/bin/true\"]\n"
	if err := os.WriteFile(filepath.Join(custom, "fixture.toml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{options: Options{Environment: lifecycle.Environment{Root: root}, ConfigDir: filepath.Join(root, "config")}}
	infos := d.agentManifests(custom)
	if infos["fixture"].Error != "" {
		t.Fatalf("override manifest not loaded: %+v", infos)
	}
}
