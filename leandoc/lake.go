package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

// checkPackages rejects a fresh checkout before
// lake env can clone the dependencies that another
// checkout already built.
func checkPackages(root string, data []byte) error {
	var manifest struct {
		PackagesDir string
		Packages    []struct{ Name, Type string }
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return fmt.Errorf("lake-manifest.json: %w", err)
	}
	dir := manifest.PackagesDir
	if dir == "" {
		dir = ".lake/packages"
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	for _, pkg := range manifest.Packages {
		if pkg.Type != "git" {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, pkg.Name)); errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s is missing %s; build here or use -C to select a built checkout", root, pkg.Name)
		} else if err != nil {
			return err
		}
	}
	return nil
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
		if name == "lake-manifest.json" && err == nil {
			if err := checkPackages(root, data); err != nil {
				return nil, err
			}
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
	path string // compiled .olean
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
		mods = append(mods, module{
			path: path,
			name: strings.ReplaceAll(rel, string(filepath.Separator), "."),
		})
		return nil
	})
	sort.Slice(mods, func(i, j int) bool { return mods[i].name < mods[j].name })
	return mods, err
}

// moduleHash identifies the compiled
// declaration, its proof, and its source
// positions. A restored hash may lack
// leading zeroes.
func moduleHash(path string) (string, error) {
	var hash string
	for _, part := range []string{"", ".server", ".private"} {
		h, err := os.ReadFile(path + part + ".hash")
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if len(h) != 0 {
			hash += part + ":" + strings.TrimLeft(strings.TrimSpace(string(h)), "0") + ";"
		}
	}
	if hash == "" {
		// Toolchains ship without hashes.
		// Don't share a timestamp match across
		// checkouts.
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s:%d@%d", path, info.Size(), info.ModTime().UnixNano()), nil
	}
	// A generated declaration can take its lines from an import even when
	// this module's own output is unchanged.
	data, err := os.ReadFile(strings.TrimSuffix(path, ".olean") + ".trace")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	var trace struct {
		DepHash string `json:"depHash"`
	}
	if json.Unmarshal(data, &trace) == nil {
		hash += trace.DepHash
	}
	return hash, nil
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

// libraries groups modules by their first
// import component in search path order.
// Two libraries can define the same name,
// so dump imports them apart.
func libraries(mods []module) [][]module {
	var groups [][]module
	index := make(map[string]int)
	for _, m := range mods {
		name, _, _ := strings.Cut(m.name, ".")
		i, ok := index[name]
		if !ok {
			i = len(groups)
			index[name] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], m)
	}
	return groups
}

// corpora returns the corpora in the order lookups prefer
// them: nearest first.
func corpora(root string, env *lakeEnv, projectOnly bool) ([]*corpus, error) {
	toolchain := &corpus{kind: "toolchain", id: shortHash(env.sysroot)}
	project := &corpus{kind: "project", id: toolchain.id}
	packages := &corpus{}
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
			if seen[m.name] {
				continue
			}
			seen[m.name] = true
			if projectOnly && c != project {
				continue
			}
			m.hash, err = moduleHash(m.path)
			if err != nil {
				return nil, err
			}
			c.mods = append(c.mods, m)
		}
	}
	if projectOnly {
		return []*corpus{project}, nil
	}
	// Building mk_all alongside Mathlib must
	// not invalidate Mathlib.
	all := []*corpus{project}
	for _, mods := range libraries(packages.mods) {
		all = append(all, &corpus{kind: "packages", id: toolchain.id, mods: mods})
	}
	return append(all, toolchain), nil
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
