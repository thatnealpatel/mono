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
	"time"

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

func view(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("leandoc view", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {}
	addr := flags.String("addr", "127.0.0.1", "")
	port := flags.Int("port", 8000, "")
	switch err := flags.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		help(stdout)
		return 0
	case err != nil:
		usage(stderr)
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

// A link is a ref as a node: proof and type say which list of refs
// has its key.
type link struct {
	node
	Proof bool `json:"proof"`
	Type  bool `json:"type"`
}

// A detail is a match of decl with what a page shows beside it.
type detail struct {
	indexing.Match
	HTML  template.HTML `json:"html,omitempty"` // the docstring, rendered
	Links []link        `json:"links"`
}

// declAnswer is the answer of decl, with details for matches.
type declAnswer struct {
	Mode       string   `json:"mode"`
	Matches    []detail `json:"matches"`
	Candidates []string `json:"candidates,omitempty"`
}

// A jump is what a page holds: what
// /api/graph is asked for, and the
// selection.
type jump struct {
	Root       string   `json:"root"`
	Open       []string `json:"open"`
	Pin        []string `json:"pin"`
	Statements bool     `json:"statements"`
	All        bool     `json:"all"`
	Select     string   `json:"select"`
	Reveal     []string `json:"reveal,omitempty"`
}

type jumped struct {
	Pages int    `json:"pages"`
	View  *jump  `json:"view"`
	Graph *graph `json:"graph"`
}

type viewer struct {
	cat  *catalog
	born int64 // tells this viewer's event ids from an earlier viewer's

	// The indexes do not change while open,
	// so these are worked out once.
	mu    sync.Mutex
	nodes map[string]node
	links map[string][]link

	jmu   sync.Mutex
	seq   int
	last  *jump
	pages map[chan struct{}]bool
}

func newViewer(cat *catalog) *viewer {
	return &viewer{
		cat:   cat,
		born:  time.Now().UnixNano(),
		nodes: make(map[string]node),
		links: make(map[string][]link),
		pages: make(map[chan struct{}]bool),
	}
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
		limit := searchLimit
		if s := r.FormValue("limit"); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 {
				writeStatus(w, http.StatusBadRequest, nil, fmt.Errorf("limit %q is not a positive number", s))
				return
			}
			limit = n
		}
		env, err := v.pick(r.FormValue("q"), limit)
		writeJSON(w, env, err)
	})
	mux.HandleFunc("GET /api/decl", func(w http.ResponseWriter, r *http.Request) {
		a, err := v.decl(r.FormValue("key"))
		if err == nil && a.Mode == "miss" {
			writeStatus(w, http.StatusNotFound, a, nil)
			return
		}
		writeJSON(w, a, err)
	})
	mux.HandleFunc("GET /api/graph", func(w http.ResponseWriter, r *http.Request) {
		q, err := graphParams(r)
		if err != nil {
			writeJSON(w, nil, err)
			return
		}
		g, err := v.graph(q)
		writeJSON(w, g, err)
	})
	mux.HandleFunc("POST /api/jump", func(w http.ResponseWriter, r *http.Request) {
		var j jump
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&j); err != nil {
			writeStatus(w, http.StatusBadRequest, nil, err)
			return
		}
		g, err := v.resolve(&j)
		if err != nil {
			writeJSON(w, nil, err)
			return
		}
		writeJSON(w, &jumped{Pages: v.send(&j), View: &j, Graph: g}, nil)
	})
	mux.HandleFunc("GET /api/events", v.events)
	return mux
}

// A paramError is a parameter view cannot read.
type paramError struct{ msg string }

func (e *paramError) Error() string { return e.msg }

// An undrawnError is a selection the view does not draw.
type undrawnError struct{ key string }

func (e *undrawnError) Error() string { return "select " + e.key + " is not drawn in the view" }

