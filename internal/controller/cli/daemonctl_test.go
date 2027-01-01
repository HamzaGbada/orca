package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/drivers/unixsock"
	"github.com/HamzaGbada/orca/internal/extensions/control"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/scheduler"
	usagerec "github.com/HamzaGbada/orca/internal/modules/usage"
)

// shortSocket is a socket path short enough for a Unix socket (108 bytes).
func shortSocket(t *testing.T) unixsock.Socket {
	dir, err := os.MkdirTemp("", "orca-cli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return unixsock.Socket(filepath.Join(dir, "daemon.sock"))
}

// client is orca daemon status and run, asking sock.
func client(sock unixsock.Socket, opts *[]Options) Connector {
	return func(_ context.Context, o Options) (*Services, error) {
		if opts != nil {
			*opts = append(*opts, o)
		}
		return &Services{Close: func() error { return nil }, Control: sock, ControlSocket: string(sock)}, nil
	}
}

func runCLI(t *testing.T, connect Connector, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := Run(context.Background(), args, nil, &out, &errOut, connect)
	return code, out.String(), errOut.String()
}

// End to end on a socket: the daemon's status, a cycle asked for (busy
// while it runs), its result; the socket gone once the daemon stopped.
func TestDaemonControl(t *testing.T) {
	sock := shortSocket(t)
	c := scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.Daily, At: scheduler.Clock{Hour: 3}, Interval: time.Minute,
		MaxObjects: 100, MaxRunTime: 30 * time.Minute}
	var written []string
	connect, _ := mockDocker(t, c, &written, nil)
	gate := make(chan struct{})
	daemon := func(ctx context.Context, o Options) (*Services, error) {
		s, err := connect(ctx, o)
		s.ServeControl, s.ControlSocket = sock.Serve, string(sock)
		newExecutor := s.NewExecutor
		s.NewExecutor = func(ctx context.Context, o executor.Origin) (Executor, error) {
			<-gate // the cycle runs until the test lets it go on
			return newExecutor(ctx, o)
		}
		return s, err
	}
	next := time.Date(time.Now().Year()+1, 1, 1, 3, 0, 0, 0, time.Local) // always ahead
	old := schedule
	t.Cleanup(func() { schedule = old })
	schedule = func(ctx context.Context, _ scheduler.Config, _ func() time.Time, _ func(context.Context, time.Duration, <-chan struct{}) scheduler.Nap,
		_ <-chan struct{}, _ func(context.Context) error, due func(time.Time)) error {
		due(next)
		var opts []Options
		code, out, errOut := runCLI(t, client(sock, &opts), "daemon", "status")
		for _, want := range []string{"ORCA DAEMON: running since ", fmt.Sprintf("pid %d, version %s\n", os.Getpid(), Version),
			"Schedule:    daily at 03:00, safety level 1\n", "Limits:      100 objects, 30m per cycle\n",
			"Next GC:     " + next.Format("2006-01-02 15:04") + " (in ", "Now:         idle\n", "Cycles:      0 since start\n", "Socket:      " + string(sock) + "\n"} {
			if code != exitOK || !strings.Contains(out, want) {
				t.Errorf("status: exit %d, missing %q in\n%s%s", code, want, out, errOut)
			}
		}
		if strings.Contains(out, "Last cycle") || len(opts) != 1 || !opts[0].NoDocker {
			t.Errorf("status before a cycle, opts %+v:\n%s", opts, out)
		}

		if code, out, errOut := runCLI(t, client(sock, nil), "daemon", "run"); code != exitOK || !strings.Contains(out, "orca daemon: a cycle started") {
			t.Errorf("run: exit %d\n%s%s", code, out, errOut)
		}
		if code, _, errOut := runCLI(t, client(sock, nil), "daemon", "run", "--json"); code != exitError || errOut != "orca: a cycle is already running\n" {
			t.Errorf("run while one runs: exit %d %q", code, errOut)
		}
		if st, err := sock.Status(ctx); err != nil || st.Running == nil || st.Cycles != 0 {
			t.Errorf("running: %+v %v", st, err)
		}
		close(gate)
		var st control.Status
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && st.Cycles == 0; time.Sleep(10 * time.Millisecond) {
			st, _ = sock.Status(ctx)
		}
		if l := st.Last; st.Cycles != 1 || st.Running != nil || l == nil || l.Trigger != "asked: daily" || l.Result != "gc run finished" ||
			l.Outcome != executor.Success || l.Completed != 2 || l.AuditLog == "" || l.EndedAt.Before(l.StartedAt) {
			t.Errorf("after the asked cycle: %+v %+v", st, st.Last)
		}
		code, out, _ = runCLI(t, client(sock, nil), "daemon", "status")
		if want := "             gc run finished: SUCCESS, 2 deleted, 0 failed, 0 skipped, 0 aborted, 0B recovered\n             audit log: "; code != exitOK ||
			!strings.Contains(out, "Last cycle:  ") || !strings.Contains(out, ", asked: daily (took ") || !strings.Contains(out, want) {
			t.Errorf("status after:\n%s", out)
		}
		// Its metrics: a new look at Docker, with the daemon's own.
		text, err := sock.Metrics(ctx)
		for _, want := range []string{"\norca_daemon_cycles_total 1\n", "\norca_daemon_last_cycle_success 1\n",
			fmt.Sprintf("\norca_daemon_last_cycle_timestamp_seconds %d\n", st.Last.EndedAt.Unix()), "\norca_reclaimable_bytes{class=\"safe\"} 0\n",
			"\norca_project_storage_bytes{project=\"(build cache)\"} 0\n"} {
			if err != nil || !strings.Contains(string(text), want) {
				t.Errorf("metrics: %v, missing %q in\n%s", err, want, text)
			}
		}
		code, out, _ = runCLI(t, client(sock, nil), "daemon", "status", "--json")
		var js control.Status
		if err := json.Unmarshal([]byte(out), &js); code != exitOK || err != nil || js.Last == nil || js.Last.Trigger != "asked: daily" || js.Mode != "daily" {
			t.Errorf("status --json: %v\n%s", err, out)
		}
		return nil
	}
	code, _, errOut := runCLI(t, daemon, "daemon")
	if code != exitOK || !strings.Contains(errOut, `msg="cycle asked for (orca daemon run)"`) || !strings.Contains(errOut, "socket="+string(sock)) ||
		!strings.Contains(errOut, `msg="gc run finished" trigger="asked: daily" outcome=SUCCESS`) {
		t.Errorf("daemon: exit %d\n%s", code, errOut)
	}
	// The metrics file after the cycle has the daemon's metrics too.
	if n := len(written); n != 1 || !strings.Contains(written[0], "\norca_daemon_cycles_total 1\n") ||
		!strings.Contains(written[0], "\norca_daemon_last_cycle_success 1\n") {
		t.Errorf("metrics file (%d writes):\n%s", n, written)
	}
	if code, _, errOut := runCLI(t, client(sock, nil), "daemon", "status"); code != exitError ||
		errOut != "orca: no orca daemon is running (no socket answers at "+string(sock)+")\n" {
		t.Errorf("after stop: exit %d %q", code, errOut)
	}
}

