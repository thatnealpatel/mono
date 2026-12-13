package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCLI(t *testing.T) {
	for _, tt := range []struct {
		args   []string
		status int
		want   string
	}{
		{[]string{"help"}, 0, "wttr.in"},
		{[]string{"help", "x"}, 1, "unknown help topic"},
		{[]string{"-h"}, 2, "Run 'wttr help'"},
		{[]string{"-help"}, 2, "Run 'wttr help'"},
		{[]string{"--help"}, 2, "Run 'wttr help'"},
		{[]string{"a", "b"}, 1, "too many arguments"},
	} {
		var out, errs bytes.Buffer
		code := cli(tt.args, &out, &errs, nil)
		if code != tt.status || (code == 0 && errs.Len() != 0) || (code != 0 && out.Len() != 0) || !strings.Contains(out.String()+errs.String(), tt.want) {
			t.Errorf("wttr %q = %d, %q, %q; want status %d and %q", tt.args, code, out.String(), errs.String(), tt.status, tt.want)
		}
	}
}

func TestLocation(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{nil, ""},
		{[]string{"-33.92,18.42"}, "-33.92,18.42"},
		{[]string{"--", "help"}, "help"},
	} {
		fetch := func(location string) ([]byte, error) {
			if location != tt.want {
				t.Errorf("location = %q, want %q", location, tt.want)
			}
			return []byte("forecast"), nil
		}
		var out, errs bytes.Buffer
		if code := cli(tt.args, &out, &errs, fetch); code != 0 || out.String() != "forecast" || errs.Len() != 0 {
			t.Errorf("wttr %q = %d, %q, %q", tt.args, code, out.String(), errs.String())
		}
	}
}
