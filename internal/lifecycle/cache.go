package lifecycle

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
)

func digestFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func gitTreeKey(dir string) (string, error) {
	head, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD in %s: %w", dir, err)
	}
	diff, err := exec.Command("git", "-C", dir, "diff", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("git diff HEAD in %s: %w", dir, err)
	}
	hash := sha256.New()
	hash.Write(head)
	hash.Write(diff)
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func digestPatches(dir string) (string, error) {
	hash := sha256.New()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		hash.Write([]byte(name))
		hash.Write([]byte{0})
		hash.Write(data)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func combineDigest(parts ...string) string {
	hash := sha256.New()
	for _, part := range parts {
		hash.Write([]byte(part))
		hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func subhurdBootKey(env Environment) (string, error) {
	hurd, err := gitTreeKey(env.HURD)
	if err != nil {
		return "", err
	}
	subhurd, err := gitTreeKey(env.SUBHURD)
	if err != nil {
		return "", err
	}
	hurdkit, err := gitTreeKey(env.HURDKIT)
	if err != nil {
		return "", err
	}
	makefile, err := digestFile(filepath.Join(env.SUBHURD, "Makefile"))
	if err != nil {
		return "", err
	}
	patches, err := digestPatches(filepath.Join(env.SUBHURD, "patches"))
	if err != nil {
		return "", err
	}
	return combineDigest(hurd, subhurd, hurdkit, makefile, patches), nil
}

func subhurdPayloadKey(env Environment, boot string) (string, error) {
	subhurd, err := gitTreeKey(env.SUBHURD)
	if err != nil {
		return "", err
	}
	makefile, err := digestFile(filepath.Join(env.SUBHURD, "Makefile"))
	if err != nil {
		return "", err
	}
	bootDigest, err := digestFile(boot)
	if err != nil {
		return "", err
	}
	parts := []string{subhurd, makefile, bootDigest}
	for _, path := range []string{
		filepath.Join(env.OVERLAYFS, "overlayfs.static"),
		filepath.Join(env.SUBHURD, "build", "ext2fs.static.patched"),
		filepath.Join(env.SUBHURD, "build", "startup.static.patched"),
		filepath.Join(env.HURDKIT, "build", "hurd-servers", "pfinet", "pfinet"),
	} {
		digest, err := digestFile(path)
		if err != nil {
			return "", err
		}
		parts = append(parts, digest)
	}
	return combineDigest(parts...), nil
}

func cacheBootFile(source, destination string) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	dir := filepath.Dir(destination)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".boot-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Chmod(0o755); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempPath, destination)
}
