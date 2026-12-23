package executor

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func runWithPolicy(t *testing.T, d *fakeDocker, onError ErrorPolicy, checker fakeChecker) ([]Operation, *Executor) {
	t.Helper()
	if checker == nil {
		checker = fakeChecker{}
	}
	e := New(d, d, d, &fakePlanner{d: d, checker: checker}, d, d.audit, testOrigin, testPolicy(onError))
	e.now, e.sleep = d.tick, d.sleep
	ops, err := e.Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	return ops, e
}

func TestRunErrorPolicy(t *testing.T) {
	// The container's removal fails.
	for _, tt := range []struct {
		policy   ErrorPolicy
		statuses string
		removals []string
	}{
		// Continue: its image waits for it, so it is skipped; the volume goes.
		{Continue, "c1-name=COMPLETED old-name=FAILED img-name=SKIPPED vol-name=COMPLETED", []string{"cache-rm c1", "rm old", "volume-rm vol"}},
		// Abort: nothing after the failure starts; nothing is rolled back.
		{Abort, "c1-name=COMPLETED old-name=FAILED img-name=ABORTED vol-name=ABORTED", []string{"cache-rm c1", "rm old"}},
	} {
		d := newDocker("c1", "old", "img", "vol")
		d.refuse["old"] = errors.New("conflict: container is in use")
		ops, e := runWithPolicy(t, d, tt.policy, nil)
		if got := statuses(ops); got != tt.statuses {
			t.Errorf("%s: statuses %s, want %s", tt.policy, got, tt.statuses)
		}
		if !slices.Equal(d.removals(), tt.removals) {
			t.Errorf("%s: removals %v, want %v", tt.policy, d.removals(), tt.removals)
		}
		if r := e.Report(); r.Outcome != PartialSuccess {
			t.Errorf("%s: outcome %q", tt.policy, r.Outcome)
		}
		if d.audit.records[0]["on_error"] != string(tt.policy) {
			t.Errorf("%s: run record %v", tt.policy, d.audit.records[0])
		}
		if tt.policy == Abort {
			for _, op := range ops[2:] {
				if op.Reason != "the run stopped after container old-name failed (gc.on_error: abort)" {
					t.Errorf("abort reason: %q", op.Reason)
				}
			}
		}
	}
}

func TestRunAbortIgnoresRaces(t *testing.T) {
	// A race (skipped: changed since the plan) is not a failure: abort
	// doesn't stop the run.
	d := newDocker("c1", "old", "img", "vol")
	ops, e := runWithPolicy(t, d, Abort, fakeChecker{"container:old": "now in use"})
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=SKIPPED img-name=SKIPPED vol-name=COMPLETED" {
		t.Errorf("statuses %s", got)
	}
	if r := e.Report(); r.Outcome != Success {
		t.Errorf("outcome %q, want %q: skips are expected", r.Outcome, Success)
	}
}

func TestRunOutcome(t *testing.T) {
	// Everything removed.
	d := newDocker("c1", "old", "img", "vol")
	if _, e := runWithPolicy(t, d, Abort, nil); e.Report().Outcome != Success {
		t.Errorf("outcome %q", e.Report().Outcome)
	}
	// The first removal fails, nothing else starts: nothing removed.
	d = newDocker("c1", "old", "img", "vol")
	d.refuse["c1"] = errors.New("builder refused")
	ops, e := runWithPolicy(t, d, Abort, nil)
	if r := e.Report(); r.Outcome != Failure || r.Failed != 1 || r.Aborted != 3 || r.Completed != 0 {
		t.Errorf("report %+v, statuses %s", r, statuses(ops))
	}
	if end := d.audit.records[len(d.audit.records)-1]; end["outcome"] != Failure {
		t.Errorf("end record %v", end)
	}
}
