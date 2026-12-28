//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/bootstrap"
	"github.com/HamzaGbada/orca/internal/controller/cli"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/remover"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/scheduler"
)

// throwaway are resources the test creates for itself, all named after a
// random token, so that nothing else on the daemon is ever touched: an
// image built FROM scratch and tagged in two repositories, a stopped
// container of it, a volume, and the build cache records of that build.
type throwaway struct {
	token, image, container, volume string
	anon                            string // the container's anonymous volume
	tags                            []string
	cache                           []string
}

func dockerCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func newThrowaway(t *testing.T, e engine.Engine) throwaway {
	t.Helper()
	ctx := context.Background()
	w := throwaway{token: fmt.Sprintf("orca-it-%d", time.Now().UnixNano())}
	w.tags = []string{w.token + "-a:1", w.token + "-b:1"}
	w.container, w.volume = w.token+"-c", w.token+"-v"

	dir := t.TempDir()
	data := make([]byte, 1<<20)
	_, _ = rand.Read(data)
	if err := os.WriteFile(filepath.Join(dir, w.token), data, 0o600); err != nil {
		t.Fatal(err)
	}
	dockerfile := "FROM scratch\nCOPY " + w.token + " /" + w.token + "\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatal(err)
	}

	before := map[string]bool{}
	recs, err := e.BuildCache(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		before[r.ID] = true
	}
	t.Cleanup(func() { // whatever the test did not remove; only ours
		_, _ = dockerCLI(t, "rm", "-f", w.container)
		_, _ = dockerCLI(t, append([]string{"rmi", "-f"}, w.tags...)...)
		_, _ = dockerCLI(t, "volume", "rm", "-f", w.volume)
		if w.anon != "" {
			_, _ = dockerCLI(t, "volume", "rm", "-f", w.anon)
		}
		for _, id := range w.cache {
			_, _ = dockerCLI(t, "builder", "prune", "-af", "--filter", "id="+id)
		}
	})

	if out, err := dockerCLI(t, "build", "-q", "-t", w.tags[0], "-t", w.tags[1], dir); err != nil {
		t.Skipf("docker build unavailable: %v: %s", err, out)
	}
	var out string
	if out, err = dockerCLI(t, "image", "inspect", "-f", "{{.Id}}", w.tags[0]); err != nil {
		t.Fatal(out)
	}
	w.image = out
	if out, err = dockerCLI(t, "create", "--name", w.container, "-v", "/data", w.tags[0], "/none"); err != nil {
		t.Fatal(out)
	}
	if w.anon, err = dockerCLI(t, "inspect", "-f", "{{range .Mounts}}{{.Name}}{{end}}", w.container); err != nil || w.anon == "" {
		t.Fatalf("anonymous volume: %q %v", w.anon, err)
	}
	if out, err = dockerCLI(t, "volume", "create", w.volume); err != nil {
		t.Fatal(out)
	}
	if recs, err = e.BuildCache(ctx); err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if !before[r.ID] && strings.Contains(r.Description, w.token) {
			w.cache = append(w.cache, r.ID)
		}
	}
	return w
}

func imageGone(t *testing.T, e engine.Engine, id string) bool {
	t.Helper()
	_, err := e.ImageLayers(context.Background(), id)
	return errors.Is(err, engine.ErrNotFound)
}

