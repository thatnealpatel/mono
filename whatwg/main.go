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
	"log"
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
	log.SetFlags(0)

	if help(os.Args[1:], os.Stderr) {
		return
	}

	cacheDir = os.Getenv("WHATWG_CACHE_DIR")
	if cacheDir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			log.Fatal(err)
		}
		cacheDir = filepath.Join(base, "whatwg")
	}

	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	sub := args[0]
	rest := args[1:]

	var err error
	switch sub {
	case "section":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "usage: whatwg section <secno>")
			os.Exit(2)
		}
		err = whatwgSection(rest[0])
	case "state":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "usage: whatwg state <name-or-secno>")
			os.Exit(2)
		}
		err = whatwgState(strings.Join(rest, " "))
	case "element":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "usage: whatwg element <name>")
			os.Exit(2)
		}
		err = whatwgElement(rest[0])
	case "algo":
		fs := flag.NewFlagSet("whatwg "+sub, flag.ExitOnError)
		list := fs.Bool("list", false, "list mode")
		var reordered []string
		for _, a := range rest {
			if a == "-list" {
				reordered = append([]string{a}, reordered...)
			} else {
				reordered = append(reordered, a)
			}
		}
		fs.Parse(reordered)
		if *list {
			err = whatwgAlgoList()
		} else if fs.NArg() == 0 {
			fmt.Fprintln(os.Stderr, "usage: whatwg algo [-list] <name-or-id>")
			os.Exit(2)
		} else {
			err = whatwgAlgoShow(strings.Join(fs.Args(), " "))
		}
	case "anchor":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "usage: whatwg anchor <slug>")
			os.Exit(2)
		}
		err = whatwgAnchor(rest[0])
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const usage = `usage: whatwg <command> [args]

  section <secno>         print a section by secno (e.g. 13.2.5)
  state <name-or-secno>   print tokenizer state switch
  element <name>          element parsing properties
  algo -list              list algorithm blocks
  algo <name-or-id>       print one algorithm block
  anchor <slug>           print fragment at #slug
  help                    print this usage
`

// help reports whether args ask for usage,
// printing it to w if they do.
func help(args []string, w io.Writer) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(w, usage)
		return true
	}
	return false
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
