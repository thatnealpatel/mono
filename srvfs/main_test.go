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

func TestCLI(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tt := range []struct {
		args   []string
		status int
		want   string
	}{
		{[]string{"help"}, 0, "0.0.0.0:11111"},
		{[]string{"-h"}, 2, "Run 'srvfs help'"},
		{[]string{"-help"}, 2, "Run 'srvfs help'"},
		{[]string{"--help"}, 2, "Run 'srvfs help'"},
		{nil, 1, "usage: srvfs"},
		{[]string{"a", "b"}, 1, "usage: srvfs"},
		{[]string{"help", "bogus"}, 1, "unknown help topic"},
		{[]string{"-x"}, 1, "not a directory"},
		{[]string{"--", "-h"}, 1, "not a directory"},
	} {
		code, out, errs := run(tt.args...)
		if code != tt.status || (code == 0 && errs != "") || (code != 0 && out != "") || !strings.Contains(out+errs, tt.want) {
			t.Errorf("srvfs %q = %d, %q, %q; want status %d and %q", tt.args, code, out, errs, tt.status, tt.want)
		}
	}
}