func TestRemoverOnRealDocker(t *testing.T) {
	e := connect(t)
	r, ok := e.(remover.Remover)
	if !ok {
		t.Fatalf("%T does not implement remover.Remover", e)
	}
	ctx := context.Background()
	w := newThrowaway(t, e)

	// The image is used by a stopped container: Docker refuses, nothing is
	// forced, and both its tags (two repositories) are still there.
	if err := r.RemoveImage(ctx, w.image); err == nil || errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("image in use: %v, want a refusal", err)
	}
	for _, tag := range w.tags {
		if out, err := dockerCLI(t, "image", "inspect", "-f", "{{.Id}}", tag); err != nil || out != w.image {
			t.Errorf("after the refusal, %s: %s %v; nothing may be untagged", tag, out, err)
		}
	}

	// The stopped container.
	cid, err := dockerCLI(t, "inspect", "-f", "{{.Id}}", w.container)
	if err != nil {
		t.Fatal(cid)
	}
	if err := r.RemoveContainer(ctx, cid); err != nil {
		t.Fatalf("remove container: %v", err)
	}
	if _, err := e.ContainerDetails(ctx, cid); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("container still there: %v", err)
	}
	if err := r.RemoveContainer(ctx, cid); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("removing it again: %v, want ErrNotFound", err)
	}
	if out, err := dockerCLI(t, "volume", "inspect", w.anon); err != nil {
		t.Errorf("the container's anonymous volume went with it: %s", out)
	}

	// Now the image, with its tags in both repositories, by ID only.
	if err := r.RemoveImage(ctx, w.image); err != nil {
		t.Fatalf("remove image: %v", err)
	}
	if !imageGone(t, e, w.image) {
		t.Error("image still there")
	}
	for _, tag := range w.tags {
		if out, err := dockerCLI(t, "image", "inspect", tag); err == nil {
			t.Errorf("tag %s still there: %s", tag, out)
		}
	}
	if err := r.RemoveImage(ctx, w.image); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("removing it again: %v, want ErrNotFound", err)
	}

	// The volume.
	if err := r.RemoveVolume(ctx, w.volume); err != nil {
		t.Fatalf("remove volume: %v", err)
	}
	vols, err := e.Volumes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(vols, func(v engine.Volume) bool { return v.Name == w.volume }) {
		t.Error("volume still there")
	}
	if err := r.RemoveVolume(ctx, w.volume); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("removing it again: %v, want ErrNotFound", err)
	}

	// The build cache records of the build, one by one.
	if len(w.cache) == 0 {
		t.Fatal("the build left no build cache record naming the test's file")
	}
	for _, id := range w.cache {
		freed, err := r.RemoveBuildCache(ctx, id)
		if err != nil {
			t.Fatalf("remove build cache %s: %v", id, err)
		}
		recs, err := e.BuildCache(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(recs, func(r engine.CacheRecord) bool { return r.ID == id }) {
			t.Errorf("build cache %s still there", id)
		}
		if _, err := r.RemoveBuildCache(ctx, id); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("removing %s again: %v, want ErrNotFound", id, err)
		}
		t.Logf("build cache %s: the builder reports %d bytes freed", id, freed)
	}
}

