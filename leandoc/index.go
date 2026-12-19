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
	project *indexing.Index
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
			if c.kind == "project" {
				fmt.Fprintln(stderr, "leandoc: no built modules for the project; run `lake build`")
			}
			continue
		}
		ix, err := openCorpus(ctx, root, cache, env, c, stderr)
		if err != nil {
			cat.Close()
			return nil, fmt.Errorf("%s: %w", c.kind, err)
		}
		cat.indexes = append(cat.indexes, ix)
		if c.kind == "project" {
			cat.project = ix
		}
	}
	return cat, nil
}

func (cat *catalog) Close() {
	for _, ix := range cat.indexes {
		ix.Close()
	}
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

	// Even unrelated cold indexes compete for the same memory.
	lock, err := os.OpenFile(filepath.Join(cache, "build.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	for first := true; ; first = false {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != nil && err != syscall.EWOULDBLOCK {
			return nil, err
		}
		// Our index may be ready even if another build has the lock.
		if ix, err := indexing.Open(path, LeanTokenizer{}); err == nil {
			return ix, nil
		}
		if err == nil {
			break
		}
		if first {
			fmt.Fprintln(stderr, "leandoc: waiting for another index build")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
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
	fmt.Fprintf(stderr, "leandoc: indexing %d %s modules\n", len(c.mods), c.kind)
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
	// Lean makes a declaration such as X.eq_def in whichever module
	// first needs it, so modules that cannot be imported together
	// can each have made the same one.
	made := make(map[string]bool)
	var n atomic.Int64
	stop := spin(stderr, func() string {
		return fmt.Sprintf("leandoc: indexing %d %s modules: %d declarations in %s",
			len(c.mods), c.kind, n.Load(), time.Since(start).Round(time.Second))
	})
	err = dump(ctx, root, names, func(d decl) error {
		if d.Source != d.Module {
			if made[d.Key] {
				return nil
			}
			made[d.Key] = true
		}
		file, ok := files[d.Source]
		if !ok {
			file = env.sourceOf(root, d.Source)
			files[d.Source] = file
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
	}
	return out, nil
}

// resolve returns the key symbol stands for: symbol itself if it is a
// key, or the key of the one declaration it names. Failing both, the
// key is empty and candidates are the keys that share the name, or
// the candidates of a lookup that missed.
func (cat *catalog) resolve(symbol string) (key string, candidates []string, err error) {
	env, err := cat.lookup(symbol)
	if err != nil {
		return "", nil, err
	}
	candidates = []string{}
	for _, m := range env.Matches {
		k := m.Key
		if k == "" {
			k = m.Name
		}
		if k == symbol {
			return k, nil, nil
		}
		if !slices.Contains(candidates, k) {
			candidates = append(candidates, k)
		}
	}
	if len(candidates) == 1 {
		return candidates[0], nil, nil
	}
	return "", append(candidates, env.Candidates...), nil
}

// search returns the n best matches across every index, or all if n is
// negative.
// search ranks the declarations of every index together, or of the
// project alone.
func (cat *catalog) search(query string, n int, project bool) (*indexing.Envelope, error) {
	if project {
		return indexing.Search(query, n, cat.project)
	}
	return indexing.Search(query, n, cat.indexes...)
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
