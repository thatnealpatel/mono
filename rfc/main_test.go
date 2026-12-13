package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func run(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = cli(args, &o, &e)
	return code, o.String(), e.String()
}

func TestHelp(t *testing.T) {
	code, out, errs := run("help")
	if code != 0 || !strings.Contains(out, "RFC_CACHE_DIR") || errs != "" {
		t.Errorf("help = %d, %q, %q", code, out, errs)
	}
}

func TestHelpTopic(t *testing.T) {
	code, out, errs := run("help", "foo")
	if code != 1 || out != "" || !strings.Contains(errs, "unknown help topic") {
		t.Errorf("help foo = %d, %q, %q", code, out, errs)
	}
}

func TestBriefUsage(t *testing.T) {
	for _, f := range []string{"-h", "-help", "--help"} {
		code, out, errs := run(f)
		if code != 2 || out != "" || !strings.Contains(errs, "Run 'rfc help' for details.") {
			t.Errorf("%s = %d, %q, %q", f, code, out, errs)
		}
	}
}

func TestInvalid(t *testing.T) {
	t.Setenv("RFC_CACHE_DIR", t.TempDir())
	for _, args := range [][]string{
		{"abc"},
		{"rfcx"},
		{"-1"},
		{"1", "2"},
		{"-bogus"},
		{"1", "help"},
		{"--", "help"},
	} {
		code, out, errs := run(args...)
		if code != 1 || out != "" || errs == "" {
			t.Errorf("%q = %d, %q, %q", args, code, out, errs)
		}
	}
}

func TestListAndShow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RFC_CACHE_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "rfc7.txt"), []byte("seven\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := run()
	if code != 0 || out != "1 RFCs available:\n7\n" || errs != "" {
		t.Errorf("list = %d, %q, %q", code, out, errs)
	}
	for _, arg := range []string{"7", "RFC7", "rfc7"} {
		code, out, errs = run(arg)
		if code != 0 || out != "seven\n" || errs != "" {
			t.Errorf("%s = %d, %q, %q", arg, code, out, errs)
		}
	}
	code, out, _ = run("--", "7")
	if code != 0 || out != "seven\n" {
		t.Errorf("-- 7 = %d, %q", code, out)
	}
}

func TestListMissingDir(t *testing.T) {
	t.Setenv("RFC_CACHE_DIR", filepath.Join(t.TempDir(), "none"))
	code, out, errs := run()
	if code != 1 || out != "" || errs == "" {
		t.Errorf("list = %d, %q, %q", code, out, errs)
	}
}
