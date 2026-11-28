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
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

//go:embed templates/dump.lean
var dumpSource []byte

// dumpVersion is part of every index key.
// Bump it when dump.lean or the records
// made from its output change meaning.
const dumpVersion = 1

type decl struct {
	Name      string   `json:"name"`
	Key       string   `json:"key"`
	Kind      string   `json:"kind"`
	Module    string   `json:"module"`
	Statement string   `json:"statement"`
	Doc       string   `json:"doc"`
	Line      int      `json:"line"`
	EndLine   int      `json:"endLine"`
	HasValue  bool     `json:"hasValue"`
	TypeRefs  []string `json:"typeRefs"`
	ValueRefs []string `json:"valueRefs"`
}

// With fewer than shardModules to a
// process, importing costs more than
// printing.
const shardModules = 250

// A dump process holds a few gigabytes
// when it imports something the size of
// Mathlib, so the default leaves half
// the processors idle.
func dumpJobs() int {
	if n, err := strconv.Atoi(os.Getenv("LEANDOC_JOBS")); err == nil && n > 0 {
		return n
	}
	return max(1, runtime.NumCPU()/2)
}

type dumpTask struct {
	mods          []string
	shard, shards int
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
	jobs := dumpJobs()
	var tasks []dumpTask
	for _, lib := range order {
		tasks = append(tasks, shardTasks(groups[lib], jobs)...)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu      sync.Mutex // guards tasks, running, first, nextID, and emit
		cond    = sync.NewCond(&mu)
		running int
		first   error
		nextID  int
		wg      sync.WaitGroup
	)
	fail := func(err error) {
		if first == nil {
			first = err
			cancel()
		}
	}
	for range jobs {
		wg.Go(func() {
			for {
				mu.Lock()
				for len(tasks) == 0 && running > 0 && first == nil {
					cond.Wait()
				}
				if len(tasks) == 0 || first != nil {
					mu.Unlock()
					cond.Broadcast()
					return
				}
				t := tasks[0]
				tasks = tasks[1:]
				running++
				nextID++
				list := filepath.Join(dir, fmt.Sprintf("modules-%d", nextID))
				mu.Unlock()

				err := runDump(ctx, root, script, list, t, func(d decl) error {
					mu.Lock()
					defer mu.Unlock()
					if first != nil {
						return first
					}
					return emit(d)
				})

				mu.Lock()
				running--
				var clash *clashError
				switch {
				case err == nil:
				case errors.As(err, &clash) && len(t.mods) > 1:
					// Even one library can hold modules
					// that define the same name, such
					// as two programs. A clash fails
					// every shard, so only the first
					// one splits.
					if t.shard == 0 {
						half := len(t.mods) / 2
						tasks = append(tasks, shardTasks(t.mods[:half], jobs)...)
						tasks = append(tasks, shardTasks(t.mods[half:], jobs)...)
					}
				default:
					fail(err)
				}
				mu.Unlock()
				cond.Broadcast()
			}
		})
	}
	wg.Wait()
	return first
}

func shardTasks(mods []string, jobs int) []dumpTask {
	shards := min(jobs, 1+len(mods)/shardModules)
	tasks := make([]dumpTask, shards)
	for i := range tasks {
		tasks[i] = dumpTask{mods: mods, shard: i, shards: shards}
	}
	return tasks
}

type clashError struct{ msg string }

func (e *clashError) Error() string { return e.msg }

func runDump(ctx context.Context, root, script, list string, t dumpTask, emit func(decl) error) error {
	if err := os.WriteFile(list, []byte(strings.Join(t.mods, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "lake", "env", "lean", "--run", script, list,
		strconv.Itoa(t.shard), strconv.Itoa(t.shards))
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
	if strings.Contains(msg, "environment already contains") {
		return &clashError{msg}
	}
	if waitErr == nil {
		waitErr = errors.New("unexpected output")
	}
	return fmt.Errorf("dump %s and %d more modules: %w\n%s", t.mods[0], len(t.mods)-1, waitErr, msg)
}
