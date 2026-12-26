package cli

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"sync"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/scheduler"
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
			}
			return nil
		}
		attrs := []any{"mode", c.Mode, "safety_level", c.Level, "config", e.svc.ConfigSource}
		switch c.Mode {
		case scheduler.Daily:
			attrs = append(attrs, "at", c.At.String())
		case scheduler.Weekly:
			attrs = append(attrs, "day", c.Day.String(), "at", c.At.String())
		case scheduler.DiskPressure:
			attrs = append(attrs, "interval", c.Interval.String(), "warning", e.svc.Disk.Warning)
		}
		attrs = append(attrs, "metrics_file", e.svc.MetricsFile, "usage_file", e.svc.UsageFile)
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
