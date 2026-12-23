//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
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

	x, err = svc.NewExecutor(ctx, origin)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := x.Run(ctx, a.Plan)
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
	}
	if count["run"] != 1 || count["start"] != ops || count["operation"] != ops || count["end"] != 1 || len(lines) != 2+2*ops {
		t.Errorf("records %v, want 1 run, %d start, %d operation, 1 end", count, ops, ops)
	}
	t.Logf("audit log %s: %d records", path, len(lines))
}