// The whole executor against the real daemon, on throwaway resources only:
// a fresh look (the whole host is analyzed), the event watch, Recheck,
// removal through the Docker driver, verification and measurement. The
// plan's deletion set is cut down to the test's own resources, and the
// test refuses to run if anything else is in it.
func TestExecutorEndToEndOnRealDocker(t *testing.T) {
	e := connect(t)
	ctx := context.Background()
	w := newThrowaway(t, e)
	cid, err := dockerCLI(t, "inspect", "-f", "{{.Id}}", w.container)
	if err != nil {
		t.Fatal(cid)
	}
	ours := map[string]bool{"image:" + w.image: true, "container:" + cid: true, "volume:" + w.volume: true}
	for _, id := range w.cache {
		ours["buildcache:"+id] = true
	}

	// Wired as orca gc wires it (bootstrap), with a configuration of its
	// own: the test's resources are seconds old, so no recent-review window
	// and no retention; volumes allowed.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // never the user's configuration
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state) // the audit log goes here, not into the user's history
	svc, err := bootstrap.Connect(ctx, cli.Options{Timeout: 10 * time.Second, Overrides: []string{
		"gc.review.recent=0", "gc.stopped_container_retention=0", "gc.build_cache_retention=0", "gc.volumes.enabled=true",
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	a, err := svc.GC.Analyze(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.Select(gc.Goal{All: true, IncludeReview: true})
	var set []string
	for _, id := range a.Plan.Selection.Candidates {
		if ours[id] {
			set = append(set, id)
		}
	}
	a.Plan.Selection.Candidates = set
	for _, id := range a.Plan.Selection.Candidates { // the guard
		if !ours[id] {
			t.Fatalf("refusing to run: %s is not the test's", id)
		}
	}
	for _, want := range []string{"image:" + w.image, "container:" + cid, "volume:" + w.volume} {
		if !slices.Contains(set, want) {
			t.Fatalf("%s is not in the deletion set %v; explain: %s", want, set, explain(a, want))
		}
	}
	if a.Plan.Daemon.ID == "" {
		t.Fatal("the plan records no daemon ID")
	}

	// A plan from another daemon is refused before anything is touched.
	other := a.Plan
	other.Daemon.ID = "not-this-daemon"
	origin := executor.Origin{Version: "integration", Mode: "execute", PlanFile: "/plans/test.json"}
	x, err := svc.NewExecutor(ctx, origin)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Check(ctx, other); err == nil || !strings.Contains(err.Error(), "another Docker daemon") {
		t.Fatalf("Check of another daemon's plan: %v", err)
	}
	if x.Log() != "" {
		t.Errorf("a refused plan started an audit log: %s", x.Log())
	}
	if imageGone(t, e, w.image) {
		t.Fatal("the refused plan removed the image")
	}

	// Executed as orca gc --execute does: from the YAML plan file --plan
	// writes.
	var file bytes.Buffer
	if err := a.Plan.WriteYAML(&file); err != nil {
		t.Fatal(err)
	}
	planned, err := gc.ReadPlan(&file)
	if err != nil {
		t.Fatal(err)
	}
	x, err = svc.NewExecutor(ctx, origin)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := x.Run(ctx, planned)
	if err != nil {
		t.Fatal(err)
	}
	checkAuditLog(t, x.Log(), filepath.Join(state, "orca", "history"), len(ops))
	r := x.Report()
	var freed int64
	for _, op := range ops {
		if op.Freed != nil {
			freed += *op.Freed
		}
	}
	if r.Completed != len(ops) || r.Recovered != freed || r.Before == nil || r.After == nil ||
		r.Deleted[gc.Image] != 1 || r.Deleted[gc.Container] != 1 || r.Deleted[gc.Volume] != 1 {
		t.Errorf("report %+v, before %v after %v", r, r.Before, r.After)
	}
	t.Logf("report: before %+v after %+v, recovered %d, protected %d", *r.Before, *r.After, r.Recovered, r.Protected)
	for _, op := range ops {
		freed := "not measured"
		if op.Freed != nil {
			freed = fmt.Sprintf("%d bytes (%s)", *op.Freed, op.FreedFrom)
		}
		t.Logf("%s %s %s: %s %s%s; expected %d, freed %s", op.ID, op.ResourceType, op.Name, op.Status, op.Reason, op.Error, op.ExpectedSize, freed)
		if op.Status != executor.Completed {
			t.Errorf("%s %s: %s %s%s", op.ResourceType, op.Name, op.Status, op.Reason, op.Error)
		}
		if op.Snapshot == nil || op.CompletedAt == nil {
			t.Errorf("%s: snapshot %v, completed %v", op.Name, op.Snapshot, op.CompletedAt)
		}
	}
	if !imageGone(t, e, w.image) {
		t.Error("image still there")
	}
}

func ptrTrue() *bool { b := true; return &b }

func explain(a *gc.Analysis, id string) string {
	x, err := a.Explain(id)
	if err != nil {
		return err.Error()
	}
	if x.Candidate != nil {
		return fmt.Sprintf("%s %s %v", x.Status, x.Candidate.Class, x.Candidate.Reasons)
	}
	return string(x.Status)
}

// checkAuditLog reads the run's audit log: in dir, private, a run record,
// a start and an operation record for each (completed) operation, an end
// record.
func checkAuditLog(t *testing.T, path, dir string, ops int) {
	t.Helper()
	if filepath.Dir(path) != dir {
		t.Fatalf("audit log %s, want it in %s", path, dir)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("audit log: %v, mode %v", err, st.Mode())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, line := range lines {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("not a JSON line: %q", line)
		}
		count[r["record"].(string)]++
		if r["record"] == "operation" && (r["status"] != "COMPLETED" || r["recovered"] == nil) {
			t.Errorf("operation record: %v", r)
		}
		if _, ok := r["max_run_time"]; r["record"] == "run" && ok { // the daemon's limit only
			t.Errorf("run record: %v", r)
		}
	}
	if count["run"] != 1 || count["start"] != ops || count["operation"] != ops || count["end"] != 1 || len(lines) != 2+2*ops {
		t.Errorf("records %v, want 1 run, %d start, %d operation, 1 end", count, ops, ops)
	}
	t.Logf("audit log %s: %d records", path, len(lines))
}

// TestRecoverOnRealDocker plants the log of a run killed during the
// removal of the test's container, then recovers it through bootstrap, as
// orca recover does. Nothing is deleted at any point.
func TestRecoverOnRealDocker(t *testing.T) {
	e := connect(t)
	ctx := context.Background()
	w := newThrowaway(t, e)
	cid, err := dockerCLI(t, "inspect", "-f", "{{.Id}}", w.container)
	if err != nil {
		t.Fatal(cid)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	history := filepath.Join(state, "orca", "history")
	if err := os.MkdirAll(history, 0o700); err != nil {
		t.Fatal(err)
	}
	gone := w.token + "-never-existed"
	log := filepath.Join(history, "gc-run-2026-12-22-100000.000.jsonl")
	lines := []string{
		`{"record":"run","run_id":"gc-run-2026-12-22-100000.000","timestamp":"2026-12-22T10:00:00Z","operations":3,"order":[` +
			`{"id":"op-001","type":"volume","resource":"` + gone + `","name":"` + gone + `"},` +
			`{"id":"op-002","type":"container","resource":"` + cid + `","name":"` + w.container + `"},` +
			`{"id":"op-003","type":"image","resource":"` + w.image + `","name":"` + w.tags[0] + `"}]}`,
		`{"record":"start","id":"op-001","operation":"remove_volume","resource":"` + gone + `","name":"` + gone + `","attempt":1}`,
		`{"record":"start","id":"op-002","operation":"remove_container","resource":"` + cid + `","name":"` + w.container + `","attempt":1}`,
	}
	if err := os.WriteFile(log, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	svc, err := bootstrap.Connect(ctx, cli.Options{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	a, err := svc.GC.Analyze(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a.Select(gc.Goal{All: true})
	a.Plan.Selection.Candidates = nil // never run: Check only
	x, err := svc.NewExecutor(ctx, executor.Origin{Version: "integration", Mode: "execute"})
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Check(ctx, a.Plan); err == nil || !strings.Contains(err.Error(), "an earlier run did not finish ("+log+")") {
		t.Fatalf("check with an unfinished run: %v", err)
	}

	rs, err := svc.Recover(ctx, "integration")
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 1 || rs[0].State != executor.Recovered || rs[0].Log != log || len(rs[0].Operations) != 3 {
		t.Fatalf("recover %+v", rs)
	}
	for i, want := range []executor.Status{executor.Completed, executor.Aborted, executor.Aborted} {
		if op := rs[0].Operations[i]; op.Status != want {
			t.Errorf("%s %s: %s (%s), want %s", op.Type, op.Name, op.Status, op.Why, want)
		}
	}
	if out, err := dockerCLI(t, "inspect", "-f", "{{.Id}}", w.container); err != nil || out != cid {
		t.Fatalf("the container is gone: %s %v", out, err)
	}
	if imageGone(t, e, w.image) {
		t.Fatal("the image is gone")
	}
	b, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(b), `"record":"recovered"`) || !strings.HasPrefix(string(b), strings.Join(lines, "\n")) {
		t.Errorf("log after recover:\n%s", b)
	}
	if err := x.Check(ctx, a.Plan); err != nil {
		t.Errorf("check after recover: %v", err)
	}
	if rs, err := svc.Recover(ctx, "integration"); err != nil || len(rs) != 0 {
		t.Errorf("second recover: %+v %v", rs, err)
	}
}

// TestDaemonCycleOnRealDocker runs one scheduled cycle, as orca daemon
// does, with its plans cut down to the test's own resources: only the SAFE
// ones (Level 1) may go, the others must stay.
func TestDaemonCycleOnRealDocker(t *testing.T) {
	e := connect(t)
	ctx := context.Background()
	w := newThrowaway(t, e)
	cid, err := dockerCLI(t, "inspect", "-f", "{{.Id}}", w.container)
	if err != nil {
		t.Fatal(cid)
	}
	ours := map[string]bool{"image:" + w.image: true, "container:" + cid: true, "volume:" + w.volume: true}
	for _, id := range w.cache {
		ours["buildcache:"+id] = true
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	svc, err := bootstrap.Connect(ctx, cli.Options{Timeout: 10 * time.Second, Overrides: []string{
		"gc.review.recent=0", "gc.stopped_container_retention=0", "gc.build_cache_retention=0",
		"scheduler.enabled=true", "scheduler.mode=daily",
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	cycle, classes, selected, log := ourCycle(svc, ours)
	if err := cycle.Run(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("classes %v, selected %v\n%s", classes, *selected, log.String())
	if !slices.Contains(*selected, "container:"+cid) {
		t.Fatalf("the stopped container (%s) was not selected", classes["container:"+cid])
	}
	for _, id := range *selected {
		if classes[id] != gc.Safe {
			t.Errorf("selected %s, which is %s", id, classes[id])
		}
	}
	if !strings.Contains(log.String(), `msg="gc run finished" trigger=daily outcome=SUCCESS`) {
		t.Errorf("log:\n%s", log.String())
	}
	if _, err := dockerCLI(t, "inspect", w.container); err == nil {
		t.Error("the SAFE container is still there")
	}
	// What is not SAFE stays.
	if classes["volume:"+w.volume] != gc.Safe {
		if out, err := dockerCLI(t, "volume", "inspect", w.volume); err != nil {
			t.Errorf("the %s volume is gone: %s", classes["volume:"+w.volume], out)
		}
	}
	if classes["image:"+w.image] != gc.Safe && imageGone(t, e, w.image) {
		t.Errorf("the %s image is gone", classes["image:"+w.image])
	}
	// The audit log says who deleted.
	logs, _ := filepath.Glob(filepath.Join(state, "orca", "history", "gc-run-*.jsonl"))
	if len(logs) != 1 {
		t.Fatalf("audit logs %v", logs)
	}
	b, _ := os.ReadFile(logs[0])
	if !strings.Contains(string(b), `"mode":"daemon","trigger":"daily"`) || !strings.Contains(string(b), `"on_error":"abort"`) ||
		!strings.Contains(string(b), `"max_run_time":"30m"`) {
		t.Errorf("run record: %s", strings.SplitN(string(b), "\n", 2)[0])
	}
}

// ourCycle is orca daemon's cycle on svc, with its plans cut down to the
// test's own resources (ours), before selecting (so that the host's own
// candidates never count toward scheduler.max_objects) and after; it
// records their classes, what was selected, and the log.
func ourCycle(svc *cli.Services, ours map[string]bool) (scheduler.Cycle, map[string]gc.Class, *[]string, *bytes.Buffer) {
	classes := map[string]gc.Class{}
	selected := new([]string)
	log := new(bytes.Buffer)
	return scheduler.Cycle{
		Config: svc.Scheduler, Disk: svc.Disk, Version: "integration", Log: slog.New(slog.NewTextHandler(log, nil)),
		Plan: func(ctx context.Context, g gc.Goal) (gc.Plan, error) {
			a, err := svc.GC.Analyze(ctx)
			if err != nil {
				return gc.Plan{}, err
			}
			a.Plan.Candidates = slices.DeleteFunc(a.Plan.Candidates, func(c gc.Candidate) bool { return !ours[c.ID] })
			a.Select(g)
			for _, c := range a.Plan.Candidates {
				classes[c.ID] = c.Class
			}
			var set []string
			for _, id := range a.Plan.Selection.Candidates {
				if ours[id] { // the guard: never anything but the test's
					set = append(set, id)
				}
			}
			*selected = set
			return a.Plan.Subset(set), nil
		},
		NewExecutor: func(ctx context.Context, o executor.Origin) (scheduler.Executor, error) {
			return svc.NewExecutor(ctx, o)
		},
	}, classes, selected, log
}

// TestDaemonMaxObjectsOnRealDocker: with two stopped containers and
// scheduler.max_objects 1, a cycle deletes one; the next deletes the other.
func TestDaemonMaxObjectsOnRealDocker(t *testing.T) {
	e := connect(t)
	ctx := context.Background()
	w := newThrowaway(t, e)
	second := w.container + "-2"
	t.Cleanup(func() { _, _ = dockerCLI(t, "rm", "-f", second) })
	ids := map[string]string{}
	for _, name := range []string{w.container, second} {
		if name == second {
			if out, err := dockerCLI(t, "create", "--name", second, w.image, "/none"); err != nil {
				t.Fatal(out)
			}
		}
		id, err := dockerCLI(t, "inspect", "-f", "{{.Id}}", name)
		if err != nil {
			t.Fatal(id)
		}
		ids[name] = "container:" + strings.TrimSpace(id)
	}
	ours := map[string]bool{ids[w.container]: true, ids[second]: true}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	svc, err := bootstrap.Connect(ctx, cli.Options{Timeout: 10 * time.Second, Overrides: []string{
		"gc.review.recent=0", "gc.stopped_container_retention=0",
		"scheduler.enabled=true", "scheduler.mode=interval", "scheduler.max_objects=1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	gone := func() int {
		n := 0
		for _, name := range []string{w.container, second} {
			if _, err := dockerCLI(t, "inspect", name); err != nil {
				n++
			}
		}
		return n
	}
	for i, want := range []string{`left_for_next_cycle=1 max_objects=1`, `msg="gc run finished" trigger=interval outcome=SUCCESS completed=1`} {
		cycle, classes, selected, log := ourCycle(svc, ours)
		if err := cycle.Run(ctx); err != nil {
			t.Fatal(err)
		}
		t.Logf("cycle %d: classes %v, selected %v\n%s", i+1, classes, *selected, log.String())
		if len(*selected) != 1 || gone() != i+1 || !strings.Contains(log.String(), want) {
			t.Errorf("cycle %d: selected %v, %d gone", i+1, *selected, gone())
		}
	}
}

// TestDaemonLevelsOnRealDocker: level 0 deletes nothing; level 2 also
// takes the REVIEW image and volume the policy allows.
func TestDaemonLevelsOnRealDocker(t *testing.T) {
	e := connect(t)
	ctx := context.Background()
	w := newThrowaway(t, e)
	cid, err := dockerCLI(t, "inspect", "-f", "{{.Id}}", w.container)
	if err != nil {
		t.Fatal(cid)
	}
	ours := map[string]bool{"image:" + w.image: true, "container:" + cid: true, "volume:" + w.volume: true}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	connectAt := func(level string) *cli.Services {
		svc, err := bootstrap.Connect(ctx, cli.Options{Timeout: 10 * time.Second, Overrides: []string{
			"gc.review.recent=0", "gc.stopped_container_retention=0", "gc.volumes.enabled=true",
			"scheduler.enabled=true", "scheduler.mode=daily", "scheduler.level=" + level,
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { svc.Close() })
		return svc
	}

	cycle, _, selected, log := ourCycle(connectAt("0"), ours)
	if err := cycle.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "analysis only (safety level 0): nothing deleted") || len(*selected) == 0 {
		t.Errorf("level 0: selected %v\n%s", *selected, log.String())
	}
	if _, err := dockerCLI(t, "inspect", w.container); err != nil || imageGone(t, e, w.image) {
		t.Fatal("level 0 deleted something")
	}

	cycle, classes, selected, log := ourCycle(connectAt("2"), ours)
	if err := cycle.Run(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("classes %v, selected %v\n%s", classes, *selected, log.String())
	for _, id := range []string{"image:" + w.image, "volume:" + w.volume} {
		if classes[id] != gc.Review || !slices.Contains(*selected, id) {
			t.Errorf("level 2: %s (%s) not selected", id, classes[id])
		}
	}
	if !strings.Contains(log.String(), `msg="gc run finished" trigger=daily outcome=SUCCESS`) {
		t.Errorf("log:\n%s", log.String())
	}
	if !imageGone(t, e, w.image) {
		t.Error("level 2 left the REVIEW image")
	}
	if out, err := dockerCLI(t, "volume", "inspect", w.volume); err == nil {
		t.Errorf("level 2 left the REVIEW volume: %s", out)
	}
}

// TestSafeOnRealDocker checks the SAFE definition on the test's own
// resources: on a fresh look, then right before each removal, after a new
// container started referencing the image and the volume.
func TestSafeOnRealDocker(t *testing.T) {
	e := connect(t)
	ctx := context.Background()
	w := newThrowaway(t, e)
	cid, err := dockerCLI(t, "inspect", "-f", "{{.Id}}", w.container)
	if err != nil {
		t.Fatal(cid)
	}
	img, ctr, vol := "image:"+w.image, "container:"+cid, "volume:"+w.volume

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	svc, err := bootstrap.Connect(ctx, cli.Options{Timeout: 10 * time.Second, Overrides: []string{
		"gc.review.recent=0", "gc.stopped_container_retention=0", "gc.volumes.enabled=true",
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	a, err := svc.GC.Analyze(ctx)
	if err != nil {
		t.Fatal(err)
	}
	none := func(string) bool { return false }
	for _, id := range []string{ctr, vol} {
		if u := a.Safe(id, none); u != nil {
			t.Errorf("%s: %v", id, u)
		}
	}
	if u := a.Safe(img, none); u == nil || u.Clause != gc.NoActiveRefs || !strings.Contains(u.Why, w.container) {
		t.Errorf("image while its container exists: %v", u)
	}
	if u := a.Safe(img, func(id string) bool { return id == ctr }); u != nil {
		t.Errorf("image once its container is removed: %v", u)
	}

	a.Select(gc.Goal{All: true, IncludeReview: true})
	var set []string
	for _, id := range a.Plan.Selection.Candidates {
		if id == img || id == ctr || id == vol {
			set = append(set, id)
		}
	}
	if len(set) != 3 {
		t.Fatalf("deletion set %v; explain: %s", set, explain(a, img))
	}
	a.Plan.Selection.Candidates = set

	// After the plan, a new container uses the image and mounts the volume.
	late := w.token + "-late"
	t.Cleanup(func() { _, _ = dockerCLI(t, "rm", "-f", late) })
	if out, err := dockerCLI(t, "create", "--name", late, "-v", w.volume+":/v", w.tags[0], "/none"); err != nil {
		t.Fatal(out)
	}

	x, err := svc.NewExecutor(ctx, executor.Origin{Version: "integration", Mode: "execute"})
	if err != nil {
		t.Fatal(err)
	}
	ops, err := x.Run(ctx, a.Plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range ops {
		t.Logf("%s %s %s: %s %s%s", op.ID, op.ResourceType, op.Name, op.Status, op.Reason, op.Error)
		switch op.ResourceID {
		case ctr:
			if op.Status != executor.Completed {
				t.Errorf("the planned container: %s", op.Status)
			}
		case img, vol:
			if op.Status != executor.Skipped || !strings.HasPrefix(op.Reason, "not SAFE (no active references): container "+late) {
				t.Errorf("%s: %s %s", op.ResourceType, op.Status, op.Reason)
			}
		}
	}
	if imageGone(t, e, w.image) {
		t.Error("the image a new container uses was removed")
	}
	if out, err := dockerCLI(t, "volume", "inspect", w.volume); err != nil {
		t.Errorf("the volume a new container mounts was removed: %s", out)
	}
}
