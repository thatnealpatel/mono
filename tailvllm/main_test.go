package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRunVLLM(t *testing.T) {
	dir := t.TempDir()
	const child = `#!/bin/sh
set -eux
[ "${TS_AUTHKEY+x}" != x ]
[ "${HF_HUB_CACHE+x}" != x ]
[ "$HF_HOME" = /dev/shm/hf ]
[ "$1" = serve ]
[ "$2" = org/model ]
exit 42
`
	if err := os.WriteFile(filepath.Join(dir, "vllm"), []byte(child), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("TS_AUTHKEY", "test-key")
	t.Setenv("HF_HUB_CACHE", "/disk")
	if got := runVLLM(t.Context(), []string{"org/model"}); got != 42 {
		t.Fatalf("runVLLM returned %d, want child exit status 42", got)
	}
}
