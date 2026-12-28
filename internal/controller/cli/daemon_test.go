package cli

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/drivers/jsonl"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/scheduler"
	"github.com/HamzaGbada/orca/internal/modules/telemetry"
	usagerec "github.com/HamzaGbada/orca/internal/modules/usage"
)

func withScheduler(c scheduler.Config) Connector {
	return func(context.Context, Options) (*Services, error) {
		// No GC service and no executor: a cycle would panic, so none may run.
		return &Services{Close: func() error { return nil }, Scheduler: c, Disk: pressure.DefaultThresholds, ConfigSource: "/etc/orca/config.yaml",
			NewWatcher: testWatcher(dockertest.New(), nil), UsageFile: "/state/orca/history/usage.json"}, nil
	}
}

// savedFiles keeps the usage files a watcher writes.
type savedFiles struct {
	mu   sync.Mutex
	list []string
}

func (s *savedFiles) last() (string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.list) == 0 {
		return "", 0
	}
	return s.list[len(s.list)-1], len(s.list)
}

// testWatcher watches d; saved, when not nil, gets each usage file written.
func testWatcher(d *dockertest.Docker, saved *savedFiles) func(*slog.Logger, chan<- struct{}) *usagerec.Watcher {
	return func(log *slog.Logger, wake chan<- struct{}) *usagerec.Watcher {
		return usagerec.NewWatcher(d, usagerec.Memory{}, func(b []byte) error {
			if saved != nil {
				saved.mu.Lock()
				defer saved.mu.Unlock()
				saved.list = append(saved.list, string(b))
			}
			return nil
		}, log, wake)
	}
}

// A cycle saves the usage recorded so far (it reads it), and forgets the
// usage of what no longer exists.
func TestDaemonRecordsUsage(t *testing.T) {
	analysis := scheduler.Config{Enabled: true, Level: scheduler.AnalysisOnly, Mode: scheduler.Daily, At: scheduler.Clock{Hour: 3}, Interval: time.Minute}
	var written []string
	connect, d := mockDocker(t, analysis, &written, nil)
	d.AddVolume(engine.Volume{Name: "kept", Driver: "local"}, 0)
	var saved savedFiles
	withWatcher := func(ctx context.Context, o Options) (*Services, error) {
		s, err := connect(ctx, o)
		s.NewWatcher = testWatcher(d, &saved)
		return s, err
	}
	old := schedule
	t.Cleanup(func() { schedule = old })
	schedule = func(ctx context.Context, _ scheduler.Config, _ func() time.Time, _ func(context.Context, time.Duration, <-chan struct{}) scheduler.Nap,
		wake <-chan struct{}, cycle func(context.Context) error, _ func(time.Time)) error {
		if wake != nil {
			t.Error("a daily daemon gets early checks")
		}
		soon := time.Now().Add(50 * time.Millisecond) // after the watcher's start
		d.Emit(engine.Event{Type: "container", Action: "start", ActorID: "c-old", Time: soon})
		d.Emit(engine.Event{Type: "volume", Action: "mount", ActorID: "ghost", Time: soon})
		d.Emit(engine.Event{Type: "volume", Action: "mount", ActorID: "kept", Time: soon})
		recorded := false
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if err := cycle(ctx); err != nil {
				return err
			}
			last, _ := saved.last()
			recorded = recorded || strings.Contains(last, `"ghost"`)
			if recorded && strings.Contains(last, `"sha256:img": {`) && strings.Contains(last, `"kept": {`) && !strings.Contains(last, "ghost") {
				return nil
			}
		}
		last, _ := saved.last()
		t.Errorf("the ghost volume's mount not recorded (%v), then forgotten:\n%s", recorded, last)
		return nil
	}
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"daemon"}, nil, &out, &errOut, withWatcher); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
}

