package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	repo       string
	cacheDir   string
	linkNextRe = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)
)

func main() {
	os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `ghdl downloads the issues and comments of a GitHub repository
into a local cache, using ETags so repeated runs only fetch changes.

usage: ghdl [-ghpat <token>] <owner/repo>
       ghdl [-ghpat <token>] rate
       ghdl help

commands:
  <owner/repo>   download the issues of a repository
  rate           print core and search API quotas and reset times
  help           print this help

flags:
  -ghpat   GitHub personal access token (default: $GITHUB_TOKEN)

environment:
  GITHUB_TOKEN     token used when -ghpat is not given
  GHDL_CACHE_DIR   cache root (default: <user cache dir>/ghdl)

Issues are written to <cache>/<owner/repo>/<number>/. Progress and
the rate limit are reported on stderr.
`

const briefUsage = `usage: ghdl [-ghpat <token>] <owner/repo> | rate
Run 'ghdl help' for details.
`

// cli runs ghdl and returns its exit status.
func cli(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ghdl", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ghpat := fs.String("ghpat", "", "GitHub personal access token")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stderr, briefUsage)
			return 2
		}
		fmt.Fprintf(stderr, "ghdl: %v\n", err)
		return 1
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fmt.Fprint(stderr, briefUsage)
		return 1
	}

	cmd, rest := rest[0], rest[1:]
	if cmd == "help" {
		if len(rest) > 0 {
			fmt.Fprintf(stderr, "ghdl: unknown help topic %q\nRun 'ghdl help' for details.\n", strings.Join(rest, " "))
			return 1
		}
		fmt.Fprint(stdout, usage)
		return 0
	}
	if cmd == "rate" && len(rest) > 0 {
		switch rest[0] {
		case "-h", "-help", "--help":
			fmt.Fprint(stderr, briefUsage)
			return 2
		}
	}
	if len(rest) > 0 {
		fmt.Fprintf(stderr, "ghdl: unexpected argument %q\n", rest[0])
		return 1
	}
	if cmd != "rate" {
		if owner, name, ok := strings.Cut(cmd, "/"); !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			fmt.Fprintf(stderr, "ghdl: invalid command or repository %q (want owner/repo)\n", cmd)
			return 1
		}
	}

	token := *ghpat
	if token == "" {
		token = os.Getenv("GITHUB_TOKEN")
	}
	if token == "" {
		fmt.Fprintln(stderr, "ghdl: provide -ghpat or set GITHUB_TOKEN")
		return 1
	}

	client = &http.Client{
		Timeout:   30 * time.Second,
		Transport: &authTransport{token: token, rt: http.DefaultTransport},
	}
	var err error
	if cmd == "rate" {
		err = rateLimit()
	} else {
		repo = cmd
		cacheRoot := os.Getenv("GHDL_CACHE_DIR")
		if cacheRoot == "" {
			base, cerr := os.UserCacheDir()
			if cerr != nil {
				fmt.Fprintf(stderr, "ghdl: %v\n", cerr)
				return 1
			}
			cacheRoot = filepath.Join(base, "ghdl")
		}
		cacheDir = filepath.Join(cacheRoot, repo)
		err = scrape()
	}
	if err != nil {
		fmt.Fprintf(stderr, "ghdl: %v\n", err)
		return 1
	}
	return 0
}

var client *http.Client

type authTransport struct {
	token string
	rt    http.RoundTripper
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	return t.rt.RoundTrip(req)
}

func scrape() error {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}

	listURL := repoURL("issues") + "?" + url.Values{
		"state":     {"all"},
		"per_page":  {"100"},
		"direction": {"asc"},
	}.Encode()
	var fetched, skipped, updated int

	for listURL != "" {
		r, err := ghGet(listURL, "")
		if err != nil {
			return fmt.Errorf("listing page: %w", err)
		}
		var raw []struct {
			Number      int       `json:"number"`
			Comments    int       `json:"comments"`
			PullRequest *struct{} `json:"pull_request"`
		}
		if err := json.Unmarshal(r.Body, &raw); err != nil {
			return fmt.Errorf("parsing issues: %w", err)
		}

		for _, entry := range raw {
			if entry.PullRequest != nil {
				continue
			}

			numStr := strconv.Itoa(entry.Number)
			issDir := filepath.Join(cacheDir, numStr)
			issFile := filepath.Join(issDir, "issue.json")
			issETag := filepath.Join(issDir, "issue.etag")
			issURL := repoURL("issues", numStr)

			cached := readETag(issETag)
			if cached != "" {
				cr, err := ghGet(issURL, cached)
				if err != nil {
					return fmt.Errorf("issue %d conditional: %w", entry.Number, err)
				}
				if cr.NotMod {
					skipped++
					progress(fetched, updated, skipped)
					continue
				}
				if err := os.WriteFile(issFile, cr.Body, 0o644); err != nil {
					return err
				}
				if err := writeETag(issETag, cr.ETag); err != nil {
					return err
				}
				if err := updateComments(issDir, numStr); err != nil {
					return err
				}
				updated++
				progress(fetched, updated, skipped)
				continue
			}

			if err := os.MkdirAll(issDir, 0o755); err != nil {
				return err
			}

			ir, err := ghGet(issURL, "")
			if err != nil {
				return fmt.Errorf("issue %d fetch: %w", entry.Number, err)
			}
			if err := os.WriteFile(issFile, ir.Body, 0o644); err != nil {
				return err
			}
			if err := writeETag(issETag, ir.ETag); err != nil {
				return err
			}

			if err := updateComments(issDir, numStr); err != nil {
				return err
			}

			fetched++
			progress(fetched, updated, skipped)
		}
		listURL = r.Next
	}
	fmt.Fprintf(os.Stderr, "\rdone: %d new, %d updated, %d unchanged\n", fetched, updated, skipped)
	return nil
}

