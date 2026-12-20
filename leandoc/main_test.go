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
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"help"}, "# Security"},
		{[]string{"-C", "missing", "help"}, "# Security"},
		{[]string{"help", "query"}, "# Searching"},
		{[]string{"help", "decl"}, "# Reading a declaration"},
		{[]string{"help", "refs"}, "# Following references"},
		{[]string{"help", "view"}, "# Drawing a proof"},
		{[]string{"help", "view"}, "# Security"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			t.Chdir(t.TempDir())

			var stdout, stderr bytes.Buffer
			if got, want := cli(t.Context(), tt.args, &stdout, &stderr), 0; got != want {
				t.Errorf("status = %d, want %d", got, want)
			}
			if !strings.Contains(stdout.String(), tt.want) {
				t.Errorf("stdout = %q, want %q in it", stdout.String(), tt.want)
			}
			if tt.args[len(tt.args)-1] != "help" && strings.Contains(stdout.String(), "# Reference: indexing") {
				t.Errorf("stdout has the whole documentation, want the topic alone")
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestCLIHelpInvalid(t *testing.T) {
	for _, args := range [][]string{
		{"help", "nothing"},
		{"help", "query", "decl"},
		{"help", "refs", "of"},
		{"help", "decl", "to"},
		{"help", "-h"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got, want := cli(t.Context(), args, &stdout, &stderr), 1; got != want {
				t.Errorf("status = %d, want %d", got, want)
			}
			if got, want := stderr.String(), "leandoc: unknown help topic"; !strings.Contains(got, want) {
				t.Errorf("stderr = %q, want %q in it", got, want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

// A help flag answers with the usage
// alone, and does not wait for the
// project or its index.
func TestCLIHelpFlag(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"-h"}, "Run 'leandoc help' for details.\n"},
		{[]string{"-help"}, "Run 'leandoc help' for details.\n"},
		{[]string{"--help"}, "Run 'leandoc help' for details.\n"},
		{[]string{"-C", "missing", "-h"}, "Run 'leandoc help' for details.\n"},
		{[]string{"query", "-h"}, "usage: leandoc [-C DIR] query [-project] QUERY...\nRun 'leandoc help query' for details.\n"},
		{[]string{"query", "sum", "--help"}, "Run 'leandoc help query' for details.\n"},
		{[]string{"decl", "-help"}, "usage: leandoc [-C DIR] decl SYMBOL\nRun 'leandoc help decl' for details.\n"},
		{[]string{"refs", "-h"}, "Run 'leandoc help refs' for details.\n"},
		{[]string{"refs", "to", "-h"}, "Run 'leandoc help refs' for details.\n"},
		{[]string{"view", "-h"}, "usage: leandoc [-C DIR] view [-addr ADDRESS] [-port PORT]\nRun 'leandoc help view' for details.\n"},
		{[]string{"view", "-port", "0", "--help"}, "Run 'leandoc help view' for details.\n"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			t.Chdir(t.TempDir())

			var stdout, stderr bytes.Buffer
			if got, want := cli(t.Context(), tt.args, &stdout, &stderr), 2; got != want {
				t.Errorf("status = %d, want %d", got, want)
			}
			if got := stderr.String(); !strings.HasPrefix(got, "usage: leandoc ") || !strings.HasSuffix(got, tt.want) {
				t.Errorf("stderr = %q, want usage ending in %q", got, tt.want)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

// After "--" a word of a query is not a flag.
func TestCLIQueryDashesWord(t *testing.T) {
	t.Chdir(t.TempDir())

	var stdout, stderr bytes.Buffer
	if got, want := cli(t.Context(), []string{"query", "--", "-h"}, &stdout, &stderr), 1; got != want {
		t.Errorf("status = %d, want %d", got, want)
	}
	if got, want := stderr.String(), "leandoc: no lean-toolchain"; !strings.HasPrefix(got, want) {
		t.Errorf("stderr = %q, want prefix %q", got, want)
	}
}

func TestCLIInvalid(t *testing.T) {
	tests := []struct {
		name string
		args []string
		msg  string
	}{
		{"NoArgs", nil, "leandoc: no command"},
		{"NoCommand", []string{"Nat.add_comm"}, `unknown command "Nat.add_comm"`},
		{"QueryNoWords", []string{"query"}, "leandoc query: no query"},
		{"QueryFlagFirst", []string{"query", "-v", "boundary", "jet"}, "unknown flag -v"},
		{"QueryFlagLast", []string{"query", "boundary", "jet", "-v"}, "unknown flag -v"},
		{"QueryOnlyDashes", []string{"query", "--"}, "leandoc query: no query"},
		{"QueryOnlyProject", []string{"query", "-project"}, "leandoc query: no query"},
		{"DeclNoSymbol", []string{"decl"}, "leandoc decl: "},
		{"DeclTwoSymbols", []string{"decl", "A", "B"}, "leandoc decl: "},
		{"RefsNoDirection", []string{"refs", "Nat.add_comm"}, "leandoc refs: "},
		{"RefsBadDirection", []string{"refs", "of", "Nat.add_comm"}, "leandoc refs: "},
		{"RefsNoSymbol", []string{"refs", "to"}, "leandoc refs: "},
		{"DirOnly", []string{"-C"}, "leandoc: -C needs a directory"},
		{"DirNoCommand", []string{"-C", "."}, "leandoc: no command"},
		{"ViewArgument", []string{"view", "Nat.add_comm"}, `unexpected argument "Nat.add_comm"`},
		{"ViewUnknownFlag", []string{"view", "-json"}, "flag provided but not defined: -json"},
		{"ViewBadPort", []string{"view", "-port", "x"}, "invalid value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			var stdout, stderr bytes.Buffer
			if got, want := cli(t.Context(), tt.args, &stdout, &stderr), 1; got != want {
				t.Errorf("status = %d, want %d", got, want)
			}
			got := stderr.String()
			for _, want := range []string{tt.msg, "usage: leandoc ", "Run 'leandoc help"} {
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
	t.Setenv("XDG_CACHE_HOME", toolchain)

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

func TestUnbuiltCheckout(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("PATH", root)
	for name, data := range map[string]string{
		"lean-toolchain":     "leanprover/lean4:v4.37.0\n",
		"lake-manifest.json": `{"packagesDir":".lake/packages","packages":[{"type":"git","name":"mathlib"}]}`,
		"lake": `#!/bin/sh
: > invoked
printf '%s\n' "$PWD/.lake/build/lib/lean" "$PWD" "$PWD/lean"
`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	check := func(msg string) {
		t.Helper()
		var out, errs bytes.Buffer
		status := cli(t.Context(), []string{"decl", "Demo.n"}, &out, &errs)
		if status != 1 || out.Len() != 0 || !strings.Contains(errs.String(), msg) || !strings.Contains(errs.String(), "-C") {
			t.Fatalf("exit %d, stdout = %q, stderr = %q", status, out.String(), errs.String())
		}
	}
	check("mathlib")
	if _, err := os.Stat("invoked"); !os.IsNotExist(err) {
		t.Fatal("ran Lake with an absent git dependency")
	}
	if err := os.MkdirAll(".lake/packages/mathlib", 0755); err != nil {
		t.Fatal(err)
	}
	check("no built modules")
}
