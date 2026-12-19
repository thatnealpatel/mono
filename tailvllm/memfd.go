package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sys/unix"
)

// A checkpoint holds the shards open in
// tailvllm, not in the vLLM workers.
// Each worker opens its own handle via
// the named symlink.
type checkpoint struct {
	shards []*os.File
}

func (c *checkpoint) close() {
	for _, f := range c.shards {
		if f != nil {
			f.Close()
		}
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
	resp, err := get(ctx, hub+"api/models/"+repo+"/revision/"+url.PathEscape(revision)+"?blobs=true", 0)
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
			Size int64
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&model); err != nil {
		return err
	}
	if model.SHA == "" {
		return fmt.Errorf("missing revision SHA")
	}
	c.shards = make([]*os.File, len(model.Siblings))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(8)
	for i, file := range model.Siblings {
		name := file.Name
		if strings.Contains(name, "/") {
			continue
		}
		switch filepath.Ext(name) {
		case ".safetensors", ".json", ".jinja", ".model", ".txt":
		default:
			continue
		}
		g.Go(func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			path := filepath.Join(dir, name)
			if strings.HasSuffix(name, ".safetensors") {
				fd, err := unix.MemfdCreate(name, unix.MFD_CLOEXEC)
				if err != nil {
					return fmt.Errorf("memfd %s: %w", name, err)
				}
				c.shards[i] = os.NewFile(uintptr(fd), name)
				if err := os.Symlink(fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), fd), path); err != nil {
					return err
				}
			}
			out, err := os.Create(path)
			if err != nil {
				return err
			}
			defer out.Close()
			address := hub + repo + "/resolve/" + model.SHA + "/" + url.PathEscape(name)
			if err := download(ctx, out, address, file.Size); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			log.Printf("loaded %s (%d bytes)", name, file.Size)
			return nil
		})
	}
	return g.Wait()
}

func get(ctx context.Context, address string, offset int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	if token := os.Getenv("HF_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	return http.DefaultClient.Do(req)
}

// download resumes interrupted transfers from the same pinned revision.
func download(ctx context.Context, out *os.File, address string, size int64) error {
	for attempt := 0; ; attempt++ {
		offset, err := out.Seek(0, io.SeekCurrent)
		if err != nil {
			return err
		}
		resp, err := get(ctx, address, offset)
		if err == nil {
			err = writeResponse(out, resp, offset, size)
			resp.Body.Close()
			if err == nil || (resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 429) {
				return err
			}
		}
		if attempt == 3 {
			return err
		}
		log.Printf("retry %s: %v", out.Name(), err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second << attempt):
		}
	}
}

func writeResponse(out *os.File, resp *http.Response, offset, size int64) error {
	switch resp.StatusCode {
	case http.StatusOK:
		// Restart if the server ignored Range.
		if offset > 0 {
			if err := out.Truncate(0); err != nil {
				return err
			}
			if _, err := out.Seek(0, io.SeekStart); err != nil {
				return err
			}
			offset = 0
		}
	case http.StatusPartialContent:
		want := fmt.Sprintf("bytes %d-%d/%d", offset, size-1, size)
		if got := resp.Header.Get("Content-Range"); got != want {
			return fmt.Errorf("Content-Range %q, want %q", got, want)
		}
	default:
		return fmt.Errorf("download: %s", resp.Status)
	}
	n, err := io.Copy(out, io.LimitReader(resp.Body, size-offset+1))
	if err != nil {
		return err
	}
	if offset+n != size {
		return fmt.Errorf("got %d bytes, want %d", offset+n, size)
	}
	return nil
}