// Another daemon answers on the socket: this one stops before it watches
// or records anything. A socket that can't be made is only a warning.
func TestDaemonSocketErrors(t *testing.T) {
	c := scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.Daily, At: scheduler.Clock{Hour: 3}, Interval: time.Minute}
	for _, tt := range []struct {
		err  error
		code int
		want string
	}{
		{fmt.Errorf("%w (/h/daemon.sock)", control.ErrRunning), exitError, "orca: another orca daemon is running (/h/daemon.sock)\n"},
		{errors.New("control socket: bind: invalid argument"), exitOK,
			`level=WARN msg="control socket not available: orca daemon status and run won't reach this daemon" error="control socket: bind: invalid argument"`},
	} {
		watched, scheduled := false, false
		connect := func(context.Context, Options) (*Services, error) {
			return &Services{Close: func() error { return nil }, Scheduler: c, Disk: pressure.DefaultThresholds,
				ServeControl: func(control.Daemon) (func() error, error) { return nil, tt.err },
				NewWatcher: func(log *slog.Logger, wake chan<- struct{}) *usagerec.Watcher {
					watched = true
					return testWatcher(dockertest.New(), nil)(log, wake)
				}}, nil
		}
		old := schedule
		schedule = func(context.Context, scheduler.Config, func() time.Time, func(context.Context, time.Duration, <-chan struct{}) scheduler.Nap,
			<-chan struct{}, func(context.Context) error, func(time.Time)) error {
			scheduled = true
			return nil
		}
		code, _, errOut := runCLI(t, connect, "daemon")
		schedule = old
		if code != tt.code || !strings.Contains(errOut, tt.want) || watched != (tt.code == exitOK) || scheduled != (tt.code == exitOK) {
			t.Errorf("%v: exit %d, watched %v, scheduled %v\n%s", tt.err, code, watched, scheduled, errOut)
		}
	}
}

