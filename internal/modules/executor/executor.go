package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/journal"
	"github.com/HamzaGbada/orca/internal/extensions/remover"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// Snapshot is a resource's metadata as read right before its removal: the
// record of what was deleted.
type Snapshot struct {
	Names      []string          `json:"names,omitempty"` // tags, container name...
	Size       int64             `json:"size"`
	State      string            `json:"state,omitempty"` // container state
	Labels     map[string]string `json:"labels,omitempty"`
	CapturedAt time.Time         `json:"captured_at"`
}

// Inspector reads the live state of one resource. It returns
// engine.ErrNotFound (wrapped) when the resource no longer exists.
type Inspector interface {
	Inspect(ctx context.Context, t gc.Type, dockerID string) (Snapshot, error)
}

// Checker is a fresh look at Docker. It decides whether a resource clears
// the SAFE definition, but for pre-delete validation (gc.Analysis.Safe);
// whether a candidate of the plan being executed may still be removed: ""
// if so, else why not (gc.Analysis.Recheck); and whether the plan was made
// on the daemon it looked at (gc.Analysis.RecheckDaemon).
type Checker interface {
	Safe(id string, removed func(id string) bool) *gc.Unsafe
	Recheck(c gc.Candidate) string
	RecheckDaemon(d gc.DaemonRef) string
}

// Planner takes a fresh look at Docker with the current policy. It also
// returns the daemon's clock when it started looking: events after that
// time may be missing from the result.
type Planner interface {
	Plan(ctx context.Context) (Checker, time.Time, error)
}

// Events lists what happened in the engine (engine.Engine.Events).
type Events interface {
	Events(ctx context.Context, since, until time.Time) ([]engine.Event, error)
}

// Disk reads the space of the filesystem holding Docker's data.
type Disk interface {
	Usage(ctx context.Context) (DiskUsage, error)
}

// DiskUsage is the used and free bytes of a filesystem; free is what an
// unprivileged user can still write, as df shows it.
type DiskUsage struct {
	Used int64 `json:"used"`
	Free int64 `json:"free"`
}

// ErrorPolicy says what a run does after a removal FAILED (S3-020). Nothing
// is ever rolled back: Docker deletions can't be undone.
type ErrorPolicy string

const (
	// Continue goes on with the other operations; those that must wait
	// for the failed one are skipped.
	Continue ErrorPolicy = "continue"
	// Abort stops the run: the operations not started yet are ABORTED.
	Abort ErrorPolicy = "abort"
)

// Retry says how often a removal that failed transiently (the daemon or
// its connection, a busy mount: engine.ErrTransient) is attempted, and how
// long to wait before the first retry; each later wait is twice as long.
// Every attempt is validated again first.
type Retry struct {
	Attempts int // in all, the first included; 1: no retry
	Backoff  time.Duration
}

// Policy is how runs handle failures, and how long they may take.
type Policy struct {
	OnError ErrorPolicy
	Retry   Retry
	// MaxRunTime, when positive, is how long a run may go on: after it,
	// the operations not started yet are ABORTED (scheduler.max_run_time:
	// orca daemon only). An operation under way finishes.
	MaxRunTime time.Duration
}

// DefaultPolicy continues after a failure, and attempts a transient
// failure 3 times, waiting 2s, then 4s.
var DefaultPolicy = Policy{OnError: Continue, Retry: Retry{Attempts: 3, Backoff: 2 * time.Second}}

// Executor runs a deletion set. It is the only holder of a Remover. Use a
// new one for each plan.
type Executor struct {
	remover remover.Remover
	inspect Inspector
	events  Events
	planner Planner
	disk    Disk // nil: freed space not measured (a remote daemon)
	store   journal.Store
	origin  Origin
	policy  Policy
	now     func() time.Time
	sleep   func(ctx context.Context, d time.Duration) bool // false: ctx was cancelled first

	// The run's audit log, and the first error writing it.
	runID  string
	log    journal.Journal
	logErr error
	report Report
	// stopped is why the run stopped (a failure with Abort, MaxRunTime),
	// "" if not.
	stopped string
	// byResource is the run's operations by candidate ID.
	byResource map[string]*Operation

	// The current fresh look at Docker, and the window of events already
	// known not to change it: everything up to since, on the daemon's
	// clock, which is offset from Orca's.
	checker Checker
	since   time.Time
	offset  time.Duration
}

