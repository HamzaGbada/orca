package executor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

var errReset = fmt.Errorf("%w: connection reset by peer", engine.ErrTransient)

func opNamed(ops []Operation, name string) Operation {
	for _, op := range ops {
		if op.Name == name {
			return op
		}
	}
	panic(name)
}

func auditOf(d *fakeDocker, record string) []map[string]any {
	var out []map[string]any
	for _, r := range d.audit.records {
		if r["record"] == record {
			out = append(out, r)
		}
	}
	return out
}

func TestRunRetriesATransientFailure(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.flaky["old"] = []error{errReset}
	d.onCall = func(call string) {
		if call == "rm old" && len(d.flaky["old"]) > 0 {
			d.free += 30 // the failed call freed part of it (a layer)
		}
	}
	ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=COMPLETED img-name=COMPLETED vol-name=COMPLETED" {
		t.Errorf("statuses %s", got)
	}
	old := opNamed(ops, "old-name")
	if old.Attempts != 2 || len(old.FailedAttempts) != 1 || old.Reason != "" || old.Error != "" {
		t.Errorf("operation %+v", old)
	}
	if !slices.Equal(d.waits, []time.Duration{2 * time.Second}) {
		t.Errorf("waits %v", d.waits)
	}
	// Validated again before the second call: inspected between the two.
	i := slices.Index(d.calls, "rm old")
	if j := slices.Index(d.calls[i+1:], "rm old"); j < 0 || !slices.Contains(d.calls[i+1:i+1+j], "inspect old") {
		t.Errorf("calls %v: no second validated call", d.calls)
	}
	if old.Freed == nil || *old.Freed != 130 { // measured from before the first attempt
		t.Errorf("freed %v, want 130", old.Freed)
	}
	retries := auditOf(d, "retry")
	if len(retries) != 1 || retries[0]["attempt"] != float64(1) || retries[0]["wait"] != "2s" ||
		!strings.Contains(retries[0]["error"].(string), "connection reset") {
		t.Errorf("retry records %v", retries)
	}
	var attempts []any
	for _, s := range auditOf(d, "start") {
		if s["name"] == "old-name" {
			attempts = append(attempts, s["attempt"])
		}
	}
	if !slices.Equal(attempts, []any{float64(1), float64(2)}) {
		t.Errorf("start records' attempts %v", attempts)
	}
	run := auditOf(d, "run")[0]["retry"].(map[string]any)
	if run["attempts"] != float64(3) || run["backoff"] != "2s" {
		t.Errorf("run record retry %v", run)
	}
}

func TestRunGivesUpAfterTheLastAttempt(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.flaky["old"] = []error{errReset, errReset, errReset, errReset}
	ops, _ := newExecutor(d).Run(context.Background(), mixedPlan())
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=FAILED img-name=SKIPPED vol-name=COMPLETED" {
		t.Errorf("statuses %s", got)
	}
	old := opNamed(ops, "old-name")
	if old.Attempts != 3 || len(old.FailedAttempts) != 3 || !strings.HasSuffix(old.Error, "connection reset by peer (after 3 attempts)") {
		t.Errorf("operation %+v", old)
	}
	if !slices.Equal(d.waits, []time.Duration{2 * time.Second, 4 * time.Second}) {
		t.Errorf("waits %v, want 2s then 4s", d.waits)
	}
}

func TestRunRetryPolicy(t *testing.T) {
	// One attempt in all: no retry.
	d := newDocker("c1", "old", "img", "vol")
	d.flaky["old"] = []error{errReset}
	e := newExecutor(d)
	e.policy.Retry = Retry{Attempts: 1, Backoff: time.Second}
	ops, _ := e.Run(context.Background(), mixedPlan())
	if old := opNamed(ops, "old-name"); old.Status != Failed || old.Error != errReset.Error() || len(d.waits) != 0 {
		t.Errorf("operation %+v, waits %v", old, d.waits)
	}
	// A permanent failure is never retried.
	d = newDocker("c1", "old", "img", "vol")
	d.refuse["old"] = errors.New("conflict: container is in use")
	ops, _ = newExecutor(d).Run(context.Background(), mixedPlan())
	if old := opNamed(ops, "old-name"); old.Status != Failed || old.Attempts != 1 || len(d.waits) != 0 {
		t.Errorf("operation %+v, waits %v", old, d.waits)
	}
}

