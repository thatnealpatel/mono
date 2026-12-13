package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"patel.codes/retrieval"
)

func main() {
	os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr))
}

const synopsis = "usage: wiki <command> [args]\n"

const usage = synopsis + `
Commands:

  build              build article index from bz2
  article <title>    article text as markdown
  links <title>      outgoing links
  search <query>     search titles
  help [command]     print documentation

Environment:

  WIKI_CACHE_DIR     index and dump directory (default: user cache dir/wiki)
  WIKI_MAX_RESULTS   maximum search results (default 100)
  RETRIEVAL_HOST     send queries to this retrieval server; build is local-only

Run 'wiki help <command>' for details.
`

var topics = map[string]string{
	"build": `usage: wiki build

Build the article index from the Wikipedia bz2 dumps in $WIKI_CACHE_DIR.
Takes no arguments. Local only: fails if RETRIEVAL_HOST is set.
`,
	"article": `usage: wiki article [--] <title>...

Print the article text for title as markdown. Multiple words are joined
with spaces. Use -- for a literal -h, -help, or --help.
Queries go to $RETRIEVAL_HOST if set, else the local index.
`,
	"links": `usage: wiki links [--] <title>...

Print the outgoing links of the article for title as JSON.
Multiple words are joined with spaces. Use -- for a literal -h, -help, or --help.
Queries go to $RETRIEVAL_HOST if set, else the local index.
`,
	"search": `usage: wiki search [--] <query>...

Search article titles and print matches as JSON. Multiple words are
joined with spaces. Use -- for a literal -h, -help, or --help.
Queries go to $RETRIEVAL_HOST if set, else the local index.
`,
}

func isHelpFlag(s string) bool {
	return s == "-h" || s == "-help" || s == "--help"
}

// cli runs wiki with args (excluding the program name)
// and returns the exit status.
func cli(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, synopsis+"Run 'wiki help' for details.\n")
		return 1
	}
	cmd, rest := args[0], args[1:]
	if isHelpFlag(cmd) {
		fmt.Fprint(stderr, synopsis+"Run 'wiki help' for details.\n")
		return 2
	}
	if cmd == "help" {
		switch {
		case len(rest) == 0:
			fmt.Fprint(stdout, usage)
		case len(rest) == 1 && topics[rest[0]] != "":
			fmt.Fprint(stdout, topics[rest[0]])
		default:
			fmt.Fprintf(stderr, "wiki: unknown help topic %q\nRun 'wiki help' for details.\n", strings.Join(rest, " "))
			return 1
		}
		return 0
	}
	if _, ok := topics[cmd]; !ok {
		fmt.Fprintf(stderr, "wiki: unknown command %q\nRun 'wiki help' for details.\n", cmd)
		return 1
	}
	if len(rest) > 0 && isHelpFlag(rest[0]) {
		line, _, _ := strings.Cut(topics[cmd], "\n")
		fmt.Fprintf(stderr, "%s\nRun 'wiki help %s' for details.\n", line, cmd)
		return 2
	}
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}

	var err error
	if cmd == "build" {
		if len(rest) > 0 {
			fmt.Fprintf(stderr, "wiki: build takes no arguments\nRun 'wiki help build' for details.\n")
			return 1
		}
		if os.Getenv("RETRIEVAL_HOST") != "" {
			fmt.Fprintln(stderr, "goof-wiki: build is local-only")
			return 1
		}
		err = wikiBuild()
	} else {
		if len(rest) == 0 {
			fmt.Fprintf(stderr, "wiki: %s: missing argument\nRun 'wiki help %s' for details.\n", cmd, cmd)
			return 1
		}
		query := strings.Join(rest, " ")
		if host := os.Getenv("RETRIEVAL_HOST"); host != "" {
			err = wikiRemote(host, cmd, query)
		} else {
			err = wikiLocal(cmd, query)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "goof-wiki: %v\n", err)
		return 1
	}
	return 0
}

func wikiCacheDir() string {
	if d := os.Getenv("WIKI_CACHE_DIR"); d != "" {
		return d
	}
	base, err := os.UserCacheDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "goof-wiki: %v\n", err)
		os.Exit(1)
	}
	return filepath.Join(base, "wiki")
}

func wikiBuild() error {
	return retrieval.BuildWiki(wikiCacheDir())
}

func wikiLocal(subcommand, query string) error {
	maxResults := 100
	if s := os.Getenv("WIKI_MAX_RESULTS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			return fmt.Errorf("WIKI_MAX_RESULTS=%q: %w", s, err)
		}
		maxResults = n
	}
	w, err := retrieval.NewWiki(wikiCacheDir(), maxResults)
	if err != nil {
		return err
	}
	switch subcommand {
	case "article":
		md, err := w.Article(query)
		if err != nil {
			return err
		}
		_, err = io.WriteString(os.Stdout, md+"\n")
		return err
	case "links":
		links, err := w.Links(query)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(links)
	case "search":
		return json.NewEncoder(os.Stdout).Encode(w.Search(query))
	}
	return nil
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

func wikiRemote(host, subcommand, query string) error {
	body, err := json.Marshal(struct {
		Subcommand string `json:"subcommand"`
		Query      string `json:"query"`
	}{subcommand, query})
	if err != nil {
		return err
	}
	resp, err := httpClient.Post(host+"/wikipedia", "application/json", bytes.NewReader(body))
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