// In disk-pressure mode, an event that may take disk space asks for an
// early check; the usage is saved when the daemon stops.
func TestDaemonEarlyDiskCheck(t *testing.T) {
	d := dockertest.New()
	var saved savedFiles
	pressureMode := scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.DiskPressure, Interval: time.Minute}
	connect := func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, Scheduler: pressureMode, Disk: pressure.DefaultThresholds,
			NewWatcher: testWatcher(d, &saved), UsageFile: "/state/orca/history/usage.json"}, nil
	}
	old := schedule
	t.Cleanup(func() { schedule = old })
	woken := false
	schedule = func(ctx context.Context, _ scheduler.Config, _ func() time.Time, _ func(context.Context, time.Duration, <-chan struct{}) scheduler.Nap,
		wake <-chan struct{}, _ func(context.Context) error, _ func(time.Time)) error {
		d.Emit(engine.Event{Type: "image", Action: "pull", ActorID: "sha256:new", Time: time.Now().Add(50 * time.Millisecond)})
		select {
		case <-wake:
			woken = true
		case <-time.After(5 * time.Second):
		}
		return nil
	}
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"daemon"}, nil, &out, &errOut, connect); code != exitOK || !woken {
		t.Fatalf("exit %d, woken %v: %s", code, woken, errOut.String())
	}
	if last, n := saved.last(); n != 1 || !strings.Contains(last, `"daemon": "dockertest"`) {
		t.Errorf("saved at stop %d times:\n%s", n, last)
	}
	if !strings.Contains(errOut.String(), "usage_file=/state/orca/history/usage.json") {
		t.Errorf("start log:\n%s", errOut.String())
	}
}

func TestDaemonNeedsTheOptIn(t *testing.T) {
	// A deadline, so that a daemon started anyway stops (exit 0) instead of
	// waiting for 03:00.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var out, errOut bytes.Buffer
	code := Run(ctx, []string{"daemon"}, strings.NewReader(""), &out, &errOut, withScheduler(scheduler.Default))
	if code != exitError || out.Len() != 0 || !strings.Contains(errOut.String(), "the scheduler is disabled") || !strings.Contains(errOut.String(), "scheduler.enabled: true") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
}

func TestDaemonStartsAndStops(t *testing.T) {
	for _, tt := range []struct {
		c    scheduler.Config
		json bool
		want []string
	}{
		{scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.Daily, At: scheduler.Clock{Hour: 3}, Interval: time.Minute}, false,
			[]string{`level=INFO msg="orca daemon started" mode=daily safety_level=1 config=/etc/orca/config.yaml at=03:00 max_objects=0 max_run_time=0`, `msg="next gc" at=`, `msg="orca daemon stopped"`}},
		{scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.Interval, Interval: 6 * time.Hour, MaxObjects: 100, MaxRunTime: 30 * time.Minute}, false,
			[]string{`mode=interval safety_level=1 config=/etc/orca/config.yaml interval=6h0m0s max_objects=100 max_run_time=30m`, `msg="next gc" at=`}},
		{scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.Weekly, At: scheduler.Clock{Hour: 4, Minute: 30}, Day: time.Saturday, Interval: time.Minute}, false,
			[]string{`mode=weekly safety_level=1 config=/etc/orca/config.yaml day=Saturday at=04:30`}},
		{scheduler.Config{Enabled: true, Level: scheduler.PolicyApproved, Mode: scheduler.Weekly, At: scheduler.Clock{Hour: 4}, Interval: time.Minute}, true,
			[]string{`"msg":"orca daemon started","mode":"weekly","safety_level":2`, `"msg":"orca daemon stopped"`}},
	} {
		// Stopped (SIGTERM) right away: no cycle runs.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		args := []string{"daemon"}
		if tt.json {
			args = append(args, "--json")
		}
		var out, errOut bytes.Buffer
		code := Run(ctx, args, strings.NewReader(""), &out, &errOut, withScheduler(tt.c))
		if code != exitOK || out.Len() != 0 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tt.c.Mode, code, out.String(), errOut.String())
		}
		for _, w := range tt.want {
			if !strings.Contains(errOut.String(), w) {
				t.Errorf("%s: missing %q in\n%s", tt.c.Mode, w, errOut.String())
			}
		}
	}
}

func TestDaemonDiskPressureStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errOut bytes.Buffer
	c := scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.DiskPressure, Interval: 15 * time.Minute}
	if code := Run(ctx, []string{"daemon"}, strings.NewReader(""), &out, &errOut, withScheduler(c)); code != exitOK ||
		!strings.Contains(errOut.String(), `mode=disk-pressure safety_level=1 config=/etc/orca/config.yaml interval=15m0s warning=70`) {
		t.Errorf("exit %d\n%s", code, errOut.String())
	}
}

// Telemetry enabled: the daemon records each use and a snapshot after a
// cycle, and removes the months past the retention; disabled: nothing.
func TestDaemonRecordsTelemetry(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		analysis := scheduler.Config{Enabled: true, Level: scheduler.AnalysisOnly, Mode: scheduler.Daily, At: scheduler.Clock{Hour: 3}, Interval: time.Minute}
		var written []string
		connect, d := mockDocker(t, analysis, &written, nil)
		store := jsonl.Dir(t.TempDir())
		if err := store.Append("telemetry-uses-2000-01.jsonl", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		withTelemetry := func(ctx context.Context, o Options) (*Services, error) {
			s, err := connect(ctx, o)
			s.Telemetry, s.TelemetryStore = telemetry.Settings{Enabled: enabled, Retention: telemetry.DefaultRetention}, store
			return s, err
		}
		old := schedule
		schedule = func(ctx context.Context, _ scheduler.Config, _ func() time.Time, _ func(context.Context, time.Duration, <-chan struct{}) scheduler.Nap,
			_ <-chan struct{}, cycle func(context.Context) error, _ func(time.Time)) error {
			d.Emit(engine.Event{Type: "container", Action: "start", ActorID: "c-old", Time: time.Now().Add(50 * time.Millisecond),
				Attributes: map[string]string{"image": "app:1"}})
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				if err := cycle(ctx); err != nil {
					return err
				}
				if uses, _ := telemetry.ReadUses(store, "dockertest", time.Time{}); len(uses) > 0 {
					break
				}
			}
			return nil
		}
		var out, errOut bytes.Buffer
		code := Run(context.Background(), []string{"daemon"}, nil, &out, &errOut, withTelemetry)
		schedule = old
		if code != exitOK {
			t.Fatalf("exit %d: %s", code, errOut.String())
		}
		uses, _ := telemetry.ReadUses(store, "dockertest", time.Time{})
		snaps, _ := telemetry.ReadSnapshots(store, "dockertest", time.Time{})
		names, _ := store.Names()
		if !enabled {
			if len(names) != 1 || !strings.Contains(errOut.String(), "telemetry=false") {
				t.Errorf("disabled, yet wrote %v\n%s", names, errOut.String())
			}
			continue
		}
		if len(uses) != 1 || uses[0] != (telemetry.Use{Time: uses[0].Time, Daemon: "dockertest", Kind: "image", ID: "sha256:img", Name: "app:1"}) {
			t.Errorf("uses %+v", uses)
		}
		if len(snaps) != 1 || snaps[0].Images != 300 { // more cycles, one snapshot an hour
			t.Errorf("snapshots %+v", snaps)
		}
		if slices.Contains(names, "telemetry-uses-2000-01.jsonl") || !strings.Contains(errOut.String(), `msg="old telemetry removed" file=telemetry-uses-2000-01.jsonl`) ||
			!strings.Contains(errOut.String(), "telemetry=true") {
			t.Errorf("files %v\n%s", names, errOut.String())
		}
	}
}

func TestDaemonLogsMinFree(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.DiskPressure, Interval: 15 * time.Minute}
	connect := func(ctx context.Context, o Options) (*Services, error) {
		s, err := withScheduler(c)(ctx, o)
		s.Disk.MinFree = 10e9
		return s, err
	}
	var out, errOut bytes.Buffer
	if code := Run(ctx, []string{"daemon"}, strings.NewReader(""), &out, &errOut, connect); code != exitOK ||
		!strings.Contains(errOut.String(), `interval=15m0s warning=70 min_free=10GB max_objects=0`) {
		t.Errorf("exit %d\n%s", code, errOut.String())
	}
}
