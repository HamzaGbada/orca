package cli

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"sync"
	"time"

	"github.com/docker/go-units"

	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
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
		run := func(ctx context.Context) error {
			save()
			last, ran = nil, false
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
				writeMetricsFile(e, log, last)
				w.Prune(present(last.Inventory()))
				if rec != nil {
					record(e, log, rec, last.Inventory())
				}
			}
			return nil
		}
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
		attrs = append(attrs, "metrics_file", e.svc.MetricsFile, "usage_file", e.svc.UsageFile, "telemetry", e.svc.Telemetry.Enabled)
		log.Info("orca daemon started", attrs...)
		next := func(at time.Time) { log.Info("next gc", "at", at.Format(time.RFC3339)) }
		if c.Mode == scheduler.DiskPressure {
			next = func(at time.Time) { log.Debug("next disk check", "at", at.Format(time.RFC3339)) }
		}
		if err := schedule(ctx, c, time.Now, scheduler.Sleep, wake, run, next); err != nil {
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
