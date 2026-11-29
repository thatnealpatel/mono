// Package main implements leandoc, an exact-name
// and BM25 search tool over the declarations of
// a Lean project, its packages, and
// its toolchain, as the project's build has them.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(cli(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func cli(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "-C" {
		if len(args) == 1 {
			usage(stderr)
			return 2
		}
		if err := os.Chdir(args[1]); err != nil {
			fmt.Fprintf(stderr, "leandoc: %v\n", err)
			return 1
		}
		args = args[2:]
	}
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	var answer func(cat *catalog) error
	switch args[0] {
	case "help", "-h", "--help":
		usage(stderr)
		return 0
	case "view":
		return view(ctx, args[1:], stderr)
	case "query":
		words := args[1:]
		verbose := len(words) > 0 && words[len(words)-1] == "-v"
		if verbose {
			words = words[:len(words)-1]
		}
		if len(words) > 0 {
			answer = func(cat *catalog) error {
				return writeQuery(stdout, cat, strings.Join(words, " "), verbose)
			}
		}
	case "decl":
		if len(args) == 2 {
			answer = func(cat *catalog) error { return writeDecl(stdout, cat, args[1]) }
		}
	case "refs":
		if len(args) == 3 && (args[1] == "to" || args[1] == "from") {
			answer = func(cat *catalog) error { return writeRefs(stdout, cat, args[1], args[2]) }
		}
	}
	if answer == nil {
		usage(stderr)
		return 2
	}

	root, err := projectRoot()
	if err != nil {
		fmt.Fprintf(stderr, "leandoc: %v\n", err)
		return 1
	}
	cat, err := openCatalog(ctx, root, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "leandoc: index: %v\n", err)
		return 1
	}
	defer cat.Close()

	if err := answer(cat); err != nil {
		fmt.Fprintf(stderr, "leandoc: %v\n", err)
		return 1
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage: leandoc [-C DIR] query QUERY... [-v]
       leandoc [-C DIR] decl SYMBOL
       leandoc [-C DIR] refs to|from SYMBOL
       leandoc [-C DIR] view [-addr ADDRESS] [-port PORT]
       leandoc help

Answers questions about the built declarations of
a Lean project, its packages, and its toolchain,
as JSON. The project is the working directory, or
DIR.

query is a BM25 search. Its results are never
truncated; pipe through jq.

decl looks a name up exactly: its statement,
docstring, location, and body. "unresolved": true
means the proof was not loaded, so refs from it
says nothing.

refs from lists the keys that the proof and the
statement of SYMBOL mention, as proof and type.
refs to lists the declarations of the project whose
proofs and whose statements mention SYMBOL;
packages and the toolchain are not searched. Each
key is a SYMBOL to pass back unchanged.

Statements, docs, and locations come from the
compiled modules, so only what lake build has
built is found. The first command after a build
indexes what changed; indexing a dependency the
size of Mathlib takes a few minutes.

leandoc view serves a page that draws what a proof
uses: pick a theorem, see the declarations its proof
term mentions, and expand any of them in place.
The address of the page holds the view, so a view
is a link and Back undoes a change to one.

An agent shows a view on every open page by posting
it to /api/jump as JSON: root, the keys to open and
to pin, statements, all, and select, which are what
/api/graph is asked with. Keys listed under reveal
are brought into view by opening a shortest path
to each from the root. The answer is the view as
worked out, its graph, and the number of pages.

examples:
	leandoc query group homomorphism
	leandoc decl Nat.add_comm
	leandoc refs from Nat.add_comm
	leandoc refs to Nat.add_comm
	leandoc view -port 8000
	curl -d '{"root": "Nat.add_comm", "reveal": ["Nat.succ_add"]}' localhost:8000/api/jump

flags:
  -C      project root, given first (default: working directory)
  -v      include BM25 scores, given last
  -addr   address view listens on (default: 127.0.0.1)
  -port   port view listens on (default: 8000)

environment:
  LEANDOC_CACHE_DIR   index cache location (default: ~/.cache/leandoc)
`)
}

func writeQuery(w io.Writer, cat *catalog, query string, verbose bool) error {
	env, err := cat.search(query, -1)
	if err != nil {
		return err
	}
	if !verbose {
		for i := range env.Matches {
			env.Matches[i].Score = 0
		}
	}
	return json.NewEncoder(w).Encode(env)
}

func writeDecl(w io.Writer, cat *catalog, name string) error {
	env, err := cat.lookup(name)
	if err != nil {
		return err
	}
	for i := range env.Matches {
		m := &env.Matches[i]
		m.Body = cat.body(m.File, m.Line, m.EndLine)
	}
	return json.NewEncoder(w).Encode(env)
}

func writeRefs(w io.Writer, cat *catalog, dir, key string) error {
	refs := struct {
		Proof []string `json:"proof"`
		Type  []string `json:"type"`
	}{[]string{}, []string{}}
	switch dir {
	case "from":
		edges, err := cat.edges(key)
		if err != nil {
			return err
		}
		for _, e := range edges {
			switch e.Kind {
			case edgeValue:
				refs.Proof = append(refs.Proof, e.To)
			case edgeType:
				refs.Type = append(refs.Type, e.To)
			}
		}
	case "to":
		if cat.project == nil {
			break
		}
		proof, err := cat.project.Sources(key, edgeValue)
		if err != nil {
			return err
		}
		typ, err := cat.project.Sources(key, edgeType)
		if err != nil {
			return err
		}
		refs.Proof = append(refs.Proof, proof...)
		refs.Type = append(refs.Type, typ...)
	}
	return json.NewEncoder(w).Encode(refs)
}
