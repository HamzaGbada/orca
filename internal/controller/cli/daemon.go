package cli

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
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
		attrs = append(attrs, "metrics_file", e.svc.MetricsFile)
		log.Info("orca daemon started", attrs...)
		next := func(at time.Time) { log.Info("next gc", "at", at.Format(time.RFC3339)) }
		if c.Mode == scheduler.DiskPressure {
			next = func(at time.Time) { log.Debug("next disk check", "at", at.Format(time.RFC3339)) }
		}
		if err := schedule(ctx, c, time.Now, scheduler.Sleep, run, next); err != nil {
			return err
		}
		log.Info("orca daemon stopped")
		return nil
	}
}

// schedule runs the cycles at their times (scheduler.Run). A variable for
// tests.
var schedule = scheduler.Run
