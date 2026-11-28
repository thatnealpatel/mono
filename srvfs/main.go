// Command srvfs serves a directory over HTTP on 0.0.0.0:11111.
// Markdown files are rendered as HTML; other files use the standard file server.
// It is intended for personal use and adds no authentication or file filtering.
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
)

func main() {
	log.SetFlags(0)
	if help(os.Args[1:], os.Stderr) {
		return
	}
	if len(os.Args) != 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	root, err := filepath.Abs(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		log.Fatalf("%s is not a directory", root)
	}

	const addr = "0.0.0.0:11111"
	log.Printf("serving %s at http://%s", root, addr)
	log.Fatal(http.ListenAndServe(addr, newHandler(root)))
}

const usage = `usage: srvfs <dir>
       srvfs help

Serves dir over HTTP on 0.0.0.0:11111.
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
