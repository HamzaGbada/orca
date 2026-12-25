package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/layers"
)

func TestRepository(t *testing.T) {
	for ref, want := range map[string]string{
		"nginx:1.27":                    "nginx",
		"nginx@sha256:abc":              "nginx",
		"nginx":                         "nginx",
		"localhost:5000/app:1":          "localhost:5000/app",
		"localhost:5000/app":            "localhost:5000/app",
		"localhost:5000/app@sha256:abc": "localhost:5000/app",
		"ghcr.io/org/tool:v2":           "ghcr.io/org/tool",
	} {
		if got := repository(ref); got != want {
			t.Errorf("repository(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestRemovalErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want error // nil: returned as is
	}{
		{"not found", cerrdefs.ErrNotFound.WithMessage("No such container: x"), engine.ErrNotFound},
		{"daemon unavailable", cerrdefs.ErrUnavailable.WithMessage("shutting down"), engine.ErrTransient},
		{"context deadline", fmt.Errorf("request: %w", context.DeadlineExceeded), engine.ErrTransient},
		{"timed out read", &net.OpError{Op: "read", Net: "unix", Err: os.ErrDeadlineExceeded}, engine.ErrTransient},
		{"other network error", &net.OpError{Op: "dial", Net: "unix", Err: syscall.EACCES}, nil},
		{"connection reset", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, engine.ErrTransient},
		{"connection refused", fmt.Errorf("dial: %w", syscall.ECONNREFUSED), engine.ErrTransient},
		{"closed", fmt.Errorf("Delete: %w", io.EOF), engine.ErrTransient},
		{"cut short", io.ErrUnexpectedEOF, engine.ErrTransient},
		{"busy mount", cerrdefs.ErrUnknown.WithMessage("driver overlay2 failed to remove root filesystem: unlinkat /var/lib/docker/overlay2/x: device or resource busy"), engine.ErrTransient},
		{"in use", cerrdefs.ErrConflict.WithMessage("container is in use"), nil},
		{"running", cerrdefs.ErrConflict.WithMessage("cannot remove a running container"), nil},
		{"permission", cerrdefs.ErrPermissionDenied, nil},
		{"invalid", cerrdefs.ErrInvalidArgument, nil},
		{"other internal error", cerrdefs.ErrInternal.WithMessage("layer store corrupted"), nil},
	} {
		got := removal(tt.err)
		switch {
		case tt.want == nil && got != tt.err:
			t.Errorf("%s: %v, want it returned as is", tt.name, got)
		case tt.want != nil && !errors.Is(got, tt.want):
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		case tt.want != nil && !strings.Contains(got.Error(), tt.err.Error()):
			t.Errorf("%s: %q lost the cause %q", tt.name, got, tt.err)
		}
		if errors.Is(got, engine.ErrTransient) && errors.Is(got, engine.ErrNotFound) {
			t.Errorf("%s: both not found and transient", tt.name)
		}
	}
}

// TestRemovalErrorsFromTheClient classifies the Docker client's own errors
// for sockets that fail in each way.
func TestRemovalErrorsFromTheClient(t *testing.T) {
	dir := t.TempDir()
	socket := func(name string) string { return filepath.Join(dir, name) }

	// Bound but not listening: the daemon is down or restarting.
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: socket("refused.sock")}); err != nil {
		t.Fatal(err)
	}
	// Listening, but closing each connection: dropped mid-request.
	dropped, err := net.Listen("unix", socket("dropped.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer dropped.Close()
	go func() {
		for {
			c, err := dropped.Accept()
			if err != nil {
				return
			}
			_, _ = c.Read(make([]byte, 16))
			_ = c.Close()
		}
	}()
	// Listening, but not ours to use.
	denied, err := net.Listen("unix", socket("denied.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer denied.Close()
	if err := os.Chmod(socket("denied.sock"), 0); err != nil {
		t.Fatal(err)
	}

	for name, transient := range map[string]bool{
		"refused.sock": true, "dropped.sock": true,
		"missing.sock": false, // a wrong path, not a passing failure
	} {
		api, err := client.New(client.WithHost("unix://" + socket(name)))
		if err != nil {
			t.Fatal(err)
		}
		_, err = api.ContainerRemove(context.Background(), "x", client.ContainerRemoveOptions{})
		if got := errors.Is(removal(err), engine.ErrTransient); got != transient {
			t.Errorf("%s: %v: transient %v, want %v", name, err, got, transient)
		}
	}
	// Every removal method classifies its errors.
	api, err := client.New(client.WithHost("unix://" + socket("refused.sock")))
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{api: api}
	ctx := context.Background()
	_, cacheErr := c.RemoveBuildCache(ctx, "x")
	for name, err := range map[string]error{
		"image": c.RemoveImage(ctx, "sha256:x"), "container": c.RemoveContainer(ctx, "x"),
		"volume": c.RemoveVolume(ctx, "x"), "build cache": cacheErr,
	} {
		if !errors.Is(err, engine.ErrTransient) {
			t.Errorf("%s removal: %v, want transient", name, err)
		}
	}
	if os.Geteuid() != 0 { // root ignores the mode
		api, err := client.New(client.WithHost("unix://" + socket("denied.sock")))
		if err != nil {
			t.Fatal(err)
		}
		_, err = api.ContainerRemove(context.Background(), "x", client.ContainerRemoveOptions{})
		if !client.IsErrConnectionFailed(err) || errors.Is(removal(err), engine.ErrTransient) {
			t.Errorf("permission denied: %v: must be a permanent connection failure", err)
		}
	}
}

func TestChainIDsMatchTheLayersModule(t *testing.T) {
	diffIDs := []string{"sha256:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("b", 64), "sha256:" + strings.Repeat("c", 64)}
	want := layers.ChainIDs(diffIDs)
	got := chainIDs(diffIDs)
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, id := range want {
		if !got[id] {
			t.Errorf("chain ID %s missing from %v", id, got)
		}
	}
	if len(chainIDs(nil)) != 0 {
		t.Error("an image without layers has chain IDs")
	}
}
