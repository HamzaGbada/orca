package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/docker/go-units"

	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
)

// ErrNoDisk ends the daemon: disk-pressure mode needs the disk usage of a
// local Docker daemon.
var ErrNoDisk = errors.New("disk-pressure mode needs the disk usage of a local Docker daemon; use mode daily or weekly for a remote one")

// Planner makes a fresh plan for a goal: a new look at Docker, then the
// deletion set (gc.Service.Analyze, gc.Analysis.Select).
type Planner func(ctx context.Context, g gc.Goal) (gc.Plan, error)

// Executor runs one deletion set (executor.Executor).
type Executor interface {
	Run(ctx context.Context, p gc.Plan) ([]executor.Operation, error)
	Log() string
	Report() executor.Report
}

// Cycle is one scheduled GC: plan, then delete what the safety level
// allows.
type Cycle struct {
	Config      Config
	Disk        pressure.Thresholds
	Plan        Planner
	NewExecutor func(ctx context.Context, o executor.Origin) (Executor, error)
	Version     string
	Log         *slog.Logger
}

// Run makes a fresh plan and deletes its deletion set: SAFE candidates,
// and at Level 2 REVIEW ones too (after SAFE ones); at Level 0 it only
// logs what it would delete. What happens is logged; it returns only an
// error that must end the daemon (ErrNoDisk).
//
//   - daily, weekly, interval: every allowed candidate;
//   - disk-pressure: nothing below the WARNING threshold (or with
//     disk.min_free free), else allowed candidates until disk.target and
//     disk.min_free.
//
// gc.max_deletion and MaxObjects cap the deletion set, MaxRunTime the run.
func (c Cycle) Run(ctx context.Context) error {
	trigger, level := string(c.Config.Mode), c.Config.Level
	goal := gc.Goal{All: true}
	if c.Config.Mode == DiskPressure {
		goal = gc.Goal{}
	}
	goal.IncludeReview, goal.MaxObjects = level >= PolicyApproved, c.Config.MaxObjects
	p, err := c.Plan(ctx, goal)
	if err != nil {
		c.Log.Error("planning failed; nothing deleted", "trigger", trigger, "error", err)
		return nil
	}
	if c.Config.Mode == DiskPressure {
		if p.Selection.DiskUsed == nil {
			return ErrNoDisk
		}
		used, free := *p.Selection.DiskUsed, *p.Selection.DiskFree
		level := c.Disk.Classify(used, free)
		if level == pressure.Normal {
			c.Log.Info("disk below the warning threshold; nothing to do", "used", fmt.Sprintf("%.1f%%", used), "level", level)
			return nil
		}
		trigger = fmt.Sprintf("disk-pressure %s %.1f%%", level, used)
		if c.Disk.LowFree(free) {
			trigger += fmt.Sprintf(", %s free (disk.min_free %s)", units.HumanSize(float64(free)), units.HumanSize(float64(c.Disk.MinFree)))
		}
	}
	if len(p.Selection.Candidates) == 0 {
		c.Log.Info("nothing to delete", "trigger", trigger, "note", p.Selection.Note)
		return nil
	}
	estimate := units.HumanSize(float64(p.Selection.Recovered))
	if level == AnalysisOnly {
		c.Log.Info("analysis only (safety level 0): nothing deleted", "trigger", trigger, "would_delete", len(p.Selection.Candidates), "estimate", estimate)
		return nil
	}
	// The deletion set holds only what the level allows.
	class := map[string]gc.Class{}
	for _, cand := range p.Candidates {
		class[cand.ID] = cand.Class
	}
	for _, id := range p.Selection.Candidates {
		if !level.Allows(class[id]) {
			c.Log.Error("refusing to run: the deletion set holds a candidate the safety level does not allow; nothing deleted",
				"trigger", trigger, "safety_level", level, "candidate", id, "class", class[id])
			return nil
		}
	}

	x, err := c.NewExecutor(ctx, executor.Origin{Version: c.Version, Mode: executor.ModeDaemon, Trigger: trigger, SafetyLevel: int(level)})
	if err != nil {
		c.Log.Error("cannot start the run; nothing deleted", "trigger", trigger, "error", err)
		return nil
	}
	attrs := []any{"trigger", trigger, "safety_level", level, "candidates", len(p.Selection.Candidates), "estimate", estimate}
	if n := p.Selection.HeldCount(gc.HeldObjects); n > 0 {
		attrs = append(attrs, "left_for_next_cycle", n, "max_objects", c.Config.MaxObjects)
	}
	c.Log.Info("gc run", attrs...)
	ops, err := x.Run(ctx, p)
	if ops == nil { // refused before anything was touched
		c.Log.Error("gc run refused; nothing deleted", "trigger", trigger, "error", err)
		return nil
	}
	r := x.Report()
	attrs = []any{"trigger", trigger, "outcome", r.Outcome, "completed", r.Completed, "failed", r.Failed,
		"skipped", r.Skipped, "aborted", r.Aborted, "recovered", units.HumanSize(float64(r.Recovered)), "audit_log", x.Log()}
	switch {
	case err != nil:
		c.Log.Error("gc run stopped", append(attrs, "error", err)...)
	case r.Outcome != executor.Success:
		c.Log.Warn("gc run finished", attrs...)
	default:
		c.Log.Info("gc run finished", attrs...)
	}
	return nil
}
