package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
)

type fakeExecutor struct {
	ran    *gc.Plan
	ops    []executor.Operation
	err    error
	report executor.Report
}

func (x *fakeExecutor) Run(_ context.Context, p gc.Plan) ([]executor.Operation, error) {
	x.ran = &p
	return x.ops, x.err
}
func (x *fakeExecutor) Log() string             { return "/history/gc-run-1.jsonl" }
func (x *fakeExecutor) Report() executor.Report { return x.report }

type harness struct {
	level   Level
	goals   []gc.Goal
	origins []executor.Origin
	x       *fakeExecutor
	log     bytes.Buffer
}

// plan has 1GB free when the disk is known (used).
func plan(used *float64, classes ...gc.Class) gc.Plan {
	p := gc.Plan{Selection: &gc.Selection{DiskUsed: used, Candidates: []string{}, Recovered: 300}}
	if used != nil {
		free := int64(1e9)
		p.Selection.DiskFree = &free
	}
	for i, c := range classes {
		id := "image:" + string(rune('a'+i))
		p.Candidates = append(p.Candidates, gc.Candidate{ID: id, Class: c})
		p.Selection.Candidates = append(p.Selection.Candidates, id)
	}
	return p
}

func (h *harness) cycle(mode Mode, p gc.Plan, planErr, execErr error) Cycle {
	return Cycle{
		Config: Config{Mode: mode, Level: h.level},
		Disk:   pressure.DefaultThresholds,
		Plan: func(_ context.Context, g gc.Goal) (gc.Plan, error) {
			h.goals = append(h.goals, g)
			return p, planErr
		},
		NewExecutor: func(_ context.Context, o executor.Origin) (Executor, error) {
			h.origins = append(h.origins, o)
			return h.x, execErr
		},
		Version: "0.5.0-test",
		Log:     slog.New(slog.NewTextHandler(&h.log, nil)),
	}
}

func newHarness() *harness {
	return &harness{level: SafeOnly, x: &fakeExecutor{ops: []executor.Operation{{Status: executor.Completed}},
		report: executor.Report{Outcome: executor.Success, Completed: 1, Recovered: 250}}}
}

func pct(v float64) *float64 { return &v }

func TestCycleDeletesSafeCandidates(t *testing.T) {
	for _, mode := range []Mode{Daily, Weekly, Interval} {
		h := newHarness()
		if err := h.cycle(mode, plan(nil, gc.Safe, gc.Safe), nil, nil).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		// Every SAFE candidate; never REVIEW.
		if len(h.goals) != 1 || h.goals[0] != (gc.Goal{All: true}) {
			t.Errorf("%s: goals %+v", mode, h.goals)
		}
		if len(h.origins) != 1 || h.origins[0] != (executor.Origin{Version: "0.5.0-test", Mode: executor.ModeDaemon, Trigger: string(mode), SafetyLevel: 1}) {
			t.Errorf("%s: origin %+v", mode, h.origins)
		}
		if h.x.ran == nil || len(h.x.ran.Selection.Candidates) != 2 {
			t.Errorf("%s: ran %+v", mode, h.x.ran)
		}
		out := h.log.String()
		for _, want := range []string{`level=INFO msg="gc run" trigger=` + string(mode) + ` safety_level=1 candidates=2 estimate=300B`,
			`level=INFO msg="gc run finished" trigger=` + string(mode) + ` outcome=SUCCESS completed=1 failed=0 skipped=0 aborted=0 recovered=250B audit_log=/history/gc-run-1.jsonl`} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: missing %q in\n%s", mode, want, out)
			}
		}
	}
}

