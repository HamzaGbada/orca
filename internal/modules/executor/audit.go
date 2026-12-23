package executor

import (
	"time"

	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// Origin says what started a run, for the audit log.
type Origin struct {
	Version  string `json:"orca_version"`
	Mode     string `json:"mode"`                // "execute", "interactive"
	PlanFile string `json:"plan_file,omitempty"` // --execute's plan file
}

// The audit log of a run (S3-019) is one journal of records, each synced
// to disk as it is written: a run record, then for each operation a start
// record right before its removal call (none if it never got there) and an
// operation record once it ends, then an end record. A run that stopped
// half-way (a crash) has a start record without its operation record, or no
// end record.

type runRecord struct {
	Record    string    `json:"record"` // "run"
	RunID     string    `json:"run_id"`
	Timestamp time.Time `json:"timestamp"`
	Origin
	Plan       planRecord `json:"plan"`
	Operations int        `json:"operations"`
}

type planRecord struct {
	GeneratedAt   time.Time    `json:"generated_at"`
	Snapshot      string       `json:"snapshot"`
	PolicyVersion string       `json:"policy_version"`
	Daemon        gc.DaemonRef `json:"daemon"`
	Goal          string       `json:"goal"`
}

type startRecord struct {
	Record    string    `json:"record"` // "start"
	Timestamp time.Time `json:"timestamp"`
	ID        string    `json:"id"`
	Operation string    `json:"operation"`
	Resource  string    `json:"resource"`
	Name      string    `json:"name"`
}

// operationRecord has the guide's fields (timestamp, operation, resource,
// size, score, reason, status, recovered) and what else the run knows.
type operationRecord struct {
	Record    string    `json:"record"` // "operation"
	Timestamp time.Time `json:"timestamp"`
	ID        string    `json:"id"`
	Operation string    `json:"operation"`
	Type      gc.Type   `json:"type"`
	Resource  string    `json:"resource"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"` // the plan's reclaimable size
	Score     float64   `json:"score"`
	// Reason is why the plan chose to delete it.
	Reason        []string  `json:"reason"`
	Status        Status    `json:"status"`
	Recovered     *int64    `json:"recovered,omitempty"`
	RecoveredFrom string    `json:"recovered_from,omitempty"`
	Why           string    `json:"why,omitempty"` // why it was skipped or aborted
	Race          bool      `json:"race,omitempty"`
	Error         string    `json:"error,omitempty"`
	Snapshot      *Snapshot `json:"snapshot,omitempty"`
}

type endRecord struct {
	Record    string    `json:"record"` // "end"
	Timestamp time.Time `json:"timestamp"`
	Completed int       `json:"completed"`
	Skipped   int       `json:"skipped"`
	Failed    int       `json:"failed"`
	Aborted   int       `json:"aborted"`
	Recovered int64     `json:"recovered"` // measured bytes, completed operations only
}

// write appends a record to the audit log. After a failed write nothing
// more is written, and the run stops (logFailed).
func (e *Executor) write(record any) {
	if e.logErr != nil {
		return
	}
	e.logErr = e.log.Append(record)
}

func (e *Executor) logFailed() string {
	return "the audit log could not be written: " + e.logErr.Error()
}

func (e *Executor) writeRun(p gc.Plan, ops int) {
	now := e.now()
	e.write(runRecord{Record: "run", RunID: e.runID, Timestamp: now, Origin: e.origin, Operations: ops,
		Plan: planRecord{GeneratedAt: p.GeneratedAt, Snapshot: p.Inventory.Snapshot, PolicyVersion: p.Policy.Version,
			Daemon: p.Daemon, Goal: p.Selection.Goal}})
}

func (e *Executor) writeStart(op *Operation) {
	e.write(startRecord{Record: "start", Timestamp: e.now(), ID: op.ID, Operation: op.Action, Resource: op.DockerID, Name: op.Name})
}

func (e *Executor) writeOperation(op *Operation, c gc.Candidate) {
	e.write(operationRecord{Record: "operation", Timestamp: e.now(), ID: op.ID, Operation: op.Action, Type: op.ResourceType,
		Resource: op.DockerID, Name: op.Name, Size: op.ExpectedSize, Score: op.Score, Reason: c.Reasons, Status: op.Status,
		Recovered: op.Freed, RecoveredFrom: op.FreedFrom, Why: op.Reason, Race: op.Race, Error: op.Error, Snapshot: op.Snapshot})
}

func (e *Executor) writeEnd(ops []*Operation) {
	r := endRecord{Record: "end", Timestamp: e.now()}
	for _, op := range ops {
		switch op.Status {
		case Completed:
			r.Completed++
			if op.Freed != nil {
				r.Recovered += *op.Freed
			}
		case Skipped:
			r.Skipped++
		case Failed:
			r.Failed++
		case Aborted:
			r.Aborted++
		}
	}
	e.write(r)
}
