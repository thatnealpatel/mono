// Package main implements a dual-mode client for
// Erdos problem metadata and upstream fetching.
//
// When RETRIEVAL_HOST is set, list and search POST
// the retrieval wire format to $RETRIEVAL_HOST/erdos.
// Otherwise they use patel.codes/retrieval locally.
//
// The fetch command always hits erdosproblems.com
// directly. The LaTeX endpoint response is tokenized
// using golang.org/x/net/html, and a 'fetched'
// tombstone prevents each problem from being queried
// upstream more than once per day.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
	"patel.codes/retrieval"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

func main() {
	os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr))
}

// cli runs erdos with args (excluding the program
// name) and returns the exit status. Help and argument
// validation happen before any setup, I/O, or network.
func cli(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, briefUsage)
		return 1
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "-h", "-help", "--help":
		fmt.Fprint(stderr, briefUsage)
		return 2
	case "help":
		return cmdHelp(rest, stdout, stderr)
	}
	if _, ok := commandHelp[cmd]; !ok {
		fmt.Fprintf(stderr, "erdos: unknown command %q\nRun 'erdos help' for details.\n", cmd)
		return 1
	}

	if len(rest) > 0 {
		switch rest[0] {
		case "-h", "-help", "--help":
			fmt.Fprintf(stderr, "%s\nRun 'erdos help %s' for details.\n", synopsis(cmd), cmd)
			return 2
		case "--":
			rest = rest[1:]
		}
	}

	var run func() error
	switch cmd {
	case "list":
		if len(rest) > 0 {
			return usageErr(stderr, cmd, "unexpected argument %q", rest[0])
		}
		run = cmdList
	case "search":
		if len(rest) == 0 {
			return usageErr(stderr, cmd, "missing query")
		}
		run = func() error { return cmdSearch(strings.Join(rest, " ")) }
	case "fetch":
		if len(rest) == 0 {
			return usageErr(stderr, cmd, "missing problem number")
		}
		if len(rest) > 1 {
			return usageErr(stderr, cmd, "unexpected argument %q", rest[1])
		}
		if !problemNumber.MatchString(rest[0]) {
			return usageErr(stderr, cmd, "invalid problem number %q", rest[0])
		}
		run = func() error { return cmdFetch(rest[0]) }
	}

	erdosCacheDir = os.Getenv("ERDOS_CACHE_DIR")
	if erdosCacheDir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			fmt.Fprintf(stderr, "erdos: %v\n", err)
			return 1
		}
		erdosCacheDir = filepath.Join(base, "erdos")
	}

	if os.Getenv("RETRIEVAL_HOST") == "" {
		if err := ensureRepo(); err != nil {
			fmt.Fprintf(stderr, "erdos: %v\n", err)
			return 1
		}
	}

	if err := run(); err != nil {
		fmt.Fprintf(stderr, "erdos: %v\n", err)
		return 1
	}
	return 0
}

var problemNumber = regexp.MustCompile(`^0*[1-9][0-9]*$`)

func synopsis(cmd string) string {
	line, _, _ := strings.Cut(commandHelp[cmd], "\n")
	return line
}

func usageErr(w io.Writer, cmd, format string, args ...any) int {
	fmt.Fprintf(w, "erdos %s: %s\n%s\nRun 'erdos help %s' for details.\n",
		cmd, fmt.Sprintf(format, args...), synopsis(cmd), cmd)
	return 1
}

var (
	erdosCacheDir string
	erdosRepoDir  string
)

const erdosRemote = "git@github.com:teorth/erdosproblems.git"

const briefUsage = `usage: erdos <command> [args]
Run 'erdos help' for details.
`

const usage = `usage: erdos <command> [args]

Look up Erdős problems and their comments.

Commands:
  list              print all problems as JSON
  search <query>    BM25 search over comments and tags
  fetch <N>         fetch problem N and its comments from erdosproblems.com
  help [command]    print this help, or help for one command

Environment:
  ERDOS_CACHE_DIR   cache directory (default: user cache dir/erdos)
  RETRIEVAL_HOST    if set, list and search query this retrieval server
                    instead of a local clone of erdosproblems

Run 'erdos help <command>' for details.
`

