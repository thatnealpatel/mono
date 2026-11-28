package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func projectRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, "lean-toolchain")); err != nil {
		return "", fmt.Errorf("no lean-toolchain in %s; use -C to name the project root", dir)
	}
	return dir, nil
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
