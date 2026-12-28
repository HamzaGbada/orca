package executor

import (
	"time"

	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// Origin says what started a run, for the audit log.
type Origin struct {
	Version  string `json:"orca_version"`
	Mode     string `json:"mode"`                // "execute", "interactive", ModeDaemon
	PlanFile string `json:"plan_file,omitempty"` // --execute's plan file
	Trigger  string `json:"trigger,omitempty"`   // a daemon run's: "daily", "disk-pressure WARNING 87.0%"...
	// SafetyLevel is a daemon run's level (1 or 2: level 0 never deletes).
	SafetyLevel int `json:"safety_level,omitempty"`
}

// ModeDaemon is the mode of a run nobody confirmed (orca daemon). It
// always stops at the first failure: nobody is there to decide.
const ModeDaemon = "daemon"

// The audit log of a run (S3-019) is one journal of records, each synced
// to disk as it is written: a run record (listing every operation, in
// order), then for each operation a start record right before each removal
// call (none if it never got there) and an operation record once it ends,
// then an end record. A run that stopped half-way (a crash) has no end
// record; orca recover (recover.go) then closes it with reconciled records
// and a recovered record.

type runRecord struct {
	Record    string    `json:"record"` // "run"
	RunID     string    `json:"run_id"`
	Timestamp time.Time `json:"timestamp"`
	Origin
	OnError    ErrorPolicy `json:"on_error"`
	Retry      retryRecord `json:"retry"`
	MaxRunTime string      `json:"max_run_time,omitempty"`
	Plan       planRecord  `json:"plan"`
	Operations int         `json:"operations"`
	// Order lists the operations, in deletion order.
	Order []orderEntry `json:"order"`
}

type orderEntry struct {
	ID       string  `json:"id"`
	Type     gc.Type `json:"type"`
	Resource string  `json:"resource"` // the Docker ID
	Name     string  `json:"name"`
}

type planRecord struct {
	GeneratedAt   time.Time    `json:"generated_at"`
	Snapshot      string       `json:"snapshot"`
	PolicyVersion string       `json:"policy_version"`
	Daemon        gc.DaemonRef `json:"daemon"`
	Goal          string       `json:"goal"`
}

// retryRecord is the run's retry policy; in a "retry" record, one retry
// to come.
type retryRecord struct {
	Record    string    `json:"record,omitempty"` // "retry"
	Timestamp time.Time `json:"timestamp,omitzero"`
	ID        string    `json:"id,omitempty"`
	Attempts  int       `json:"attempts,omitempty"` // the policy's maximum
	Backoff   string    `json:"backoff,omitempty"`  // the policy's first wait
	Attempt   int       `json:"attempt,omitempty"`  // the attempt that failed
	Error     string    `json:"error,omitempty"`
	Wait      string    `json:"wait,omitempty"` // before the next attempt
}

type startRecord struct {
	Record    string    `json:"record"` // "start"
	Timestamp time.Time `json:"timestamp"`
	ID        string    `json:"id"`
	Operation string    `json:"operation"`
	Resource  string    `json:"resource"`
	Name      string    `json:"name"`
	Attempt   int       `json:"attempt"`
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
	Reason        []string `json:"reason"`
	Status        Status   `json:"status"`
	Recovered     *int64   `json:"recovered,omitempty"`
	RecoveredFrom string   `json:"recovered_from,omitempty"`
	Why           string   `json:"why,omitempty"` // why it was skipped or aborted
	Race          bool     `json:"race,omitempty"`
	Error         string   `json:"error,omitempty"`
	Attempts      int      `json:"attempts,omitempty"`
	// FailedAttempts are the transient errors before the outcome.
	FailedAttempts []string  `json:"failed_attempts,omitempty"`
	Snapshot       *Snapshot `json:"snapshot,omitempty"`
}

// endRecord holds the run's report (Report): its completed, skipped,
// failed, aborted and recovered fields are those of v0.4.0's end record.
type endRecord struct {
	Record    string    `json:"record"` // "end"
	Timestamp time.Time `json:"timestamp"`
	Report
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

func (e *Executor) writeRun(p gc.Plan, ops []*Operation) {
	now := e.now()
	order := make([]orderEntry, len(ops))
	for i, op := range ops {
		order[i] = orderEntry{ID: op.ID, Type: op.ResourceType, Resource: op.DockerID, Name: op.Name}
	}
	e.write(runRecord{Record: "run", RunID: e.runID, Timestamp: now, Origin: e.origin, Operations: len(ops), Order: order,
		OnError: e.policy.OnError, Retry: retryRecord{Attempts: e.policy.Retry.Attempts, Backoff: e.policy.Retry.Backoff.String()},
		MaxRunTime: maxRunTime(e.policy.MaxRunTime),
		Plan: planRecord{GeneratedAt: p.GeneratedAt, Snapshot: p.Inventory.Snapshot, PolicyVersion: p.Policy.Version,
			Daemon: p.Daemon, Goal: p.Selection.Goal}})
}

func (e *Executor) writeStart(op *Operation, attempt int) {
	e.write(startRecord{Record: "start", Timestamp: e.now(), ID: op.ID, Operation: op.Action, Resource: op.DockerID, Name: op.Name, Attempt: attempt})
}

func (e *Executor) writeRetry(op *Operation, attempt int, err error, wait time.Duration) {
	e.write(retryRecord{Record: "retry", Timestamp: e.now(), ID: op.ID, Attempt: attempt, Error: err.Error(), Wait: wait.String()})
}

func (e *Executor) writeOperation(op *Operation, c gc.Candidate) {
	e.write(operationRecord{Record: "operation", Timestamp: e.now(), ID: op.ID, Operation: op.Action, Type: op.ResourceType,
		Resource: op.DockerID, Name: op.Name, Size: op.ExpectedSize, Score: op.Score, Reason: c.Reasons, Status: op.Status,
		Recovered: op.Freed, RecoveredFrom: op.FreedFrom, Why: op.Reason, Race: op.Race, Error: op.Error,
		Attempts: op.Attempts, FailedAttempts: op.FailedAttempts, Snapshot: op.Snapshot})
}

func (e *Executor) writeEnd() {
	e.write(endRecord{Record: "end", Timestamp: e.now(), Report: e.report})
}

func maxRunTime(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return duration.Format(d)
}
