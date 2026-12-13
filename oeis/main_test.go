package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"patel.codes/retrieval"
)

func TestSearchOutputFormat(t *testing.T) {
	out := retrieval.OeisSearchResult{
		Query:   "groups",
		Results: 2,
		Matches: []retrieval.OeisSearchMatch{
			{ID: "A000001", Name: "Number of groups of order n", Score: 5.0},
			{ID: "A000040", Name: "The prime numbers", Score: 3.0},
		},
	}
	data, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var parsed retrieval.OeisSearchResult
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got, want := parsed.Query, "groups"; got != want {
		t.Errorf("query = %q, want %q", got, want)
	}
	if got, want := len(parsed.Matches), 2; got != want {
		t.Fatalf("len(matches) = %d, want %d", got, want)
	}
	if got, want := parsed.Matches[0].ID, "A000001"; got != want {
		t.Errorf("matches[0].id = %q, want %q", got, want)
	}
}

func TestMatchOutputArray(t *testing.T) {
	matches := []retrieval.OeisMatch{
		{ID: "A000045", Name: "Fibonacci numbers", Terms: "0,1,1,2,3,5,8,13,21,34,"},
		{ID: "A000079", Name: "Powers of 2", Terms: "1,2,4,8,16,32,64,128,256,512,"},
	}
	data, err := json.Marshal(matches)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var parsed []retrieval.OeisMatch
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got, want := len(parsed), 2; got != want {
		t.Fatalf("len(matches) = %d, want %d", got, want)
	}
	if got, want := parsed[0].ID, "A000045"; got != want {
		t.Errorf("matches[0].id = %q, want %q", got, want)
	}
	if got, want := parsed[1].ID, "A000079"; got != want {
		t.Errorf("matches[1].id = %q, want %q", got, want)
	}
}

func TestRemoteMode(t *testing.T) {
	want := `{"id":"A000045","name":"Fibonacci numbers","terms":"0,1,1,2,3,"}` + "\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.Path, "/oeis"; got != want {
			t.Errorf("path = %q, want %q", got, want)
		}
		if got, want := r.Method, http.MethodPost; got != want {
			t.Errorf("method = %q, want %q", got, want)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		var req struct {
			Subcommand string `json:"subcommand"`
			Query      string `json:"query"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("unmarshal request: %v", err)
			return
		}
		if got, want := req.Subcommand, "show"; got != want {
			t.Errorf("subcommand = %q, want %q", got, want)
		}
		if got, want := req.Query, "A000045"; got != want {
			t.Errorf("query = %q, want %q", got, want)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, want)
	}))
	defer srv.Close()

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	origStdout := os.Stdout
	os.Stdout = pw
	t.Cleanup(func() { os.Stdout = origStdout })

	if err := oeisRemote(srv.Client(), srv.URL, "show", "A000045"); err != nil {
		t.Fatalf("oeisRemote: %v", err)
	}
	pw.Close()
	got, err := io.ReadAll(pr)
	if err != nil {
		t.Fatalf("read pipe: %v", err)
	}
	if string(got) != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestRemoteModeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "store not loaded", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	err := oeisRemote(srv.Client(), srv.URL, "show", "A000045")
	if err == nil {
		t.Fatal("expected error for 503 response")
	}
	if !errors.Is(err, errRemoteStatus) {
		t.Errorf("error = %v, want %v", err, errRemoteStatus)
	}
}

func TestCLI(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		code      int
		stdout    string
		stderrHas string
	}{
		{"Help", []string{"help"}, 0, helpText, ""},
		{"HelpTopic", []string{"help", "show"}, 0, commands["show"], ""},
		{"HelpUnknownTopic", []string{"help", "nope"}, 1, "", "unknown help topic"},
		{"HelpExcess", []string{"help", "show", "match"}, 1, "", "unknown help topic"},
		{"TopFlag", []string{"-help"}, 2, "", "Run 'oeis help' for details."},
		{"TopFlagLong", []string{"--help"}, 2, "", "usage: oeis"},
		{"CommandFlag", []string{"search", "-h"}, 2, "", "Run 'oeis help search' for details."},
		{"NoArgs", nil, 1, "", "missing command"},
		{"Unknown", []string{"bogus"}, 1, "", "unknown command"},
		{"MissingOperand", []string{"show"}, 1, "", "missing operand"},
		{"MissingAfterDashes", []string{"match", "--"}, 1, "", "missing operand"},
		{"ExcessShow", []string{"show", "A000001", "A000002"}, 1, "", "one sequence ID"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got, want := cli(tt.args, &stdout, &stderr), tt.code; got != want {
				t.Errorf("cli(%q) = %d, want %d", tt.args, got, want)
			}
			if got, want := stdout.String(), tt.stdout; got != want {
				t.Errorf("stdout = %q, want %q", got, want)
			}
			if tt.stderrHas == "" && stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.stderrHas) {
				t.Errorf("stderr = %q, want substring %q", stderr.String(), tt.stderrHas)
			}
		})
	}
}
