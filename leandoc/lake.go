package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type lakeEnv struct {
	libs    []string
	srcs    []string
	sysroot string
}

// lakeConfig lists the files that decide
// what `lake env` prints.
var lakeConfig = []string{
	"lean-toolchain",
	"lake-manifest.json",
	"lakefile.toml",
	"lakefile.lean",
}

// Lake takes most of a second to answer, so readLakeEnv saves the answer in
// cache until the configuration changes.
func readLakeEnv(ctx context.Context, root, cache string) (*lakeEnv, error) {
	h := sha256.New()
	for _, name := range lakeConfig {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		fmt.Fprintf(h, "%s %d\n%s\n", name, len(data), data)
	}
	saved := filepath.Join(cache, "env-"+shortHash(root)+"-"+hex.EncodeToString(h.Sum(nil))[:16])

	out, err := os.ReadFile(saved)
	if err != nil {
		cmd := exec.CommandContext(ctx, "lake", "env", "printenv", "LEAN_PATH", "LEAN_SRC_PATH", "LEAN_SYSROOT")
		cmd.Dir = root
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if out, err = cmd.Output(); err != nil {
			return nil, fmt.Errorf("lake env: %w\n%s", err, bytes.TrimSpace(stderr.Bytes()))
		}
		if err := replaceFiles(saved, out, filepath.Join(cache, "env-"+shortHash(root)+"-*")); err != nil {
			return nil, err
		}
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 3 {
		return nil, fmt.Errorf("lake env: want 3 lines, got %d", len(lines))
	}
	env := &lakeEnv{
		libs:    filepath.SplitList(lines[0]),
		sysroot: lines[2],
	}
	// Lake leaves out the toolchain's own sources.
	srcs := append(filepath.SplitList(lines[1]), filepath.Join(env.sysroot, "src", "lean"))
	seen := make(map[string]bool)
	for _, s := range srcs {
		if !seen[s] {
			seen[s] = true
			env.srcs = append(env.srcs, s)
		}
	}
	return env, nil
}

func replaceFiles(path string, data []byte, pattern string) error {
	// Another process may write path and remove what matches pattern meanwhile.
	tmp := filepath.Join(filepath.Dir(path), fmt.Sprintf("tmp-%d", os.Getpid()))
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return removeOthers(path, pattern)
}

func removeOthers(keep, pattern string) error {
	old, err := filepath.Glob(pattern)
	if err != nil {
		return err
	}
	for _, p := range old {
		if p != keep {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

type module struct {
	name string // dotted, as in an import
	hash string // changes when the build does
}

// A lib that is missing has not been built.
func modulesIn(lib string) ([]module, error) {
	var mods []module
	err := filepath.WalkDir(lib, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == lib && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".olean") {
			return nil
		}
		rel, err := filepath.Rel(lib, strings.TrimSuffix(path, ".olean"))
		if err != nil {
			return err
		}
		// Lake writes the hash of each
		// artifact beside it. Proofs and
		// source positions are in parts that
		// change apart from the .olean. A
		// toolchain ships without hashes, but
		// is never rebuilt in place.
		var hash []byte
		for _, part := range []string{"", ".server", ".private"} {
			h, err := os.ReadFile(path + part + ".hash")
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			hash = append(hash, h...)
		}
		if len(hash) == 0 {
			info, err := d.Info()
			if err != nil {
				return err
			}
			hash = fmt.Appendf(nil, "%d@%d", info.Size(), info.ModTime().UnixNano())
		}
		mods = append(mods, module{
			name: strings.ReplaceAll(rel, string(filepath.Separator), "."),
			hash: string(bytes.TrimSpace(hash)),
		})
		return nil
	})
	sort.Slice(mods, func(i, j int) bool { return mods[i].name < mods[j].name })
	return mods, err
}

// A corpus is the set of modules that share one index.
type corpus struct {
	kind string // "toolchain", "packages", or "project"
	id   string
	mods []module
}

func (c *corpus) key() string {
	h := sha256.New()
	fmt.Fprintf(h, "dump %d\n", dumpVersion)
	for _, m := range c.mods {
		fmt.Fprintf(h, "%s %s\n", m.name, m.hash)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// corpora returns the corpora in the order lookups prefer
// them: nearest first.
func corpora(root string, env *lakeEnv) ([]*corpus, error) {
	project := &corpus{kind: "project", id: shortHash(root)}
	packages := &corpus{kind: "packages", id: shortHash(root)}
	toolchain := &corpus{kind: "toolchain", id: shortHash(env.sysroot)}
	seen := make(map[string]bool)
	for _, lib := range env.libs {
		mods, err := modulesIn(lib)
		if err != nil {
			return nil, err
		}
		c := project
		switch {
		case within(env.sysroot, lib):
			c = toolchain
		case within(filepath.Join(root, ".lake", "packages"), lib) || !within(root, lib):
			c = packages
		}
		for _, m := range mods {
			// The first library on the path is
			// the one an import of the name
			// would load.
			if !seen[m.name] {
				seen[m.name] = true
				c.mods = append(c.mods, m)
			}
		}
	}
	return []*corpus{project, packages, toolchain}, nil
}

func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// sourceOf returns the source file of module name,
// relative to root when inside it, or "" if no source
// root has it.
func (env *lakeEnv) sourceOf(root, name string) string {
	rel := filepath.Join(strings.Split(name, ".")...) + ".lean"
	for _, src := range env.srcs {
		path := filepath.Join(src, rel)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if within(root, path) {
			path, _ = filepath.Rel(root, path)
		}
		return path
	}
	return ""
}
