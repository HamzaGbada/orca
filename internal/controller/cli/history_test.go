package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/drivers/jsonl"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/fsmeasure"
	"github.com/HamzaGbada/orca/internal/modules/discovery"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/logs"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/report"
	"github.com/HamzaGbada/orca/internal/modules/telemetry"
)

func withHistory(store telemetry.Store, enabled bool) Connector {
	d := dockertest.New()
	return func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, Discovery: discovery.NewService(d),
			Telemetry: telemetry.Settings{Enabled: enabled, Retention: telemetry.DefaultRetention}, TelemetryStore: store}, nil
	}
}

func TestHistoryCommand(t *testing.T) {
	store := jsonl.Dir(t.TempDir())
	rec := telemetry.NewRecorder(store)
	start := time.Now().Add(-48 * time.Hour)
	for i, s := range []telemetry.Snapshot{
		{Time: start, Daemon: "dockertest", DiskUsed: 100e9, Images: 10e9, Containers: 1e6, Volumes: 2e9, BuildCache: 3e9, Logs: 5e6,
			VolumeSizes: map[string]int64{"pgdata": 1e9}, LogSizes: map[string]telemetry.Log{"c1": {Container: "api", Size: 5e6}}},
		{Time: start.Add(48 * time.Hour), Daemon: "dockertest", DiskUsed: 101e9, Images: 9e9, Containers: 1e6, Volumes: 2.4e9, BuildCache: 3e9, Logs: 9e6,
			VolumeSizes: map[string]int64{"pgdata": 1.4e9}, LogSizes: map[string]telemetry.Log{"c1": {Container: "api", Size: 9e6}}},
		{Time: start.Add(time.Hour), Daemon: "elsewhere", Images: 1}, // another daemon's
	} {
		if _, err := rec.Snapshot(s); err != nil && i < 2 {
			t.Fatal(err)
		}
	}
	for _, u := range []telemetry.Use{
		{Time: start.Add(time.Hour), Daemon: "dockertest", Kind: "image", ID: "sha256:" + strings.Repeat("a", 64), Name: "app:1"},
		{Time: start.Add(2 * time.Hour), Daemon: "dockertest", Kind: "image", ID: "sha256:" + strings.Repeat("a", 64), Name: "app:1"},
		{Time: start.Add(5 * time.Hour), Daemon: "dockertest", Kind: "image", ID: "sha256:" + strings.Repeat("a", 64), Name: "app:1"},
		{Time: start.Add(3 * time.Hour), Daemon: "dockertest", Kind: "volume", ID: "pgdata", Name: "pgdata"},
		{Time: start.Add(4 * time.Hour), Daemon: "dockertest", Kind: "image", ID: "sha256:" + strings.Repeat("b", 64), Name: "sha256:" + strings.Repeat("b", 64)},
	} {
		if err := rec.Use(u); err != nil {
			t.Fatal(err)
		}
	}

	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"history"}, nil, &out, &errOut, withHistory(store, true)); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	for _, want := range []string{
		"ORCA HISTORY: last 30 days\n2 snapshots, ",
		"STORAGE       THEN    NOW     CHANGE   PER DAY\n",
		"Disk used     100GB   101GB   +1GB     +500MB\n",
		"Images        10GB    9GB     -1GB     -500MB\n",
		"Containers    1MB     1MB     0B       0B\n",
		"Volumes       2GB     2.4GB   +400MB   +200MB\n",
		"Logs          5MB     9MB     +4MB     +2MB\n",
		"GROWING VOLUMES\nVOLUME   THEN   NOW     PER DAY\npgdata   1GB    1.4GB   +200MB\n",
		"GROWING LOGS\nCONTAINER   THEN   NOW   PER DAY\napi         5MB    9MB   +2MB\n",
		"MOST USED (recorded runs and mounts)\nKIND     NAME           USES   EVERY     LAST USED\n",
		"image    app:1          3      ~1 hour   43 hours ago\n",
		"image    bbbbbbbbbbbb   1      -         44 hours ago\n",
		"volume   pgdata         1      -         45 hours ago\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, out.String())
		}
	}

	out.Reset()
	if code := Run(context.Background(), []string{"history", "--json", "--days", "1"}, nil, &out, &errOut, withHistory(store, true)); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var s telemetry.Summary
	if err := json.Unmarshal(out.Bytes(), &s); err != nil || s.Snapshots != 1 || len(s.Uses) != 0 || s.Last.Images != 9e9 {
		t.Errorf("--days 1: %+v %v\n%s", s, err, out.String())
	}

	for enabled, want := range map[bool]string{
		true:  "No telemetry recorded on this Docker daemon in that time.\norca daemon records it while it runs (telemetry.enabled is true).\n",
		false: "Telemetry is off: set telemetry.enabled: true and run orca daemon (see configs/example.yaml).\n",
	} {
		out.Reset()
		if code := Run(context.Background(), []string{"history"}, nil, &out, &errOut, withHistory(jsonl.Dir(t.TempDir()), enabled)); code != exitOK ||
			!strings.Contains(out.String(), want) {
			t.Errorf("empty, enabled %v: exit %d\n%s", enabled, code, out.String())
		}
	}
	errOut.Reset()
	if code := Run(context.Background(), []string{"history", "--days", "0"}, nil, &out, &errOut, withHistory(store, true)); code != exitError ||
		!strings.Contains(errOut.String(), "--days must be at least 1") {
		t.Errorf("--days 0: exit %d %s", code, errOut.String())
	}
}