func repoURL(parts ...string) string {
	segs := append([]string{"repos", repo}, parts...)
	u, _ := url.JoinPath("https://api.github.com", segs...)
	return u
}

type ghResponse struct {
	Body   []byte
	Next   string
	ETag   string
	NotMod bool
}

func ghGet(rawURL, ifNoneMatch string) (*ghResponse, error) {
	var retries int
	for {
		req, err := http.NewRequest("GET", rawURL, nil)
		if err != nil {
			return nil, err
		}
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusNotModified {
			return &ghResponse{NotMod: true}, nil
		}
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			wait := rateLimitWait(resp)
			if wait == 0 {
				return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, body)
			}
			fmt.Fprintf(os.Stderr, "\nrate limited, resuming in %s\n", wait.Round(time.Second))
			time.Sleep(wait + time.Minute)
			continue
		}
		if resp.StatusCode >= 500 {
			retries++
			if retries > 5 {
				return nil, fmt.Errorf("HTTP %d after %d retries: %s", resp.StatusCode, retries, body)
			}
			fmt.Fprintf(os.Stderr, "\nHTTP %d, retrying in 5s\n", resp.StatusCode)
			time.Sleep(5 * time.Second)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, body)
		}
		r := &ghResponse{Body: body, ETag: resp.Header.Get("ETag")}
		if m := linkNextRe.FindStringSubmatch(resp.Header.Get("Link")); m != nil {
			r.Next = m[1]
		}
		return r, nil
	}
}

func rateLimitWait(resp *http.Response) time.Duration {
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil {
			return time.Duration(secs) * time.Second
		}
	}
	if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && reset > 0 {
		wait := time.Until(time.Unix(reset, 0))
		if wait < time.Second {
			return time.Second
		}
		return wait
	}
	return 0
}

func readETag(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func progress(fetched, updated, skipped int) {
	fmt.Fprintf(os.Stderr, "\r%d new, %d updated, %d unchanged", fetched, updated, skipped)
}

func writeETag(path, etag string) error {
	if etag == "" {
		return nil
	}
	return os.WriteFile(path, []byte(etag+"\n"), 0o644)
}

func updateComments(issDir, numStr string) error {
	cmtETagFile := filepath.Join(issDir, "comments.etag")
	cmtURL := repoURL("issues", numStr, "comments") + "?" + url.Values{"per_page": {"100"}}.Encode()
	cached := readETag(cmtETagFile)
	cmts, etag, err := ghGetAll(cmtURL, cached)
	if err != nil {
		return fmt.Errorf("issue %s comments: %w", numStr, err)
	}
	if cmts == nil {
		return nil
	}
	if err := os.WriteFile(filepath.Join(issDir, "comments.json"), cmts, 0o644); err != nil {
		return err
	}
	return writeETag(cmtETagFile, etag)
}

func ghGetAll(rawURL, ifNoneMatch string) ([]byte, string, error) {
	var all []json.RawMessage
	var lastETag string
	first := true
	for rawURL != "" {
		etag := ""
		if first {
			etag = ifNoneMatch
			first = false
		}
		r, err := ghGet(rawURL, etag)
		if err != nil {
			return nil, "", err
		}
		if r.NotMod {
			return nil, "", nil
		}
		var page []json.RawMessage
		if err := json.Unmarshal(r.Body, &page); err != nil {
			return nil, "", err
		}
		all = append(all, page...)
		lastETag = r.ETag
		rawURL = r.Next
	}
	b, err := json.Marshal(all)
	return b, lastETag, err
}

func rateLimit() error {
	r, err := ghGet("https://api.github.com/rate_limit", "")
	if err != nil {
		return err
	}
	type bucket struct {
		Limit     int `json:"limit"`
		Remaining int `json:"remaining"`
		Reset     int `json:"reset"`
	}
	var result struct {
		Resources struct {
			Core   bucket `json:"core"`
			Search bucket `json:"search"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(r.Body, &result); err != nil {
		return err
	}
	for _, b := range []struct {
		name string
		bucket
	}{
		{"core", result.Resources.Core},
		{"search", result.Resources.Search},
	} {
		reset := time.Unix(int64(b.Reset), 0)
		fmt.Fprintf(os.Stderr, "%s: %d/%d remaining (resets %s)\n", b.name, b.Remaining, b.Limit, reset.Format(time.Kitchen))
	}
	return nil
}
