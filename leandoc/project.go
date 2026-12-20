package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"patel.codes/indexing"
)

// projectKeys replaces the local artifact hash of
// each project module with the identity of the
// inputs read by the documentation extractor. Lean
// loads private proof bodies even across ordinary
// imports. A change there can alter a reference
// without changing the importer's depHash.
func projectKeys(project, packages *corpus) error {
	if len(project.mods) == 0 {
		return nil
	}
	base := sha256.New()
	fmt.Fprintf(base, "project records 1 %s %d\n", project.id, dumpVersion)
	// The same external environment renders
	// all misses, independent of which
	// project modules happen to be missing
	// in this invocation.
	for _, m := range packages.mods {
		if m.name == "Mathlib" {
			project.mathlib = true
		}
		fmt.Fprintf(base, "%s %s %s\n", m.name, m.hash, m.ir)
	}
	names := make(map[string]int, len(project.mods))
	imports := make([][]string, len(project.mods))
	for i, m := range project.mods {
		names[m.name] = i
		deps, err := directImports(m.path)
		if err != nil {
			// A standalone .olean need not have a
			// language-server index. In that case
			// require the entire set to match, not
			// a guessed closure.
			fmt.Fprintln(base, "fallback")
			for _, m := range project.mods {
				fmt.Fprintf(base, "%s %s %s\n", m.name, m.hash, m.ir)
			}
			imports = nil
			break
		}
		imports[i] = deps
	}
	prefix := base.Sum(nil)
	keys := make([]string, len(project.mods))
	var visit func(int) error
	visit = func(i int) error {
		if keys[i] == "-" {
			return fmt.Errorf("cyclic compiled imports at %s", project.mods[i].name)
		}
		if keys[i] != "" {
			return nil
		}
		keys[i] = "-"
		h := sha256.New()
		h.Write(prefix)
		m := project.mods[i]
		fmt.Fprintf(h, "%s %s %s\n", m.name, m.hash, m.ir)
		if imports != nil {
			for _, dep := range imports[i] {
				if j, ok := names[dep]; ok {
					if err := visit(j); err != nil {
						return err
					}
					h.Write([]byte(keys[j]))
				}
			}
		}
		keys[i] = hex.EncodeToString(h.Sum(nil))
		return nil
	}
	for i := range project.mods {
		if err := visit(i); err != nil {
			return err
		}
		project.mods[i].hash = keys[i]
	}
	return nil
}

// directImports reads the import names recorded by
// Lean, not the source.
func directImports(path string) ([]string, error) {
	data, err := os.ReadFile(strings.TrimSuffix(path, ".olean") + ".ilean")
	if err != nil {
		return nil, err
	}
	// Lean puts the array of [module,
	// flags...] tuples after the decls
	// object, before the much larger
	// references. Include the closing
	// brace: a declaration can itself be
	// named directImports.
	var rows [][]any
	if _, tail, ok := bytes.Cut(data, []byte(`},"directImports":`)); ok {
		if err := json.NewDecoder(bytes.NewReader(tail)).Decode(&rows); err != nil {
			return nil, err
		}
	} else {
		var v struct{ DirectImports [][]any }
		if err := json.Unmarshal(data, &v); err != nil {
			return nil, err
		}
		rows = v.DirectImports
	}
	if rows == nil {
		return nil, fmt.Errorf("missing directImports")
	}
	var names []string
	for _, row := range rows {
		if len(row) == 0 {
			return nil, fmt.Errorf("empty import")
		}
		name, ok := row[0].(string)
		if !ok {
			return nil, fmt.Errorf("missing module name")
		}
		names = append(names, name)
	}
	return names, nil
}

// buildProject extracts only the cold part of a selection. The write
// transaction starts after Lean exits and the inputs have been rechecked.
func (cat *catalog) buildProject(ctx context.Context, store *indexing.Store, c *corpus, missing []string, stderr io.Writer) error {
	records := make(map[string][]indexing.Record, len(missing))
	for _, key := range missing {
		records[key] = nil
	}
	owners := make(map[string]string, len(missing))
	var mods []module
	for _, m := range c.mods {
		if _, ok := records[m.hash]; ok {
			mods = append(mods, m)
			owners[m.name] = m.hash
		}
	}
	start := time.Now()
	fmt.Fprintf(stderr, "leandoc: indexing %d of %d project modules\n", len(mods), len(c.mods))
	args := []string{"--project"}
	if c.mathlib {
		args = append(args, "Mathlib")
	}
	count := 0
	err := dump(ctx, cat.root, mods, args, func(d decl) error {
		key, ok := owners[d.Module]
		if !ok {
			return fmt.Errorf("unexpected module %q", d.Module)
		}
		r := d.record()
		r.Shared = d.Source != d.Module
		records[key] = append(records[key], r)
		count++
		return nil
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := corpora(cat.root, cat.env, true)
	if err != nil {
		return err
	}
	if !slices.Equal(c.mods, current[0].mods) {
		return fmt.Errorf("project changed during indexing; retry after the build")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := store.Publish(records); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "leandoc: indexed %d declarations of %d project modules in %s\n", count, len(mods), time.Since(start).Round(time.Second))
	return nil
}
