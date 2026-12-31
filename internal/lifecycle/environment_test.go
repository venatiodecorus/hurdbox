package lifecycle

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrimaryRepoRootForNormalAndLinkedWorktree(t *testing.T) {
	base := t.TempDir()
	normal := filepath.Join(base, "normal")
	if err := os.MkdirAll(filepath.Join(normal, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := primaryRepoRoot(normal); got != normal {
		t.Fatalf("normal root = %q", got)
	}
	main := filepath.Join(base, "main")
	linked := filepath.Join(base, ".worktrees", "feature")
	gitdir := filepath.Join(main, ".git", "worktrees", "feature")
	if err := os.MkdirAll(gitdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(linked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := primaryRepoRoot(linked); got != main {
		t.Fatalf("linked root = %q, want %q", got, main)
	}
	for _, key := range []string{"HURDBOX_ROOT", "HURDKIT", "HURD", "SUBHURD", "OVERLAYFS", "PODMAN", "GVISOR", "HURDBOX_HURD_GO"} {
		t.Setenv(key, "")
	}
	env, err := environmentForExecutable(filepath.Join(linked, "bin", "hurdbox"))
	if err != nil {
		t.Fatal(err)
	}
	if env.Root != linked {
		t.Fatalf("asset root = %q, want %q", env.Root, linked)
	}
	if env.SiblingRoot != main {
		t.Fatalf("sibling root = %q, want %q", env.SiblingRoot, main)
	}
	wantHurdkit := filepath.Join(main, "..", "hurdkit")
	if env.HURDKIT != wantHurdkit {
		t.Fatalf("HURDKIT = %q, want %q", env.HURDKIT, wantHurdkit)
	}
}
