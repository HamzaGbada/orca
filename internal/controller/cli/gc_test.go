package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
)

type fakeExecutor struct {
	checkErr error
	ops      []executor.Operation
	runErr   error
	report   executor.Report
	onRun    func()
	checked  bool
	ran      *gc.Plan
	origin   executor.Origin
}

func (f *fakeExecutor) Log() string { return "/state/orca/history/gc-run-1.jsonl" }

// Report is the test's report, with the counts of its operations.
func (f *fakeExecutor) Report() executor.Report {
	r := f.report
	for _, op := range f.ops {
		switch op.Status {
		case executor.Completed:
			r.Completed++
		case executor.Failed:
			r.Failed++
		case executor.Skipped:
			r.Skipped++
		case executor.Aborted:
			r.Aborted++
		}
	}
	return r
}

func (f *fakeExecutor) Check(context.Context, gc.Plan) error { f.checked = true; return f.checkErr }
func (f *fakeExecutor) Run(_ context.Context, p gc.Plan) ([]executor.Operation, error) {
	f.ran = &p
	if f.onRun != nil {
		f.onRun()
	}
	return f.ops, f.runErr
}

// gcPlan: a stopped container, its image (removed after it) and a volume,
// in deletion order, freeing 300 bytes.
func gcPlan() gc.Plan {
	c := func(t gc.Type, id string, removeFirst ...string) gc.Candidate {
		return gc.Candidate{ID: string(t) + ":" + id, Type: t, Name: id + "-name", ResourceID: id, Class: gc.Safe,
			Summary: "unused", ReclaimableSize: 100, Score: 50, RemoveFirst: removeFirst, Deletion: &gc.Deletion{Enabled: true}}
	}
	return gc.Plan{Format: gc.FormatVersion, GeneratedAt: time.Date(2026, 12, 23, 15, 4, 5, 0, time.UTC),
		Daemon:     gc.DaemonRef{ID: "d1", Address: "unix:///var/run/docker.sock"},
		Candidates: []gc.Candidate{c(gc.Container, "old"), c(gc.Image, "img", "container:old"), c(gc.Volume, "vol")},
		Selection: &gc.Selection{Goal: gc.GoalAll, Candidates: []string{"container:old", "image:img", "volume:vol"},
			Recovered: 300, RecoveredExact: true}}
}

// writeGCPlan writes a plan file as orca gc --plan does (YAML).
func writeGCPlan(t *testing.T, p gc.Plan) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gc-plan.yaml")
	var b bytes.Buffer
	if err := p.WriteYAML(&b); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func terminal(t *testing.T, on bool) {
	old := isTerminal
	isTerminal = func(io.Reader) bool { return on }
	t.Cleanup(func() { isTerminal = old })
}

// withExecutor connects to services holding only x; made counts the
// executors created.
func withExecutor(x *fakeExecutor, made *int) Connector {
	return func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, NewExecutor: func(_ context.Context, o executor.Origin) (Executor, error) {
			*made++
			x.origin = o
			return x, nil
		}}, nil
	}
}

func runIn(connect Connector, stdin string, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = Run(context.Background(), args, strings.NewReader(stdin), &out, &errOut, connect)
	return code, out.String(), errOut.String()
}

func TestGCModes(t *testing.T) {
	path := writeGCPlan(t, gcPlan())
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"gc"}, "choose one of --dry-run, --interactive, --plan or --execute <file>"},
		{[]string{"gc", "--dry-run", "--plan"}, "choose one of"},
		{[]string{"gc", "--interactive", "--execute", path}, "choose one of"},
		{[]string{"gc", "--execute", path, "--details"}, "--details applies to --dry-run and --plan"},
		{[]string{"gc", "--interactive", "--details"}, "--details applies to --dry-run and --plan"},
		{[]string{"gc", "--execute", path, "--all"}, "the plan file fixes the deletion set"},
		{[]string{"gc", "--execute", path, "--free", "1GB"}, "the plan file fixes the deletion set"},
		{[]string{"gc", "--execute", path, "--include-review"}, "the plan file fixes the deletion set"},
	} {
		made := 0
		code, _, stderr := runIn(withExecutor(&fakeExecutor{}, &made), "", tt.args...)
		if code != exitUsage || !strings.Contains(stderr, tt.want) || made != 0 {
			t.Errorf("%v: exit %d, %d executors, stderr %q; want usage error %q", tt.args, code, made, stderr, tt.want)
		}
	}
}

