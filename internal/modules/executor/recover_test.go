package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// crashedLog runs mixedPlan and returns its audit log cut right after the
// record named last ("start op-002"), as a crash would leave it.
func crashedLog(t *testing.T, last string) []any {
	t.Helper()
	d := newDocker("c1", "old", "img", "vol")
	if _, err := newExecutor(d).Run(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	var out []any
	for _, r := range d.audit.records {
		out = append(out, r)
		k := r["record"].(string)
		if id, ok := r["id"]; ok {
			k += " " + id.(string)
		}
		if k == last {
			return out
		}
	}
	t.Fatalf("no record %q in %s", last, d.audit.kinds())
	return nil
}

func recoverNow(t *testing.T, s *memStore, d *fakeDocker) []Recovery {
	t.Helper()
	got, err := Recover(context.Background(), s, d, "0.5.0-test", d.tick)
	if err != nil {
		t.Fatal(err)
	}
	if s.held != 0 {
		t.Errorf("%d journals left open", s.held)
	}
	return got
}

func summary(r Recovery) string {
	var s []string
	for _, op := range r.Operations {
		s = append(s, op.Name+"="+string(op.Status))
	}
	return strings.Join(s, " ")
}

const crashed = "gc-run-2026-12-22-100000.000.jsonl"

func TestRecover(t *testing.T) {
	for name, tt := range map[string]struct {
		gone      bool // the container is gone now
		want      string
		completed float64
	}{
		"still present": {false, "old-name=ABORTED img-name=ABORTED vol-name=ABORTED", 0},
		"gone":          {true, "old-name=COMPLETED img-name=ABORTED vol-name=ABORTED", 1},
	} {
		s := newMemStore()
		// Killed during the container's removal call.
		s.add(crashed, crashedLog(t, "start op-002")...)
		d := newDocker("old", "img", "vol")
		if tt.gone {
			delete(d.live, "old")
		}
		got := recoverNow(t, s, d)
		if len(got) != 1 {
			t.Fatalf("%s: %+v", name, got)
		}
		r := got[0]
		if r.State != Recovered || r.Log != "/history/"+crashed || r.RunID == "" || r.Finished != 1 || r.Unlisted || summary(r) != tt.want {
			t.Errorf("%s: %+v", name, r)
		}
		why := map[bool]string{false: whyStillThere, true: whyGone}[tt.gone]
		if r.Operations[0].Why != why || r.Operations[1].Why != whyNotStarted || r.Operations[0].Type != "container" || r.Operations[0].Resource != "old" {
			t.Errorf("%s: operations %+v", name, r.Operations)
		}
		// Only the stopped operation's resource was looked at; nothing removed.
		if strings.Join(d.calls, ",") != "inspect old" {
			t.Errorf("%s: calls %v", name, d.calls)
		}
		// Closed: reconciled records, then the recovered record.
		recs := s.records(crashed)
		tail := recs[len(recs)-4:]
		if tail[0]["record"] != "reconciled" || tail[0]["id"] != "op-002" || tail[0]["why"] != why || tail[2]["status"] != "ABORTED" {
			t.Errorf("%s: reconciled records %v", name, tail[:3])
		}
		// c1 completed before the stop.
		outcome := PartialSuccess
		if end := tail[3]; end["record"] != "recovered" || end["orca_version"] != "0.5.0-test" || end["finished"] != float64(1) ||
			end["completed"] != 1+tt.completed || end["aborted"] != 3-tt.completed || end["failed"] != float64(0) || end["outcome"] != outcome {
			t.Errorf("%s: recovered record %v", name, end)
		}
		if r.Completed != 1+int(tt.completed) || r.Outcome != outcome {
			t.Errorf("%s: totals %+v", name, r.Totals)
		}
		// Recovered once: never again.
		n := len(s.logs[crashed])
		if again := recoverNow(t, s, d); len(again) != 0 || len(s.logs[crashed]) != n {
			t.Errorf("%s: second recover %+v", name, again)
		}
	}
}

func TestRecoverLeavesOtherLogsAlone(t *testing.T) {
	s := newMemStore()
	complete := crashedLog(t, "end")
	s.add("gc-run-1.jsonl", complete...)
	s.add("gc-run-2.jsonl", crashedLog(t, "start op-002")...) // held by a running orca
	s.busy["gc-run-2.jsonl"] = true
	s.add("notes.txt", map[string]string{"record": "run"})
	d := newDocker("old")
	got := recoverNow(t, s, d)
	if len(got) != 1 || got[0].Log != "gc-run-2.jsonl" || got[0].State != Running || len(d.calls) != 0 {
		t.Errorf("recover %+v, calls %v", got, d.calls)
	}
	if len(s.logs["gc-run-1.jsonl"]) != len(complete) {
		t.Error("a finished log changed")
	}
}

func TestRecoverBeforeAnyRemoval(t *testing.T) {
	s := newMemStore()
	s.add(crashed, crashedLog(t, "run")...)
	d := newDocker("c1", "old", "img", "vol")
	got := recoverNow(t, s, d)
	if len(got) != 1 || got[0].Finished != 0 || got[0].Aborted != 4 || got[0].Outcome != Failure ||
		summary(got[0]) != "c1-name=ABORTED old-name=ABORTED img-name=ABORTED vol-name=ABORTED" || len(d.calls) != 0 {
		t.Errorf("recover %+v, calls %v", got, d.calls)
	}
}

func TestRecoverALogOfOrca040(t *testing.T) {
	// No order in the run record: only the started operations are known.
	records := crashedLog(t, "start op-002")
	delete(records[0].(map[string]any), "order")
	s := newMemStore()
	s.add(crashed, records...)
	got := recoverNow(t, s, newDocker("img", "vol"))
	if len(got) != 1 || !got[0].Unlisted || summary(got[0]) != "old-name=COMPLETED" || got[0].Finished != 1 {
		t.Errorf("recover %+v", got)
	}
}

func TestRecoverFailures(t *testing.T) {
	for name, tt := range map[string]struct {
		setup func(s *memStore, d *fakeDocker)
		error string
	}{
		"docker cannot say": {func(_ *memStore, d *fakeDocker) { d.inspectErr["old"] = errors.New("daemon gone") },
			"inspect container old-name: daemon gone: nothing written, run orca recover again"},
		"unreadable": {func(s *memStore, _ *fakeDocker) { s.openErr[crashed] = errors.New("line 3 is not a JSON record") },
			"line 3 is not a JSON record"},
		"no run record": {func(s *memStore, _ *fakeDocker) { s.logs[crashed] = s.logs[crashed][1:] }, "no run record"},
		"cannot write":  {func(s *memStore, _ *fakeDocker) { s.failAt = 4 }, "disk full"},
	} {
		s := newMemStore()
		s.add(crashed, crashedLog(t, "start op-002")...)
		d := newDocker("old", "img", "vol")
		tt.setup(s, d)
		n := len(s.logs[crashed])
		got := recoverNow(t, s, d)
		if len(got) != 1 || got[0].State != Unreadable || got[0].Error != tt.error {
			t.Errorf("%s: %+v", name, got)
		}
		// Not closed: still unfinished, to recover again.
		for _, r := range s.records(crashed)[min(n, len(s.logs[crashed])):] {
			if r["record"] == "recovered" {
				t.Errorf("%s: closed anyway", name)
			}
		}
		if name == "docker cannot say" && len(s.logs[crashed]) != n {
			t.Errorf("%s: wrote %d records", name, len(s.logs[crashed])-n)
		}
	}
}

func TestCheckRefusesWhileARunIsUnfinished(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.audit.add(crashed, crashedLog(t, "start op-002")...)
	e := newExecutor(d)
	want := "an earlier run did not finish (/history/" + crashed + "): run orca recover first"
	if err := e.Check(context.Background(), mixedPlan()); err == nil || err.Error() != want {
		t.Fatalf("check: %v", err)
	}
	if ops, err := e.Run(context.Background(), mixedPlan()); ops != nil || err == nil || err.Error() != want || len(d.removals()) != 0 {
		t.Fatalf("run: %v %v, removals %v", ops, err, d.removals())
	}
	if d.audit.held != 0 {
		t.Errorf("%d logs left open", d.audit.held)
	}
	// Still running elsewhere: not a crash.
	d.audit.busy[crashed] = true
	if err := e.Check(context.Background(), mixedPlan()); err != nil {
		t.Errorf("check beside a running orca: %v", err)
	}
	// Recovered: allowed.
	delete(d.audit.busy, crashed)
	if _, err := Recover(context.Background(), d.audit.memStore, d, "test", d.tick); err != nil {
		t.Fatal(err)
	}
	if err := e.Check(context.Background(), mixedPlan()); err != nil {
		t.Errorf("check after recover: %v", err)
	}
	// An unreadable log refuses too.
	d.audit.openErr[crashed] = errors.New("permission denied")
	if err := e.Check(context.Background(), mixedPlan()); err == nil || err.Error() != "audit log "+crashed+": permission denied" {
		t.Errorf("unreadable log: %v", err)
	}
}

func TestRunLogListsItsOperations(t *testing.T) {
	records := crashedLog(t, "run")
	order := records[0].(map[string]any)["order"].([]any)
	if len(order) != 4 {
		t.Fatalf("order %v", order)
	}
	if o := order[1].(map[string]any); o["id"] != "op-002" || o["type"] != "container" || o["resource"] != "old" || o["name"] != "old-name" {
		t.Errorf("order entry %v", o)
	}
}

func TestRecoverAfterTheLastOperation(t *testing.T) {
	// Stopped before the end record only, with a failure in the run.
	d0 := newDocker("c1", "old", "img", "vol")
	d0.refuse["vol"] = errors.New("volume is in use")
	if _, err := newExecutor(d0).Run(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	records := d0.audit.records[:len(d0.audit.records)-1]
	s := newMemStore()
	for _, r := range records {
		s.add(crashed, r)
	}
	d := newDocker()
	got := recoverNow(t, s, d)
	want := Totals{Completed: 3, Failed: 1, Outcome: PartialSuccess}
	if len(got) != 1 || got[0].Finished != 4 || len(got[0].Operations) != 0 || got[0].Totals != want || len(d.calls) != 0 {
		t.Errorf("recover %+v, calls %v", got, d.calls)
	}
}
