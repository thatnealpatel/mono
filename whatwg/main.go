// Package main implements a thin-wrapper
// around the WHATWG spec that enables
// deterministic traversal of the spec in
// JSON output.
//
// The upstream https://html.spec.whatwg.org
// is checked at most once per day based
// on the etag that is saved.
//
// On reasonably fast consumer hardware, the
// parsing of the entire spec is O(10ms) to
// O(100ms) obviating the need for an type of
// caching.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"iter"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
)

var (
	cacheDir   string
	httpClient = &http.Client{Timeout: 30 * time.Second}
)

func main() {
	os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr))
}

// cli runs whatwg with args and returns the exit status.
// Help and argument validation happen before any cache
// or network access.
func cli(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "whatwg: missing command\n"+briefUsage)
		return 1
	}
	sub, rest := args[0], args[1:]
	if sub == "help" {
		return helpCmd(rest, stdout, stderr)
	}
	if isHelpFlag(sub) {
		fmt.Fprint(stderr, briefUsage)
		return 2
	}
	cmd, ok := commands[sub]
	if !ok {
		fmt.Fprintf(stderr, "whatwg: unknown command %q\n%s", sub, briefUsage)
		return 1
	}
	if len(rest) > 0 && isHelpFlag(rest[0]) {
		fmt.Fprintf(stderr, "usage: whatwg %s\nRun 'whatwg help %s' for details.\n", cmd.synopsis, sub)
		return 2
	}
	var run func() error
	if sub == "algo" {
		fs := flag.NewFlagSet("whatwg algo", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		list := fs.Bool("list", false, "")
		// -list was accepted anywhere before --.
		for i, arg := range rest {
			if arg == "--" {
				break
			}
			if arg == "-list" && i > 0 {
				rest = append([]string{"-list"}, slices.Delete(rest, i, i+1)...)
				break
			}
		}
		if err := fs.Parse(rest); err != nil {
			if err == flag.ErrHelp {
				fmt.Fprintf(stderr, "usage: whatwg %s\nRun 'whatwg help algo' for details.\n", cmd.synopsis)
				return 2
			}
			fmt.Fprintf(stderr, "whatwg: %v\nusage: whatwg %s\n", err, cmd.synopsis)
			return 1
		}
		switch {
		case *list && fs.NArg() > 0:
			fmt.Fprintf(stderr, "whatwg: algo -list takes no operands\nusage: whatwg %s\n", cmd.synopsis)
			return 1
		case *list:
			run = whatwgAlgoList
		case fs.NArg() == 0:
			fmt.Fprintf(stderr, "whatwg: algo: missing <name-or-id>\nusage: whatwg %s\n", cmd.synopsis)
			return 1
		default:
			q := strings.Join(fs.Args(), " ")
			run = func() error { return whatwgAlgoShow(q) }
		}
	} else {
		ops := rest
		if len(ops) > 0 && ops[0] == "--" {
			ops = ops[1:]
		}
		// state joins multi-word names; the rest take one
		// operand.
		if len(ops) == 0 || (sub != "state" && len(ops) > 1) {
			fmt.Fprintf(stderr, "usage: whatwg %s\n", cmd.synopsis)
			return 1
		}
		switch sub {
		case "section":
			run = func() error { return whatwgSection(ops[0]) }
		case "state":
			q := strings.Join(ops, " ")
			run = func() error { return whatwgState(q) }
		case "element":
			run = func() error { return whatwgElement(ops[0]) }
		case "anchor":
			run = func() error { return whatwgAnchor(ops[0]) }
		}
	}

	cacheDir = os.Getenv("WHATWG_CACHE_DIR")
	if cacheDir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		cacheDir = filepath.Join(base, "whatwg")
	}
	if err := run(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func isHelpFlag(s string) bool {
	return s == "-h" || s == "-help" || s == "--help"
}

type command struct {
	synopsis string
	doc      string
}

var commands = map[string]command{
	"section": {"section <secno>", `Print a section by section number as JSON: secno, title,
size_bytes, and children (secno, title, size_bytes).

  whatwg section 13.2.5
`},
	"state": {"state <name-or-secno>", `Print a tokenizer state (section 13.2.5.x) as JSON with its
kind ("switch" or "steps") and, for switch states, its rules.
The name may be a title, an id, or a title without " state";
multiple words are joined with spaces.

  whatwg state 13.2.5.1
  whatwg state data
`},
	"element": {"element <name>", `Print element parsing properties as JSON: element, secno,
content_model, tokenizer_state, content_attributes.

  whatwg element template
`},
	"algo": {"algo -list | <name-or-id>", `List algorithm blocks or print one.

Flags:
  -list   print every algorithm block as one JSON object per
          line (secno, anchor, name); takes no operands.

Without -list, <name-or-id> is an anchor, a name, or a secno;
extra words are joined with spaces. Output is JSON including
the block's raw HTML. Use "--" to end flags.

  whatwg algo -list
  whatwg algo "parse error"
`},
	"anchor": {"anchor <slug>", `Print the fragment at #slug as JSON (anchor, html). A leading
"#" is accepted.

  whatwg anchor parsing-main-inbody
`},
}

const briefUsage = "usage: whatwg <command> [args]\nRun 'whatwg help' for details.\n"

const usage = `usage: whatwg <command> [args]

Traverse the WHATWG HTML spec, printing JSON on stdout.
The spec is cached and rechecked at most once a day;
WHATWG_CACHE_DIR overrides the cache directory.

Commands:
  section <secno>         print a section by secno (e.g. 13.2.5)
  state <name-or-secno>   print tokenizer state switch
  element <name>          element parsing properties
  algo -list | <name-or-id>
                          list algorithm blocks (-list) or print one
  anchor <slug>           print fragment at #slug
  help [command]          print this help or help for a command

Run 'whatwg help <command>' for details.
`

// helpCmd implements "whatwg help [command]".
func helpCmd(args []string, stdout, stderr io.Writer) int {
	switch len(args) {
	case 0:
		fmt.Fprint(stdout, usage)
		return 0
	case 1:
		if c, ok := commands[args[0]]; ok {
			fmt.Fprintf(stdout, "usage: whatwg %s\n\n%s", c.synopsis, c.doc)
			return 0
		}
		fmt.Fprintf(stderr, "whatwg: unknown help topic %q\nRun 'whatwg help' for details.\n", args[0])
	default:
		fmt.Fprintf(stderr, "whatwg: help: too many arguments\n")
	}
	return 1
}

func whatwgSection(secno string) error {
	doc, err := specDoc()
	if err != nil {
		return err
	}
	start := findHeadingBySecno(doc, secno)
	if start == nil {
		return fmt.Errorf("section %q not found", secno)
	}
	return whatwgSectionJSON(secno, start)
}

const specURL = "https://html.spec.whatwg.org/"

func specFile() string { return filepath.Join(cacheDir, "spec.html") }
func etagFile() string { return filepath.Join(cacheDir, "etag") }

func ensureSpec() error {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	var etag string
	if info, err := os.Stat(etagFile()); err == nil {
		if time.Since(info.ModTime()) < 24*time.Hour {
			return nil
		}
		b, err := os.ReadFile(etagFile())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("reading etag: %w", err)
		}
		etag = strings.TrimSpace(string(b))
	}
	resp, err := httpClient.Head(specURL)
	if err != nil {
		if _, serr := os.Stat(specFile()); serr == nil {
			fmt.Fprintln(os.Stderr, "whatwg: update check failed, using cached spec")
			return nil
		}
		return fmt.Errorf("checking spec: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("checking spec: HTTP %s", resp.Status)
	}
	remoteEtag := resp.Header.Get("ETag")
	if etag != "" && remoteEtag == etag {
		if err := os.Chtimes(etagFile(), time.Time{}, time.Now()); err != nil {
			return fmt.Errorf("touching etag: %w", err)
		}
		return nil
	}
	fmt.Fprintf(os.Stderr, "whatwg: updating spec ... ")
	dlResp, err := httpClient.Get(specURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR")
		return fmt.Errorf("fetching spec: %w", err)
	}
	defer dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, dlResp.Status)
		return fmt.Errorf("fetching spec: HTTP %s", dlResp.Status)
	}
	f, err := os.Create(specFile())
	if err != nil {
		return err
	}
	n, err := io.Copy(f, dlResp.Body)
	if closeErr := f.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(specFile()) // ignore error
		fmt.Fprintln(os.Stderr, "ERROR")
		return fmt.Errorf("writing spec: %w", err)
	}
	if newEtag := dlResp.Header.Get("ETag"); newEtag != "" {
		if err := os.WriteFile(etagFile(), []byte(newEtag), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "whatwg: writing etag: %v\n", err)
		}
	}
	fmt.Fprintf(os.Stderr, "OK (%d bytes)\n", n)
	return nil
}