var commandHelp = map[string]string{
	"list": `usage: erdos list

Print all problems as JSON on stdout. Takes no arguments.
Without RETRIEVAL_HOST, clones or refreshes a local copy of
erdosproblems (at most once per day).
`,
	"search": `usage: erdos search [--] <query>...

BM25 search over problem comments and tags. Results are JSON on
stdout. Multiple words are joined with spaces. Use -- for a
literal -h, -help, or --help.
`,
	"fetch": `usage: erdos fetch [--] <N>

Fetch problem N (a positive integer) and its forum comments
from erdosproblems.com and print them as JSON. Results are cached
for a day.
`,
}

func cmdHelp(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) == 1 && commandHelp[args[0]] != "" {
		fmt.Fprint(stdout, commandHelp[args[0]])
		return 0
	}
	fmt.Fprintf(stderr, "erdos: unknown help topic %q\nRun 'erdos help' for details.\n", strings.Join(args, " "))
	return 1
}

func cmdList() error {
	if host := os.Getenv("RETRIEVAL_HOST"); host != "" {
		return postRemote(host, "list", "")
	}
	store, err := retrieval.NewErdos(erdosRepoDir, 20)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(store.List())
}

func cmdSearch(query string) error {
	if host := os.Getenv("RETRIEVAL_HOST"); host != "" {
		return postRemote(host, "search", query)
	}
	store, err := retrieval.NewErdos(erdosRepoDir, 20)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(store.Search(query))
}

func postRemote(host, subcommand, query string) error {
	body, err := json.Marshal(struct {
		Subcommand string `json:"subcommand"`
		Query      string `json:"query"`
	}{subcommand, query})
	if err != nil {
		return err
	}
	resp, err := httpClient.Post(host+"/erdos", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, err := io.ReadAll(resp.Body)
		if err != nil {
			return fmt.Errorf("retrieval returned %s (body unreadable: %w)", resp.Status, err)
		}
		return fmt.Errorf("retrieval returned %s: %s", resp.Status, bytes.TrimSpace(msg))
	}
	_, err = io.Copy(os.Stdout, resp.Body)
	return err
}

func ensureRepo() error {
	if err := os.MkdirAll(erdosCacheDir, 0o755); err != nil {
		return err
	}
	erdosRepoDir = filepath.Join(erdosCacheDir, "erdosproblems.git")
	if _, err := os.Stat(filepath.Join(erdosRepoDir, ".git")); err == nil {
		return ensureFresh(erdosRepoDir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "clone", erdosRemote, erdosRepoDir)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("cloning erdosproblems: %w", err)
	}
	return nil
}

func ensureFresh(dir string) error {
	marker := filepath.Join(erdosCacheDir, "fetched")
	if b, err := os.ReadFile(marker); err == nil {
		var ts int64
		if _, err := fmt.Sscanf(string(b), "%d", &ts); err == nil {
			if time.Since(time.Unix(ts, 0)) < 24*time.Hour {
				return nil
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	fetch := exec.CommandContext(ctx, "git", "-C", dir, "fetch")
	fetch.Stderr = os.Stderr
	if err := fetch.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "erdos: fetch failed, using cached data")
		return nil
	}
	if err := os.WriteFile(marker, fmt.Appendf(nil, "%d\n", time.Now().Unix()), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "erdos: writing marker: %v\n", err)
	}
	local, err := gitRev(dir, "HEAD")
	if err != nil {
		return fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	remote, err := gitRev(dir, "@{u}")
	if err != nil {
		return fmt.Errorf("git rev-parse @{u}: %w", err)
	}
	if local == remote {
		return nil
	}
	short := func(s string) string {
		if len(s) > 8 {
			return s[:8]
		}
		return s
	}
	fmt.Fprintf(os.Stderr, "erdos: updating %s..%s ... ", short(local), short(remote))
	pull := exec.CommandContext(ctx, "git", "-C", dir, "pull", "--ff-only")
	pull.Stderr = os.Stderr
	if err := pull.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "update failed, using cached data")
		return nil
	}
	fmt.Fprintln(os.Stderr, "done")
	return nil
}

