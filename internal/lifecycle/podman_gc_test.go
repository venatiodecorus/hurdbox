package lifecycle

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPrunePreparedImagesKeepsCurrentRecentAndInUse(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	paths := map[string]string{}
	for _, name := range []string{"image-current.qcow2", "image-stale.qcow2", "image-recent.qcow2", "image-in-use.qcow2", "notes.txt"} {
		paths[name] = filepath.Join(dir, name)
		if err := os.WriteFile(paths[name], []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := now.Add(-25 * time.Hour)
	for _, name := range []string{"image-stale.qcow2", "image-in-use.qcow2"} {
		if err := os.Chtimes(paths[name], old, old); err != nil {
			t.Fatal(err)
		}
	}
	prunePreparedImages(dir, paths["image-current.qcow2"], map[string]bool{paths["image-in-use.qcow2"]: true}, now, 24*time.Hour)
	if _, err := os.Stat(paths["image-stale.qcow2"]); !os.IsNotExist(err) {
		t.Fatalf("stale unreferenced image remains: %v", err)
	}
	for _, name := range []string{"image-current.qcow2", "image-recent.qcow2", "image-in-use.qcow2", "notes.txt"} {
		if _, err := os.Stat(paths[name]); err != nil {
			t.Fatalf("expected %s to remain: %v", name, err)
		}
	}
}
