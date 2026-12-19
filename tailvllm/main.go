// Command tailvllm serves a local vLLM instance over Tailscale.
// It binds the vLLM API to loopback so it is not exposed on the
// container network interface. Only tsnet listens for remote
// connections, forwarding tailnet TCP port 8000 to 127.0.0.1:8000.
//
// Prefer the default when the checkpoint fits in /dev/shm with room
// for vLLM's shared memory. vLLM downloads the model directly into
// its RAM-backed Hub cache. SHM_SIZE optionally checks the free space
// at startup; it does not resize the mount or reserve memory.
//
// Use --memfd OWNER/MODEL when the checkpoint fits in container RAM
// but not in /dev/shm. On the RunPod A40 we tested, the mount was
// limited to 25 GB of the container's 50 GB. Staging Qwen3-8B's
// top-level safetensors in anonymous files reduced /dev/shm usage
// from about 16 GiB to 16 MiB. The weights still count against the
// container memory limit. Leave room for metadata and worker IPC
// on the mount, but do not include the weights in SHM_SIZE.
//
// Choose --memfd for capacity, not speed. On four RunPod B300s,
// vLLM downloaded the 464 GB NVIDIA GLM-5.3 NVFP4 checkpoint to
// /dev/shm in 80 seconds (5.8 GB/s). Our original HTTP downloader
// completed 297 GB of shards in 662 seconds before we stopped it.
// The memfd path now uses Hub Xet transfers for Xet-backed shards;
// we have not measured its throughput on that checkpoint.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"tailscale.com/ipn"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/tsnet"
)

const (
	host     = "127.0.0.1"
	port     = 8000
	shm      = "/dev/shm"
	hfHome   = shm + "/hf"
	hubCache = hfHome + "/hub"
	tag      = "tag:inference"
)

func main() {
	log.SetPrefix("tailvllm: ")
	os.Exit(run(os.Args[1:]))
}

// run connects to the tailnet, forwards
// TCP, and runs vLLM until it exits.
func run(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	key := os.Getenv("TS_AUTHKEY")
	if key == "" {
		log.Print("TS_AUTHKEY is required")
		return 1
	}
	if err := checkSHM(os.Getenv("SHM_SIZE")); err != nil {
		log.Print(err)
		return 1
	}

	ts := &tsnet.Server{
		Hostname:      os.Getenv("TS_HOSTNAME"),
		AuthKey:       key,
		Ephemeral:     true,
		Store:         new(mem.Store),
		AdvertiseTags: []string{tag},
	}
	defer ts.Close()
	join, cancel := context.WithTimeout(ctx, 2*time.Minute)
	status, err := ts.Up(join)
	cancel()
	if err != nil {
		log.Printf("join tailnet: %v", err)
		return 1
	}
	if status.Self == nil || status.Self.Tags == nil || !slices.Contains(status.Self.Tags.AsSlice(), tag) {
		log.Printf("node did not get %s; check TS_AUTHKEY and tailnet policy", tag)
		return 1
	}

	client, err := ts.LocalClient()
	if err != nil {
		log.Printf("tailscale client: %v", err)
		return 1
	}
	var config ipn.ServeConfig
	config.SetTCPForwarding(port, host+":"+strconv.Itoa(port), false, 0, "")
	if err := client.SetServeConfig(ctx, &config); err != nil {
		log.Printf("forward tailnet TCP: %v", err)
		return 1
	}
	return runVLLM(ctx, args)
}

// runVLLM starts vLLM and returns its exit status. On
// container shutdown it sends SIGTERM, then kills the
// child if it does not exit within WaitDelay.
func runVLLM(ctx context.Context, args []string) int {
	if len(args) > 0 && args[0] == "--memfd" {
		if len(args) < 2 || strings.HasPrefix(args[1], "-") {
			log.Print("--memfd requires a Hugging Face model ID")
			return 1
		}
		dir, err := os.MkdirTemp(hfHome, "model-")
		if err != nil {
			log.Print(err)
			return 1
		}
		defer os.RemoveAll(dir)
		repo := args[1]
		var weights checkpoint
		defer weights.close()
		if err := weights.stage(ctx, dir, repo, hubRevision(args[2:])); err != nil {
			log.Printf("stage %s: %v", repo, err)
			return 1
		}
		args = append([]string{dir, "--served-model-name", repo}, args[2:]...)
	}
	cmd := exec.CommandContext(ctx, "vllm", serveArgs(args)...)
	cmd.Env = childEnv(os.Environ())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Run(); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return 128 + int(status.Signal())
			}
			return exit.ExitCode()
		}
		if !errors.Is(err, context.Canceled) {
			log.Printf("run vllm: %v", err)
			return 1
		}
	}
	return 0
}

func serveArgs(args []string) []string {
	i := slices.Index(args, "--")
	if i < 0 {
		i = len(args)
	}
	out := append([]string{"serve"}, args[:i]...)
	out = append(out, "--uds=", "--host="+host, "--port="+strconv.Itoa(port), "--download-dir="+hubCache)
	return append(out, args[i:]...)
}

// childEnv lets the Hub and Transformers
// derive their cache paths from HF_HOME.
// Clear settings that would otherwise
// take precedence over that directory.
func childEnv(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "TS_AUTHKEY", "HF_HOME", "HF_HUB_CACHE", "HUGGINGFACE_HUB_CACHE",
			"HF_ASSETS_CACHE", "HUGGINGFACE_ASSETS_CACHE", "HF_XET_CACHE", "HF_MODULES_CACHE":
		default:
			out = append(out, entry)
		}
	}
	return append(out, "HF_HOME="+hfHome)
}

func checkSHM(size string) error {
	var st unix.Statfs_t
	if err := unix.Statfs(shm, &st); err != nil {
		return fmt.Errorf("stat %s: %w", shm, err)
	}
	if st.Type != unix.TMPFS_MAGIC {
		return fmt.Errorf("%s is not tmpfs", shm)
	}
	avail := st.Bavail * uint64(st.Bsize)
	log.Printf("%s: %d bytes available", shm, avail)
	if size != "" {
		min, err := parseSize(size)
		if err != nil {
			return fmt.Errorf("SHM_SIZE: %w", err)
		}
		if avail < min {
			return fmt.Errorf("%s has %d bytes available; SHM_SIZE=%s requires %d bytes", shm, avail, size, min)
		}
	}
	return os.MkdirAll(hfHome, 0700)
}

func parseSize(size string) (uint64, error) {
	shift := uint(0)
	if len(size) > 0 {
		if i := strings.IndexByte("KMGT", size[len(size)-1]); i >= 0 {
			shift = uint(i+1) * 10
			size = size[:len(size)-1]
		}
	}
	n, err := strconv.ParseUint(size, 10, 64-int(shift))
	if err != nil {
		return 0, err
	}
	return n << shift, nil
}