func specDoc() (*html.Node, error) {
	if err := ensureSpec(); err != nil {
		return nil, err
	}
	f, err := os.Open(specFile())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return html.Parse(f)
}

func findHeadingBySecno(doc *html.Node, target string) *html.Node {
	for h := range eachHeading(doc) {
		if h.Secno == target {
			return h.node
		}
	}
	return nil
}

func eachHeading(doc *html.Node) iter.Seq[heading] {
	return func(yield func(heading) bool) {
		for n := range doc.Descendants() {
			if _, ok := headingLevel(n); !ok {
				continue
			}
			if attr(n, "id") == "" {
				continue
			}
			if !yield(extractHeading(n)) {
				return
			}
		}
	}
}

type heading struct {
	Level int    `json:"level"`
	ID    string `json:"id"`
	Secno string `json:"secno,omitempty"`
	Title string `json:"title"`
	node  *html.Node
}

func headingLevel(n *html.Node) (int, bool) {
	if n == nil || n.Type != html.ElementNode {
		return 0, false
	}
	if len(n.Data) == 2 && n.Data[0] == 'h' && n.Data[1] >= '1' && n.Data[1] <= '6' {
		return int(n.Data[1] - '0'), true
	}
	return 0, false
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func extractHeading(n *html.Node) heading {
	lvl, _ := headingLevel(n)
	h := heading{Level: lvl, ID: attr(n, "id"), node: n}
	var dfnText, trailing strings.Builder
	for c := range n.ChildNodes() {
		switch {
		case isElement(c, "span") && slices.Contains(strings.Fields(attr(c, "class")), "secno"):
			h.Secno = collapseSpace(textOf(c))
		case isElement(c, "dfn"):
			if dfnText.Len() == 0 {
				dfnText.WriteString(textOf(c))
			}
		case isElement(c, "a") && slices.Contains(strings.Fields(attr(c, "class")), "self-link"):
		case c.Type == html.TextNode:
			trailing.WriteString(c.Data)
		case c.Type == html.ElementNode:
			trailing.WriteString(textOf(c))
		}
	}
	title := collapseSpace(dfnText.String())
	if title == "" {
		title = collapseSpace(trailing.String())
	}
	h.Title = title
	return h
}

func isElement(n *html.Node, name string) bool {
	return n != nil && n.Type == html.ElementNode && n.Data == name
}

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func textOf(n *html.Node) string {
	var b strings.Builder
	for d := range n.Descendants() {
		if d.Type == html.TextNode {
			b.WriteString(d.Data)
		}
	}
	return b.String()
}

type sectionJSON struct {
	Secno     string         `json:"secno"`
	Title     string         `json:"title"`
	SizeBytes int            `json:"size_bytes"`
	Children  []sectionChild `json:"children"`
}

type sectionChild struct {
	Secno     string `json:"secno"`
	Title     string `json:"title"`
	SizeBytes int    `json:"size_bytes"`
}

type countingWriter struct{ n int64 }

func (w *countingWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}

func whatwgSectionJSON(secno string, start *html.Node) error {
	h := extractHeading(start)
	out := sectionJSON{Secno: h.Secno, Title: h.Title}
	var cw countingWriter
	bw := bufio.NewWriter(&cw)
	if err := html.Render(bw, start); err != nil {
		return fmt.Errorf("rendering section: %w", err)
	}
	parentLevel := h.Level
	var childStart *html.Node
	var childHeading heading
	for n := start.NextSibling; n != nil; n = n.NextSibling {
		if lvl, ok := headingLevel(n); ok {
			s := extractHeading(n).Secno
			if s != "" && !isDescendantSecno(s, secno) {
				break
			}
			if childStart != nil {
				out.Children = append(out.Children, sectionChild{
					Secno:     childHeading.Secno,
					Title:     childHeading.Title,
					SizeBytes: sectionSize(childStart, n),
				})
			}
			if lvl == parentLevel+1 {
				childStart = n
				childHeading = extractHeading(n)
			} else {
				childStart = nil
			}
		}
		if err := html.Render(bw, n); err != nil {
			return fmt.Errorf("rendering section: %w", err)
		}
	}
	if childStart != nil {
		out.Children = append(out.Children, sectionChild{
			Secno:     childHeading.Secno,
			Title:     childHeading.Title,
			SizeBytes: sectionSize(childStart, nil),
		})
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("flushing section: %w", err)
	}
	out.SizeBytes = int(cw.n)
	return printJSON(out)
}

func isDescendantSecno(child, parent string) bool {
	return child == parent || strings.HasPrefix(child, parent+".")
}

func sectionSize(start, end *html.Node) int {
	var cw countingWriter
	bw := bufio.NewWriter(&cw)
	for n := start; n != nil && n != end; n = n.NextSibling {
		if err := html.Render(bw, n); err != nil {
			// countingWriter never errors; this is defensive.
			return int(cw.n)
		}
	}
	if err := bw.Flush(); err != nil {
		return int(cw.n)
	}
	return int(cw.n)
}

func renderHTML(n *html.Node) string {
	var b strings.Builder
	// strings.Builder.Write never errors, but don't discard.
	if err := html.Render(&b, n); err != nil {
		return b.String()
	}
	return b.String()
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

type switchRule struct {
	Conditions  []string `json:"conditions"`
	Prose       string   `json:"prose"`
	Refs        []string `json:"refs,omitempty"`
	InfraRefs   []string `json:"infra_refs,omitempty"`
	ParseErrors []string `json:"parse_errors,omitempty"`
}

func whatwgState(query string) error {
	doc, err := specDoc()
	if err != nil {
		return err
	}
	h, ok := findStateHeading(doc, query)
	if !ok {
		return fmt.Errorf("state %q not found", query)
	}
	body, isSwitch := findStateBody(h.node)
	if body == nil {
		return fmt.Errorf("state %q has no algorithm block", query)
	}
	rules := []switchRule{}
	if isSwitch {
		rules = parseSwitchDL(body)
	}
	out := struct {
		heading
		Kind  string       `json:"kind"`
		Rules []switchRule `json:"rules"`
	}{h, kindOf(isSwitch), rules}
	return printJSON(out)
}

func findStateHeading(doc *html.Node, query string) (heading, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	qTrim := strings.TrimSuffix(q, " state")
	const tokSecnoPrefix = "13.2.5."
	for h := range eachHeading(doc) {
		if !strings.HasPrefix(h.Secno, tokSecnoPrefix) {
			continue
		}
		idLower := strings.ToLower(h.ID)
		titleLower := strings.ToLower(h.Title)
		titleTrim := strings.TrimSuffix(titleLower, " state")
		if h.Secno == query ||
			idLower == q ||
			titleLower == q ||
			titleTrim == qTrim ||
			idLower == q+"-state" {
			return h, true
		}
	}
	return heading{}, false
}

func findStateBody(h *html.Node) (body *html.Node, isSwitch bool) {
	var algo *html.Node
	for n := range followingNodes(h) {
		if _, ok := headingLevel(n); ok {
			break
		}
		if isElement(n, "dl") && slices.Contains(strings.Fields(attr(n, "class")), "switch") {
			return n, true
		}
		if algo == nil && isElement(n, "div") && hasAttr(n, "data-algorithm") {
			algo = n
		}
	}
	return algo, false
}

func followingNodes(start *html.Node) iter.Seq[*html.Node] {
	return func(yield func(*html.Node) bool) {
		n := start
		for {
			if n.FirstChild != nil {
				n = n.FirstChild
			} else {
				for n != nil && n.NextSibling == nil {
					n = n.Parent
				}
				if n == nil {
					return
				}
				n = n.NextSibling
			}
			if !yield(n) {
				return
			}
		}
	}
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func parseSwitchDL(dl *html.Node) []switchRule {
	var rules []switchRule
	var pending []string
	for c := range dl.ChildNodes() {
		switch {
		case isElement(c, "dt"):
			pending = append(pending, collapseSpace(textOf(c)))
		case isElement(c, "dd"):
			rules = append(rules, switchRule{
				Conditions:  pending,
				Prose:       collapseSpace(textOf(c)),
				Refs:        hashHrefs(c),
				InfraRefs:   infraHrefs(c),
				ParseErrors: parseErrorNames(c),
			})
			pending = nil
		}
	}
	return rules
}

func hashHrefs(root *html.Node) []string {
	var out []string
	seen := map[string]bool{}
	for n := range root.Descendants() {
		if !isElement(n, "a") {
			continue
		}
		if h := attr(n, "href"); strings.HasPrefix(h, "#") {
			id := h[1:]
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

func infraHrefs(root *html.Node) []string {
	const prefix = "https://infra.spec.whatwg.org/#"
	var out []string
	seen := map[string]bool{}
	for n := range root.Descendants() {
		if !isElement(n, "a") {
			continue
		}
		if h := attr(n, "href"); strings.HasPrefix(h, prefix) {
			id := strings.TrimPrefix(h, prefix)
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

func parseErrorNames(root *html.Node) []string {
	var out []string
	seen := map[string]bool{}
	for n := range root.Descendants() {
		if !isElement(n, "a") {
			continue
		}
		h := attr(n, "href")
		if !strings.HasPrefix(h, "#parse-error-") {
			continue
		}
		name := strings.TrimPrefix(h, "#parse-error-")
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func kindOf(isSwitch bool) string {
	if isSwitch {
		return "switch"
	}
	return "steps"
}

type algoRecord struct {
	Secno  string `json:"secno,omitempty"`
	Anchor string `json:"anchor"`
	Name   string `json:"name"`
	node   *html.Node
}

func whatwgAlgoList() error {
	doc, err := specDoc()
	if err != nil {
		return err
	}
	algos := scanAlgos(doc)
	bw := bufio.NewWriter(os.Stdout)
	defer bw.Flush()
	enc := json.NewEncoder(bw)
	for _, a := range algos {
		if err := enc.Encode(a); err != nil {
			return err
		}
	}
	return nil
}

func scanAlgos(doc *html.Node) []algoRecord {
	var out []algoRecord
	var section heading
	var dfnID, dfnText string
	var haveDfn bool
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		if _, ok := headingLevel(n); ok && attr(n, "id") != "" {
			section = extractHeading(n)
			dfnID, dfnText, haveDfn = "", "", false
			continue
		}
		if isElement(n, "dfn") {
			dfnID = attr(n, "id")
			dfnText = collapseSpace(textOf(n))
			haveDfn = true
			continue
		}
		if isElement(n, "div") && hasAttr(n, "data-algorithm") {
			anchor, name := dfnID, dfnText
			if !haveDfn {
				anchor = section.ID
				name = section.Title + " (§)"
			} else if anchor == "" {
				anchor = section.ID
			}
			if anchor == "" {
				anchor = "-"
			}
			out = append(out, algoRecord{
				Secno:  section.Secno,
				Anchor: anchor,
				Name:   name,
				node:   n,
			})
		}
	}
	return out
}

// whatwgAlgoShow returns raw HTML:
// algorithm blocks have varied internal
// structure (nested lists, conditionals,
// prose) that resists useful decomposition.
func whatwgAlgoShow(query string) error {
	doc, err := specDoc()
	if err != nil {
		return err
	}
	algos := scanAlgos(doc)
	q := strings.ToLower(strings.TrimSpace(query))
	qTrim := strings.TrimSuffix(q, " (§)")
	for _, a := range algos {
		anchorLower := strings.ToLower(a.Anchor)
		nameLower := strings.ToLower(a.Name)
		nameTrim := strings.TrimSuffix(nameLower, " (§)")
		if anchorLower == q || nameLower == q || nameTrim == qTrim || a.Secno == query {
			return printJSON(struct {
				Secno  string `json:"secno,omitempty"`
				Anchor string `json:"anchor"`
				Name   string `json:"name"`
				HTML   string `json:"html"`
			}{a.Secno, a.Anchor, a.Name, renderHTML(a.node)})
		}
	}
	return fmt.Errorf("algorithm %q not found", query)
}

// whatwgAnchor returns raw HTML: anchors
// point to arbitrary spec elements whose
// structure varies too widely to decompose.
func whatwgAnchor(slug string) error {
	slug = strings.TrimPrefix(slug, "#")
	doc, err := specDoc()
	if err != nil {
		return err
	}
	n := findAnchor(doc, slug)
	if n == nil {
		return fmt.Errorf("anchor %q not found", slug)
	}
	return printJSON(struct {
		Anchor string `json:"anchor"`
		HTML   string `json:"html"`
	}{slug, renderHTML(n)})
}

func findAnchor(doc *html.Node, slug string) *html.Node {
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && attr(n, "id") == slug {
			return n
		}
	}
	return nil
}