func TestCycleDiskPressure(t *testing.T) {
	// Below WARNING: nothing.
	h := newHarness()
	if err := h.cycle(DiskPressure, plan(pct(69.9), gc.Safe), nil, nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.origins) != 0 || !strings.Contains(h.log.String(), `msg="disk below the warning threshold; nothing to do" used=69.9% level=NORMAL`) {
		t.Errorf("normal: origins %v\n%s", h.origins, h.log.String())
	}
	// At WARNING or above: down to disk.target (the default goal).
	for used, level := range map[float64]string{70: "WARNING", 87: "CRITICAL", 96: "EMERGENCY"} {
		h = newHarness()
		if err := h.cycle(DiskPressure, plan(pct(used), gc.Safe), nil, nil).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("disk-pressure %s %.1f%%", level, used)
		if h.goals[0] != (gc.Goal{}) || len(h.origins) != 1 || h.origins[0].Trigger != want || h.x.ran == nil {
			t.Errorf("%.1f%%: goals %+v origins %+v, want trigger %q", used, h.goals, h.origins, want)
		}
	}
	// Below WARNING, under disk.min_free: WARNING.
	for minFree, want := range map[int64]string{1e9 + 1: "disk-pressure WARNING 50.0%, 1GB free (disk.min_free 1GB)", 1e9: ""} {
		h = newHarness()
		c := h.cycle(DiskPressure, plan(pct(50), gc.Safe), nil, nil)
		c.Disk.MinFree = minFree
		if err := c.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if want == "" && len(h.origins) != 0 || want != "" && (len(h.origins) != 1 || h.origins[0].Trigger != want) {
			t.Errorf("min_free %d: origins %+v\n%s", minFree, h.origins, h.log.String())
		}
	}
	// A remote daemon: the daemon must stop.
	h = newHarness()
	if err := h.cycle(DiskPressure, plan(nil, gc.Safe), nil, nil).Run(context.Background()); !errors.Is(err, ErrNoDisk) || len(h.origins) != 0 {
		t.Errorf("remote: %v, origins %v", err, h.origins)
	}
}

func TestCycleDeletesNothing(t *testing.T) {
	for name, tt := range map[string]struct {
		p       gc.Plan
		planErr error
		log     string
	}{
		"empty deletion set": {plan(nil), nil, `level=INFO msg="nothing to delete" trigger=daily`},
		"not SAFE": {plan(nil, gc.Safe, gc.Review), nil,
			`level=ERROR msg="refusing to run: the deletion set holds a candidate the safety level does not allow; nothing deleted" trigger=daily safety_level=1 candidate=image:b class=REVIEW`},
		"planning fails": {gc.Plan{}, errors.New("docker unreachable"),
			`level=ERROR msg="planning failed; nothing deleted" trigger=daily error="docker unreachable"`},
	} {
		h := newHarness()
		if err := h.cycle(Daily, tt.p, tt.planErr, nil).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.origins) != 0 || h.x.ran != nil || !strings.Contains(h.log.String(), tt.log) {
			t.Errorf("%s: origins %v\n%s", name, h.origins, h.log.String())
		}
	}
}

func TestCycleRunOutcomes(t *testing.T) {
	for name, tt := range map[string]struct {
		x       *fakeExecutor
		execErr error
		log     string
	}{
		"cannot start": {&fakeExecutor{}, errors.New("docker info: timeout"),
			`level=ERROR msg="cannot start the run; nothing deleted" trigger=daily error="docker info: timeout"`},
		"refused (an unfinished run)": {&fakeExecutor{err: errors.New("an earlier run did not finish (/h/x.jsonl): run orca recover first")}, nil,
			`level=ERROR msg="gc run refused; nothing deleted" trigger=daily error="an earlier run did not finish (/h/x.jsonl): run orca recover first"`},
		"partial": {&fakeExecutor{ops: []executor.Operation{{}}, report: executor.Report{Outcome: executor.PartialSuccess, Completed: 1, Failed: 1, Aborted: 2}}, nil,
			`level=WARN msg="gc run finished" trigger=daily outcome="PARTIAL SUCCESS" completed=1 failed=1 skipped=0 aborted=2`},
		"stopped": {&fakeExecutor{ops: []executor.Operation{{}}, err: errors.New("audit log /x: disk full: the run was stopped"),
			report: executor.Report{Outcome: executor.PartialSuccess}}, nil,
			`level=ERROR msg="gc run stopped" trigger=daily outcome="PARTIAL SUCCESS"`},
	} {
		h := newHarness()
		h.x = tt.x
		if err := h.cycle(Daily, plan(nil, gc.Safe), nil, tt.execErr).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(h.log.String(), tt.log) {
			t.Errorf("%s: missing %q in\n%s", name, tt.log, h.log.String())
		}
	}
}

