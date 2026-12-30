package unixsock

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/control"
)

type daemon struct {
	runs       int
	err        error
	metricsErr error
}

func (d *daemon) Status() control.Status {
	return control.Status{Version: "test", PID: 7, Mode: "daily"}
}
func (d *daemon) Run() error { d.runs++; return d.err }
func (d *daemon) Metrics(context.Context) ([]byte, error) {
	return []byte("orca_daemon_cycles_total 3\n"), d.metricsErr
}

// socket is a short path: a Unix socket's must fit in 108 bytes.
func socket(t *testing.T) Socket {
	dir, err := os.MkdirTemp("", "orca-sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return Socket(filepath.Join(dir, "state", "daemon.sock"))
}

func TestServeAndAsk(t *testing.T) {
	s, d := socket(t), &daemon{}
	ctx := context.Background()
	if _, err := s.Status(ctx); !errors.Is(err, control.ErrNotRunning) {
		t.Errorf("no socket: %v", err)
	}
	stop, err := s.Serve(d)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{string(s): 0o600, filepath.Dir(string(s)): 0o700} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", path, st.Mode().Perm(), err, want)
		}
	}
	if st, err := s.Status(ctx); err != nil || st.Version != "test" || st.PID != 7 || st.Mode != "daily" {
		t.Errorf("status: %+v %v", st, err)
	}
	if err := s.Run(ctx); err != nil || d.runs != 1 {
		t.Errorf("run: %v, %d runs", err, d.runs)
	}
	d.err = control.ErrBusy
	if err := s.Run(ctx); !errors.Is(err, control.ErrBusy) {
		t.Errorf("busy: %v", err)
	}
	d.err = errors.New("disk on fire")
	if err := s.Run(ctx); err == nil || !strings.Contains(err.Error(), "500 Internal Server Error: disk on fire") {
		t.Errorf("failed: %v", err)
	}

	if text, err := s.Metrics(ctx); err != nil || string(text) != "orca_daemon_cycles_total 3\n" {
		t.Errorf("metrics: %q %v", text, err)
	}
	d.metricsErr = errors.New("docker gone")
	if _, err := s.Metrics(ctx); err == nil || !strings.Contains(err.Error(), "500 Internal Server Error: docker gone") {
		t.Errorf("metrics failed: %v", err)
	}

	// Only these: a wrong method or path is refused.
	c := http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", string(s))
	}}}
	d.metricsErr = nil
	resp, err := c.Get("http://orca/metrics")
	if err != nil || resp.Header.Get("Content-Type") != "text/plain; version=0.0.4" {
		t.Errorf("metrics: %v %v", resp, err)
	}
	if resp != nil {
		resp.Body.Close()
	}
	for _, r := range []struct{ method, path string }{{"GET", "/run"}, {"POST", "/status"}, {"GET", "/"}, {"POST", "/metrics"}} {
		req, _ := http.NewRequest(r.method, "http://orca"+r.path, nil)
		resp, err := c.Do(req)
		if err != nil || resp.StatusCode < 400 {
			t.Errorf("%s %s: %v %v", r.method, r.path, resp, err)
		}
		if resp != nil {
			resp.Body.Close()
		}
	}
	if d.runs != 3 {
		t.Errorf("runs %d", d.runs)
	}

	// A second daemon on the same socket is refused.
	if _, err := s.Serve(d); !errors.Is(err, control.ErrRunning) {
		t.Errorf("second daemon: %v", err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(string(s)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket left after stop: %v", err)
	}
	if _, err := s.Status(ctx); !errors.Is(err, control.ErrNotRunning) {
		t.Errorf("stopped: %v", err)
	}
}

func TestServeReplacesAStaleSocket(t *testing.T) {
	s := socket(t)
	if err := os.MkdirAll(filepath.Dir(string(s)), 0o700); err != nil {
		t.Fatal(err)
	}
	// A socket left by a daemon that died: nothing answers on it.
	l, err := net.Listen("unix", string(s))
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if _, err := s.Status(context.Background()); !errors.Is(err, control.ErrNotRunning) {
		t.Errorf("stale socket: %v", err)
	}
	stop, err := s.Serve(&daemon{})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.Status(ctx); err != nil {
		t.Errorf("replaced: %v", err)
	}
}

func TestServeFails(t *testing.T) {
	// The directory cannot be made: a file is in the way.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Socket(filepath.Join(dir, "f", "daemon.sock")).Serve(&daemon{}); err == nil || !strings.HasPrefix(err.Error(), "control socket: ") {
		t.Errorf("no directory: %v", err)
	}
	// Something that is not a socket, and cannot be removed, is in the way.
	busy := filepath.Join(dir, "busy")
	if err := os.MkdirAll(filepath.Join(busy, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Socket(busy).Serve(&daemon{}); err == nil || !strings.HasPrefix(err.Error(), "control socket: remove ") {
		t.Errorf("in the way: %v", err)
	}
	// Too long a path for a Unix socket.
	if _, err := Socket(filepath.Join(dir, strings.Repeat("x", 120))).Serve(&daemon{}); err == nil || !strings.HasPrefix(err.Error(), "control socket: ") {
		t.Errorf("long path: %v", err)
	}
}
