package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/journal"
	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// Crash recovery (S3-021). A run that stopped without its end record (a
// crash, a kill, a power cut) leaves Docker in a state its log doesn't
// fully tell: an operation may have been stopped during its removal call.
// Recover reconciles such logs with Docker as it is now and closes them. It
// never removes anything, and never resumes a run: what is still there is
// left for a new plan. Until then, Check refuses to delete.

// States of a log after Recover.
const (
	Recovered  = "recovered" // reconciled and closed now
	Running    = "running"   // held by a run still going: left alone
	Unreadable = "failed"    // could not be reconciled: nothing written
)

// Recovery is what Recover found for one unfinished log.
type Recovery struct {
	Log       string    `json:"log"`
	State     string    `json:"state"`
	RunID     string    `json:"run_id,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	// Finished counts the operations that ended before the stop (their
	// operation record is in the log).
	Finished int `json:"finished"`
	// The run's totals, recalculated: the finished operations' statuses
	// and the reconciled ones; and its outcome (Report.Outcome).
	Totals
	// Operations are the others, reconciled.
	Operations []Reconciled `json:"operations,omitempty"`
	// Unlisted: the run record doesn't list its operations (a log of
	// orca 0.4.0), so those that never started are not known.
	Unlisted bool   `json:"unlisted,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Reconciled is an operation unfinished at the stop, as Docker shows it
// now: COMPLETED if its resource is gone, ABORTED if not, or if it never
// started.
type Reconciled struct {
	ID       string  `json:"id"`
	Type     gc.Type `json:"type"`
	Resource string  `json:"resource"`
	Name     string  `json:"name"`
	Status   Status  `json:"status"`
	Why      string  `json:"why"`
}

// Reasons of reconciled operations.
const (
	whyGone       = "stopped during its removal; now gone: the call took effect (or the resource was removed since)"
	whyStillThere = "stopped during its removal; still present: not removed"
	whyNotStarted = "never started: the run stopped before it"
)

type reconciledRecord struct {
	Record    string    `json:"record"` // "reconciled"
	Timestamp time.Time `json:"timestamp"`
	Reconciled
}

// Totals count a run's operations by status.
type Totals struct {
	Completed int    `json:"completed"`
	Failed    int    `json:"failed"`
	Skipped   int    `json:"skipped"`
	Aborted   int    `json:"aborted"`
	Outcome   string `json:"outcome,omitempty"`
}

func (t *Totals) add(s Status) {
	switch s {
	case Completed:
		t.Completed++
	case Failed:
		t.Failed++
	case Skipped:
		t.Skipped++
	case Aborted:
		t.Aborted++
	}
	t.Outcome = outcome(t.Completed, t.Failed, t.Aborted)
}

type recoveredRecord struct {
	Record    string    `json:"record"` // "recovered"
	Timestamp time.Time `json:"timestamp"`
	Version   string    `json:"orca_version"`
	Finished  int       `json:"finished"`
	Totals
}

// Recover reconciles every unfinished run log in s with Docker, seen
// through i, and closes it: one reconciled record per unfinished
// operation, then a recovered record (written by orca version). A log
// whose resources can't all be inspected is left as it is, to recover
// again. It returns what it found, logs held by a running orca included.
func Recover(ctx context.Context, s journal.Store, i Inspector, version string, now func() time.Time) ([]Recovery, error) {
	names, err := runLogs(s)
	if err != nil {
		return nil, err
	}
	var out []Recovery
	for _, name := range names {
		j, records, err := s.Open(name)
		switch {
		case errors.Is(err, journal.ErrBusy):
			out = append(out, Recovery{Log: name, State: Running})
			continue
		case err != nil:
			out = append(out, Recovery{Log: name, State: Unreadable, Error: err.Error()})
			continue
		}
		r, done, err := parseLog(records)
		if !done {
			r.Log = j.Path()
			if err == nil {
				err = r.reconcile(ctx, i)
			}
			if err == nil {
				err = r.close(j, version, now)
			}
			if r.State = Recovered; err != nil {
				r.State, r.Error = Unreadable, err.Error()
			}
			out = append(out, r)
		}
		j.Close()
	}
	return out, nil
}

// unfinished returns the first run log in s that a crash left unfinished,
// "" if none; logs held by a running orca are not.
func unfinished(s journal.Store) (string, error) {
	names, err := runLogs(s)
	if err != nil {
		return "", err
	}
	for _, name := range names {
		j, records, err := s.Open(name)
		switch {
		case errors.Is(err, journal.ErrBusy):
			continue
		case err != nil:
			return "", fmt.Errorf("audit log %s: %w", name, err)
		}
		_, done, _ := parseLog(records)
		path := j.Path()
		j.Close()
		if !done {
			return path, nil
		}
	}
	return "", nil
}

func runLogs(s journal.Store) ([]string, error) {
	names, err := s.Names()
	if err != nil {
		return nil, fmt.Errorf("audit logs: %w", err)
	}
	var logs []string
	for _, n := range names {
		if strings.HasPrefix(n, "gc-run-") && strings.HasSuffix(n, ".jsonl") {
			logs = append(logs, n)
		}
	}
	return logs, nil
}

// logLine holds the fields of any record that recovery reads.
type logLine struct {
	Record    string       `json:"record"`
	RunID     string       `json:"run_id"`
	Timestamp time.Time    `json:"timestamp"`
	Order     []orderEntry `json:"order"`
	ID        string       `json:"id"`
	Operation string       `json:"operation"`
	Resource  string       `json:"resource"`
	Name      string       `json:"name"`
	Status    Status       `json:"status"`
}

// parseLog reads a run log: done if it has its end record or was
// recovered already. Otherwise r holds the run and its unfinished
// operations, not yet reconciled (status PENDING if started, ABORTED if
// never started).
func parseLog(records [][]byte) (r Recovery, done bool, err error) {
	var order []orderEntry
	listed := false
	var started []orderEntry
	finished := map[string]bool{}
	for _, b := range records {
		var l logLine
		if err := json.Unmarshal(b, &l); err != nil {
			return r, false, err
		}
		switch l.Record {
		case "run":
			r.RunID, r.StartedAt, order, listed = l.RunID, l.Timestamp, l.Order, l.Order != nil
		case "start":
			if !finished[l.ID] && !containsID(started, l.ID) {
				started = append(started, orderEntry{ID: l.ID, Type: typeOf(l.Operation), Resource: l.Resource, Name: l.Name})
			}
		case "operation":
			if !finished[l.ID] {
				finished[l.ID] = true
				r.Totals.add(l.Status)
			}
		case "end", "recovered":
			return r, true, nil
		}
	}
	if r.RunID == "" {
		return r, false, errors.New("no run record")
	}
	r.Finished, r.Unlisted = len(finished), !listed
	if !listed {
		order = started
	}
	for _, o := range order {
		if finished[o.ID] {
			continue
		}
		op := Reconciled{ID: o.ID, Type: o.Type, Resource: o.Resource, Name: o.Name, Status: Pending}
		if !containsID(started, o.ID) {
			op.Status, op.Why = Aborted, whyNotStarted
		}
		r.Operations = append(r.Operations, op)
	}
	return r, false, nil
}

func containsID(entries []orderEntry, id string) bool {
	for _, e := range entries {
		if e.ID == id {
			return true
		}
	}
	return false
}

// typeOf is the resource type of a start record's operation.
func typeOf(action string) gc.Type {
	for t, a := range actions {
		if a == action {
			return t
		}
	}
	return ""
}

// reconcile settles each operation stopped during its removal by looking
// at its resource now.
func (r *Recovery) reconcile(ctx context.Context, i Inspector) error {
	for k, op := range r.Operations {
		if op.Status != Pending {
			continue
		}
		_, err := i.Inspect(ctx, op.Type, op.Resource)
		switch {
		case errors.Is(err, engine.ErrNotFound):
			op.Status, op.Why = Completed, whyGone
		case err != nil:
			return fmt.Errorf("inspect %s %s: %w: nothing written, run orca recover again", op.Type, op.Name, err)
		default:
			op.Status, op.Why = Aborted, whyStillThere
		}
		r.Operations[k] = op
	}
	for _, op := range r.Operations {
		r.Totals.add(op.Status)
	}
	return nil
}

// close writes the reconciled operations and the recovered record.
func (r *Recovery) close(j journal.Journal, version string, now func() time.Time) error {
	for _, op := range r.Operations {
		if err := j.Append(reconciledRecord{Record: "reconciled", Timestamp: now(), Reconciled: op}); err != nil {
			return err
		}
	}
	return j.Append(recoveredRecord{Record: "recovered", Timestamp: now(), Version: version, Finished: r.Finished, Totals: r.Totals})
}
