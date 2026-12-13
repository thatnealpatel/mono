package main

import (
	"bytes"
	"strings"
	"testing"
)

func run(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = cli(args, &o, &e)
	return code, o.String(), e.String()
}

func TestHelpStdout(t *testing.T) {
	code, o, e := run("help")
	if code != 0 || o != usage || e != "" {
		t.Errorf("help = %d, %q, %q", code, o, e)
	}
	for name, c := range commands {
		code, o, e := run("help", name)
		if code != 0 || e != "" || !strings.HasPrefix(o, "usage: whatwg "+c.synopsis+"\n") {
			t.Errorf("help %s = %d, %q, %q", name, code, o, e)
		}
	}
}

func TestHelpAlgoFlags(t *testing.T) {
	_, o, _ := run("help", "algo")
	for _, want := range []string{"-list", "algo -list | <name-or-id>", "--"} {
		if !strings.Contains(o, want) {
			t.Errorf("help algo missing %q:\n%s", want, o)
		}
	}
}

func TestHelpFlags(t *testing.T) {
	for _, a := range []string{"-h", "-help", "--help"} {
		code, o, e := run(a)
		if code != 2 || o != "" || e != briefUsage {
			t.Errorf("%s = %d, %q, %q", a, code, o, e)
		}
		for name, c := range commands {
			code, o, e := run(name, a)
			want := "usage: whatwg " + c.synopsis + "\nRun 'whatwg help " + name + "' for details.\n"
			if code != 2 || o != "" || e != want {
				t.Errorf("%s %s = %d, %q, %q", name, a, code, o, e)
			}
		}
		// -h in algo flag position after other flags.
		if code, o, _ := run("algo", "-list", a); code != 2 || o != "" {
			t.Errorf("algo -list %s = %d, %q", a, code, o)
		}
	}
}

func TestInvalid(t *testing.T) {
	tests := [][]string{
		nil,
		{"bogus"},
		{"section"},
		{"section", "1", "2"},
		{"section", "--"},
		{"state"},
		{"element"},
		{"element", "a", "b"},
		{"anchor"},
		{"algo"},
		{"algo", "--"},
		{"algo", "-bogus"},
		{"algo", "-list=x"},
		{"algo", "-list", "name"},
		{"algo", "name", "-list"},
		{"help", "bogus"},
		{"help", "algo", "extra"},
	}
	for _, args := range tests {
		// Must fail before touching the cache or network.
		t.Setenv("WHATWG_CACHE_DIR", t.TempDir()+"/none")
		code, o, e := run(args...)
		if code != 1 || o != "" || e == "" {
			t.Errorf("%q = %d, %q, %q; want 1, empty stdout, diagnostic", args, code, o, e)
		}
		if strings.Contains(e, "updating spec") {
			t.Errorf("%q touched network: %q", args, e)
		}
	}
}
