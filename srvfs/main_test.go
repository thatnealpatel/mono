package main

import (
	"bytes"
	"testing"
)

func TestHelp(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{"Help", []string{"help"}, true},
		{"Short", []string{"-h"}, true},
		{"Long", []string{"--help"}, true},
		{"NoArgs", nil, false},
		{"SingleDash", []string{"-help"}, false},
		{"NotFirst", []string{"x", "help"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			if got, want := help(tt.args, &buf), tt.want; got != want {
				t.Errorf("help(%q) = %t, want %t", tt.args, got, want)
			}
			if got, want := buf.String() == usage, tt.want; got != want {
				t.Errorf("help(%q) wrote %q", tt.args, buf.String())
			}
		})
	}
}