func TestHistoryRowsCapped(t *testing.T) {
	s := telemetry.Summary{Snapshots: 2, From: time.Now().Add(-time.Hour), To: time.Now()}
	for i := range historyRows + 2 {
		s.Volumes = append(s.Volumes, telemetry.Growth{Name: "v" + strings.Repeat("x", i), Then: 1, Now: 2})
		s.Uses = append(s.Uses, telemetry.UseTotal{Kind: "volume", ID: "v", Uses: 1, Last: time.Now()})
	}
	var b strings.Builder
	if err := writeHistory(&b, s, 7, true); err != nil {
		t.Fatal(err)
	}
	if strings.Count(b.String(), "and 2 more (--json)\n") != 2 || strings.Contains(b.String(), "v"+strings.Repeat("x", historyRows)+" ") {
		t.Errorf("rows not capped:\n%s", b.String())
	}
	if perDay(10, 59*time.Minute) != "-" || perDay(10, time.Hour) != "+240B" || signed(0) != "0B" {
		t.Errorf("perDay/signed: %s %s %s", perDay(10, 59*time.Minute), perDay(10, time.Hour), signed(0))
	}
}

// orca logs and orca report use the growth telemetry measured.
func TestMeasuredLogRates(t *testing.T) {
	store := jsonl.Dir(t.TempDir())
	now := time.Now()
	if _, err := telemetry.NewRecorder(store).Snapshot(telemetry.Snapshot{Time: now.Add(-48 * time.Hour), Daemon: "d1",
		LogSizes: map[string]telemetry.Log{"c1": {Container: "api", Size: 1000}}}); err != nil {
		t.Fatal(err)
	}
	inv := inventory.Inventory{DaemonTime: now, CollectedAt: now.Add(time.Hour), Host: inventory.Host{ID: "d1"}, Containers: []inventory.Container{
		{Container: engine.Container{ID: "c1", Name: "api"}, Log: inventory.Log{Size: 3000}},
		{Container: engine.Container{ID: "c2", Name: "web"}, Log: inventory.Log{Size: -1}},
	}}
	var errOut bytes.Buffer
	e := &env{stderr: &errOut, svc: &Services{Telemetry: telemetry.Settings{Enabled: true, Retention: telemetry.DefaultRetention}, TelemetryStore: store}}
	if r := measuredLogRates(e, inv); len(r) != 1 || r["c1"] != 1000 {
		t.Errorf("rates %v", r)
	}
	inv.Host.ID = "d2"
	if r := measuredLogRates(e, inv); len(r) != 0 {
		t.Errorf("another daemon: %v", r)
	}
	inv.Host.ID, inv.DaemonTime = "d1", time.Time{} // collected at now+1h: 2000 over 49h
	if r := measuredLogRates(e, inv); r["c1"] != 979 {
		t.Errorf("no daemon time: %v", r)
	}
	if r := measuredLogRates(&env{svc: &Services{TelemetryStore: store, Telemetry: telemetry.DefaultSettings}}, inv); r != nil {
		t.Errorf("telemetry off: %v", r)
	}
	e.svc.TelemetryStore = brokenStore{}
	if r := measuredLogRates(e, inv); r != nil || errOut.String() != "orca: warning: telemetry not read: permission denied\n" {
		t.Errorf("unreadable store: %v %q", r, errOut.String())
	}
	if g := growthText(logs.Entry{PerDay: 5 * mib, Measured: true}); g != "5.243MB (measured)" {
		t.Errorf("growth %q", g)
	}
	if g := growthText(logs.Entry{PerDay: -1}); g != "-" {
		t.Errorf("growth %q", g)
	}
}

// brokenStore cannot be listed.
type brokenStore struct{ telemetry.Store }

func (brokenStore) Names() ([]string, error) { return nil, errors.New("permission denied") }

func TestHistoryUnreadable(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"history"}, nil, &out, &errOut, withHistory(brokenStore{}, true)); code != exitError ||
		!strings.Contains(errOut.String(), "permission denied") {
		t.Errorf("exit %d: %s", code, errOut.String())
	}
}

// zeroClock is a daemon that reports no time.
type zeroClock struct{ *dockertest.Docker }

func (z zeroClock) Info(ctx context.Context) (engine.DaemonInfo, error) {
	info, err := z.Docker.Info(ctx)
	info.SystemTime = time.Time{}
	return info, err
}