func gitRev(dir, ref string) (string, error) {
	out, err := exec.Command("git", "-C", dir, "rev-parse", ref).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func problemDir(number string) string {
	return filepath.Join(erdosCacheDir, number)
}

func problemCacheFresh(number string) bool {
	marker := filepath.Join(problemDir(number), "fetched")
	b, err := os.ReadFile(marker)
	if err != nil {
		return false
	}
	var ts int64
	if _, err := fmt.Sscanf(string(b), "%d", &ts); err != nil {
		return false
	}
	return time.Since(time.Unix(ts, 0)) < 24*time.Hour
}

func writeProblemCache(number string, prob []byte, comments []byte) error {
	dir := problemDir(number)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "problem.json"), prob, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "comments.json"), comments, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "fetched"), fmt.Appendf(nil, "%d\n", time.Now().Unix()), 0o644)
}

type CachedProblem struct {
	Statement string   `json:"statement"`
	Sections  []string `json:"sections,omitempty"`
}

type FetchResult struct {
	Number    string      `json:"number"`
	Statement string      `json:"statement"`
	Sections  []string    `json:"sections,omitempty"`
	Comments  []ForumPost `json:"comments"`
}

func httpGet(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "patel.codes.erdos/1.0")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d for %s", resp.StatusCode, url)
	}
	return io.ReadAll(resp.Body)
}

func cmdFetch(number string) error {
	dir := problemDir(number)

	if problemCacheFresh(number) {
		probData, err := os.ReadFile(filepath.Join(dir, "problem.json"))
		if err != nil {
			return err
		}
		commData, err := os.ReadFile(filepath.Join(dir, "comments.json"))
		if err != nil {
			return err
		}
		return emitFetchResult(number, probData, commData)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	latexURL, err := neturl.JoinPath("https://www.erdosproblems.com", "latex", number)
	if err != nil {
		return err
	}
	latexBody, err := httpGet(ctx, latexURL)
	if err != nil {
		return err
	}

	statement, sections := parseHTML(string(latexBody))
	if statement == "" {
		return fmt.Errorf("no problem statement found for #%s", number)
	}

	prob := CachedProblem{Statement: statement, Sections: sections}
	probData, err := json.Marshal(prob)
	if err != nil {
		return err
	}

	forumURL, err := neturl.JoinPath("https://www.erdosproblems.com", "forum", "thread", number)
	if err != nil {
		return err
	}
	forumBody, err := httpGet(ctx, forumURL)
	if err != nil {
		return err
	}

	posts, err := parseForumPosts(string(forumBody))
	if err != nil {
		return err
	}
	commData, err := json.Marshal(posts)
	if err != nil {
		return err
	}

	if err := writeProblemCache(number, probData, commData); err != nil {
		fmt.Fprintf(os.Stderr, "erdos: writing cache: %v\n", err)
	}

	return emitFetchResult(number, probData, commData)
}

func emitFetchResult(number string, probData, commData []byte) error {
	var prob CachedProblem
	if err := json.Unmarshal(probData, &prob); err != nil {
		return err
	}
	var posts []ForumPost
	if err := json.Unmarshal(commData, &posts); err != nil {
		return err
	}
	result := FetchResult{
		Number:    number,
		Statement: prob.Statement,
		Sections:  prob.Sections,
		Comments:  posts,
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(result)
}

func parseHTML(s string) (statement string, sections []string) {
	z := html.NewTokenizer(strings.NewReader(s))
	var target string
	var depth int
	var buf strings.Builder

	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return
		case html.StartTagToken:
			tn, hasAttr := z.TagName()
			tag := string(tn)
			if tag == "div" && hasAttr {
				id, class := divAttrs(z)
				if id == "content" && statement == "" {
					target = "statement"
					depth = 1
					buf.Reset()
					continue
				}
				if class == "problem-additional-text" && statement != "" {
					target = "additional"
					depth = 1
					buf.Reset()
					continue
				}
			}
			if target != "" {
				if tag == "div" {
					depth++
				}
				switch tag {
				case "br":
					buf.WriteByte('\n')
				case "p":
					if buf.Len() > 0 {
						buf.WriteString("\n\n")
					}
				case "i":
					buf.WriteByte('*')
				}
			}
		case html.EndTagToken:
			tn, _ := z.TagName()
			tag := string(tn)
			if target != "" && tag == "i" {
				buf.WriteByte('*')
			}
			if target != "" && tag == "div" {
				depth--
				if depth == 0 {
					text := cleanMath(buf.String())
					if text != "" {
						switch target {
						case "statement":
							statement = text
						case "additional":
							sections = append(sections, text)
						}
					}
					target = ""
				}
			}
		case html.TextToken:
			if target != "" {
				buf.Write(z.Text())
			}
		}
	}
}