// graphParams reads the query of /api/graph. A parameter it does not
// know, or cannot read, is an error: the graph of some other view
// would pass for the one asked for.
func graphParams(r *http.Request) (*graphQuery, error) {
	if err := r.ParseForm(); err != nil {
		return nil, &paramError{err.Error()}
	}
	q := &graphQuery{root: r.Form.Get("root"), open: set(r.Form["open"]), pinned: set(r.Form["pin"])}
	for name, values := range r.Form {
		var flag *bool
		switch name {
		case "root":
			if len(values) > 1 {
				return nil, &paramError{"root is given more than once"}
			}
			continue
		case "open", "pin":
			continue
		case "statements":
			flag = &q.statements
		case "all":
			flag = &q.all
		default:
			return nil, &paramError{"unknown parameter " + name}
		}
		on, err := strconv.ParseBool(values[len(values)-1])
		if err != nil {
			return nil, &paramError{fmt.Sprintf("%s=%s is not 1 or 0", name, values[len(values)-1])}
		}
		*flag = on
	}
	return q, nil
}

// graph lays out the view q asks for. Each key of q must be a
// declaration, so that a key misspelled, or two given as one, is not
// taken for a node with nothing to draw.
func (v *viewer) graph(q *graphQuery) (*graph, error) {
	root, err := v.cat.find(q.root)
	if err != nil {
		return nil, err
	}
	for _, ks := range []map[string]bool{q.open, q.pinned} {
		for _, key := range keys(ks) {
			if err := v.known(key); err != nil {
				return nil, err
			}
		}
	}
	return buildGraph(q, nodeOf(root), v.linksOf)
}

func (v *viewer) known(key string) error {
	n, err := v.node(key)
	if err != nil {
		return err
	}
	if !n.Known {
		return fmt.Errorf("%w: %s", errNoDecl, key)
	}
	return nil
}

// writeJSON answers with v, or with err as {"error": ...} under the
// status that fits it, so that every answer of /api can be piped to jq.
func writeJSON(w http.ResponseWriter, v any, err error) {
	var (
		lost    *unreachedError
		undrawn *undrawnError
		param   *paramError
	)
	status := http.StatusOK
	switch {
	case errors.Is(err, errNoDecl):
		status = http.StatusNotFound
	case errors.As(err, &param):
		status = http.StatusBadRequest
	case errors.As(err, &lost), errors.As(err, &undrawn):
		status = http.StatusUnprocessableEntity
	case err != nil:
		status = http.StatusInternalServerError
	}
	writeStatus(w, status, v, err)
}

