package executor

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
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

func TestRunOfTheDaemonAlwaysAborts(t *testing.T) {
	// gc.on_error says continue; nobody is there to decide: abort.
	d := newDocker("c1", "old", "img", "vol")
	d.refuse["old"] = errors.New("conflict: container is in use")
	daemon := Origin{Version: "test", Mode: ModeDaemon, Trigger: "daily", SafetyLevel: 2}
	e := New(d, d, d, &fakePlanner{d: d, checker: fakeChecker{}}, d, d.audit, daemon, testPolicy(Continue))
	e.now, e.sleep = d.tick, d.sleep
	ops, err := e.Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=FAILED img-name=ABORTED vol-name=ABORTED" {
		t.Errorf("statuses %s", got)
	}
	if run := d.audit.records[0]; run["on_error"] != "abort" || run["mode"] != "daemon" || run["trigger"] != "daily" || run["safety_level"] != float64(2) {
		t.Errorf("run record %v", run)
	}
}

func TestRunTakesTheRunLock(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.audit.busy["gc.lock"] = true // another orca is deleting
	ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
	if ops != nil || err == nil || err.Error() != "another orca run is deleting (gc.lock): nothing was deleted, try again later" ||
		len(d.removals()) != 0 || d.audit.name != "" {
		t.Fatalf("run beside another: %v %v, removals %v, log %q", ops, err, d.removals(), d.audit.name)
	}
	delete(d.audit.busy, "gc.lock")
	if _, err := newExecutor(d).Run(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	if d.audit.locks != 1 || d.audit.held != 0 {
		t.Errorf("locks taken %d, held after the run %d", d.audit.locks, d.audit.held)
	}
}

func TestRunStopsAtMaxRunTime(t *testing.T) {
	for _, limit := range []time.Duration{0, 30 * time.Minute, time.Hour + time.Minute} {
		d := newDocker("c1", "old", "img", "vol")
		d.onCall = func(call string) {
			if call == "rm old" { // a removal taking an hour
				d.clock = d.clock.Add(time.Hour)
			}
		}
		pol := testPolicy(Continue)
		pol.MaxRunTime = limit
		e := New(d, d, d, &fakePlanner{d: d, checker: fakeChecker{}}, d, d.audit, testOrigin, pol)
		e.now, e.sleep = d.tick, d.sleep
		ops, err := e.Run(context.Background(), mixedPlan())
		if err != nil {
			t.Fatal(err)
		}
		want, record := "c1-name=COMPLETED old-name=COMPLETED img-name=COMPLETED vol-name=COMPLETED", any(nil)
		if limit == 30*time.Minute { // the removal under way finished; nothing after it started
			want, record = "c1-name=COMPLETED old-name=COMPLETED img-name=ABORTED vol-name=ABORTED", "30m"
			if ops[2].Reason != "the run reached scheduler.max_run_time (30m): left for the next cycle" || e.Report().Aborted != 2 {
				t.Errorf("reason %q, report %+v", ops[2].Reason, e.Report())
			}
		}
		if limit == time.Hour+time.Minute {
			record = "61m"
		}
		if got := statuses(ops); got != want {
			t.Errorf("limit %s: %s", limit, got)
		}
		if got := d.audit.records[0]["max_run_time"]; got != record {
			t.Errorf("limit %s: run record max_run_time %v", limit, got)
		}
	}
}

func TestRunMaxRunTimeEdges(t *testing.T) {
	// The clock stands still but for an hour-long removal of old: a limit
	// of exactly an hour is reached.
	d := newDocker("c1", "old", "img", "vol")
	d.onCall = func(call string) {
		if call == "rm old" {
			d.clock = d.clock.Add(time.Hour)
		}
	}
	pol := testPolicy(Continue)
	pol.MaxRunTime = time.Hour
	e := New(d, d, d, &fakePlanner{d: d, checker: fakeChecker{}}, d, d.audit, testOrigin, pol)
	e.now, e.sleep = func() time.Time { return d.clock.Add(-daemonAhead) }, d.sleep
	ops, err := e.Run(context.Background(), mixedPlan())
	if err != nil || statuses(ops) != "c1-name=COMPLETED old-name=COMPLETED img-name=ABORTED vol-name=ABORTED" {
		t.Errorf("exactly the limit: %s %v", statuses(ops), err)
	}

	// Stopped by a failure first: that stays the reason.
	d = newDocker("c1", "old", "img", "vol")
	d.refuse["old"] = errors.New("conflict: container is in use")
	d.onCall = func(call string) {
		if call == "rm old" {
			d.clock = d.clock.Add(time.Hour)
		}
	}
	pol = testPolicy(Abort)
	pol.MaxRunTime = time.Minute
	e = New(d, d, d, &fakePlanner{d: d, checker: fakeChecker{}}, d, d.audit, testOrigin, pol)
	e.now, e.sleep = d.tick, d.sleep
	ops, _ = e.Run(context.Background(), mixedPlan())
	if ops[2].Status != Aborted || ops[2].Reason != "the run stopped after container old-name failed (gc.on_error: abort)" {
		t.Errorf("failure first: %s %q", ops[2].Status, ops[2].Reason)
	}
}
