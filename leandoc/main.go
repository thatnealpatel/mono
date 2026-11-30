package main

import (
	"context"
	_ "embed"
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

//go:embed doc.go
var doc string

func usage(w io.Writer) {
	for line := range strings.Lines(doc) {
		text, ok := strings.CutPrefix(line, "//")
		if !ok {
			return
		}
		fmt.Fprint(w, strings.TrimPrefix(text, " "))
	}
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

// A refs answer names the key it resolved SYMBOL to, so that empty
// lists say the declaration is there and has no references.
type refsAnswer struct {
	Mode  string   `json:"mode"`
	Key   string   `json:"key"`
	Proof []string `json:"proof"`
	Type  []string `json:"type"`
}

type refsMiss struct {
	Mode       string   `json:"mode"`
	Candidates []string `json:"candidates"`
}

func writeRefs(w io.Writer, cat *catalog, dir, symbol string) error {
	key, candidates, err := cat.resolve(symbol)
	if err != nil {
		return err
	}
	if key == "" {
		return json.NewEncoder(w).Encode(refsMiss{"miss", candidates})
	}
	refs := refsAnswer{"refs", key, []string{}, []string{}}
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
