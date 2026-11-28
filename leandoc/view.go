package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"patel.codes/indexing"
	"patel.codes/render"
)

var (
	//go:embed templates/view.html templates/view.css
	templates embed.FS
	//go:embed templates/view.js
	viewScript string

	viewPage  = template.Must(template.ParseFS(templates, "templates/*"))
	errNoDecl = errors.New("no such declaration")
)

const searchLimit = 30

func view(ctx context.Context, args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("leandoc view", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { usage(stderr) }
	addr := flags.String("addr", "127.0.0.1", "")
	port := flags.Int("port", 8000, "")
	switch err := flags.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case err != nil:
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "leandoc view: unexpected argument %q\n", flags.Arg(0))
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

	ln, err := net.Listen("tcp", net.JoinHostPort(*addr, strconv.Itoa(*port)))
	if err != nil {
		fmt.Fprintf(stderr, "leandoc: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "leandoc: serving %s at http://%s/\n", root, ln.Addr())

	srv := &http.Server{Handler: newViewer(cat).handler()}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "leandoc: %v\n", err)
		return 1
	}
	return 0
}

type node struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Kind       string `json:"kind,omitempty"`
	Known      bool   `json:"known"` // false if referred to but in no index
	Unresolved bool   `json:"unresolved,omitempty"`
}

type link struct {
	node
	Proof     bool `json:"proof"`
	Statement bool `json:"statement"`
}

type detail struct {
	node
	Statement string        `json:"statement"`
	Doc       template.HTML `json:"doc,omitempty"`
	Body      string        `json:"body,omitempty"`
	File      string        `json:"file,omitempty"`
	Line      int           `json:"line,omitempty"`
	Links     []link        `json:"links"`
}

type viewer struct {
	cat *catalog

	// The indexes do not change while open,
	// so links are worked out once.
	mu    sync.Mutex
	links map[string][]link
}

func newViewer(cat *catalog) *viewer {
	return &viewer{cat: cat, links: make(map[string][]link)}
}

func (v *viewer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		err := viewPage.ExecuteTemplate(w, "view.html", struct {
			Stylesheet template.CSS
			Script     template.JS
		}{render.Stylesheet(), template.JS(viewScript)})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, r *http.Request) {
		nodes, err := v.pick(r.FormValue("q"))
		writeJSON(w, nodes, err)
	})
	mux.HandleFunc("GET /api/decl", func(w http.ResponseWriter, r *http.Request) {
		d, err := v.detail(r.FormValue("key"))
		writeJSON(w, d, err)
	})
	mux.HandleFunc("GET /api/graph", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		q := &graphQuery{
			root:       r.Form.Get("root"),
			open:       set(r.Form["open"]),
			pinned:     set(r.Form["pin"]),
			statements: r.Form.Get("statements") != "",
			all:        r.Form.Get("all") != "",
		}
		root, err := v.cat.find(q.root)
		if err != nil {
			writeJSON(w, nil, err)
			return
		}
		g, err := buildGraph(q, nodeOf(root), v.linksOf)
		writeJSON(w, g, err)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, v any, err error) {
	switch {
	case errors.Is(err, errNoDecl):
		http.Error(w, err.Error(), http.StatusNotFound)
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	default:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
}

func set(keys []string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

func nodeOf(m indexing.Match) node {
	n := node{Key: m.Key, Name: m.Name, Kind: m.Kind, Known: true, Unresolved: m.Unresolved}
	if n.Key == "" {
		n.Key = m.Name
	}
	return n
}

func (cat *catalog) find(key string) (indexing.Match, error) {
	for _, ix := range cat.indexes {
		env, err := ix.Lookup(key)
		if err != nil {
			return indexing.Match{}, err
		}
		// Lookup matches names as well as keys.
		for _, m := range env.Matches {
			if nodeOf(m).Key == key {
				return m, nil
			}
		}
	}
	return indexing.Match{}, errNoDecl
}

func (v *viewer) pick(q string) ([]node, error) {
	nodes := []node{}
	q = strings.TrimSpace(q)
	if q == "" {
		return nodes, nil
	}
	seen := make(map[string]bool)
	add := func(matches []indexing.Match) {
		for _, m := range matches {
			if n := nodeOf(m); !seen[n.Key] && len(nodes) < searchLimit {
				seen[n.Key] = true
				nodes = append(nodes, n)
			}
		}
	}
	if isIdentQuery(q) {
		env, err := v.cat.lookup(q)
		if err != nil {
			return nil, err
		}
		add(env.Matches)
		for _, c := range env.Candidates {
			env, err := v.cat.lookup(c)
			if err != nil {
				return nil, err
			}
			add(env.Matches)
		}
	}
	env, err := v.cat.search(q, searchLimit)
	if err != nil {
		return nil, err
	}
	add(env.Matches)
	return nodes, nil
}

func (v *viewer) linksOf(key string) ([]link, error) {
	v.mu.Lock()
	links, ok := v.links[key]
	v.mu.Unlock()
	if ok {
		return links, nil
	}

	edges, err := v.cat.edges(key)
	if err != nil {
		return nil, err
	}
	links = []link{}
	at := make(map[string]int)
	for _, e := range edges {
		i, ok := at[e.To]
		if !ok {
			n := node{Key: e.To, Name: e.To}
			switch m, err := v.cat.find(e.To); {
			case errors.Is(err, errNoDecl):
			case err != nil:
				return nil, err
			default:
				n = nodeOf(m)
			}
			i = len(links)
			at[e.To] = i
			links = append(links, link{node: n})
		}
		switch e.Kind {
		case edgeValue:
			links[i].Proof = true
		case edgeType:
			links[i].Statement = true
		}
	}
	slices.SortStableFunc(links, func(a, b link) int { return strings.Compare(a.Name, b.Name) })

	v.mu.Lock()
	v.links[key] = links
	v.mu.Unlock()
	return links, nil
}

func (v *viewer) detail(key string) (*detail, error) {
	m, err := v.cat.find(key)
	if err != nil {
		return nil, err
	}
	links, err := v.linksOf(key)
	if err != nil {
		return nil, err
	}
	return &detail{
		node:      nodeOf(m),
		Statement: m.Signature,
		Doc:       docHTML(m.Docstring),
		Body:      v.cat.body(m.File, m.Line, m.EndLine),
		File:      m.File,
		Line:      m.Line,
		Links:     links,
	}, nil
}

// docHTML trusts a docstring as it does
// the build that compiled it, and keeps
// its HTML. One whose math render cannot
// read is shown as it was written.
func docHTML(doc string) template.HTML {
	html, err := render.Render(doc)
	if err != nil {
		return template.HTML("<pre>" + template.HTMLEscapeString(doc) + "</pre>")
	}
	return html
}
