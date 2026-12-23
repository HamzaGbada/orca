package executor

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// reportRun runs mixedPlan, its volume now protected by a label (skipped as
// a race), with a PROTECTED, a REVIEW (not selected) and an EXTERNAL
// resource in the plan: only the PROTECTED one counts as protected.
func reportRun(t *testing.T, d *fakeDocker, disk Disk) Report {
	t.Helper()
	p := &fakePlanner{d: d, checker: fakeChecker{"volume:vol": "now PROTECTED: labelled orca.gc.protected"}}
	e := New(d, d, d, p, disk, d.audit, testOrigin, testPolicy(Continue))
	e.now, e.sleep = d.tick, d.sleep
	plan := mixedPlan()
	plan.Candidates = append(plan.Candidates,
		gc.Candidate{ID: "image:keep", Type: gc.Image, Name: "keep:1", Class: gc.Protected},
		gc.Candidate{ID: "image:new", Type: gc.Image, Name: "new:1", Class: gc.Review},           // not selected
		gc.Candidate{ID: "bindmount:/srv", Type: gc.BindMount, Name: "/srv", Class: gc.External}) // never Docker's
	if _, err := e.Run(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	return e.Report()
}

func TestRunReport(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.used, d.free = 5000, 1000
	r := reportRun(t, d, d)
	if r.Before == nil || *r.Before != (DiskUsage{Used: 5000, Free: 1000}) || r.After == nil || *r.After != (DiskUsage{Used: 4700, Free: 1300}) {
		t.Errorf("before %v after %v", r.Before, r.After)
	}
	if want := map[gc.Type]int{gc.BuildCache: 1, gc.Container: 1, gc.Image: 1}; !maps.Equal(r.Deleted, want) {
		t.Errorf("deleted %v, want %v", r.Deleted, want)
	}
	// Build cache: the builder's 70 bytes; the others: the free-space change.
	if want := map[gc.Type]int64{gc.BuildCache: 70, gc.Container: 100, gc.Image: 100}; !maps.Equal(r.RecoveredByType, want) || r.Recovered != 270 || r.Unmeasured != 0 {
		t.Errorf("recovered %v = %d, unmeasured %d", r.RecoveredByType, r.Recovered, r.Unmeasured)
	}
	if r.Completed != 3 || r.Skipped != 1 || r.Failed != 0 || r.Aborted != 0 || r.Protected != 1 {
		t.Errorf("counts %+v", r)
	}
	if r.StartedAt.IsZero() || !r.EndedAt.After(r.StartedAt) {
		t.Errorf("started %v ended %v", r.StartedAt, r.EndedAt)
	}
	// The audit log's end record is the report, with v0.4.0's fields.
	end := d.audit.records[len(d.audit.records)-1]
	if end["record"] != "end" || end["completed"] != 3.0 || end["recovered"] != 270.0 || end["protected"] != 1.0 ||
		end["before"] == nil || end["deleted"].(map[string]any)["image"] != 1.0 || end["recovered_by_type"].(map[string]any)["buildcache"] != 70.0 {
		t.Errorf("end record: %v", end)
	}
}

func TestRunReportWithoutDisk(t *testing.T) {
	// A remote daemon: no disk figures; only build cache is measured (the
	// builder's report).
	d := newDocker("c1", "old", "img", "vol")
	r := reportRun(t, d, nil)
	if r.Before != nil || r.After != nil || r.Recovered != 70 || r.Unmeasured != 2 || r.Completed != 3 {
		t.Errorf("report %+v", r)
	}

	// The disk can't be read: unknown, and the run goes on.
	d = newDocker("c1", "old", "img", "vol")
	d.freeErr = errors.New("statfs failed")
	if r := reportRun(t, d, d); r.Before != nil || r.After != nil || r.Completed != 3 {
		t.Errorf("report %+v", r)
	}
}

func TestRunReportAfterAnInterrupt(t *testing.T) {
	// Stopped during the container's removal: the report still reads the
	// disk after the run, and counts the aborted operations.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newDocker("c1", "old", "img", "vol")
	d.used, d.free = 5000, 1000
	d.onCall = func(call string) {
		if call == "rm old" {
			cancel()
		}
	}
	e := newExecutor(d)
	if _, err := e.Run(ctx, mixedPlan()); err != nil {
		t.Fatal(err)
	}
	r := e.Report()
	if r.After == nil || *r.After != (DiskUsage{Used: 4800, Free: 1200}) || r.Completed != 2 || r.Aborted != 2 || r.Outcome != PartialSuccess {
		t.Errorf("report %+v, after %v", r, r.After)
	}
}
