package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/remover"
	"github.com/HamzaGbada/orca/internal/modules/gc"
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

// Executor runs deletion sets. It is the only holder of a Remover.
type Executor struct {
	remover remover.Remover
	inspect Inspector
	now     func() time.Time
}

// New returns an executor that removes through r and reads through i.
func New(r remover.Remover, i Inspector) *Executor {
	return &Executor{remover: r, inspect: i, now: time.Now}
}

// alreadyGone is the reason of an operation whose resource disappeared
// before Orca removed it: nothing was deleted, and operations waiting for
// it may go on.
const alreadyGone = "already removed by someone else"

// Run carries out the plan's deletion set, transaction-like: each
// operation is validated, its resource snapshotted, removed and verified
// before the next one starts, in the plan's deletion order. Never a bulk
// loop of removals.
//
// The plan is checked first (gc.Plan.CheckOrder); a plan that fails it, or
// has no deletion set, is refused and nothing is touched. Then:
//   - an operation waiting for one that did not complete is SKIPPED (an
//     image whose container could not be removed is kept), and the others
//     go on;
//   - once ctx is cancelled, operations not yet removing are ABORTED.
//
// It returns every operation in its final status.
func (e *Executor) Run(ctx context.Context, p gc.Plan) ([]Operation, error) {
	if p.Selection == nil {
		return nil, errors.New("the plan has no deletion set")
	}
	if err := p.CheckOrder(); err != nil {
		return nil, err
	}
	ops, err := operations(p)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*Operation, len(ops))
	for _, op := range ops {
		byID[op.ID] = op
		e.run(ctx, op, byID)
	}
	out := make([]Operation, len(ops))
	for i, op := range ops {
		out[i] = *op
	}
	return out, nil
}

func (e *Executor) run(ctx context.Context, op *Operation, byID map[string]*Operation) {
	if ctx.Err() != nil {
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

	// Validate and snapshot.
	op.to(Validating, e.now())
	snap, err := e.inspect.Inspect(ctx, op.ResourceType, op.DockerID)
	switch {
	case errors.Is(err, engine.ErrNotFound):
		op.Reason = alreadyGone
		op.to(Skipped, e.now())
		return
	case err != nil:
		op.Error = "validation: " + err.Error()
		op.to(Failed, e.now())
		return
	}
	snap.CapturedAt = e.now()
	op.Snapshot = &snap
	if ctx.Err() != nil {
		op.Reason = "the run was stopped"
		op.to(Aborted, e.now())
		return
	}

	// Execute. From here the operation runs to its end even if the run is
	// stopped: a removal cut off half-way, or left unverified, would leave
	// its outcome unknown. A second interrupt still ends the process.
	ctx = context.WithoutCancel(ctx)
	op.to(Executing, e.now())
	err = e.remove(ctx, op)
	switch {
	case errors.Is(err, engine.ErrNotFound):
		op.Reason = alreadyGone
		op.to(Skipped, e.now())
		return
	case err != nil:
		op.Error = err.Error()
		op.to(Failed, e.now())
		return
	}

	// Verify.
	op.to(Verifying, e.now())
	_, err = e.inspect.Inspect(ctx, op.ResourceType, op.DockerID)
	switch {
	case errors.Is(err, engine.ErrNotFound):
		op.to(Completed, e.now())
	case err != nil:
		op.Error = "verification: " + err.Error()
		op.to(Failed, e.now())
	default:
		op.Error = "verification: still present after removal"
		op.to(Failed, e.now())
	}
}

// removed reports whether an operation's resource is gone, so operations
// waiting for it may go on.
func removed(op *Operation) bool {
	return op.Status == Completed || (op.Status == Skipped && op.Reason == alreadyGone)
}

func (e *Executor) remove(ctx context.Context, op *Operation) error {
	switch op.ResourceType {
	case gc.Image:
		return e.remover.RemoveImage(ctx, op.DockerID)
	case gc.Container:
		return e.remover.RemoveContainer(ctx, op.DockerID)
	case gc.Volume:
		return e.remover.RemoveVolume(ctx, op.DockerID)
	case gc.BuildCache:
		return e.remover.RemoveBuildCache(ctx, op.DockerID)
	}
	panic("executor: no removal for " + string(op.ResourceType)) // operations() accepts only these
}
