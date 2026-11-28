package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"patel.codes/indexing"
)

type catalog struct {
	root    string
	indexes []*indexing.Index // nearest first
}

func openCatalog(ctx context.Context, root string, stderr io.Writer) (*catalog, error) {
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}
	env, err := readLakeEnv(ctx, root, cache)
	if err != nil {
		return nil, err
	}
	all, err := corpora(root, env)
	if err != nil {
		return nil, err
	}
	cat := &catalog{root: root}
	for _, c := range all {
		if len(c.mods) == 0 {
			if c.kind != "toolchain" {
				fmt.Fprintf(stderr, "leandoc: no built modules for the %s; run `lake build`\n", c.kind)
			}
			continue
		}
		ix, err := openCorpus(ctx, root, cache, env, c, stderr)
		if err != nil {
			cat.Close()
			return nil, fmt.Errorf("%s: %w", c.kind, err)
		}
		cat.indexes = append(cat.indexes, ix)
	}
	return cat, nil
}

func (cat *catalog) Close() error {
	var errs []error
	for _, ix := range cat.indexes {
		errs = append(errs, ix.Close())
	}
	return errors.Join(errs...)
}

func openCorpus(ctx context.Context, root, cache string, env *lakeEnv, c *corpus, stderr io.Writer) (*indexing.Index, error) {
	prefix := filepath.Join(cache, c.kind+"-"+c.id)
	path := prefix + "-" + c.key() + ".db"
	ix, err := indexing.Open(path, LeanTokenizer{})
	if err == nil {
		return ix, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		// An index from another schema is rebuilt.
		fmt.Fprintf(stderr, "leandoc: discarding %s: %v\n", path, err)
	}

	// One process builds; the rest wait for it and then find the index
	// in place.
	lock, err := os.OpenFile(prefix+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	if ix, err := indexing.Open(path, LeanTokenizer{}); err == nil {
		return ix, nil
	}

	if err := buildCorpus(ctx, root, path, env, c, stderr); err != nil {
		return nil, err
	}
	if err := removeOthers(path, prefix+"-*.db"); err != nil {
		return nil, err
	}
	return indexing.Open(path, LeanTokenizer{})
}

func buildCorpus(ctx context.Context, root, path string, env *lakeEnv, c *corpus, stderr io.Writer) error {
	start := time.Now()
	b, err := indexing.Create(path, LeanTokenizer{})
	if err != nil {
		return err
	}
	defer b.Abort()

	names := make([]string, len(c.mods))
	for i, m := range c.mods {
		names[i] = m.name
	}
	files := make(map[string]string)
	var n atomic.Int64
	stop := spin(stderr, func() string {
		return fmt.Sprintf("leandoc: indexing %d %s modules: %d declarations in %s",
			len(c.mods), c.kind, n.Load(), time.Since(start).Round(time.Second))
	})
	err = dump(ctx, root, names, func(d decl) error {
		file, ok := files[d.Module]
		if !ok {
			file = env.sourceOf(root, d.Module)
			files[d.Module] = file
		}
		n.Add(1)
		return b.Add(d.record(file))
	})
	if err == nil {
		err = b.Close()
	}
	stop()
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "leandoc: indexed %d declarations of %d %s modules in %s\n",
		n.Load(), len(c.mods), c.kind, time.Since(start).Round(time.Second))
	return nil
}

func spin(stderr io.Writer, status func() string) (stop func()) {
	f, ok := stderr.(*os.File)
	if !ok {
		return func() {}
	}
	if fi, err := f.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return func() {}
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for i := 0; ; i++ {
			fmt.Fprintf(f, "\r%c %s", `|/-\`[i%4], status())
			select {
			case <-done:
				fmt.Fprint(f, "\r\033[K")
				return
			case <-tick.C:
			}
		}
	})
	return func() {
		close(done)
		wg.Wait()
	}
}

// A value edge says the proof or
// definition mentions the target; a type
// edge says the statement does.
const (
	edgeType  = "type"
	edgeValue = "value"
)

func (d decl) record(file string) indexing.Record {
	r := indexing.Record{
		Name:      d.Name,
		Kind:      d.Kind,
		Signature: d.Statement,
		Docstring: d.Doc,
		File:      file,
		Line:      d.Line,
		EndLine:   d.EndLine,
	}
	if d.Key != d.Name {
		// Lean marks a private name it prints
		// with a dagger; the key says as much.
		r.Key = d.Key
		r.Signature = strings.Replace(d.Statement, d.Name+"✝", d.Name, 1)
	}
	switch d.Kind {
	case "theorem", "def", "instance", "opaque":
		// These have a body by nature, so one
		// that is missing was not loaded.
		r.Unresolved = !d.HasValue
	}
	r.Edges = make([]indexing.Edge, 0, len(d.TypeRefs)+len(d.ValueRefs))
	for _, to := range d.TypeRefs {
		r.Edges = append(r.Edges, indexing.Edge{To: to, Kind: edgeType})
	}
	for _, to := range d.ValueRefs {
		r.Edges = append(r.Edges, indexing.Edge{To: to, Kind: edgeValue})
	}
	return r
}

func (cat *catalog) lookup(name string) (*indexing.Envelope, error) {
	out := &indexing.Envelope{Mode: "miss", Matches: []indexing.Match{}}
	for _, ix := range cat.indexes {
		env, err := ix.Lookup(name)
		if err != nil {
			return nil, err
		}
		out.Matches = append(out.Matches, env.Matches...)
		for _, c := range env.Candidates {
			if !slices.Contains(out.Candidates, c) {
				out.Candidates = append(out.Candidates, c)
			}
		}
	}
	if len(out.Matches) > 0 {
		out.Mode = "exact"
		out.Candidates = nil
		for i := range out.Matches {
			m := &out.Matches[i]
			m.Body = cat.body(m.File, m.Line, m.EndLine)
		}
	}
	return out, nil
}

// search returns the n best matches across every index, or all if n is
// negative.
func (cat *catalog) search(query string, n int) (*indexing.Envelope, error) {
	out := &indexing.Envelope{Mode: "search", Matches: []indexing.Match{}}
	for _, ix := range cat.indexes {
		env, err := ix.SearchN(query, n)
		if err != nil {
			return nil, err
		}
		out.Matches = append(out.Matches, env.Matches...)
	}
	sort.SliceStable(out.Matches, func(i, j int) bool {
		return out.Matches[i].Score > out.Matches[j].Score
	})
	if n >= 0 && len(out.Matches) > n {
		out.Matches = out.Matches[:n]
	}
	return out, nil
}

func (cat *catalog) edges(key string) ([]indexing.Edge, error) {
	for _, ix := range cat.indexes {
		edges, err := ix.Edges(key)
		if err != nil {
			return nil, err
		}
		if len(edges) > 0 {
			return edges, nil
		}
	}
	return []indexing.Edge{}, nil
}
