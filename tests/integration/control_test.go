//go:build integration

package integration

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/bootstrap"
	"github.com/HamzaGbada/orca/internal/controller/cli"
	"github.com/HamzaGbada/orca/internal/drivers/unixsock"
	"github.com/HamzaGbada/orca/internal/extensions/control"
)

// TestDaemonSocketOnRealDocker runs orca daemon at safety level 0 (it
// deletes nothing) on the real Docker daemon, and asks it through its
// control socket for its status and a cycle.
func TestDaemonSocketOnRealDocker(t *testing.T) {
	connect(t)                                // skips without Docker
	state, err := os.MkdirTemp("", "orca-it") // short: a socket path fits in 108 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state) })
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", state)
	sock := unixsock.Socket(filepath.Join(state, "orca", "history", "daemon.sock"))
	args := []string{"daemon", "--set", "scheduler.enabled=true", "--set", "scheduler.level=0", "--set", "scheduler.mode=daily"}

	ctx, stop := context.WithCancel(context.Background())
	var logs bytes.Buffer
	exited := make(chan int)
	go func() { exited <- cli.Run(ctx, args, nil, &bytes.Buffer{}, &logs, bootstrap.Connect) }()
	defer func() {
		stop()
		if code := <-exited; code != 0 {
			t.Errorf("orca daemon: exit %d\n%s", code, logs.String())
		}
		if _, err := os.Stat(string(sock)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("socket left: %v", err)
		}
	}()

	var st control.Status
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if st, err = sock.Status(ctx); err == nil || time.Now().After(deadline) {
			break
		}
	}
	if err != nil || st.Mode != "daily" || st.SafetyLevel != 0 || st.Next == nil || st.Socket != string(sock) {
		t.Fatalf("status: %+v %v", st, err)
	}
	if info, err := os.Stat(string(sock)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("socket mode: %v %v", info.Mode(), err)
	}

	// A second daemon on the same history directory is refused.
	var second bytes.Buffer
	if code := cli.Run(context.Background(), args, nil, &bytes.Buffer{}, &second, bootstrap.Connect); code == 0 ||
		!strings.Contains(second.String(), "another orca daemon is running") {
		t.Errorf("second daemon: exit %d\n%s", code, second.String())
	}

	// orca daemon run, then orca daemon status, as a person would.
	var out, errOut bytes.Buffer
	if code := cli.Run(context.Background(), []string{"daemon", "run"}, nil, &out, &errOut, bootstrap.Connect); code != 0 {
		t.Fatalf("daemon run: exit %d %s", code, errOut.String())
	}
	for deadline := time.Now().Add(2 * time.Minute); st.Cycles == 0 && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		st, _ = sock.Status(ctx)
	}
	if l := st.Last; st.Cycles != 1 || l == nil || l.Trigger != "asked: daily" || l.AuditLog != "" ||
		!(strings.HasPrefix(l.Result, "analysis only (safety level 0)") || l.Result == "nothing to delete") {
		t.Errorf("asked cycle: %+v %+v\n%s", st, st.Last, logs.String())
	}
	out.Reset()
	if code := cli.Run(context.Background(), []string{"daemon", "status"}, nil, &out, &errOut, bootstrap.Connect); code != 0 ||
		!strings.Contains(out.String(), "Cycles:      1 since start\n") || !strings.Contains(out.String(), ", asked: daily (took ") {
		t.Errorf("daemon status: exit %d\n%s%s", code, out.String(), errOut.String())
	}
	// Its metrics, from a new look at the real Docker.
	text, err := sock.Metrics(ctx)
	for _, want := range []string{"\norca_storage_bytes ", "\norca_project_storage_bytes{project=\"(build cache)\"} ",
		"\norca_daemon_cycles_total 1\n", "\norca_daemon_last_cycle_success 1\n"} {
		if err != nil || !strings.Contains(string(text), want) {
			t.Errorf("metrics: %v, missing %q in\n%s", err, want, text)
		}
	}
}