// localDocker is a daemon on this host, so its logs are measured.
type localDocker struct{ *dockertest.Docker }

func (l localDocker) Info(ctx context.Context) (engine.DaemonInfo, error) {
	info, err := l.Docker.Info(ctx)
	info.Host = "unix:///var/run/docker.sock"
	return info, err
}

// logFiles measures every log at size.
type logFiles struct {
	fsmeasure.Measurer
	size int64
}

func (f logFiles) MeasureFiles(_ context.Context, path string) (fsmeasure.Usage, error) {
	return fsmeasure.Usage{Path: path, ApparentBytes: f.size}, nil
}

func (logFiles) Capacity(_ context.Context, path string) (fsmeasure.Capacity, error) {
	return fsmeasure.Capacity{Path: path, TotalBytes: 100, UsedBytes: 10, AvailBytes: 90}, nil
}

func TestHistoryEdges(t *testing.T) {
	// No daemon time: the window ends now; a 40-day-old snapshot is out.
	store := jsonl.Dir(t.TempDir())
	if _, err := telemetry.NewRecorder(store).Snapshot(telemetry.Snapshot{Time: time.Now().Add(-40 * 24 * time.Hour), Daemon: "dockertest"}); err != nil {
		t.Fatal(err)
	}
	connect := func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, Discovery: discovery.NewService(zeroClock{dockertest.New()}),
			Telemetry: telemetry.Settings{Enabled: true, Retention: telemetry.DefaultRetention}, TelemetryStore: store}, nil
	}
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"history"}, nil, &out, &errOut, connect); code != exitOK || !strings.Contains(out.String(), "No telemetry recorded") {
		t.Errorf("exit %d\n%s%s", code, out.String(), errOut.String())
	}

	// A disk measured at the start, not at the end; a long volume name.
	long := strings.Repeat("f", 64)
	s := telemetry.Summary{Snapshots: 2, From: time.Now().Add(-time.Hour), To: time.Now(), First: telemetry.Snapshot{DiskUsed: 5}, Last: telemetry.Snapshot{DiskUsed: -1},
		Uses: []telemetry.UseTotal{{Kind: "volume", ID: long, Name: long, Uses: 1, Last: time.Now()}}}
	var b strings.Builder
	if err := writeHistory(&b, s, 1, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "Disk used     5B     -     -        -\n") || !strings.Contains(b.String(), "volume   "+long+"   1") {
		t.Errorf("edges:\n%s", b.String())
	}
}

// End to end on a local daemon whose logs are measured: orca logs and
// orca report use the growth telemetry measured.
func TestLogsAndReportUseMeasuredGrowth(t *testing.T) {
	old := time.Now().Add(-10 * 24 * time.Hour)
	d := dockertest.New()
	d.AddImage(engine.Image{ID: "sha256:img", CreatedAt: old}, dockertest.Layer{DiffID: "sha256:l", Size: 10})
	d.AddContainer(engine.Container{ID: "c-api", Name: "api", ImageID: "sha256:img", State: "running", CreatedAt: old},
		engine.ContainerDetails{StartedAt: old, LogDriver: "json-file", LogPath: "/var/lib/docker/containers/c-api/c-api-json.log"})
	store := jsonl.Dir(t.TempDir())
	if _, err := telemetry.NewRecorder(store).Snapshot(telemetry.Snapshot{Time: time.Now().Add(-48 * time.Hour), Daemon: "dockertest",
		LogSizes: map[string]telemetry.Log{"c-api": {Container: "api", Size: 1_000_000}}}); err != nil {
		t.Fatal(err)
	}
	col := inventory.NewCollector(localDocker{d}, logFiles{size: 3_000_000}, nil, inventory.Options{Disk: pressure.DefaultThresholds, LargeLogBytes: 1 << 40})
	connect := func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, Inventory: col, GC: gc.NewService(col, gc.DefaultPolicy()),
			Telemetry: telemetry.Settings{Enabled: true, Retention: telemetry.DefaultRetention}, TelemetryStore: store}, nil
	}
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"logs"}, nil, &out, &errOut, connect); code != exitOK ||
		!strings.Contains(out.String(), "3MB    unlimited   1000kB (measured)   33MB") ||
		!strings.Contains(errOut.String(), "WARNING: api: unlimited log, 3MB now, 1000kB/day measured by telemetry: 33MB in 30 days.") {
		t.Errorf("orca logs: exit %d\n%s%s", code, out.String(), errOut.String())
	}
	out.Reset()
	if code := Run(context.Background(), []string{"report", "--json"}, nil, &out, &errOut, connect); code != exitOK {
		t.Fatalf("orca report: exit %d %s", code, errOut.String())
	}
	var r report.Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Logs.Projected30 < 32_999_000 || r.Logs.Projected30 > 33_001_000 {
		t.Errorf("projected %d (want about 3MB + 30 × 1MB) %v", r.Logs.Projected30, err)
	}
}