func TestDaemonStateStarting(t *testing.T) {
	var d daemonState
	if err := d.Run(); err == nil || err.Error() != "orca daemon is starting: try again" {
		t.Errorf("not ready: %v", err)
	}
	d.ready(func() error { return control.ErrBusy })
	if err := d.Run(); !errors.Is(err, control.ErrBusy) {
		t.Errorf("ready: %v", err)
	}
}

func TestWriteDaemonStatus(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	next, running := now.Add(15*time.Minute), now.Add(-2*time.Minute)
	st := control.Status{Version: "0.6.0", PID: 42, StartedAt: now.Add(-3 * time.Hour), Schedule: "disk checked every 15m, GC at WARNING (70%) or above",
		Mode: "disk-pressure", SafetyLevel: 2, MaxObjects: 5, MaxRunTime: "1h", Next: &next, Running: &running, Cycles: 4, Socket: "/h/daemon.sock",
		Last: &control.Cycle{Trigger: "disk-pressure WARNING 71.0%", StartedAt: now.Add(-time.Hour), EndedAt: now.Add(-time.Hour + 90*time.Second),
			Result: "gc run stopped", Error: "audit log full", Outcome: "PARTIAL SUCCESS", Completed: 2, Failed: 0, Aborted: 3, Recovered: 2e9, AuditLog: "/h/gc-run-1.jsonl"}}
	var b strings.Builder
	writeDaemonStatus(&b, st, now)
	want := "ORCA DAEMON: running since 2026-12-30 09:00 (3 hours), pid 42, version 0.6.0\n" +
		"Schedule:    disk checked every 15m, GC at WARNING (70%) or above, safety level 2\n" +
		"Limits:      5 objects, 1h per cycle\n" +
		"Next check:  2026-12-30 12:15 (in 15 minutes)\n" +
		"Now:         a cycle is running, since 2026-12-30 11:58 (2 minutes)\n" +
		"Cycles:      4 since start\n" +
		"Last cycle:  2026-12-30 11:00, disk-pressure WARNING 71.0% (took 1 minute)\n" +
		"             gc run stopped: PARTIAL SUCCESS, 2 deleted, 0 failed, 0 skipped, 3 aborted, 2GB recovered\n" +
		"             error: audit log full\n" +
		"             audit log: /h/gc-run-1.jsonl\n" +
		"Socket:      /h/daemon.sock\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
	b.Reset()
	st.Next = &now
	if writeDaemonStatus(&b, st, now); !strings.Contains(b.String(), "Next check:  2026-12-30 12:00 (due now)\n") {
		t.Errorf("due:\n%s", b.String())
	}
	st.Next, st.Running, st.Last = nil, nil, &control.Cycle{Trigger: "daily", StartedAt: now, EndedAt: now, Result: "nothing to delete"}
	b.Reset()
	writeDaemonStatus(&b, st, now)
	if out := b.String(); strings.Contains(out, "Next") || !strings.Contains(out, "Now:         idle\n") ||
		!strings.Contains(out, "(took under a minute)\n             nothing to delete\nSocket:") {
		t.Errorf("idle:\n%s", out)
	}
}

func TestScheduleText(t *testing.T) {
	for c, want := range map[scheduler.Config]string{
		{Mode: scheduler.Daily, At: scheduler.Clock{Hour: 3}}:                                 "daily at 03:00",
		{Mode: scheduler.Weekly, Day: time.Friday, At: scheduler.Clock{Hour: 22, Minute: 30}}: "weekly, Friday at 22:30",
		{Mode: scheduler.Interval, Interval: 6 * time.Hour}:                                   "every 6h",
		{Mode: scheduler.DiskPressure, Interval: 15 * time.Minute}:                            "disk checked every 15m, GC at WARNING (70%) or above",
	} {
		if got := scheduleText(c, pressure.DefaultThresholds); got != want {
			t.Errorf("%s: %q, want %q", c.Mode, got, want)
		}
	}
}

