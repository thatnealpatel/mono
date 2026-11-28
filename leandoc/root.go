package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// projectRoot returns the Lean project
// root: LEANDOC_ROOT if set, otherwise
// the nearest ancestor of the working
// directory containing a lean-toolchain
// file.
func projectRoot() (string, error) {
	if root := os.Getenv("LEANDOC_ROOT"); root != "" {
		return root, nil
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	start := dir
	for {
		if _, err := os.Stat(filepath.Join(dir, "lean-toolchain")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no lean-toolchain in %s or any parent; set LEANDOC_ROOT", start)
		}
		dir = parent
	}
}

func cacheDir() (string, error) {
	dir := os.Getenv("LEANDOC_CACHE_DIR")
	if dir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(base, "leandoc")
	}
	return dir, os.MkdirAll(dir, 0o755)
}