func divAttrs(z *html.Tokenizer) (id, class string) {
	for {
		key, val, more := z.TagAttr()
		switch string(key) {
		case "id":
			id = string(val)
		case "class":
			class = string(val)
		}
		if !more {
			return
		}
	}
}

var reMultiNL = regexp.MustCompile(`\n{3,}`)

func cleanMath(s string) string {
	s = reMultiNL.ReplaceAllString(s, "\n\n")
	for _, noise := range []string{
		"Back to the problem",
	} {
		s = strings.ReplaceAll(s, noise, "")
	}
	return strings.TrimSpace(s)
}

type ForumPost struct {
	ID       string      `json:"id"`
	Author   string      `json:"author"`
	Date     string      `json:"date"`
	BodyHTML string      `json:"body_html"`
	Depth    int         `json:"depth"`
	Replies  []ForumPost `json:"replies,omitempty"`
}

func parseForumPosts(s string) ([]ForumPost, error) {
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return nil, fmt.Errorf("parsing forum HTML: %w", err)
	}

	var posts []ForumPost
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if isPostList(n) {
			posts = append(posts, extractPostsFromList(n)...)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return posts, nil
}

func isPostList(n *html.Node) bool {
	if n.Type != html.ElementNode || n.Data != "ul" {
		return false
	}
	for _, a := range n.Attr {
		if a.Key == "class" && strings.Contains(a.Val, "post-list") {
			return true
		}
	}
	return false
}

func extractPostsFromList(ul *html.Node) []ForumPost {
	var posts []ForumPost
	for li := ul.FirstChild; li != nil; li = li.NextSibling {
		if li.Type != html.ElementNode || li.Data != "li" {
			continue
		}
		if !hasClass(li, "post") {
			continue
		}
		post := extractPost(li)
		posts = append(posts, post)
	}
	return posts
}

func extractPost(li *html.Node) ForumPost {
	var p ForumPost
	p.ID = getAttr(li, "id")
	p.Depth = parseDepth(li)

	for c := li.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		if c.Data == "div" && hasClass(c, "post-body") {
			p.BodyHTML = renderChildren(c)
		}
		if c.Data == "div" && hasClass(c, "post-meta") {
			p.Author, p.Date = parsePostMeta(c)
		}
		if c.Data == "ul" && hasClass(c, "replies") {
			p.Replies = extractPostsFromList(c)
		}
	}
	return p
}

func parseDepth(n *html.Node) int {
	cls := getAttr(n, "class")
	for _, part := range strings.Fields(cls) {
		if strings.HasPrefix(part, "depth-") {
			var d int
			if _, err := fmt.Sscanf(part, "depth-%d", &d); err == nil {
				return d
			}
		}
	}
	return 0
}

func parsePostMeta(div *html.Node) (author, date string) {
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "strong" {
			author = textContent(n)
		}
		if n.Type == html.ElementNode && n.Data == "a" {
			href := getAttr(n, "href")
			if strings.Contains(href, "#post-") {
				date = textContent(n)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(div)
	return strings.TrimSpace(author), strings.TrimSpace(date)
}

func textContent(n *html.Node) string {
	var buf strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			buf.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return buf.String()
}

func renderChildren(n *html.Node) string {
	var buf strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&buf, c); err != nil {
			return buf.String()
		}
	}
	return strings.TrimSpace(buf.String())
}

func hasClass(n *html.Node, cls string) bool {
	for _, a := range n.Attr {
		if a.Key == "class" {
			for _, part := range strings.Fields(a.Val) {
				if part == cls {
					return true
				}
			}
		}
	}
	return false
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
