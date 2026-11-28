package main

import (
	"bytes"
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("LEANDOC_ROOT", "")
			t.Chdir(realTempDir(t))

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
	t.Setenv("LEANDOC_ROOT", "")
	t.Chdir(realTempDir(t))

	var stdout, stderr bytes.Buffer
	if got, want := cli(t.Context(), []string{"-help"}, &stdout, &stderr), 1; got != want {
		t.Errorf("status = %d, want %d", got, want)
	}
	if !strings.Contains(stderr.String(), "no lean-toolchain") {
		t.Errorf("stderr = %q, want a project root error", stderr.String())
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
			t.Setenv("LEANDOC_ROOT", "")
			t.Chdir(realTempDir(t))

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
