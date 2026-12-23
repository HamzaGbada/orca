// Package executor carries out a plan's deletion set, one operation at a
// time: validate, snapshot, execute, verify (ADR 0002). It is the only
// module that may use the deletion contract (remover.Remover).
package executor

import (
	"fmt"
	"slices"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// Status is the state of an operation.
type Status string

const (
	Pending    Status = "PENDING"    // not started
	Validating Status = "VALIDATING" // re-checking the resource
	Executing  Status = "EXECUTING"  // the removal call is made
	Verifying  Status = "VERIFYING"  // checking the resource is gone
	Completed  Status = "COMPLETED"  // removed and verified
	Failed     Status = "FAILED"     // a check or the removal went wrong
	Skipped    Status = "SKIPPED"    // not removed: a check said no
	Aborted    Status = "ABORTED"    // not removed: the run was stopped
)

// transitions is the state machine. Each line lists where a status may
// go; COMPLETED, FAILED, SKIPPED and ABORTED are final. Once the removal
// call is made, an operation can no longer be aborted: it ends COMPLETED,
// FAILED, or SKIPPED if the resource was already gone.
var transitions = map[Status][]Status{
	Pending: {Validating, Skipped, Aborted},
	// To Verifying: the resource is gone after a failed attempt.
	Validating: {Executing, Verifying, Skipped, Failed, Aborted},
	Executing:  {Verifying, Skipped, Failed},
	// To Validating: a retry after a transient failure.
	Verifying: {Completed, Validating, Failed},
}

// Final reports whether no transition leaves s.
func (s Status) Final() bool { return len(transitions[s]) == 0 }

// Operation is the removal of one resource of the deletion set (the
// guide's GCOperation).
type Operation struct {
	ID           string  `json:"id"`          // "op-001", in deletion order
	ResourceID   string  `json:"resource_id"` // the plan's candidate ID, e.g. "image:sha256:..."
	ResourceType gc.Type `json:"resource_type"`
	Name         string  `json:"name"`
	Action       string  `json:"action"` // "remove_image", ...
	// DockerID is what the removal call is given: an image or container
	// ID, a volume name, a build cache ID.
	DockerID     string  `json:"docker_id"`
	ExpectedSize int64   `json:"expected_size"` // the plan's reclaimable size
	Score        float64 `json:"score"`
	// After lists the operations that must complete first (the plan's
	// remove_first).
	After []string `json:"after,omitempty"`

	Status      Status     `json:"status"`
	StartedAt   time.Time  `json:"started_at,omitzero"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	// Attempts counts the removal calls made; FailedAttempts holds the
	// errors of the transient failures that led to a retry (or ended it).
	Attempts       int      `json:"attempts,omitempty"`
	FailedAttempts []string `json:"failed_attempts,omitempty"`
	// Reason says why it was skipped or aborted, or notes a completed one
	// found gone after a failed attempt; Error what went wrong.
	Reason string `json:"reason,omitempty"`
	// Race is set when Docker changed under the plan: the resource was
	// removed by someone else, or the plan no longer covers it (S3-010).
	Race  bool   `json:"race,omitempty"`
	Error string `json:"error,omitempty"`
	// Freed is what the removal actually freed, measured as FreedFrom says;
	// nil when not measured. ExpectedSize is the plan's estimate.
	Freed     *int64 `json:"freed,omitempty"`
	FreedFrom string `json:"freed_from,omitempty"`
	// Snapshot is the resource as validation saw it, right before removal.
	Snapshot *Snapshot `json:"snapshot,omitempty"`
}

// to moves the operation to a new status. An illegal transition is a bug
// in the executor, and stops it before any further removal.
func (op *Operation) to(s Status, now time.Time) {
	if !slices.Contains(transitions[op.Status], s) {
		panic(fmt.Sprintf("executor: %s: illegal transition %s -> %s", op.ID, op.Status, s))
	}
	if op.Status == Pending && s == Validating {
		op.StartedAt = now
	}
	op.Status = s
	if s.Final() {
		op.CompletedAt = &now
	}
}

var actions = map[gc.Type]string{
	gc.Image:      "remove_image",
	gc.Container:  "remove_container",
	gc.Volume:     "remove_volume",
	gc.BuildCache: "remove_build_cache",
}

// operations turns a plan's deletion set into pending operations, in its
// deletion order. The plan must pass gc.Plan.CheckOrder.
func operations(p gc.Plan) ([]*Operation, error) {
	byID := make(map[string]gc.Candidate, len(p.Candidates))
	for _, c := range p.Candidates {
		byID[c.ID] = c
	}
	opID := map[string]string{} // candidate ID -> operation ID
	ops := make([]*Operation, 0, len(p.Selection.Candidates))
	for i, id := range p.Selection.Candidates {
		c := byID[id]
		action, ok := actions[c.Type]
		if !ok {
			return nil, fmt.Errorf("deletion set: orca cannot remove %s %s", c.Type, c.Name)
		}
		op := &Operation{
			ID: fmt.Sprintf("op-%03d", i+1), ResourceID: c.ID, ResourceType: c.Type, Name: c.Name,
			Action: action, DockerID: c.ResourceID, ExpectedSize: c.ReclaimableSize, Score: c.Score, Status: Pending,
		}
		for _, dep := range c.RemoveFirst {
			op.After = append(op.After, opID[dep])
		}
		opID[id] = op.ID
		ops = append(ops, op)
	}
	return ops, nil
}
