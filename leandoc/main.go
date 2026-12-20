package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(cli(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func cli(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var dir string
	changeDir := len(args) > 0 && args[0] == "-C"
	if changeDir {
		if len(args) == 1 {
			return invalid(stderr, "", "-C needs a directory")
		}
		dir, args = args[1], args[2:]
	}
	if len(args) == 0 {
		return invalid(stderr, "", "no command")
	}
	command := args[0]
	if isHelpFlag(command) {
		usage(stderr, "")
		return 2
	}
	if _, ok := topics[command]; ok && command != "view" {
		for _, a := range args[1:] {
			if a == "--" {
				break
			}
			if isHelpFlag(a) {
				usage(stderr, command)
				return 2
			}
		}
	}
	var answer func(cat *catalog) error
	var projectOnly bool
	switch command {
	case "help":
		return helpCommand(args[1:], stdout, stderr)
	case "view":
		addr, port, status := viewFlags(args[1:], stderr)
		if status != 0 {
			return status
		}
		answer = func(cat *catalog) error { return view(ctx, cat, addr, port, stderr) }
	case "query":
		words, project, err := queryWords(args[1:])
		if err != nil {
			return invalid(stderr, command, err.Error())
		}
		if len(words) == 0 {
			return invalid(stderr, command, "no query")
		}
		projectOnly = project
		answer = func(cat *catalog) error {
			return writeQuery(stdout, cat, strings.Join(words, " "))
		}
	case "decl":
		if len(args) != 2 {
			return invalid(stderr, command, "want one SYMBOL")
		}
		answer = func(cat *catalog) error { return writeDecl(stdout, cat, args[1]) }
	case "refs":
		if len(args) != 3 || (args[1] != "to" && args[1] != "from") {
			return invalid(stderr, command, "want to|from SYMBOL")
		}
		answer = func(cat *catalog) error { return writeRefs(stdout, cat, args[1], args[2]) }
	default:
		return invalid(stderr, "", fmt.Sprintf("unknown command %q", command))
	}
	if changeDir {
		if err := os.Chdir(dir); err != nil {
			fmt.Fprintf(stderr, "leandoc: %v\n", err)
			return 1
		}
	}

	root, err := projectRoot()
	if err != nil {
		fmt.Fprintf(stderr, "leandoc: %v\n", err)
		return 1
	}
	cat, err := openCatalog(ctx, root, projectOnly, stderr)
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

func isHelpFlag(a string) bool {
	return a == "-h" || a == "-help" || a == "--help"
}

// Each topic selects sections of doc.go by heading.
var topics = map[string][]string{
	"query": {"Searching"},
	"decl":  {"Reading a declaration"},
	"refs":  {"Following references"},
	"view":  {"Drawing a proof", "Reference: routes of view", "Security"},
}

// documentation strips the comment
// markers from the opening comment of
// doc.go.
func documentation() string {
	var b strings.Builder
	for line := range strings.Lines(doc) {
		text, ok := strings.CutPrefix(line, "//")
		if !ok {
			break
		}
		b.WriteString(strings.TrimPrefix(text, " "))
	}
	return b.String()
}

func helpCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, documentation())
		return 0
	}
	headings, ok := topics[args[0]]
	if len(args) != 1 || !ok {
		fmt.Fprintf(stderr, "leandoc: unknown help topic %q\nRun 'leandoc help' for details.\n", strings.Join(args, " "))
		return 1
	}
	fmt.Fprintf(stdout, "%s\n\n", synopsis(args[0]))
	var show bool
	for line := range strings.Lines(documentation()) {
		if heading, ok := strings.CutPrefix(line, "# "); ok {
			show = slices.Contains(headings, strings.TrimSpace(heading))
		}
		if show {
			fmt.Fprint(stdout, line)
		}
	}
	return 0
}

// The first indented block of doc.go
// lists the command lines.
func synopsis(command string) string {
	var lines []string
	for line := range strings.Lines(doc) {
		text, ok := strings.CutPrefix(line, "//\t")
		if !ok {
			if len(lines) > 0 {
				break
			}
			continue
		}
		if command == "" || strings.Contains(text, "] "+command+" ") {
			lines = append(lines, strings.TrimSpace(text))
		}
	}
	return strings.Join(lines, "\n       ")
}

func usage(w io.Writer, command string) {
	fmt.Fprintln(w, "usage:", synopsis(command))
	fmt.Fprintf(w, "Run '%s' for details.\n", strings.TrimSpace("leandoc help "+command))
}

// invalid reports a command line that cannot be answered.
func invalid(w io.Writer, command, msg string) int {
	fmt.Fprintf(w, "%s: %s\n", strings.TrimSpace("leandoc "+command), msg)
	usage(w, command)
	return 1
}

// queryWords returns the words of a query and whether it is of the
// project alone. An argument that starts with "-" is a flag; after
// "--" every argument is a word.
func queryWords(args []string) (words []string, project bool, err error) {
	for i, a := range args {
		switch {
		case a == "--":
			return append(words, args[i+1:]...), project, nil
		case a == "-project" || a == "--project":
			project = true
		case strings.HasPrefix(a, "-"):
			return nil, false, fmt.Errorf("unknown flag %s", a)
		default:
			words = append(words, a)
		}
	}
	return words, project, nil
}

// The matches are in order, best first, and the order is the answer:
// a score says nothing more to a caller.
func writeQuery(w io.Writer, cat *catalog, query string) error {
	env, err := cat.search(query, -1)
	if err != nil {
		return err
	}
	for i := range env.Matches {
		env.Matches[i].Score = 0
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