// New returns an executor that removes through r, reads resources through
// i, watches changes through ev, re-plans through p, measures freed space
// through d (nil: not measured) and keeps the run's audit log in s; o says
// what started the run, pol how to handle failures (a ModeDaemon run
// always aborts).
func New(r remover.Remover, i Inspector, ev Events, p Planner, d Disk, s journal.Store, o Origin, pol Policy) *Executor {
	if o.Mode == ModeDaemon {
		pol.OnError = Abort
	}
	return &Executor{remover: r, inspect: i, events: ev, planner: p, disk: d, store: s, origin: o, policy: pol, now: time.Now, sleep: sleep}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// Log locates the audit log of the run, once Run has started it.
func (e *Executor) Log() string {
	if e.log == nil {
		return ""
	}
	return e.log.Path()
}

// maxPlans bounds the fresh looks taken for one operation while Docker
// keeps changing.
const maxPlans = 3

// goneAfterFailure notes a completed operation whose removal call failed
// transiently, but whose resource was gone right after.
const goneAfterFailure = "gone after a failed attempt: the call likely took effect"

// alreadyGone is the reason of an operation whose resource disappeared
// before Orca removed it: nothing was deleted, and operations waiting for
// it may go on.
const alreadyGone = "already removed by someone else"

// Check refuses a plan this executor must not run, before anything is
// touched: one without a deletion set, one failing gc.Plan.CheckOrder, one
// made on another daemon (or data root, or storage driver); and any plan
// while an earlier run's log is unfinished (a crash), until orca recover
// has reconciled it: nothing is deleted on top of an unknown state. It takes the
// first fresh look at Docker for that; Run calls it, and a caller may call
// it first, e.g. before asking for confirmation: the look is then kept, and
// taken again only if Docker reported a relevant change meanwhile.
func (e *Executor) Check(ctx context.Context, p gc.Plan) error {
	if p.Selection == nil {
		return errors.New("the plan has no deletion set")
	}
	if err := p.CheckOrder(); err != nil {
		return err
	}
	if _, err := operations(p); err != nil {
		return err
	}
	switch log, err := unfinished(e.store); {
	case err != nil:
		return err
	case log != "":
		return fmt.Errorf("an earlier run did not finish (%s): run orca recover first", log)
	}
	if err := e.current(ctx); err != nil {
		return fmt.Errorf("validation: %w", err)
	}
	if why := e.checker.RecheckDaemon(p.Daemon); why != "" {
		return errors.New(why)
	}
	return nil
}

// runLock is held in the audit log's store by the run deleting now.
const runLock = "gc.lock"

// Run carries out the plan's deletion set, transaction-like: each
// operation is validated, its resource snapshotted, removed and verified
// before the next one starts, in the plan's deletion order. Never a bulk
// loop of removals.
//
// Only one run deletes at a time on a store (the run lock); another one is
// refused. The plan is checked first (Check); a plan that fails it is
// refused and nothing is touched. Then:
//   - an operation waiting for one that did not complete is SKIPPED (an
//     image whose container could not be removed is kept), and the others
//     go on, unless the error policy is Abort: then the first FAILED
//     operation stops the run, and the rest is ABORTED;
//   - validation re-checks each operation against a fresh look at Docker
//     (S3-009, S3-010): the one Check took, and a new one whenever Docker
//     reports an event that could change a decision. An operation the
//     plan no longer covers is SKIPPED, marked as a race;
//   - once ctx is cancelled, operations not yet removing are ABORTED;
//   - every step is written to the audit log (audit.go) as it happens. If
//     the log can't be created, nothing is touched; if a write fails, the
//     run stops as if cancelled, and Run returns the error with the
//     operations.
//
// It returns every operation in its final status.
func (e *Executor) Run(ctx context.Context, p gc.Plan) ([]Operation, error) {
	// One deleting run at a time, whatever started it.
	lock, err := e.store.Lock(runLock)
	switch {
	case errors.Is(err, journal.ErrBusy):
		return nil, fmt.Errorf("another orca run is deleting (%s): nothing was deleted, try again later", runLock)
	case err != nil:
		return nil, fmt.Errorf("run lock: %w: nothing was deleted", err)
	}
	defer lock.Close()
	if err := e.Check(ctx, p); err != nil {
		return nil, err
	}
	ops, err := operations(p)
	if err != nil {
		return nil, err
	}
	cands := make(map[string]gc.Candidate, len(p.Candidates))
	for _, c := range p.Candidates {
		cands[c.ID] = c
	}

	// No audit log, no deletion.
	e.runID = "gc-run-" + e.now().Format("2006-01-02-150405.000")
	if e.log, err = e.store.Create(e.runID + ".jsonl"); err != nil {
		return nil, fmt.Errorf("audit log: %w: nothing was deleted", err)
	}
	e.writeRun(p, ops)
	if e.logErr != nil {
		e.log.Close()
		return nil, fmt.Errorf("audit log %s: %w: nothing was deleted", e.log.Path(), e.logErr)
	}

	started, before := e.now(), e.usage(ctx)
	byID := make(map[string]*Operation, len(ops))
	e.byResource = make(map[string]*Operation, len(ops))
	for _, op := range ops {
		byID[op.ID] = op
		e.byResource[op.ResourceID] = op
		if limit := e.policy.MaxRunTime; e.stopped == "" && limit > 0 && e.now().Sub(started) >= limit {
			e.stopped = "the run reached scheduler.max_run_time (" + duration.Format(limit) + "): left for the next cycle"
		}
		e.run(ctx, op, cands[op.ResourceID], byID)
		e.writeOperation(op, cands[op.ResourceID])
		if op.Status == Failed && e.policy.OnError == Abort { // after it, nothing else can fail
			e.stopped = fmt.Sprintf("the run stopped after %s %s failed (gc.on_error: abort)", op.ResourceType, op.Name)
		}
	}
	e.report = newReport(p, ops, started, e.now(), before, e.usage(ctx))
	e.writeEnd()
	if err := e.log.Close(); err != nil && e.logErr == nil {
		e.logErr = err
	}
	out := make([]Operation, len(ops))
	for i, op := range ops {
		out[i] = *op
	}
	if e.logErr != nil {
		return out, fmt.Errorf("audit log %s: %w: the run was stopped", e.log.Path(), e.logErr)
	}
	return out, nil
}

func (e *Executor) run(ctx context.Context, op *Operation, c gc.Candidate, byID map[string]*Operation) {
	switch {
	case e.logErr != nil:
		op.Reason = e.logFailed()
		op.to(Aborted, e.now())
		return
	case e.stopped != "":
		op.Reason = e.stopped
		op.to(Aborted, e.now())
		return
	case ctx.Err() != nil:
		op.Reason = "the run was stopped"
		op.to(Aborted, e.now())
		return
	}
	for _, id := range op.After {
		if dep := byID[id]; !removed(dep) {
			op.Reason = fmt.Sprintf("must be removed after %s %s, which is %s", dep.ResourceType, dep.Name, dep.Status)
			op.to(Skipped, e.now())
			return
		}
	}

	op.to(Validating, e.now())
	var before int64
	var measured bool
	for attempt := 1; ; attempt++ {
		ok, valid := e.validate(ctx, op, c, attempt, before, measured)
		if !valid {
			return
		}
		e.writeStart(op, attempt) // the trace of the call, before it is made
		if e.logErr != nil {
			op.Reason = e.logFailed()
			op.to(Aborted, e.now())
			return
		}

		// Execute. From here the attempt runs to its end even if the run
		// is stopped: a removal cut off half-way, or left unverified,
		// would leave its outcome unknown. A second interrupt still ends
		// the process.
		exec := context.WithoutCancel(ctx)
		if attempt == 1 {
			before, measured = e.free(exec)
		}
		op.Attempts = attempt
		op.to(Executing, e.now())
		reported, err := e.remove(exec, op, ok)
		switch {
		case err == nil:
			e.verify(exec, op, reported, before, measured)
			return
		case errors.Is(err, engine.ErrNotFound) && attempt == 1:
			op.Race, op.Reason = true, alreadyGone
			op.to(Skipped, e.now())
			return
		case errors.Is(err, engine.ErrNotFound): // an earlier attempt took effect
			op.to(Verifying, e.now())
			e.goneAfterFailure(exec, op, before, measured)
			return
		case !errors.Is(err, engine.ErrTransient):
			op.Error = err.Error()
			op.to(Failed, e.now())
			return
		}

		// A transient failure: did the call take effect anyway? If not (or
		// if Docker can't say yet), wait and try again, validating first.
		op.FailedAttempts = append(op.FailedAttempts, err.Error())
		op.to(Verifying, e.now())
		_, ierr := e.inspect.Inspect(exec, op.ResourceType, op.DockerID)
		switch {
		case errors.Is(ierr, engine.ErrNotFound):
			e.goneAfterFailure(exec, op, before, measured)
			return
		case attempt >= e.policy.Retry.Attempts:
			op.Error = err.Error()
			if attempt > 1 {
				op.Error += fmt.Sprintf(" (after %d attempts)", attempt)
			}
			op.to(Failed, e.now())
			return
		}
		wait := e.policy.Retry.Backoff << (attempt - 1)
		e.writeRetry(op, attempt, err, wait)
		if e.logErr != nil {
			op.Error = err.Error() + "; not retried: " + e.logFailed()
			op.to(Failed, e.now())
			return
		}
		if !e.sleep(ctx, wait) {
			e.stop(op, attempt+1)
			return
		}
		op.to(Validating, e.now()) // the retry
	}
}

// validate checks, right before an attempt, that the operation may still
// remove its resource: Docker as it is now, then the resource, then the
// SAFE definition (safe). It returns the proof the removal call needs, and
// false once the operation has ended (skipped, failed, aborted, or found
// gone after a failed attempt).
func (e *Executor) validate(ctx context.Context, op *Operation, c gc.Candidate, attempt int, before int64, measured bool) (cleared, bool) {
	err := e.current(ctx)
	switch {
	case errors.Is(err, errKeptChanging):
		op.Race, op.Reason = true, err.Error()
		op.to(Skipped, e.now())
		return cleared{}, false
	case err != nil:
		op.Error = "validation: " + err.Error()
		op.to(Failed, e.now())
		return cleared{}, false
	}
	snap, err := e.inspect.Inspect(ctx, op.ResourceType, op.DockerID)
	switch {
	case errors.Is(err, engine.ErrNotFound) && attempt == 1:
		op.Race, op.Reason = true, alreadyGone
		op.to(Skipped, e.now())
		return cleared{}, false
	case errors.Is(err, engine.ErrNotFound): // gone during the wait
		op.to(Verifying, e.now())
		e.goneAfterFailure(context.WithoutCancel(ctx), op, before, measured)
		return cleared{}, false
	case err != nil:
		op.Error = "validation: " + err.Error()
		op.to(Failed, e.now())
		return cleared{}, false
	}
	snap.CapturedAt = e.now()
	op.Snapshot = &snap
	ok, unsafe := e.safe(op, c, snap, attempt)
	if unsafe != nil {
		op.Race, op.Reason = true, unsafe.Error()
		op.to(Skipped, e.now())
		return cleared{}, false
	}
	if ctx.Err() != nil {
		e.stop(op, attempt)
		return cleared{}, false
	}
	return ok, true
}

// stop ends an operation when the run is stopped before the given
// attempt: ABORTED before the first, FAILED with the last error before a
// retry.
func (e *Executor) stop(op *Operation, attempt int) {
	if attempt == 1 {
		op.Reason = "the run was stopped"
		op.to(Aborted, e.now())
		return
	}
	op.Error = op.FailedAttempts[len(op.FailedAttempts)-1] + "; the run was stopped before retrying"
	op.to(Failed, e.now())
}

// verify checks that a removal call that succeeded left nothing behind.
func (e *Executor) verify(ctx context.Context, op *Operation, reported, before int64, measured bool) {
	op.to(Verifying, e.now())
	_, err := e.inspect.Inspect(ctx, op.ResourceType, op.DockerID)
	switch {
	case errors.Is(err, engine.ErrNotFound):
		e.recordFreed(ctx, op, reported, before, measured)
		op.to(Completed, e.now())
	case err != nil:
		op.Error = "verification: " + err.Error()
		op.to(Failed, e.now())
	default:
		op.Error = "verification: still present after removal"
		op.to(Failed, e.now())
	}
}

// goneAfterFailure completes an operation whose resource is gone after a
// transient failure: the call likely took effect. Freed space is the
// change since before the first attempt; for build cache, without the
// builder's report, unknown.
func (e *Executor) goneAfterFailure(ctx context.Context, op *Operation, before int64, measured bool) {
	op.Reason = goneAfterFailure
	if op.ResourceType != gc.BuildCache {
		e.recordFreed(ctx, op, 0, before, measured)
	}
	op.to(Completed, e.now())
}

// current makes sure the checker reflects Docker as it is now: it takes a
// fresh look at the first call (from Check), and again whenever Docker reports a
// relevant event since the last look, up to maxPlans times.
func (e *Executor) current(ctx context.Context) error {
	for range maxPlans {
		if e.checker != nil {
			changed, err := e.changed(ctx)
			if err != nil {
				return err
			}
			if !changed {
				return nil
			}
		}
		base := e.now()
		c, since, err := e.planner.Plan(ctx)
		if err != nil {
			if errors.Is(err, errKeptChanging) {
				return err
			}
			return fmt.Errorf("re-plan: %w", err)
		}
		e.checker, e.since, e.offset = c, since, since.Sub(base)
	}
	changed, err := e.changed(ctx)
	switch {
	case err != nil:
		return err
	case changed:
		return errKeptChanging
	}
	return nil
}

// changed reports whether Docker had a relevant event since the last look
// or check; if not, the checked window is extended to now. A full event
// history may be missing older events: it counts as a change.
func (e *Executor) changed(ctx context.Context) (bool, error) {
	until := e.now().Add(e.offset) // the daemon's clock now
	evs, err := e.events.Events(ctx, e.since, until)
	if err != nil {
		return false, fmt.Errorf("watching Docker: %w", err)
	}
	if len(evs) >= engine.EventHistory {
		return true, nil
	}
	for _, ev := range evs {
		if relevant(ev) {
			return true, nil
		}
	}
	e.since = until
	return false, nil
}

// harmless are the event actions that can't make removing a planned
// resource less safe: removals (Orca's own included: they only take
// references away) and actions that only look at or use a running
// container. Any other action, unknown ones included, means a fresh look.
var harmless = map[string]bool{
	"destroy": true, "delete": true, "untag": true, "prune": true, "remove": true,
	"exec_create": true, "exec_start": true, "exec_die": true, "exec_detach": true,
	"attach": true, "detach": true, "resize": true, "top": true,
	"export": true, "save": true, "push": true, "copy": true, "archive-path": true, "extract-to-dir": true,
}

func relevant(ev engine.Event) bool {
	return !harmless[ev.Action] && !strings.HasPrefix(ev.Action, "health_status")
}

// removed reports whether an operation's resource is gone, so operations
// waiting for it may go on.
func removed(op *Operation) bool {
	return op.Status == Completed || (op.Status == Skipped && op.Reason == alreadyGone)
}

// remove makes the removal call; for build cache it also returns the bytes
// the builder reports reclaimed. It refuses without the proof that this
// attempt cleared the SAFE check (safe).
func (e *Executor) remove(ctx context.Context, op *Operation, ok cleared) (int64, error) {
	if ok.op != op || ok.attempt != op.Attempts {
		panic(fmt.Sprintf("executor: removal of %s %s without a SAFE check", op.ResourceType, op.Name))
	}
	switch op.ResourceType {
	case gc.Image:
		return 0, e.remover.RemoveImage(ctx, op.DockerID)
	case gc.Container:
		return 0, e.remover.RemoveContainer(ctx, op.DockerID)
	case gc.Volume:
		return 0, e.remover.RemoveVolume(ctx, op.DockerID)
	case gc.BuildCache:
		return e.remover.RemoveBuildCache(ctx, op.DockerID)
	}
	panic("executor: no removal for " + string(op.ResourceType)) // operations() accepts only these
}

// Sources of Operation.Freed.
const (
	FreedByBuilder   = "builder report"
	FreedByFreeSpace = "free-space change"
)

func (e *Executor) free(ctx context.Context) (int64, bool) {
	if e.disk == nil {
		return 0, false
	}
	u, err := e.disk.Usage(ctx)
	return u.Free, err == nil
}

// recordFreed sets what a completed removal freed: the builder's own count
// for build cache, else the change of free space around the removal. Other
// writes to the disk meanwhile show up in it; a failed measurement leaves
// it unknown, and never fails the removal, which is done.
func (e *Executor) recordFreed(ctx context.Context, op *Operation, reported, before int64, measured bool) {
	if op.ResourceType == gc.BuildCache {
		op.Freed, op.FreedFrom = &reported, FreedByBuilder
		return
	}
	if after, ok := e.free(ctx); ok && measured {
		freed := after - before
		op.Freed, op.FreedFrom = &freed, FreedByFreeSpace
	}
}