func TestLevelAllows(t *testing.T) {
	for _, tt := range []struct {
		level Level
		safe  bool
		rev   bool
	}{{AnalysisOnly, false, false}, {SafeOnly, true, false}, {PolicyApproved, true, true}, {3, false, false}} {
		for class, want := range map[gc.Class]bool{gc.Safe: tt.safe, gc.Review: tt.rev, gc.Protected: false, gc.External: false} {
			if got := tt.level.Allows(class); got != want {
				t.Errorf("level %d allows %s: %v, want %v", tt.level, class, got, want)
			}
		}
	}
}

func TestCycleLevel0OnlyLogs(t *testing.T) {
	for _, mode := range []Mode{Daily, DiskPressure} {
		h := newHarness()
		h.level = AnalysisOnly
		if err := h.cycle(mode, plan(pct(90), gc.Safe, gc.Safe), nil, nil).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.origins) != 0 || h.x.ran != nil {
			t.Errorf("%s: level 0 started a run: %v", mode, h.origins)
		}
		if h.goals[0].IncludeReview {
			t.Errorf("%s: level 0 planned with REVIEW", mode)
		}
		if !strings.Contains(h.log.String(), `msg="analysis only (safety level 0): nothing deleted" trigger=`) ||
			!strings.Contains(h.log.String(), `would_delete=2 estimate=300B`) {
			t.Errorf("%s: log\n%s", mode, h.log.String())
		}
	}
	// Below WARNING, level 0 says so, as level 1 does.
	h := newHarness()
	h.level = AnalysisOnly
	_ = h.cycle(DiskPressure, plan(pct(10), gc.Safe), nil, nil).Run(context.Background())
	if !strings.Contains(h.log.String(), "disk below the warning threshold") {
		t.Errorf("log\n%s", h.log.String())
	}
}

func TestCycleLevel2TakesReview(t *testing.T) {
	for _, mode := range []Mode{Daily, DiskPressure} {
		h := newHarness()
		h.level = PolicyApproved
		if err := h.cycle(mode, plan(pct(90), gc.Safe, gc.Review), nil, nil).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !h.goals[0].IncludeReview || h.goals[0].All != (mode != DiskPressure) {
			t.Errorf("%s: goal %+v", mode, h.goals[0])
		}
		if h.x.ran == nil || len(h.origins) != 1 || h.origins[0].SafetyLevel != 2 {
			t.Errorf("%s: ran %v, origins %+v", mode, h.x.ran != nil, h.origins)
		}
	}
	// Never PROTECTED or EXTERNAL, even at level 2.
	for _, class := range []gc.Class{gc.Protected, gc.External} {
		h := newHarness()
		h.level = PolicyApproved
		_ = h.cycle(Daily, plan(nil, gc.Safe, class), nil, nil).Run(context.Background())
		if h.x.ran != nil || !strings.Contains(h.log.String(), "safety_level=2 candidate=image:b class="+string(class)) {
			t.Errorf("%s ran at level 2\n%s", class, h.log.String())
		}
	}
}

// scheduler.max_objects caps the deletion set; what it held is logged.
func TestCycleMaxObjects(t *testing.T) {
	h := newHarness()
	p := plan(nil, gc.Safe, gc.Safe)
	p.Selection.Held = []gc.Held{{ID: "image:c", Kind: gc.HeldObjects}, {ID: "image:d", Kind: gc.HeldBlocked}, {ID: "image:e", Kind: gc.HeldBlocked}}
	c := h.cycle(Daily, p, nil, nil)
	c.Config.MaxObjects = 2
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.goals[0] != (gc.Goal{All: true, MaxObjects: 2}) {
		t.Errorf("goal %+v", h.goals[0])
	}
	if want := `msg="gc run" trigger=daily safety_level=1 candidates=2 estimate=300B left_for_next_cycle=1 max_objects=2`; !strings.Contains(h.log.String(), want) {
		t.Errorf("missing %q in\n%s", want, h.log.String())
	}
}

