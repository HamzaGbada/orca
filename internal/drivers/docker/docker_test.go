package docker

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

func TestConnectDaemonUnavailable(t *testing.T) {
	host := "unix://" + filepath.Join(t.TempDir(), "missing.sock")

	_, err := Connect(context.Background(), Target{URL: host}, time.Second)
	if !errors.Is(err, engine.ErrUnavailable) {
		t.Errorf("err = %v, want engine.ErrUnavailable", err)
	}
}

func TestConnectTimeout(t *testing.T) {
	// A socket that accepts connections but never answers.
	sock := filepath.Join(t.TempDir(), "silent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
		}
	}()

	start := time.Now()
	_, err = Connect(context.Background(), Target{URL: "unix://" + sock}, 200*time.Millisecond)
	if !errors.Is(err, engine.ErrUnavailable) {
		t.Errorf("err = %v, want engine.ErrUnavailable", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Connect took %s, want it bounded by the timeout", elapsed)
	}
}

func TestConnectCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Connect(ctx, Target{URL: "unix://" + filepath.Join(t.TempDir(), "missing.sock")}, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
