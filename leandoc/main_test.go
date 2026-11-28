package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIUsage(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
	}{
		{"Help", []string{"help"}, 0},
		{"NoArgs", nil, 2},
		{"VerboseOnly", []string{"-v"}, 2},
		{"DirOnly", []string{"-C"}, 2},
		{"DirNoQuery", []string{"-C", "."}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			var stdout, stderr bytes.Buffer
			if got, want := cli(t.Context(), tt.args, &stdout, &stderr), tt.want; got != want {
				t.Errorf("status = %d, want %d", got, want)
			}
			if !strings.HasPrefix(stderr.String(), "usage: leandoc") {
				t.Errorf("stderr = %q, want usage", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestCLIQueryNotHelp(t *testing.T) {
	t.Chdir(t.TempDir())

	var stdout, stderr bytes.Buffer
	if got, want := cli(t.Context(), []string{"-help"}, &stdout, &stderr), 1; got != want {
		t.Errorf("status = %d, want %d", got, want)
	}
	if !strings.Contains(stderr.String(), "no lean-toolchain") {
		t.Errorf("stderr = %q, want a project root error", stderr.String())
	}
}

func TestCLIDir(t *testing.T) {
	project := t.TempDir()
	toolchain := filepath.Join(project, "lean-toolchain")
	if err := os.WriteFile(toolchain, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, "Proofs"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEANDOC_CACHE_DIR", toolchain)

	tests := []struct {
		name string
		wd   string
		dir  string
		msg  string
	}{
		{"Root", t.TempDir(), project, "leandoc: index: "},
		{"Nested", project, "Proofs", "leandoc: no lean-toolchain in "},
		{"Missing", project, "Missing", "leandoc: chdir Missing: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(tt.wd)

			var stdout, stderr bytes.Buffer
			if got, want := cli(t.Context(), []string{"-C", tt.dir, "Nat.add_comm"}, &stdout, &stderr), 1; got != want {
				t.Errorf("status = %d, want %d", got, want)
			}
			if got, want := stderr.String(), tt.msg; !strings.HasPrefix(got, want) {
				t.Errorf("stderr = %q, want prefix %q", got, want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestCLIView(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
		msg  string
	}{
		{"Help", []string{"view", "-h"}, 0, "usage: leandoc"},
		{"Argument", []string{"view", "Nat.add_comm"}, 2, `unexpected argument "Nat.add_comm"`},
		{"UnknownFlag", []string{"view", "-json"}, 2, "usage: leandoc"},
		{"NoProject", []string{"view", "-port", "0"}, 1, "no lean-toolchain"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			var stdout, stderr bytes.Buffer
			if got, want := cli(t.Context(), tt.args, &stdout, &stderr), tt.want; got != want {
				t.Errorf("status = %d, want %d", got, want)
			}
			if got, want := stderr.String(), tt.msg; !strings.Contains(got, want) {
				t.Errorf("stderr = %q, want %q in it", got, want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}
