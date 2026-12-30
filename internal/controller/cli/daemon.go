package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/docker/go-units"

	"github.com/HamzaGbada/orca/internal/extensions/control"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/scheduler"
	"github.com/HamzaGbada/orca/internal/modules/telemetry"
	usagerec "github.com/HamzaGbada/orca/internal/modules/usage"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// daemonCmd is orca daemon (S3-022): GC on the configured schedule, at
// the configured safety level (scheduler.level), until stopped (SIGTERM, Ctrl-C). It logs to stderr, as
// text or, with --json, as JSON lines.
func daemonCmd(*flag.FlagSet) func(context.Context, *env) error {
	return func(ctx context.Context, e *env) error {
		c := e.svc.Scheduler
		if !c.Enabled {
			return errors.New("the scheduler is disabled: orca daemon deletes with nobody confirming, so it runs only with scheduler.enabled: true in the configuration (see configs/example.yaml)")
		}
		var h slog.Handler = slog.NewTextHandler(e.stderr, nil)
		if e.json {
			h = slog.NewJSONHandler(e.stderr, nil)
		}
		log := slog.New(h)
		// The control socket first: another daemon answering on it (the same
		// history directory) ends this one before it touches anything.
		st := &daemonState{metrics: func(ctx context.Context, st control.Status) ([]byte, error) {
			a, err := e.svc.GC.Analyze(ctx)
			if err != nil {
				return nil, err
			}
			return daemonMetrics(e, a, st)
		}, status: control.Status{Version: Version, PID: os.Getpid(), StartedAt: time.Now(),
			Schedule: scheduleText(c, e.svc.Disk), Mode: string(c.Mode), SafetyLevel: int(c.Level),
			MaxObjects: c.MaxObjects, MaxRunTime: duration.Format(c.MaxRunTime), Socket: e.svc.ControlSocket,
			MetricsFile: e.svc.MetricsFile, UsageFile: e.svc.UsageFile, Telemetry: e.svc.Telemetry.Enabled}}
		var asking sync.WaitGroup // a cycle asked for, waited for at stop
		defer asking.Wait()
		if e.svc.ServeControl != nil {
			stop, err := e.svc.ServeControl(st)
			switch {
			case errors.Is(err, control.ErrRunning):
				return err
			case err != nil:
				log.Warn("control socket not available: orca daemon status and run won't reach this daemon", "error", err)
			default:
				defer stop()
			}
		}
		// The usage watcher records image and volume uses from the event
		// stream, saved every minute and before each cycle (which reads
		// them); in disk-pressure mode, events that may take disk space
		// ask for an early check.
		var wake chan struct{}
		if c.Mode == scheduler.DiskPressure {
			wake = make(chan struct{}, 1)
		}
		w := e.svc.NewWatcher(log, wake)
		// Telemetry, when enabled: each use, and a snapshot after a cycle
		// (at most hourly); months past the retention are removed.
		var rec *telemetry.Recorder
		if e.svc.Telemetry.Enabled {
			rec = telemetry.NewRecorder(e.svc.TelemetryStore)
			w.OnUse = func(u usagerec.Use) {
				if err := rec.Use(telemetry.Use{Time: u.Time, Daemon: u.Daemon, Kind: u.Kind, ID: u.ID, Name: u.Name}); err != nil {
					log.Warn("telemetry not recorded", "error", err)
				}
			}
		}
		save := func() {
			if err := w.Save(); err != nil {
				log.Warn("usage not saved", "file", e.svc.UsageFile, "error", err)
			}
		}
		wctx, stopWatching := context.WithCancel(ctx)
		var watching sync.WaitGroup
		watching.Go(func() { w.Run(wctx) })
		watching.Go(func() {
			tick := time.NewTicker(time.Minute)
			defer tick.Stop()
			for {
				select {
				case <-tick.C:
					save()
				case <-wctx.Done():
					return
				}
			}
		})
		defer func() { // the last events recorded, then saved
			stopWatching()
			watching.Wait()
			save()
		}()
		// The cycle's own look at Docker gives the metrics file, unless the
		// cycle deleted something: then a new look does.
		var last *gc.Analysis
		var ran bool
		cycle := scheduler.Cycle{
			Config: c, Disk: e.svc.Disk, Version: Version, Log: log,
			Plan: func(ctx context.Context, g gc.Goal) (gc.Plan, error) {
				a, err := e.svc.GC.Analyze(ctx)
				if err != nil {
					return gc.Plan{}, err
				}
				a.Select(g)
				last = a
				return a.Plan, nil
			},
			NewExecutor: func(ctx context.Context, o executor.Origin) (scheduler.Executor, error) {
				ran = true
				return e.svc.NewExecutor(ctx, o)
			},
		}
		// One cycle at a time, scheduled or asked for.
		var cycling sync.Mutex
		run := func(ctx context.Context, cycle scheduler.Cycle) error {
			save()
			last, ran = nil, false
			started := time.Now()
			st.set(func(s *control.Status) { s.Running = &started })
			cycle.Done = func(r scheduler.Result) {
				ended := time.Now()
				st.set(func(s *control.Status) { s.Running, s.Last = nil, finished(r, started, ended); s.Cycles++ })
			}
			if err := cycle.Run(ctx); err != nil {
				return err
			}
			if ran {
				a, err := e.svc.GC.Analyze(ctx)
				if err != nil {
					log.Warn("metrics not updated", "error", err)
					return nil
				}
				last = a
			}
			if last != nil {
				writeMetricsFile(e, log, last, st.Status())
				w.Prune(present(last.Inventory()))
				if rec != nil {
					record(e, log, rec, last.Inventory())
				}
			}
			return nil
		}
		scheduled := func(ctx context.Context) error {
			cycling.Lock()
			defer cycling.Unlock()
			return run(ctx, cycle)
		}
		st.ready(func() error {
			if !cycling.TryLock() {
				return control.ErrBusy
			}
			asked := cycle
			asked.Asked = true
			asking.Go(func() {
				defer cycling.Unlock()
				log.Info("cycle asked for (orca daemon run)")
				if err := run(ctx, asked); err != nil {
					log.Error("asked cycle stopped", "error", err)
				}
			})
			return nil
		})
		attrs := []any{"mode", c.Mode, "safety_level", c.Level, "config", e.svc.ConfigSource}
		switch c.Mode {
		case scheduler.Daily:
			attrs = append(attrs, "at", c.At.String())
		case scheduler.Weekly:
			attrs = append(attrs, "day", c.Day.String(), "at", c.At.String())
		case scheduler.Interval:
			attrs = append(attrs, "interval", c.Interval.String())
		case scheduler.DiskPressure:
			attrs = append(attrs, "interval", c.Interval.String(), "warning", e.svc.Disk.Warning)
			if e.svc.Disk.MinFree > 0 {
				attrs = append(attrs, "min_free", units.HumanSize(float64(e.svc.Disk.MinFree)))
			}
		}
		attrs = append(attrs, "max_objects", c.MaxObjects, "max_run_time", duration.Format(c.MaxRunTime))
		attrs = append(attrs, "metrics_file", e.svc.MetricsFile, "usage_file", e.svc.UsageFile, "telemetry", e.svc.Telemetry.Enabled,
			"socket", e.svc.ControlSocket)
		log.Info("orca daemon started", attrs...)
		next := func(at time.Time) {
			st.set(func(s *control.Status) { s.Next = &at })
			if c.Mode == scheduler.DiskPressure {
				log.Debug("next disk check", "at", at.Format(time.RFC3339))
				return
			}
			log.Info("next gc", "at", at.Format(time.RFC3339))
		}
		if err := schedule(ctx, c, time.Now, scheduler.Sleep, wake, scheduled, next); err != nil {
			return err
		}
		log.Info("orca daemon stopped")
		return nil
	}
}

