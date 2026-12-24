package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/HamzaGbada/orca/internal/extensions/journal"
)

var testOrigin = Origin{Version: "0.4.0-test", Mode: "execute", PlanFile: "/plans/gc-plan.json"}

// fakeAudit is an in-memory audit log. Each record also goes into the fake
// Docker's calls ("audit start op-002"), so tests can check it was written
// before the removal call.
type fakeAudit struct {
	*memStore // the logs of earlier runs
	d         *fakeDocker
	createErr error
	failAt    int // this Append (1-based) fails
	appends   int
	name      string
	closed    bool
	records   []map[string]any
}

var _ journal.Store = (*fakeAudit)(nil)

func (a *fakeAudit) Create(name string) (journal.Journal, error) {
	if a.createErr != nil {
		return nil, a.createErr
	}
	a.name = name
	return a, nil
}

func (a *fakeAudit) Append(r any) error {
	a.appends++
	if a.appends == a.failAt {
		return errors.New("disk full")
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	a.records = append(a.records, m)
	a.d.record(fmt.Sprintf("audit %s %v", m["record"], m["id"]))
	return nil
}

func (a *fakeAudit) Path() string { return "/history/" + a.name }
func (a *fakeAudit) Close() error { a.closed = true; return nil }

func (a *fakeAudit) kinds() string {
	var out []string
	for _, r := range a.records {
		k := r["record"].(string)
		if id, ok := r["id"]; ok {
			k += " " + id.(string)
		}
		out = append(out, k)
	}
	return strings.Join(out, ", ")
}

func TestRunWritesTheAuditLog(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	p.checker = fakeChecker{"volume:vol": "now PROTECTED: labelled orca.gc.protected"}
	plan := mixedPlan()
	plan.Selection.Goal = "all"
	for i := range plan.Candidates {
		plan.Candidates[i].Reasons = []string{"unused"}
	}
	ops, err := e.Run(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	a := d.audit
	if !strings.HasPrefix(a.name, "gc-run-") || !strings.HasSuffix(a.name, ".jsonl") || !a.closed || e.Log() != "/history/"+a.name {
		t.Errorf("name %q, closed %v, Log %q", a.name, a.closed, e.Log())
	}
	// No start record for the skipped volume: no removal call was made.
	want := "run, start op-001, operation op-001, start op-002, operation op-002, start op-003, operation op-003, operation op-004, end"
	if got := a.kinds(); got != want {
		t.Fatalf("records:\n%s\nwant\n%s", got, want)
	}

	run := a.records[0]
	if run["mode"] != "execute" || run["plan_file"] != "/plans/gc-plan.json" || run["orca_version"] != "0.4.0-test" ||
		run["operations"] != 4.0 || run["run_id"] != strings.TrimSuffix(a.name, ".jsonl") || run["plan"].(map[string]any)["goal"] != "all" {
		t.Errorf("run record: %v", run)
	}
	cache := a.records[2]
	if cache["operation"] != "remove_build_cache" || cache["resource"] != "c1" || cache["status"] != "COMPLETED" ||
		cache["size"] != 100.0 || cache["score"] != 50.0 || cache["recovered"] != 70.0 || cache["recovered_from"] != FreedByBuilder ||
		fmt.Sprint(cache["reason"]) != "[unused]" || cache["snapshot"] == nil || cache["timestamp"] == nil {
		t.Errorf("build cache record: %v", cache)
	}
	vol := a.records[7]
	if vol["status"] != "SKIPPED" || vol["race"] != true || !strings.Contains(vol["why"].(string), "changed since the plan") {
		t.Errorf("volume record: %v", vol)
	}
	end := a.records[8]
	if end["completed"] != 3.0 || end["skipped"] != 1.0 || end["failed"] != 0.0 || end["aborted"] != 0.0 {
		t.Errorf("end record: %v", end)
	}
	if ops[0].Freed == nil || end["recovered"] != float64(*ops[0].Freed+*ops[1].Freed+*ops[2].Freed) {
		t.Errorf("end recovered %v", end["recovered"])
	}

	// Each start record is written before its removal call.
	for _, call := range []string{"cache-rm c1", "rm old", "rmi img"} {
		i, start := slices.Index(d.calls, call), -1
		for j, c := range d.calls[:max(i, 0)] {
			if strings.HasPrefix(c, "audit start ") {
				start = j
			}
		}
		if i < 0 || start < 0 || slices.ContainsFunc(d.calls[start+1:i], func(c string) bool { return strings.HasPrefix(c, "audit ") }) {
			t.Errorf("%s: not right after its start record: %v", call, d.calls)
		}
	}
}

func TestRunNoAuditLogNoDeletion(t *testing.T) {
	for name, setup := range map[string]func(a *fakeAudit){
		"cannot create":       func(a *fakeAudit) { a.createErr = errors.New("permission denied") },
		"cannot write header": func(a *fakeAudit) { a.failAt = 1 },
	} {
		d := newDocker("c1", "old", "img", "vol")
		setup(d.audit)
		ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
		if err == nil || !strings.Contains(err.Error(), "nothing was deleted") || ops != nil || len(d.removals()) != 0 {
			t.Errorf("%s: err %v, %d operations, removals %v", name, err, len(ops), d.removals())
		}
	}
}

func TestRunStopsWhenTheAuditLogFails(t *testing.T) {
	for name, tt := range map[string]struct {
		failAt int
		want   string
	}{
		// 1 run, 2 start op-001, 3 operation op-001, 4 start op-002.
		"before a removal call": {4, "c1-name=COMPLETED old-name=ABORTED img-name=ABORTED vol-name=ABORTED"},
		"after a removal":       {3, "c1-name=COMPLETED old-name=ABORTED img-name=ABORTED vol-name=ABORTED"},
	} {
		d := newDocker("c1", "old", "img", "vol")
		d.audit.failAt = tt.failAt
		ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
		if err == nil || !strings.Contains(err.Error(), "disk full: the run was stopped") {
			t.Errorf("%s: err %v", name, err)
		}
		if got := statuses(ops); got != tt.want {
			t.Errorf("%s: statuses %s, want %s", name, got, tt.want)
		}
		if want := []string{"cache-rm c1"}; !slices.Equal(d.removals(), want) {
			t.Errorf("%s: removals %v, want %v", name, d.removals(), want)
		}
		if ops[1].Reason != "the audit log could not be written: disk full" || !d.audit.closed {
			t.Errorf("%s: %+v, closed %v", name, ops[1], d.audit.closed)
		}
	}
}