func TestGCDeletesOnlyFromATerminal(t *testing.T) {
	terminal(t, false)
	path := writeGCPlan(t, gcPlan())
	for _, args := range [][]string{{"gc", "--execute", path}, {"gc", "--interactive"}} {
		made := 0
		code, _, stderr := runIn(withExecutor(&fakeExecutor{}, &made), "DELETE 300B\ny\ny\ny\ny\n", args...)
		if code != exitError || !strings.Contains(stderr, "needs a terminal: nothing was deleted") || made != 0 {
			t.Errorf("%v: exit %d, %d executors, stderr %q", args, code, made, stderr)
		}
	}
}

func completed(name string, freed int64) executor.Operation {
	return executor.Operation{ResourceType: gc.Container, Name: name, Status: executor.Completed, Freed: &freed, FreedFrom: executor.FreedByFreeSpace}
}

func TestGCExecute(t *testing.T) {
	terminal(t, true)
	p := gcPlan()
	path := writeGCPlan(t, p)
	x := &fakeExecutor{ops: []executor.Operation{
		completed("old-name", 250),
		{ResourceType: gc.Image, Name: "img-name", Status: executor.Skipped, Race: true, Reason: "changed since the plan: now in use"},
		{ResourceType: gc.Volume, Name: "vol-name", Status: executor.Completed},
	}, report: executor.Report{
		Before: &executor.DiskUsage{Used: 5000, Free: 1000}, After: &executor.DiskUsage{Used: 4750, Free: 1250},
		Deleted:         map[gc.Type]int{gc.Container: 1, gc.Volume: 1},
		RecoveredByType: map[gc.Type]int64{gc.Container: 250}, Recovered: 250, Unmeasured: 1, Protected: 2,
		Outcome: executor.Success,
	}}
	made := 0
	code, stdout, stderr := runIn(withExecutor(x, &made), "DELETE 300B\n", "gc", "--execute", path)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !x.checked || x.ran == nil || !slices.Equal(x.ran.Selection.Candidates, p.Selection.Candidates) {
		t.Errorf("checked %v, ran %+v", x.checked, x.ran)
	}
	if want := (executor.Origin{Version: Version, Mode: "execute", PlanFile: path}); x.origin != want {
		t.Errorf("origin %+v, want %+v", x.origin, want)
	}
	if !strings.Contains(stderr, "Audit log: /state/orca/history/gc-run-1.jsonl") {
		t.Errorf("stderr lacks the audit log:\n%s", stderr)
	}
	for _, want := range []string{"1   container   old-name   100B   unused", "3 to delete, freeing 300B.",
		"is skipped.\n\nWARNING\n\nOrca will delete:\n\n  1 image\n  1 container\n  1 volume\n\nEstimated reclaim:\n  300B\n\n" +
			"Type:\n\n    DELETE 300B\n\nto continue (anything else cancels): "} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	for _, want := range []string{
		"ORCA GC REPORT", "Result: SUCCESS\n\nBefore:\n  Used:         5kB\n  Free:         1kB",
		"Deleted:\n  Images:       0\n  Containers:   1\n  Build cache:  0\n  Volumes:      1",
		"Recovered:\n  Images:       0B\n  Containers:   250B\n  Build cache:  0B\n  Volumes:      0B",
		"Total:\n  250B, and 1 removal(s) not measured", "After:\n  Used:         4.75kB\n  Free:         1.25kB",
		"Failed:     0\nSkipped:    1\nProtected:  2 (never touched)",
		"Not completed:", "SKIPPED   image   img-name   changed since the plan: now in use",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	// Completed operations are in the report's counts, not listed; no
	// Aborted line when nothing was aborted.
	if strings.Contains(stdout, "old-name") || strings.Contains(stdout, "Aborted:") {
		t.Errorf("stdout:\n%s", stdout)
	}

	// --json writes the report and every operation.
	x = &fakeExecutor{ops: []executor.Operation{completed("old-name", 250)},
		report: executor.Report{Recovered: 250, Deleted: map[gc.Type]int{gc.Container: 1}}}
	_, stdout, _ = runIn(withExecutor(x, &made), "DELETE 300B\n", "gc", "--execute", path, "--json")
	var out struct {
		Report     executor.Report      `json:"report"`
		Operations []executor.Operation `json:"operations"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil || len(out.Operations) != 1 || *out.Operations[0].Freed != 250 ||
		out.Report.Recovered != 250 || out.Report.Completed != 1 || out.Report.Deleted[gc.Container] != 1 {
		t.Errorf("JSON %v %+v:\n%s", err, out, stdout)
	}

	// Everything completed, disk not measured: no list.
	x = &fakeExecutor{ops: []executor.Operation{completed("old-name", 250)}}
	_, stdout, _ = runIn(withExecutor(x, &made), "DELETE 300B\n", "gc", "--execute", path)
	if !strings.Contains(stdout, "Before:\n  not measured") || !strings.Contains(stdout, "After:\n  not measured") || strings.Contains(stdout, "Not completed") {
		t.Errorf("stdout:\n%s", stdout)
	}
}

func TestGCExecuteNeedsTheExactPhrase(t *testing.T) {
	terminal(t, true)
	path := writeGCPlan(t, gcPlan())
	for _, answer := range []string{"", "y\n", "yes\n", "delete 300B\n", "DELETE\n", "DELETE 300\n", "DELETE 300B and more\n"} {
		x := &fakeExecutor{}
		made := 0
		code, _, stderr := runIn(withExecutor(x, &made), answer, "gc", "--execute", path)
		if code != exitOK || x.ran != nil || !strings.Contains(stderr, "Cancelled: nothing was deleted.") {
			t.Errorf("answer %q: exit %d, ran %v, stderr %q", answer, code, x.ran != nil, stderr)
		}
	}
	// Spaces around the phrase are fine.
	x := &fakeExecutor{}
	made := 0
	runIn(withExecutor(x, &made), "  DELETE 300B  \n", "gc", "--execute", path)
	if x.ran == nil {
		t.Error("the typed phrase with spaces around it was refused")
	}
}

func TestGCExecuteRefusals(t *testing.T) {
	terminal(t, true)
	// Check refuses: no prompt, no run.
	x := &fakeExecutor{checkErr: errors.New("the plan was made on another Docker daemon")}
	made := 0
	path := writeGCPlan(t, gcPlan())
	code, _, stderr := runIn(withExecutor(x, &made), "DELETE 300B\n", "gc", "--execute", path)
	if code != exitError || x.ran != nil || strings.Contains(stderr, "Type ") ||
		!strings.Contains(stderr, "refusing to execute "+path+": the plan was made on another Docker daemon") {
		t.Errorf("exit %d, ran %v, stderr %q", code, x.ran != nil, stderr)
	}

	// No deletion set, or an empty one.
	noSet := gcPlan()
	noSet.Selection = nil
	code, _, stderr = runIn(withExecutor(&fakeExecutor{}, &made), "", "gc", "--execute", writeGCPlan(t, noSet))
	if code != exitError || !strings.Contains(stderr, "has no deletion set: write one with orca gc --plan") {
		t.Errorf("no deletion set: exit %d, %q", code, stderr)
	}
	empty := gcPlan()
	empty.Selection.Candidates = nil
	made = 0
	code, _, stderr = runIn(withExecutor(&fakeExecutor{}, &made), "", "gc", "--execute", writeGCPlan(t, empty))
	if code != exitOK || made != 0 || !strings.Contains(stderr, "nothing to delete") {
		t.Errorf("empty deletion set: exit %d, %d executors, %q", code, made, stderr)
	}

	// Not a plan file.
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"format":"something"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr = runIn(withExecutor(&fakeExecutor{}, &made), "", "gc", "--execute", bad); code != exitError || !strings.Contains(stderr, "not an Orca plan") {
		t.Errorf("bad file: exit %d, %q", code, stderr)
	}
}

func TestGCExecuteReadsJSONPlans(t *testing.T) {
	// Plan files written by orca 0.4.0 are JSON.
	terminal(t, true)
	p := gcPlan()
	path := filepath.Join(t.TempDir(), "gc-plan.json")
	var b bytes.Buffer
	if err := p.WriteJSON(&b); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	x := &fakeExecutor{ops: []executor.Operation{completed("old-name", 250)}}
	made := 0
	code, _, stderr := runIn(withExecutor(x, &made), "DELETE 300B\n", "gc", "--execute", path)
	if code != exitOK || x.ran == nil || !slices.Equal(x.ran.Selection.Candidates, p.Selection.Candidates) || x.ran.Daemon != p.Daemon {
		t.Errorf("exit %d, ran %+v: %s", code, x.ran, stderr)
	}
}

func TestGCExecuteReportsFailures(t *testing.T) {
	terminal(t, true)
	x := &fakeExecutor{ops: []executor.Operation{
		completed("old-name", 250),
		{ResourceType: gc.Image, Name: "img-name", Status: executor.Failed, Error: "image is being used by a container"},
	}}
	made := 0
	code, stdout, stderr := runIn(withExecutor(x, &made), "DELETE 300B\n", "gc", "--execute", writeGCPlan(t, gcPlan()))
	if code != exitError || !strings.Contains(stderr, "1 of 2 removals failed") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "image is being used by a container") || !strings.Contains(stdout, "Failed:     1") {
		t.Errorf("stdout:\n%s", stdout)
	}
}

func interactiveRun(t *testing.T, answers string, x *fakeExecutor) (stderr string, made int, err error) {
	t.Helper()
	var errOut, out bytes.Buffer
	e := &env{in: bufio.NewReader(strings.NewReader(answers)), terminal: true, stdout: &out, stderr: &errOut,
		svc: &Services{NewExecutor: func(_ context.Context, o executor.Origin) (Executor, error) { made++; x.origin = o; return x, nil }}}
	err = interactive(context.Background(), e, gcPlan())
	return errOut.String(), made, err
}

func TestInteractive(t *testing.T) {
	// Everything approved: one run, in the deletion order.
	x := &fakeExecutor{}
	stderr, _, err := interactiveRun(t, "y\nY\nyes\nDELETE 300B\n", x)
	if err != nil || x.ran == nil || !slices.Equal(x.ran.Selection.Candidates, []string{"container:old", "image:img", "volume:vol"}) {
		t.Fatalf("err %v, ran %+v\n%s", err, x.ran, stderr)
	}
	if want := (executor.Origin{Version: Version, Mode: "interactive"}); x.origin != want {
		t.Errorf("origin %+v, want %+v", x.origin, want)
	}
	for _, want := range []string{"Candidate 1 of 3", "Type:   container\nName:   old-name\nSize:   100B\nScore:  50.0\nReason: unused",
		"\nWARNING\n\nOrca will delete:\n\n  1 image\n  1 container\n  1 volume\n\nEstimated reclaim:\n  at least 300B\n\nType:\n\n    DELETE 300B\n\nto continue"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}

	// The container kept: its image is kept without asking, the volume
	// goes.
	x = &fakeExecutor{}
	stderr, _, err = interactiveRun(t, "n\ny\nDELETE 100B\n", x)
	if err != nil || x.ran == nil || !slices.Equal(x.ran.Selection.Candidates, []string{"volume:vol"}) {
		t.Fatalf("err %v, ran %+v\n%s", err, x.ran, stderr)
	}
	if got := strings.Count(stderr, "Delete? [y/N]"); got != 2 {
		t.Errorf("asked %d times, want 2 (not for the image)", got)
	}
	if !strings.Contains(stderr, "Kept: container old-name must be removed first, and you keep it.") ||
		!strings.Contains(stderr, "Orca will delete:\n\n  1 volume\n\nEstimated reclaim:\n  at least 100B\n") {
		t.Errorf("stderr:\n%s", stderr)
	}
	if x.ran.Selection.Recovered != 100 || x.ran.Selection.RecoveredExact {
		t.Errorf("subset recovered %d exact %v", x.ran.Selection.Recovered, x.ran.Selection.RecoveredExact)
	}

	// The phrase not typed, nothing approved, or the input ends: no
	// executor at all.
	for answers, want := range map[string]string{
		"y\ny\ny\nn\n":           "Cancelled: nothing was deleted.",
		"y\ny\ny\ny\n":           "Cancelled: nothing was deleted.", // y no longer confirms
		"y\ny\ny\nDELETE 100B\n": "Cancelled: nothing was deleted.", // the size of another set
		"n\nn\n":                 "Nothing approved: nothing was deleted.",
		"y\n":                    "Cancelled: nothing was deleted.", // then end of input: the rest kept, the final question declined
		"":                       "Nothing approved: nothing was deleted.",
	} {
		x = &fakeExecutor{}
		stderr, made, err := interactiveRun(t, answers, x)
		if err != nil || made != 0 || !strings.Contains(stderr, want) {
			t.Errorf("answers %q: err %v, %d executors, stderr:\n%s", answers, err, made, stderr)
		}
	}
}

func TestAskReturnsOnInterrupt(t *testing.T) {
	r, w := io.Pipe() // nobody ever answers
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	e := &env{in: bufio.NewReader(r), stderr: io.Discard}
	done := make(chan error, 1)
	go func() {
		_, err := ask(ctx, e, "Delete? [y/N] ")
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ask kept waiting after Ctrl-C")
	}
}

func TestSavePlan(t *testing.T) {
	t.Chdir(t.TempDir())
	p := gcPlan()
	name, err := savePlan(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := "gc-plan-" + p.GeneratedAt.Local().Format("2006-01-02-150405") + ".yaml"; name != want {
		t.Errorf("name %q, want %q", name, want)
	}
	if b, _ := os.ReadFile(name); !strings.HasPrefix(string(b), "format: orca.plan/v1\n") {
		t.Errorf("not a YAML plan:\n%.200s", b)
	}
	st, err := os.Stat(name)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("stat %v, mode %v", err, st.Mode())
	}
	got, err := readPlanFile(name)
	if err != nil || got.Daemon.ID != "d1" || !slices.Equal(got.Selection.Candidates, p.Selection.Candidates) {
		t.Errorf("read back: %v %+v", err, got.Selection)
	}
	// An existing file is never overwritten.
	if err := os.WriteFile(name, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := savePlan(p); !errors.Is(err, os.ErrExist) {
		t.Errorf("second save: %v, want a refusal", err)
	}
	if b, _ := os.ReadFile(name); string(b) != "mine" {
		t.Errorf("the existing file was overwritten: %q", b)
	}
}

func TestGCExecuteInterrupted(t *testing.T) {
	// Ctrl-C during the run: what was done is reported, and orca exits as
	// interrupted, not as a success.
	terminal(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	x := &fakeExecutor{onRun: cancel, ops: []executor.Operation{
		completed("old-name", 250),
		{ResourceType: gc.Image, Name: "img-name", Status: executor.Aborted, Reason: "the run was stopped"},
	}}
	made := 0
	var out, errOut bytes.Buffer
	code := Run(ctx, []string{"gc", "--execute", writeGCPlan(t, gcPlan())}, strings.NewReader("DELETE 300B\n"), &out, &errOut, withExecutor(x, &made))
	if code != exitInterrupted || !strings.Contains(out.String(), "the run was stopped") || !strings.Contains(out.String(), "Aborted:    1") {
		t.Errorf("exit %d, stdout:\n%s", code, out.String())
	}
}

func TestGCExecuteInterruptedAtThePrompt(t *testing.T) {
	// Ctrl-C instead of the phrase: nothing runs, orca exits as interrupted.
	terminal(t, true)
	r, w := io.Pipe() // nobody ever answers
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	x := &fakeExecutor{}
	made := 0
	var out, errOut bytes.Buffer
	code := Run(ctx, []string{"gc", "--execute", writeGCPlan(t, gcPlan())}, r, &out, &errOut, withExecutor(x, &made))
	if code != exitInterrupted || x.ran != nil || !strings.Contains(errOut.String(), "to continue") {
		t.Errorf("exit %d, ran %v, stderr:\n%s", code, x.ran != nil, errOut.String())
	}
}

func TestGCExecuteAuditLogFails(t *testing.T) {
	terminal(t, true)
	path := writeGCPlan(t, gcPlan())
	// Not created: nothing was run, no report.
	x := &fakeExecutor{runErr: errors.New("audit log: permission denied: nothing was deleted")}
	made := 0
	code, stdout, stderr := runIn(withExecutor(x, &made), "DELETE 300B\n", "gc", "--execute", path)
	if code != exitError || stdout != "" || !strings.Contains(stderr, "audit log: permission denied: nothing was deleted") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// Failed during the run: what was done is reported, and orca fails.
	x = &fakeExecutor{runErr: errors.New("audit log /x: disk full: the run was stopped"), ops: []executor.Operation{
		completed("old-name", 250),
		{ResourceType: gc.Image, Name: "img-name", Status: executor.Aborted, Reason: "the audit log could not be written: disk full"},
	}}
	code, stdout, stderr = runIn(withExecutor(x, &made), "DELETE 300B\n", "gc", "--execute", path)
	if code != exitError || !strings.Contains(stdout, "the audit log could not be written") ||
		!strings.Contains(stderr, "Audit log: ") || !strings.Contains(stderr, "disk full: the run was stopped") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}
