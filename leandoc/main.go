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

	"patel.codes/indexing"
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
	switch args[0] {
	case "help", "-h", "--help":
		usage(stderr)
		return 0
	case "view":
		return view(ctx, args[1:], stderr)
	}

	var verbose bool
	if args[0] == "-v" {
		verbose = true
		args = args[1:]
		if len(args) == 0 {
			usage(stderr)
			return 2
		}
	}
	query := strings.Join(args, " ")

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

	if err := run(stdout, cat, query, verbose); err != nil {
		fmt.Fprintf(stderr, "leandoc: %v\n", err)
		return 1
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage: leandoc [-C DIR] [-v] <query...>
       leandoc [-C DIR] view [-addr ADDRESS] [-port PORT]
       leandoc help

Exact-name lookup and BM25 search over the built
declarations of a Lean project, its
packages, and its toolchain, as a JSON envelope.
The project is the working directory, or DIR.

A single whitespace-free token is an exact lookup.
Anything else is a ranked search. Search results are
never truncated; pipe through jq.

An exact match lists the keys its proof and its
statement mention as proof_refs and type_refs, each
a query to pass back unchanged. "unresolved": true
means the proof was not loaded, so proof_refs says
nothing.

Statements, docs, and locations come from the
compiled modules, so only what lake build has
built is found. The first query after a build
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
	leandoc Nat.add_comm
	leandoc List.map
	leandoc group homomorphism
	leandoc view -port 9001
	curl -d '{"root": "Nat.add_comm", "reveal": ["Nat.succ_add"]}' localhost:8000/api/jump

flags:
  -C      project root, given first (default: working directory)
  -v      include BM25 score in output
  -addr   address view listens on (default: 127.0.0.1)
  -port   port view listens on (default: 8000)

environment:
  LEANDOC_CACHE_DIR   index cache location (default: ~/.cache/leandoc)
  LEANDOC_JOBS        indexing processes (default: half the processors)
`)
}

func isIdentQuery(q string) bool {
	return !strings.ContainsAny(q, " \t\n\r")
}

func run(w io.Writer, cat *catalog, query string, verbose bool) error {
	var env *indexing.Envelope
	var err error
	if isIdentQuery(query) {
		env, err = cat.lookup(query)
	} else {
		env, err = cat.search(query, -1)
		if err == nil && !verbose {
			for i := range env.Matches {
				env.Matches[i].Score = 0
			}
		}
	}
	if err != nil {
		return err
	}
	if env.Mode != "exact" {
		return json.NewEncoder(w).Encode(env)
	}
	matches := make([]exactMatch, len(env.Matches))
	for i, m := range env.Matches {
		x := &matches[i]
		x.Match = m
		x.Body = cat.body(m.File, m.Line, m.EndLine)
		edges, err := cat.edges(nodeOf(m).Key)
		if err != nil {
			return err
		}
		for _, e := range edges {
			switch e.Kind {
			case edgeValue:
				x.ProofRefs = append(x.ProofRefs, e.To)
			case edgeType:
				x.TypeRefs = append(x.TypeRefs, e.To)
			}
		}
	}
	return json.NewEncoder(w).Encode(struct {
		Mode    string       `json:"mode"`
		Matches []exactMatch `json:"matches"`
	}{env.Mode, matches})
}

type exactMatch struct {
	indexing.Match
	ProofRefs []string `json:"proof_refs,omitempty"`
	TypeRefs  []string `json:"type_refs,omitempty"`
}
