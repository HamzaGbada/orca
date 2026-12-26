package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/drivers/jsonl"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/scheduler"
)

// mockServices are the services on the in-memory Docker: a stopped
// container and its untagged image, both SAFE. written receives what
// WriteMetrics is given.
func mockServices(t *testing.T, c scheduler.Config, written *[]string, writeErr error) Connector {
	connect, _ := mockDocker(t, c, written, writeErr)
	return connect
}

func mockDocker(t *testing.T, c scheduler.Config, written *[]string, writeErr error) (Connector, *dockertest.Docker) {
	old := time.Now().Add(-60 * 24 * time.Hour)
	d := dockertest.New()
	d.AddImage(engine.Image{ID: "sha256:img", CreatedAt: old}, dockertest.Layer{DiffID: "sha256:l1", Size: 300})
	d.AddContainer(engine.Container{ID: "c-old", Name: "old", ImageID: "sha256:img", State: "exited", CreatedAt: old},
		engine.ContainerDetails{StartedAt: old, FinishedAt: old})
	col := inventory.NewCollector(d, nil, nil, inventory.Options{Disk: pressure.DefaultThresholds})
	policy := gc.DefaultPolicy()
	history := jsonl.Dir(t.TempDir())
	return func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, Scheduler: c, Disk: pressure.DefaultThresholds,
			GC: gc.NewService(col, policy),
			NewExecutor: func(_ context.Context, o executor.Origin) (Executor, error) {
				return executor.New(d, executor.NewInspector(d), d, executor.NewPlanner(col, policy), nil, history, o, executor.DefaultPolicy), nil
			},
			History:      func() (executor.History, error) { return executor.ReadHistory(history) },
			WriteMetrics: func(b []byte) error { *written = append(*written, string(b)); return writeErr },
			MetricsFile:  "/state/orca/history/metrics.txt",
			NewWatcher:   testWatcher(d, nil),
		}, nil
	}, d
}

func TestMetricsCommand(t *testing.T) {
	var written []string
	connect := mockServices(t, scheduler.Config{}, &written, nil)
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"metrics"}, nil, &out, &errOut, connect); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	for _, want := range []string{"# TYPE orca_storage_bytes gauge\norca_storage_bytes 300\n", `orca_candidates_total{class="safe"} 2`,
		`orca_gc_runs_total{outcome="success"} 0`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	if code := Run(context.Background(), []string{"metrics", "--json"}, nil, &out, &errOut, connect); code != exitOK ||
		!strings.Contains(out.String(), `"storage_bytes": 300`) || !strings.Contains(out.String(), `"safe": 2`) {
		t.Errorf("exit %d, JSON:\n%s", code, out.String())
	}
	if len(written) != 0 {
		t.Error("orca metrics wrote the daemon's file")
	}
}

// oneCycle makes orca daemon run exactly one cycle, then stop.
func oneCycle(t *testing.T) {
	old := schedule
	schedule = func(ctx context.Context, _ scheduler.Config, _ func() time.Time, _ func(context.Context, time.Duration, <-chan struct{}) scheduler.Nap,
		_ <-chan struct{}, cycle func(context.Context) error, _ func(time.Time)) error {
		return cycle(ctx)
	}
	t.Cleanup(func() { schedule = old })
}

func TestDaemonWritesMetrics(t *testing.T) {
	oneCycle(t)
	daily := scheduler.Config{Enabled: true, Mode: scheduler.Daily, At: scheduler.Clock{Hour: 3}, Interval: time.Minute}

	// Level 0: the cycle's own plan gives the metrics.
	var written []string
	daily.Level = scheduler.AnalysisOnly
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"daemon"}, nil, &out, &errOut, mockServices(t, daily, &written, nil)); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if len(written) != 1 || !strings.Contains(written[0], `orca_candidates_total{class="safe"} 2`) ||
		!strings.Contains(errOut.String(), "metrics_file=/state/orca/history/metrics.txt") {
		t.Errorf("written %q\n%s", written, errOut.String())
	}

	// Level 1: the cycle deletes both, then a new look gives the metrics.
	written = nil
	daily.Level = scheduler.SafeOnly
	errOut.Reset()
	if code := Run(context.Background(), []string{"daemon"}, nil, &out, &errOut, mockServices(t, daily, &written, nil)); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if len(written) != 1 || !strings.Contains(written[0], "orca_storage_bytes 0\n") || !strings.Contains(written[0], `orca_candidates_total{class="safe"} 0`) ||
		!strings.Contains(written[0], `orca_gc_runs_total{outcome="success"} 1`) {
		t.Errorf("written after the run %q\n%s", written, errOut.String())
	}

	// A later cycle can't look at Docker: its metrics are not written
	// from the earlier cycle's look.
	old := schedule
	t.Cleanup(func() { schedule = old })
	written = nil
	connect, d := mockDocker(t, daily, &written, nil)
	schedule = func(ctx context.Context, _ scheduler.Config, _ func() time.Time, _ func(context.Context, time.Duration, <-chan struct{}) scheduler.Nap,
		_ <-chan struct{}, cycle func(context.Context) error, _ func(time.Time)) error {
		if err := cycle(ctx); err != nil {
			return err
		}
		d.Unavailable(fmt.Errorf("%w: Cannot connect to the Docker daemon", engine.ErrUnavailable))
		return cycle(ctx)
	}
	errOut.Reset()
	if code := Run(context.Background(), []string{"daemon"}, nil, &out, &errOut, connect); code != exitOK || len(written) != 1 {
		t.Errorf("exit %d, %d metrics written, want 1 (the first cycle's)\n%s", code, len(written), errOut.String())
	}
	oneCycle(t)

	// The file can't be written: logged, the daemon goes on.
	written = nil
	daily.Level = scheduler.AnalysisOnly
	errOut.Reset()
	if code := Run(context.Background(), []string{"daemon"}, nil, &out, &errOut, mockServices(t, daily, &written, errors.New("disk full"))); code != exitOK ||
		!strings.Contains(errOut.String(), `msg="metrics not updated" file=/state/orca/history/metrics.txt error="disk full"`) {
		t.Errorf("exit %d\n%s", code, errOut.String())
	}
}
