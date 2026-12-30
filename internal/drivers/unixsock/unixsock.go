// Package unixsock serves orca daemon's control surface (control.Daemon)
// as HTTP with JSON on a Unix domain socket, and is its client. No TCP
// port: only who can open the socket file (its owner: mode 0600, in a 0700
// directory) can ask.
//
//	GET  /status  200, the control.Status
//	POST /run     202 {"started":true}; 409 {"error":...} while a cycle runs
//
// Scripts can ask too: curl --unix-socket <socket> http://orca/status
package unixsock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/control"
)

// Socket is the path of the socket.
type Socket string

var _ control.Client = Socket("")

// Serve answers on the socket for d until stop is called; stop removes
// the socket. A socket a daemon still answers on is refused
// (control.ErrRunning); one left by a daemon that died is replaced.
func (s Socket) Serve(d control.Daemon) (stop func() error, err error) {
	path := string(s)
	if conn, err := net.DialTimeout("unix", path, time.Second); err == nil {
		conn.Close()
		return nil, fmt.Errorf("%w (%s)", control.ErrRunning, path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("control socket: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("control socket: %w", err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("control socket: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, fmt.Errorf("control socket: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, d.Status())
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		text, err := d.Metrics(r.Context())
		if err != nil {
			reply(w, http.StatusInternalServerError, failure{err.Error()})
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4") // the Prometheus text format
		_, _ = w.Write(text)
	})
	mux.HandleFunc("POST /run", func(w http.ResponseWriter, _ *http.Request) {
		switch err := d.Run(); {
		case errors.Is(err, control.ErrBusy):
			reply(w, http.StatusConflict, failure{err.Error()})
		case err != nil:
			reply(w, http.StatusInternalServerError, failure{err.Error()})
		default:
			reply(w, http.StatusAccepted, map[string]bool{"started": true})
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l) }() // http.ErrServerClosed once stopped
	return srv.Close, nil            // closing the listener removes the socket
}

type failure struct {
	Error string `json:"error"`
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// Status asks the daemon for its status.
func (s Socket) Status(ctx context.Context) (control.Status, error) {
	var st control.Status
	err := s.ask(ctx, http.MethodGet, "/status", http.StatusOK, &st)
	return st, err
}

// Run asks the daemon to start a cycle now.
func (s Socket) Run(ctx context.Context) error {
	return s.ask(ctx, http.MethodPost, "/run", http.StatusAccepted, nil)
}

// Metrics asks the daemon for its metrics' text.
func (s Socket) Metrics(ctx context.Context) ([]byte, error) {
	var text []byte
	err := s.ask(ctx, http.MethodGet, "/metrics", http.StatusOK, &text)
	return text, err
}

func (s Socket) ask(ctx context.Context, method, path string, want int, out any) error {
	c := http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", string(s))
		},
	}}
	req, err := http.NewRequestWithContext(ctx, method, "http://orca"+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("%w (no socket answers at %s)", control.ErrNotRunning, s)
		}
		return fmt.Errorf("orca daemon (%s): %w", s, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case want:
		switch o := out.(type) {
		case nil:
			return nil
		case *[]byte:
			*o, err = io.ReadAll(resp.Body)
			return err
		}
		return json.NewDecoder(resp.Body).Decode(out)
	case http.StatusConflict:
		return control.ErrBusy
	}
	var f failure
	_ = json.NewDecoder(resp.Body).Decode(&f)
	return fmt.Errorf("orca daemon (%s): %s: %s", s, resp.Status, f.Error)
}