func writeStatus(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		v = struct {
			Error string `json:"error"`
		}{err.Error()}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// resolve lays out the view j asks for and leaves
// in j what a page is to hold.
func (v *viewer) resolve(j *jump) (*graph, error) {
	q := &graphQuery{
		root:       j.Root,
		open:       set(j.Open),
		pinned:     set(j.Pin),
		statements: j.Statements,
		all:        j.All,
	}
	if _, err := v.cat.find(j.Root); err != nil {
		return nil, err
	}
	for _, key := range j.Reveal {
		if err := v.known(key); err != nil {
			return nil, err
		}
	}
	if err := q.reveal(j.Reveal, v.linksOf); err != nil {
		return nil, err
	}
	g, err := v.graph(q)
	if err != nil {
		return nil, err
	}
	switch {
	case j.Select == "" && len(j.Reveal) > 0:
		j.Select = j.Reveal[0]
	case j.Select == "":
		j.Select = j.Root
	case !slices.ContainsFunc(g.Nodes, func(n graphNode) bool { return n.Key == j.Select }):
		return nil, &undrawnError{j.Select}
	}
	j.Open, j.Pin, j.Reveal = keys(q.open), keys(q.pinned), nil
	return g, nil
}

func (v *viewer) send(j *jump) int {
	v.jmu.Lock()
	defer v.jmu.Unlock()
	v.seq++
	v.last = j
	for wake := range v.pages {
		select {
		case wake <- struct{}{}:
		default: // already due to look
		}
	}
	return len(v.pages)
}

// events streams jumps to a page. A page just opened is sent the
// last jump as "last", to take only if it has no view of its own.
// A page that lost the stream says what it heard last, and is sent
// a jump only if it missed one.
func (v *viewer) events(w http.ResponseWriter, r *http.Request) {
	wake := make(chan struct{}, 1)
	v.jmu.Lock()
	v.pages[wake] = true
	v.jmu.Unlock()
	defer func() {
		v.jmu.Lock()
		delete(v.pages, wake)
		v.jmu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	flush := http.NewResponseController(w).Flush
	heard := r.Header.Get("Last-Event-ID")
	name := "last"
	if heard != "" {
		name = "jump"
	}
	for {
		v.jmu.Lock()
		id, j := strconv.FormatInt(v.born, 36)+"."+strconv.Itoa(v.seq), v.last
		v.jmu.Unlock()
		if j != nil && id != heard {
			data, _ := json.Marshal(j)
			fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", id, name, data)
			heard = id
		}
		name = "jump"
		if flush() != nil {
			return
		}
		select {
		case <-wake:
		case <-r.Context().Done():
			return
		}
	}
}

func keys(m map[string]bool) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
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
	return indexing.Match{}, fmt.Errorf("%w: %s", errNoDecl, key)
}

// pick answers as query does, with the n best matches. A name leads
// with the declarations that have it, then those that share its last
// component.
func (v *viewer) pick(q string, n int) (*indexing.Envelope, error) {
	out := &indexing.Envelope{Mode: "search", Matches: []indexing.Match{}}
	q = strings.TrimSpace(q)
	if q == "" {
		return out, nil
	}
	seen := make(map[string]bool)
	add := func(matches []indexing.Match) {
		for _, m := range matches {
			if key := nodeOf(m).Key; !seen[key] && len(out.Matches) < n {
				seen[key] = true
				// As in a match of query.
				m.Docstring, m.Score = "", 0
				out.Matches = append(out.Matches, m)
			}
		}
	}
	if !strings.ContainsAny(q, " \t\n\r") {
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
	env, err := v.cat.search(q, n, false)
	if err != nil {
		return nil, err
	}
	add(env.Matches)
	return out, nil
}

func (v *viewer) node(key string) (node, error) {
	v.mu.Lock()
	n, ok := v.nodes[key]
	v.mu.Unlock()
	if ok {
		return n, nil
	}

	m, err := v.cat.find(key)
	switch {
	case errors.Is(err, errNoDecl):
		n = node{Key: key, Name: key}
	case err != nil:
		return node{}, err
	default:
		n = nodeOf(m)
	}

	v.mu.Lock()
	v.nodes[key] = n
	v.mu.Unlock()
	return n, nil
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
			n, err := v.node(e.To)
			if err != nil {
				return nil, err
			}
			i = len(links)
			at[e.To] = i
			links = append(links, link{node: n})
		}
		switch e.Kind {
		case edgeValue:
			links[i].Proof = true
		case edgeType:
			links[i].Type = true
		}
	}
	slices.SortStableFunc(links, func(a, b link) int { return strings.Compare(a.Name, b.Name) })

	v.mu.Lock()
	v.links[key] = links
	v.mu.Unlock()
	return links, nil
}

// decl answers as the decl command does for symbol, a name or a key.
func (v *viewer) decl(symbol string) (*declAnswer, error) {
	env, err := v.cat.lookup(symbol)
	if err != nil {
		return nil, err
	}
	a := &declAnswer{Mode: env.Mode, Matches: []detail{}, Candidates: env.Candidates}
	for _, m := range env.Matches {
		links, err := v.linksOf(nodeOf(m).Key)
		if err != nil {
			return nil, err
		}
		m.Body = v.cat.body(m.File, m.Line, m.EndLine)
		d := detail{Match: m, Links: links}
		if m.Docstring != "" {
			d.HTML = docHTML(m.Docstring)
		}
		a.Matches = append(a.Matches, d)
	}
	return a, nil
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
