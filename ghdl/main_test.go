package main

import (
	"bytes"
	"strings"
	"testing"
)

func run(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = cli(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestHelpCommand(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"-ghpat", "x", "help"}} {
		code, out, errs := run(args...)
		if code != 0 || out == "" || errs != "" {
			t.Errorf("cli(%q) = %d, stdout %q, stderr %q; want 0, help on stdout only", args, code, out, errs)
		}
	}
	if _, full, _ := run("help"); !strings.Contains(full, "usage:") || !strings.Contains(full, "-ghpat") {
		t.Errorf("help lacks synopsis or flags: %q", full)
	}
}

func TestHelpFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-h"}, {"-help"}, {"--help"},
		{"rate", "-h"}, {"rate", "-help"}, {"rate", "--help"},
		{"-ghpat", "x", "rate", "-h"},
	} {
		t.Setenv("GITHUB_TOKEN", "")
		code, out, errs := run(args...)
		if code != 2 || out != "" || !strings.HasPrefix(errs, "usage: ") || !strings.Contains(errs, "Run 'ghdl help'") {
			t.Errorf("cli(%q) = %d, stdout %q, stderr %q; want 2, brief usage on stderr", args, code, out, errs)
		}
	}
}

func TestInvalid(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	for _, args := range [][]string{
		{"help", "nope"},
		{"help", "rate"},
		{"-bogus"},
		{"notarepo"},
		{"owner/repo", "extra"},
		{"rate", "extra"},
		{"rate"},
		{"owner/repo"},
	} {
		code, out, errs := run(args...)
		if code != 1 || out != "" || errs == "" {
			t.Errorf("cli(%q) = %d, stdout %q, stderr %q; want 1, stderr only", args, code, out, errs)
		}
	}
}

func TestNoArgs(t *testing.T) {
	code, out, errs := run()
	if code != 1 || out != "" || !strings.HasPrefix(errs, "usage: ") {
		t.Errorf("cli() = %d, stdout %q, stderr %q; want 1, usage on stderr", code, out, errs)
	}
}
