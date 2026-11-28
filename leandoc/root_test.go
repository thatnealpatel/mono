package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectRootEnv(t *testing.T) {
	t.Setenv("LEANDOC_ROOT", "/explicit/root")
	root, err := projectRoot()
	if err != nil {
		t.Fatal(err)
	}
	if root != "/explicit/root" {
		t.Errorf("got %q", root)
	}
}

func TestProjectRootWalksUp(t *testing.T) {
	t.Setenv("LEANDOC_ROOT", "")
	dir := realTempDir(t)
	if err := os.WriteFile(filepath.Join(dir, "lean-toolchain"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(dir, "Proofs", "Sub")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(deep)
	root, err := projectRoot()
	if err != nil {
		t.Fatal(err)
	}
	if root != dir {
		t.Errorf("got %q, want %q", root, dir)
	}
}

func TestProjectRootMissing(t *testing.T) {
	t.Setenv("LEANDOC_ROOT", "")
	t.Chdir(realTempDir(t))
	_, err := projectRoot()
	if err == nil || !strings.Contains(err.Error(), "LEANDOC_ROOT") {
		t.Errorf("err = %v, want mention of LEANDOC_ROOT", err)
	}
}

// realTempDir resolves symlinks so that
// paths compare equal with what os.Getwd
// reports after Chdir.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
