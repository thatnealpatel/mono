// Package main provides a dumb-cache
// layer around fetching RFC documents.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

func main() {
	os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr))
}

const brief = `usage: rfc [--] [<number>]
Run 'rfc help' for details.
`

const usage = `usage: rfc [--] [<number>]
       rfc help

Read and cache RFC documents.

  (no args)     list downloaded RFCs
  <number>      print RFC text, downloading it if needed
                ("rfc<number>" is also accepted)
  help          print this help

Documents are cached in $RFC_CACHE_DIR, or in the
user cache directory under "rfc" if it is unset.
`

func cli(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "help" {
		if len(args) > 1 {
			fmt.Fprintf(stderr, "rfc: unknown help topic %q\nRun 'rfc help' for details.\n", strings.Join(args[1:], " "))
			return 1
		}
		fmt.Fprint(stdout, usage)
		return 0
	}

	fs := flag.NewFlagSet("rfc", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, brief)
			return 2
		}
		fmt.Fprintf(stderr, "rfc: %v\n%s", err, brief)
		return 1
	}

	var num string
	switch fs.NArg() {
	case 0:
	case 1:
		arg := fs.Arg(0)
		num = strings.TrimPrefix(strings.ToLower(arg), "rfc")
		if n, err := strconv.Atoi(num); err != nil || n < 0 {
			fmt.Fprintf(stderr, "rfc: invalid RFC number: %s\n", arg)
			return 1
		}
	default:
		fmt.Fprintf(stderr, "rfc: too many arguments\n%s", brief)
		return 1
	}

	dir := os.Getenv("RFC_CACHE_DIR")
	if dir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			fmt.Fprintf(stderr, "rfc: %v\n", err)
			return 1
		}
		dir = filepath.Join(base, "rfc")
	}

	var err error
	if fs.NArg() == 0 {
		err = rfcList(stdout, dir)
	} else {
		err = rfcShow(stdout, dir, num)
	}
	if err != nil {
		fmt.Fprintf(stderr, "rfc: %v\n", err)
		return 1
	}
	return 0
}

func rfcList(w io.Writer, dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("no rfcs directory: %w", err)
	}
	var nums []int
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "rfc") && strings.HasSuffix(name, ".txt") {
			n, err := strconv.Atoi(name[3 : len(name)-4])
			if err == nil {
				nums = append(nums, n)
			}
		}
	}
	slices.Sort(nums)
	fmt.Fprintf(w, "%d RFCs available:\n", len(nums))
	for i, n := range nums {
		if i > 0 {
			fmt.Fprint(w, "  ")
		}
		fmt.Fprintf(w, "%d", n)
		if (i+1)%10 == 0 {
			fmt.Fprintln(w)
		}
	}
	if len(nums)%10 != 0 {
		fmt.Fprintln(w)
	}
	return nil
}

func rfcShow(w io.Writer, dir, num string) error {
	if err := rfcEnsure(dir, num); err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(dir, "rfc"+num+".txt"))
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

func rfcEnsure(dir, num string) error {
	path := filepath.Join(dir, "rfc"+num+".txt")
	_, err := os.Stat(path)
	if err == nil {
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	url, err := neturl.JoinPath("https://www.rfc-editor.org", "rfc", "rfc"+num+".txt")
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "downloading rfc%s.txt ... ", num)
	resp, err := httpClient.Get(url)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR")
		return fmt.Errorf("fetching rfc %s: %w", num, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, resp.Status)
		return fmt.Errorf("rfc %s: HTTP %s", num, resp.Status)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, resp.Body)
	if closeErr := f.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path) // ignore error
		fmt.Fprintln(os.Stderr, "ERROR")
		return fmt.Errorf("writing rfc %s: %w", num, err)
	}
	fmt.Fprintf(os.Stderr, "OK (%d bytes)\n", n)
	return nil
}
