package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCLIHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}, {"view", "-h"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Chdir(t.TempDir())

			var stdout, stderr bytes.Buffer
			if got, want := cli(t.Context(), args, &stdout, &stderr), 0; got != want {
				t.Errorf("status = %d, want %d", got, want)
			}
			for _, want := range []string{"Leandoc answers", "# Searching", "# Security"} {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout = %q, want %q in it", stdout.String(), want)
				}
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestCLIUsage(t *testing.T) {
	tests := []struct {
		name string
		args []string
		msg  string
	}{
		{"NoArgs", nil, ""},
		{"NoCommand", []string{"Nat.add_comm"}, ""},
		{"QueryNoWords", []string{"query"}, ""},
		{"QueryFlagFirst", []string{"query", "-v", "boundary", "jet"}, "unknown flag -v"},
		{"QueryFlagLast", []string{"query", "boundary", "jet", "-v"}, "unknown flag -v"},
		{"QueryOnlyDashes", []string{"query", "--"}, ""},
		{"QueryOnlyProject", []string{"query", "-project"}, ""},
		{"DeclNoSymbol", []string{"decl"}, ""},
		{"RefsNoDirection", []string{"refs", "Nat.add_comm"}, ""},
		{"RefsBadDirection", []string{"refs", "of", "Nat.add_comm"}, ""},
		{"DirOnly", []string{"-C"}, ""},
		{"DirNoQuery", []string{"-C", "."}, ""},
		{"ViewArgument", []string{"view", "Nat.add_comm"}, `unexpected argument "Nat.add_comm"`},
		{"ViewUnknownFlag", []string{"view", "-json"}, "flag provided but not defined: -json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			var stdout, stderr bytes.Buffer
			if got, want := cli(t.Context(), tt.args, &stdout, &stderr), 2; got != want {
				t.Errorf("status = %d, want %d", got, want)
			}
			got := stderr.String()
			for _, want := range []string{tt.msg, "usage:\n\tleandoc [-C DIR] query [-project] QUERY...\n", "\tleandoc help\nRun 'leandoc help'"} {
				if !strings.Contains(got, want) {
					t.Errorf("stderr = %q, want %q in it", got, want)
				}
			}
			// The usage is the command lines, not the documentation.
			if n := strings.Count(got, "\n"); n > 10 || strings.Contains(got, "#") {
				t.Errorf("stderr = %q, want the short usage", got)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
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
		{"Nested", project, "Proofs", "leandoc: index: "},
		{"Outside", project, t.TempDir(), "leandoc: no lean-toolchain in "},
		{"Missing", project, "Missing", "leandoc: chdir Missing: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(tt.wd)

			var stdout, stderr bytes.Buffer
			if got, want := cli(t.Context(), []string{"-C", tt.dir, "decl", "Nat.add_comm"}, &stdout, &stderr), 1; got != want {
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

func TestCLIViewNoProject(t *testing.T) {
	t.Chdir(t.TempDir())

	var stdout, stderr bytes.Buffer
	if got, want := cli(t.Context(), []string{"view", "-port", "0"}, &stdout, &stderr), 1; got != want {
		t.Errorf("status = %d, want %d", got, want)
	}
	if got, want := stderr.String(), "no lean-toolchain"; !strings.Contains(got, want) {
		t.Errorf("stderr = %q, want %q in it", got, want)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
}

func TestQueryWords(t *testing.T) {
	tests := []struct {
		args    []string
		want    []string
		project bool
	}{
		{[]string{"boundary", "jet"}, []string{"boundary", "jet"}, false},
		{[]string{"eight-knot"}, []string{"eight-knot"}, false},
		{[]string{"--", "-v", "--"}, []string{"-v", "--"}, false},
		{[]string{"sum", "--", "-1"}, []string{"sum", "-1"}, false},
		{[]string{"-project", "sum"}, []string{"sum"}, true},
		{[]string{"sum", "-project", "le"}, []string{"sum", "le"}, true},
		{[]string{"sum", "--", "-project"}, []string{"sum", "-project"}, false},
		{[]string{"-v", "sum"}, nil, false},
		{[]string{"sum", "-v"}, nil, false},
		{[]string{"-project", "sum", "-v"}, nil, false},
		{[]string{"sum", "-"}, nil, false},
	}
	for _, tt := range tests {
		got, project, err := queryWords(tt.args)
		if !slices.Equal(got, tt.want) || project != tt.project || (err != nil) != (tt.want == nil) {
			t.Errorf("queryWords(%q) = %q, %v, %v, want %q, %v", tt.args, got, project, err, tt.want, tt.project)
		}
	}
}
