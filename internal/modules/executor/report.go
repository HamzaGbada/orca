package executor

import (
	"context"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// Report is the outcome of a run, the GC report: the disk before and
// after, what was deleted and recovered by type, and how many operations
// did not complete.
type Report struct {
	// Outcome is Success, PartialSuccess or Failure.
	Outcome   string    `json:"outcome"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	// Before and After are the data root's filesystem around the run; nil
	// when not measured (a remote daemon, or the reading failed).
	Before *DiskUsage `json:"before,omitempty"`
	After  *DiskUsage `json:"after,omitempty"`
	// Deleted counts the completed operations by type.
	Deleted map[gc.Type]int `json:"deleted"`
	// RecoveredByType sums what the completed operations freed, as
	// measured (Operation.Freed); Recovered is the total.
	RecoveredByType map[gc.Type]int64 `json:"recovered_by_type"`
	Recovered       int64             `json:"recovered"`
	// Unmeasured counts completed operations whose freed space is unknown.
	Unmeasured int `json:"unmeasured,omitempty"`
	Completed  int `json:"completed"`
	Failed     int `json:"failed"`
	Skipped    int `json:"skipped"`
	Aborted    int `json:"aborted"`
	// Protected counts the plan's PROTECTED resources: never touched.
	Protected int `json:"protected"`
}

// Outcomes of a run. Skipped operations (races) are expected and don't
// make a run less successful; a failed or aborted one does.
const (
	Success        = "SUCCESS"         // nothing failed or aborted
	PartialSuccess = "PARTIAL SUCCESS" // some removed, some failed or aborted
	Failure        = "FAILED"          // nothing removed, something failed or aborted
)

// Report returns the report of the run, once Run has returned operations.
func (e *Executor) Report() Report { return e.report }

func newReport(p gc.Plan, ops []*Operation, started, ended time.Time, before, after *DiskUsage) Report {
	r := Report{StartedAt: started, EndedAt: ended, Before: before, After: after,
		Deleted: map[gc.Type]int{}, RecoveredByType: map[gc.Type]int64{}}
	for _, op := range ops {
		switch op.Status {
		case Completed:
			r.Completed++
			r.Deleted[op.ResourceType]++
			if op.Freed == nil {
				r.Unmeasured++
				continue
			}
			r.RecoveredByType[op.ResourceType] += *op.Freed
			r.Recovered += *op.Freed
		case Failed:
			r.Failed++
		case Skipped:
			r.Skipped++
		case Aborted:
			r.Aborted++
		}
	}
	for _, c := range p.Candidates {
		if c.Class == gc.Protected {
			r.Protected++
		}
	}
	r.Outcome = outcome(r.Completed, r.Failed, r.Aborted)
	return r
}

func outcome(completed, failed, aborted int) string {
	switch {
	case failed+aborted == 0:
		return Success
	case completed > 0:
		return PartialSuccess
	default:
		return Failure
	}
}

// usage reads the disk for the report; nil when not measured. Reading is
// harmless, so it is done even after the run was stopped.
func (e *Executor) usage(ctx context.Context) *DiskUsage {
	if e.disk == nil {
		return nil
	}
	u, err := e.disk.Usage(context.WithoutCancel(ctx))
	if err != nil {
		return nil
	}
	return &u
}
