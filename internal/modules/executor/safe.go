package executor

import (
	"fmt"

	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// cleared is the proof that one attempt of an operation passed the SAFE
// check: only safe makes one that is not empty, and the removal call
// refuses any other.
type cleared struct {
	op      *Operation
	attempt int
}

// stopped are the container states orca removes (S3-012): never a
// running, paused or restarting container.
var stopped = map[string]bool{"exited": true, "created": true, "dead": true}

// safe checks the SAFE definition (gc.Clause) for an attempt to remove the
// operation's resource, right before it: snap is the resource as it is
// now. The freshest facts come first:
//   - the snapshot: a container that is not stopped, or build cache in use
//     by a build, is a GC root, whatever the look says;
//   - the fresh look at Docker (Checker.Safe): every clause but
//     validation; what this run removed references nothing any more;
//   - pre-delete validation: removing it is still what the plan decided
//     (Checker.Recheck).
//
// It returns the proof the removal call needs, or the first clause that
// fails.
func (e *Executor) safe(op *Operation, c gc.Candidate, snap Snapshot, attempt int) (cleared, *gc.Unsafe) {
	switch {
	case op.ResourceType == gc.Container && !stopped[snap.State]:
		return cleared{}, &gc.Unsafe{Clause: gc.NotRoot, Why: fmt.Sprintf("now %s: orca removes only stopped containers", snap.State)}
	case op.ResourceType == gc.BuildCache && snap.State == "in use":
		return cleared{}, &gc.Unsafe{Clause: gc.NotRoot, Why: "now in use by a running build"}
	}
	gone := func(id string) bool { dep := e.byResource[id]; return dep != nil && removed(dep) }
	if u := e.checker.Safe(c.ID, gone); u != nil {
		return cleared{}, u
	}
	if why := e.checker.Recheck(c); why != "" {
		return cleared{}, &gc.Unsafe{Clause: gc.Validated, Why: "changed since the plan: " + why}
	}
	return cleared{op, attempt}, nil
}