// Done is told what each cycle did; an asked cycle says so in its trigger.
func TestCycleResult(t *testing.T) {
	run := func(mode Mode, asked bool, level Level, p gc.Plan, planErr, execErr error, x *fakeExecutor) (Result, error, []executor.Origin) {
		h := newHarness()
		h.level = level
		if x != nil {
			h.x = x
		}
		c := h.cycle(mode, p, planErr, execErr)
		c.Asked = asked
		var got []Result
		c.Done = func(r Result) { got = append(got, r) }
		err := c.Run(context.Background())
		if len(got) != 1 {
			t.Fatalf("Done called %d times", len(got))
		}
		return got[0], err, h.origins
	}
	r, _, origins := run(Daily, true, SafeOnly, plan(nil, gc.Safe), nil, nil, nil)
	if r.Trigger != "asked: daily" || r.Message != "gc run finished" || r.Report == nil || r.Report.Completed != 1 ||
		r.AuditLog != "/history/gc-run-1.jsonl" || r.Error != "" || origins[0].Trigger != "asked: daily" {
		t.Errorf("asked daily: %+v %+v", r, origins)
	}
	if r, _, _ := run(Weekly, false, SafeOnly, plan(nil, gc.Safe), nil, nil, nil); r.Trigger != "weekly" {
		t.Errorf("scheduled: %+v", r)
	}
	if r, _, origins := run(DiskPressure, true, SafeOnly, plan(pct(87), gc.Safe), nil, nil, nil); r.Trigger != "asked: disk-pressure CRITICAL 87.0%" || origins[0].Trigger != r.Trigger {
		t.Errorf("asked disk-pressure: %+v", r)
	}
	stopped := &fakeExecutor{ops: []executor.Operation{{Status: executor.Completed}}, err: errors.New("audit log full"),
		report: executor.Report{Outcome: executor.PartialSuccess, Completed: 1}}
	refused := &fakeExecutor{err: errors.New("another orca run is deleting")}
	for name, tt := range map[string]struct {
		mode    Mode
		level   Level
		p       gc.Plan
		planErr error
		execErr error
		x       *fakeExecutor
		message string
		error   string
	}{
		"below warning": {mode: DiskPressure, p: plan(pct(50), gc.Safe), message: "disk below the warning threshold (50.0% used); nothing to do"},
		"no disk":       {mode: DiskPressure, p: plan(nil, gc.Safe), message: "stopped", error: ErrNoDisk.Error()},
		"nothing":       {mode: Daily, p: plan(nil), message: "nothing to delete"},
		"level 0":       {mode: Daily, level: AnalysisOnly, p: plan(nil, gc.Safe), message: "analysis only (safety level 0): nothing deleted; would delete 1 (300B)"},
		"not allowed":   {mode: Daily, p: plan(nil, gc.Review), message: "refusing to run: the deletion set holds a candidate the safety level does not allow; nothing deleted"},
		"plan fails":    {mode: Daily, planErr: errors.New("docker unreachable"), message: "planning failed; nothing deleted", error: "docker unreachable"},
		"no executor":   {mode: Daily, p: plan(nil, gc.Safe), execErr: errors.New("info failed"), message: "cannot start the run; nothing deleted", error: "info failed"},
		"refused":       {mode: Daily, p: plan(nil, gc.Safe), x: refused, message: "gc run refused; nothing deleted", error: "another orca run is deleting"},
		"stopped":       {mode: Daily, p: plan(nil, gc.Safe), x: stopped, message: "gc run stopped", error: "audit log full"},
	} {
		level := tt.level
		if level == 0 && name != "level 0" {
			level = SafeOnly
		}
		r, err, _ := run(tt.mode, false, level, tt.p, tt.planErr, tt.execErr, tt.x)
		if r.Message != tt.message || r.Error != tt.error || (name == "no disk") != (err != nil) || r.Trigger == "" {
			t.Errorf("%s: %+v %v", name, r, err)
		}
		if (name == "stopped") != (r.Report != nil) {
			t.Errorf("%s: report %+v", name, r.Report)
		}
	}
}
