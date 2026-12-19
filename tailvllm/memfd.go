package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

//go:embed download.py
var downloadScript string

// A checkpoint holds the shards open in
// tailvllm, not in the vLLM workers.
// Each worker opens its own handle via
// the named symlink.
type checkpoint struct {
	shards []*os.File
}

func (c *checkpoint) close() {
	for _, f := range c.shards {
		f.Close()
	}
}

func hubRevision(args []string) string {
	revision := "main"
	for i, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--revision" && i+1 < len(args) {
			revision = args[i+1]
		} else if v, ok := strings.CutPrefix(arg, "--revision="); ok {
			revision = v
		}
	}
	return revision
}

// stage downloads a single Hub revision into dir, with only metadata charged
// to the /dev/shm mount.
func (c *checkpoint) stage(ctx context.Context, dir, repo, revision string) error {
	const hub = "https://huggingface.co/"
	req, err := http.NewRequestWithContext(ctx, "GET", hub+"api/models/"+repo+"/revision/"+url.PathEscape(revision), nil)
	if err != nil {
		return err
	}
	if token := os.Getenv("HF_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("model info: %s", resp.Status)
	}
	var model struct {
		SHA      string
		Siblings []struct {
			Name string `json:"rfilename"`
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&model); err != nil {
		return err
	}
	if model.SHA == "" {
		return fmt.Errorf("missing revision SHA")
	}
	cmd := exec.CommandContext(ctx, "python3", "-c", downloadScript, repo, model.SHA, dir)
	cmd.Env = childEnv(os.Environ())
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	for _, file := range model.Siblings {
		name := file.Name
		if strings.Contains(name, "/") {
			continue
		}
		switch filepath.Ext(name) {
		case ".safetensors":
			fd, err := unix.MemfdCreate(name, unix.MFD_CLOEXEC)
			if err != nil {
				return fmt.Errorf("memfd %s: %w", name, err)
			}
			c.shards = append(c.shards, os.NewFile(uintptr(fd), name))
			if err := os.Symlink(fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), fd), filepath.Join(dir, name)); err != nil {
				return err
			}
		case ".json", ".jinja", ".model", ".txt":
		default:
			continue
		}
		cmd.Args = append(cmd.Args, name)
	}
	// Only the downloader inherits the
	// shards, in argument order starting
	// at fd 3.
	cmd.ExtraFiles = c.shards
	return cmd.Run()
}
