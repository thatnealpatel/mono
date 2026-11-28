package main

import (
	"os"
	"path/filepath"
	"strings"
)

func (cat *catalog) body(file string, first, last int) string {
	if file == "" || first < 1 || last < first {
		return ""
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(cat.root, file)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	if first > len(lines) {
		return ""
	}
	return strings.Join(lines[first-1:min(last, len(lines))], "\n")
}
