// Command srvfs serves a directory over HTTP on 0.0.0.0:11111.
// Markdown files are rendered as HTML; other files use the standard file server.
// It is intended for personal use and adds no authentication or file filtering.
package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	os.Exit(cli(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = "usage: srvfs [--] <dir>\n"

const helpText = usage + `       srvfs help

Serves dir over HTTP on 0.0.0.0:11111.
Markdown files are rendered as HTML; other files use the standard
file server. There is no authentication or file filtering.

Use -- to serve a directory named help, -h, -help, or --help.
`

// cli runs srvfs with args and returns the exit status.
func cli(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "-h", "-help", "--help":
			fmt.Fprint(stderr, usage+"Run 'srvfs help' for details.\n")
			return 2
		case "help":
			if len(args) > 1 {
				fmt.Fprintf(stderr, "srvfs: unknown help topic %q\nRun 'srvfs help' for details.\n", strings.Join(args[1:], " "))
				return 1
			}
			fmt.Fprint(stdout, helpText)
			return 0
		case "--":
			args = args[1:]
		}
	}
	if len(args) != 1 {
		fmt.Fprint(stderr, "srvfs: want exactly one dir\n"+usage+"Run 'srvfs help' for details.\n")
		return 1
	}

	root, err := filepath.Abs(args[0])
	if err != nil {
		fmt.Fprintln(stderr, "srvfs:", err)
		return 1
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		fmt.Fprintf(stderr, "srvfs: %s is not a directory\n", root)
		return 1
	}

	const addr = "0.0.0.0:11111"
	fmt.Fprintf(stderr, "serving %s at http://%s\n", root, addr)
	fmt.Fprintln(stderr, "srvfs:", http.ListenAndServe(addr, newHandler(root)))
	return 1
}