func TestRunGoneAfterAFailedAttempt(t *testing.T) {
	for name, tt := range map[string]struct {
		id, opName string
		setup      func(d *fakeDocker, e *Executor)
		attempts   int
		freed      bool
		waits      int
	}{
		// The failed call took effect: found gone right after.
		"right after": {"old", "old-name", func(d *fakeDocker, _ *Executor) {
			d.flaky["old"], d.tookEffect["old"] = []error{errReset}, true
		}, 1, true, 0},
		// Found gone while validating the retry.
		"during the wait": {"old", "old-name", func(d *fakeDocker, e *Executor) {
			d.flaky["old"] = []error{errReset}
			e.sleep = func(context.Context, time.Duration) bool { delete(d.live, "old"); return true }
		}, 1, true, 0},
		// The retry's call says not found: the first one took effect.
		"at the retry": {"old", "old-name", func(d *fakeDocker, _ *Executor) {
			d.flaky["old"] = []error{errReset}
			d.onCall = func(call string) {
				if call == "rm old" && len(d.flaky["old"]) == 0 {
					d.vanish["old"] = true
				}
			}
		}, 2, true, 1},
		// Build cache: without the builder's report, the freed space is unknown.
		"build cache": {"c1", "c1-name", func(d *fakeDocker, _ *Executor) {
			d.flaky["c1"], d.tookEffect["c1"] = []error{errReset}, true
		}, 1, false, 0},
	} {
		d := newDocker("c1", "old", "img", "vol")
		e := newExecutor(d)
		tt.setup(d, e)
		ops, err := e.Run(context.Background(), mixedPlan())
		if err != nil {
			t.Fatal(err)
		}
		op := opNamed(ops, tt.opName)
		if op.Status != Completed || op.Race || op.Reason != goneAfterFailure || op.Attempts != tt.attempts {
			t.Errorf("%s: operation %+v", name, op)
		}
		if (op.Freed != nil) != tt.freed {
			t.Errorf("%s: freed %v", name, op.Freed)
		}
		if name != "during the wait" && len(d.waits) != tt.waits { // that one's sleep is not the fake
			t.Errorf("%s: waits %v, want %d", name, d.waits, tt.waits)
		}
		if r := e.Report(); r.Outcome != Success {
			t.Errorf("%s: outcome %s", name, r.Outcome)
		}
	}
}

func TestRunRetryIsValidatedAgain(t *testing.T) {
	// The container was started during the wait: the retry is a race.
	d := newDocker("c1", "old", "img", "vol")
	d.flaky["old"] = []error{errReset}
	e := newExecutor(d)
	e.sleep = func(context.Context, time.Duration) bool {
		s := d.live["old"]
		s.State = "running"
		d.live["old"] = s
		return true
	}
	ops, _ := e.Run(context.Background(), mixedPlan())
	old := opNamed(ops, "old-name")
	if old.Status != Skipped || !old.Race || old.Reason != "not SAFE (not a GC root): now running: orca removes only stopped containers" {
		t.Errorf("operation %+v", old)
	}
	if n := strings.Count(strings.Join(d.calls, ","), "rm old"); n != 1 {
		t.Errorf("%d removal calls, want 1", n)
	}
}

func TestRunRetriesWhenDockerCannotSay(t *testing.T) {
	// The connection is down: the check after the failed call fails too.
	// Still retried; the retry's own validation looks again.
	d := newDocker("c1", "old", "img", "vol")
	d.flaky["old"] = []error{errReset}
	d.onCall = func(call string) {
		if call == "rm old" && len(d.flaky["old"]) > 0 { // the first call only
			d.inspectErr["old"] = errReset
		}
	}
	e := newExecutor(d)
	e.sleep = func(context.Context, time.Duration) bool { delete(d.inspectErr, "old"); return true }
	ops, _ := e.Run(context.Background(), mixedPlan())
	if old := opNamed(ops, "old-name"); old.Status != Completed || old.Attempts != 2 {
		t.Errorf("operation %+v", old)
	}
}

func TestRunInterruptedBeforeARetry(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.flaky["old"] = []error{errReset}
	ctx, cancel := context.WithCancel(context.Background())
	e := newExecutor(d)
	e.sleep = func(context.Context, time.Duration) bool { cancel(); return false }
	ops, _ := e.Run(ctx, mixedPlan())
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=FAILED img-name=ABORTED vol-name=ABORTED" {
		t.Errorf("statuses %s", got)
	}
	if old := opNamed(ops, "old-name"); old.Error != errReset.Error()+"; the run was stopped before retrying" {
		t.Errorf("error %q", old.Error)
	}
}