// schedule runs the cycles at their times (scheduler.Run). A variable for
// tests.
var schedule = scheduler.Run

// present lists the images and volumes of inv, and when Docker was looked
// at, for forgetting the usage of the others (usage.Watcher.Prune).
func present(inv inventory.Inventory) (images, volumes map[string]bool, seen time.Time) {
	images, volumes = map[string]bool{}, map[string]bool{}
	for _, img := range inv.Images {
		images[img.ID] = true
	}
	for _, v := range inv.Volumes {
		volumes[v.Name] = true
	}
	return images, volumes, inv.DaemonTime
}

// record writes a telemetry snapshot of inv (at most hourly) and removes
// the months past the retention. Failing is logged, never fatal.
func record(e *env, log *slog.Logger, rec *telemetry.Recorder, inv inventory.Inventory) {
	s := telemetry.NewSnapshot(inv)
	if _, err := rec.Snapshot(s); err != nil {
		log.Warn("telemetry not recorded", "error", err)
	}
	removed, err := telemetry.Trim(e.svc.TelemetryStore, s.Time, e.svc.Telemetry.Retention)
	if err != nil {
		log.Warn("old telemetry not removed", "error", err)
	}
	for _, name := range removed {
		log.Info("old telemetry removed", "file", name)
	}
}

// daemonState is what orca daemon status shows: control.Daemon on the
// control socket.
type daemonState struct {
	mu      sync.Mutex
	status  control.Status
	run     func() error // nil until the daemon is ready
	metrics func(context.Context, control.Status) ([]byte, error)
}

func (d *daemonState) Status() control.Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.status // its pointers are replaced, never written through
}

func (d *daemonState) Run() error {
	d.mu.Lock()
	run := d.run
	d.mu.Unlock()
	if run == nil {
		return errors.New("orca daemon is starting: try again")
	}
	return run()
}

func (d *daemonState) Metrics(ctx context.Context) ([]byte, error) {
	return d.metrics(ctx, d.Status())
}

// ready lets Run start cycles through run.
func (d *daemonState) ready(run func() error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.run = run
}

func (d *daemonState) set(f func(*control.Status)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f(&d.status)
}

// finished is a cycle's result for orca daemon status.
func finished(r scheduler.Result, started, ended time.Time) *control.Cycle {
	c := &control.Cycle{Trigger: r.Trigger, StartedAt: started, EndedAt: ended, Result: r.Message, Error: r.Error, AuditLog: r.AuditLog}
	if rep := r.Report; rep != nil {
		c.Outcome, c.Completed, c.Failed, c.Skipped, c.Aborted, c.Recovered = rep.Outcome, rep.Completed, rep.Failed, rep.Skipped, rep.Aborted, rep.Recovered
	}
	return c
}

// scheduleText says when GC runs.
func scheduleText(c scheduler.Config, disk pressure.Thresholds) string {
	switch c.Mode {
	case scheduler.Weekly:
		return fmt.Sprintf("weekly, %s at %s", c.Day, c.At)
	case scheduler.Interval:
		return "every " + duration.Format(c.Interval)
	case scheduler.DiskPressure:
		return fmt.Sprintf("disk checked every %s, GC at WARNING (%g%%) or above", duration.Format(c.Interval), disk.Warning)
	}
	return "daily at " + c.At.String()
}