// gated is a daemon on sock whose deletion runs wait for gate; arrivals
// counts the runs that reached it.
func gated(t *testing.T, sock unixsock.Socket, gate <-chan struct{}, arrivals *atomic.Int32) Connector {
	c := scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.Daily, At: scheduler.Clock{Hour: 3}, Interval: time.Minute,
		MaxObjects: 100, MaxRunTime: 30 * time.Minute}
	var written []string
	connect, _ := mockDocker(t, c, &written, nil)
	return func(ctx context.Context, o Options) (*Services, error) {
		s, err := connect(ctx, o)
		s.ServeControl, s.ControlSocket = sock.Serve, string(sock)
		newExecutor := s.NewExecutor
		s.NewExecutor = func(ctx context.Context, o executor.Origin) (Executor, error) {
			arrivals.Add(1)
			<-gate
			return newExecutor(ctx, o)
		}
		return s, err
	}
}

// A scheduled cycle due while an asked one runs waits for it.
func TestDaemonCyclesOneAtATime(t *testing.T) {
	sock, gate := shortSocket(t), make(chan struct{})
	var arrivals atomic.Int32
	old := schedule
	t.Cleanup(func() { schedule = old })
	schedule = func(ctx context.Context, _ scheduler.Config, _ func() time.Time, _ func(context.Context, time.Duration, <-chan struct{}) scheduler.Nap,
		_ <-chan struct{}, cycle func(context.Context) error, _ func(time.Time)) error {
		if err := sock.Run(ctx); err != nil {
			t.Fatal(err)
		}
		done := make(chan error)
		go func() { done <- cycle(ctx) }() // due now
		time.Sleep(100 * time.Millisecond)
		if n := arrivals.Load(); n != 1 {
			t.Errorf("%d runs at once", n)
		}
		close(gate)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		// The asked cycle deleted everything: the scheduled one had nothing left.
		if st, err := sock.Status(ctx); err != nil || st.Cycles != 2 || st.Last.Trigger != "daily" || st.Last.Result != "nothing to delete" || arrivals.Load() != 1 {
			t.Errorf("after: %+v %v, %d runs", st.Last, err, arrivals.Load())
		}
		return nil
	}
	if code, _, errOut := runCLI(t, gated(t, sock, gate, &arrivals), "daemon"); code != exitOK {
		t.Errorf("exit %d\n%s", code, errOut)
	}
}

// Stopping, the daemon waits for an asked cycle to end.
func TestDaemonWaitsForAnAskedCycle(t *testing.T) {
	sock, gate := shortSocket(t), make(chan struct{})
	var arrivals atomic.Int32
	old := schedule
	t.Cleanup(func() { schedule = old })
	schedule = func(ctx context.Context, _ scheduler.Config, _ func() time.Time, _ func(context.Context, time.Duration, <-chan struct{}) scheduler.Nap,
		_ <-chan struct{}, _ func(context.Context) error, _ func(time.Time)) error {
		if err := sock.Run(ctx); err != nil {
			t.Fatal(err)
		}
		for arrivals.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		time.AfterFunc(100*time.Millisecond, func() { close(gate) })
		return nil // stopping while the cycle runs
	}
	code, _, errOut := runCLI(t, gated(t, sock, gate, &arrivals), "daemon")
	if code != exitOK || !strings.Contains(errOut, `msg="gc run finished" trigger="asked: daily" outcome=SUCCESS`) {
		t.Errorf("exit %d\n%s", code, errOut)
	}
}

func TestDaemonOf(t *testing.T) {
	started, ended := time.Unix(100, 0), time.Unix(160, 0)
	if d := daemonOf(control.Status{}); d.Cycles != 0 || d.LastCycle != nil || d.LastSuccess {
		t.Errorf("before a cycle: %+v", d)
	}
	for _, c := range []struct {
		last control.Cycle
		ok   bool
	}{
		{control.Cycle{Result: "nothing to delete"}, true}, // no run
		{control.Cycle{Outcome: executor.Success}, true},
		{control.Cycle{Outcome: executor.PartialSuccess}, false},
		{control.Cycle{Outcome: executor.Failure}, false},
		{control.Cycle{Outcome: executor.Unfinished}, false},
		{control.Cycle{Error: "planning failed"}, false}, // no run
		{control.Cycle{Outcome: executor.Success, Error: "metrics"}, false},
	} {
		c.last.StartedAt, c.last.EndedAt = started, ended
		d := daemonOf(control.Status{Cycles: 3, Last: &c.last})
		if d.Cycles != 3 || d.LastCycle == nil || !d.LastCycle.Equal(ended) || d.LastSuccess != c.ok {
			t.Errorf("%+v: %+v", c.last, d)
		}
	}
}
