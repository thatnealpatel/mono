package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

//go:embed templates/dump.lean
var dumpSource []byte

// dumpVersion is part of every index key.
// Bump it when dump.lean, the records
// made from its output, or the terms
// LeanTokenizer makes of them change
// meaning.
const dumpVersion = 5

type decl struct {
	Name      string   `json:"name"`
	Key       string   `json:"key"`
	Kind      string   `json:"kind"`
	Module    string   `json:"module"` // has the declaration
	Source    string   `json:"source"` // has its lines
	Statement string   `json:"statement"`
	Doc       string   `json:"doc"`
	Line      int      `json:"line"`
	EndLine   int      `json:"endLine"`
	HasValue  bool     `json:"hasValue"`
	TypeRefs  []string `json:"typeRefs"`
	ValueRefs []string `json:"valueRefs"`
}

// dump calls emit with each declaration of mods, one call at a time.
func dump(ctx context.Context, root string, mods []string, emit func(decl) error) error {
	dir, err := os.MkdirTemp("", "leandoc-dump-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	script := filepath.Join(dir, "dump.lean")
	if err := os.WriteFile(script, dumpSource, 0o644); err != nil {
		return err
	}

	// Two libraries may define the same
	// name, so only modules of one import
	// together.
	groups := make(map[string][]string)
	var order []string
	for _, m := range mods {
		lib, _, _ := strings.Cut(m, ".")
		if groups[lib] == nil {
			order = append(order, lib)
		}
		groups[lib] = append(groups[lib], m)
	}
	list := filepath.Join(dir, "modules")
	for _, lib := range order {
		if err := runDump(ctx, root, script, list, groups[lib], emit); err != nil {
			return err
		}
	}
	return nil
}

func runDump(ctx context.Context, root, script, list string, mods []string, emit func(decl) error) error {
	if err := os.WriteFile(list, []byte(strings.Join(mods, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "lake", "env", "lean", "--run", script, list)
	cmd.Dir = root
	// lake env runs lean as a child, which outlives lake
	// unless the group is killed.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	// Lean reports errors in the program itself on stdout.
	var emitErr error
	var stray string
	lines := bufio.NewScanner(stdout)
	lines.Buffer(make([]byte, 1<<20), 1<<30)
	for lines.Scan() {
		var d decl
		if err := json.Unmarshal(lines.Bytes(), &d); err != nil {
			if len(stray) < 2000 {
				stray += lines.Text() + "\n"
			}
			continue
		}
		if emitErr = emit(d); emitErr != nil {
			break
		}
	}
	if emitErr == nil {
		emitErr = lines.Err()
	}
	if emitErr != nil {
		// Nobody reads the pipe now, so the
		// process would block writing to it.
		_ = cmd.Cancel()
	}
	waitErr := cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case emitErr != nil:
		return emitErr
	case waitErr == nil && stray == "":
		return nil
	}
	msg := strings.TrimSpace(stray + stderr.String())
	// Even modules of one library can define the same name. Lean fails during
	// import, before printing any records. Split only then.
	if len(mods) > 1 && strings.Contains(msg, "environment already contains") {
		mid := len(mods) / 2
		if err := runDump(ctx, root, script, list, mods[:mid], emit); err != nil {
			return err
		}
		return runDump(ctx, root, script, list, mods[mid:], emit)
	}
	if waitErr == nil {
		waitErr = errors.New("unexpected output")
	}
	return fmt.Errorf("dump %s and %d more modules: %w\n%s", mods[0], len(mods)-1, waitErr, msg)
}
