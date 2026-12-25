package executor_test

// The executor against the in-memory Docker (06 §39): the whole path the
// CLI takes, from a fresh look at Docker (the real collector and analysis)
// to the deletion set, the run, and what Docker looks like after it. The
// in-memory Docker refuses what Docker refuses, and dockertest.Contract
// checks it against a real daemon.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/config"
	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/drivers/jsonl"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
)

var old = time.Now().Add(-60 * 24 * time.Hour)

// The names Orca gives the untagged image and the build cache record.
const (
	dangling = "<none> dangling"
	cache1   = "regular cache1"
)

// host is a Docker holding:
//
//   - base:1 and app:1, built locally (REVIEW), sharing layer l1 (1000 B);
//     app:1 adds l2 (500 B) and is used by the stopped container "old",
//     which mounts the named volume "data";
//   - an untagged image (SAFE), layer l3 (300 B);
//   - prot:1, protected by label;
//   - web:1, used by the running container "web";
//   - the named volume "orphan" (4000 B) nothing mounts;
//   - the build cache record "cache1" (50 B).
func host() *dockertest.Docker {
	d := dockertest.New()
	img := func(id string, tags []string, labels map[string]string, layers ...dockertest.Layer) {
		d.AddImage(engine.Image{ID: id, RepoTags: tags, CreatedAt: old, Labels: labels}, layers...)
	}
	l1 := dockertest.Layer{DiffID: "sha256:l1", Size: 1000}
	img("sha256:base", []string{"base:1"}, nil, l1)
	img("sha256:app", []string{"app:1"}, nil, l1, dockertest.Layer{DiffID: "sha256:l2", Size: 500})
	img("sha256:dangling", nil, nil, dockertest.Layer{DiffID: "sha256:l3", Size: 300})
	img("sha256:prot", []string{"prot:1"}, map[string]string{"orca.gc.protected": "true"}, dockertest.Layer{DiffID: "sha256:l4", Size: 700})
	img("sha256:web", []string{"web:1"}, nil, dockertest.Layer{DiffID: "sha256:l5", Size: 200})
	d.AddContainer(engine.Container{ID: "c-old", Name: "old", ImageID: "sha256:app", State: "exited", CreatedAt: old,
		Mounts: []engine.Mount{{Type: engine.MountVolume, Name: "data", Destination: "/data"}}},
		engine.ContainerDetails{StartedAt: old, FinishedAt: old})
	d.AddContainer(engine.Container{ID: "c-web", Name: "web", ImageID: "sha256:web", State: "running", CreatedAt: old},
		engine.ContainerDetails{StartedAt: old})
	d.AddVolume(engine.Volume{Name: "orphan", Driver: "local", Scope: "local", CreatedAt: old}, 4000)
	d.AddCache(engine.CacheRecord{ID: "cache1", Type: "regular", Size: 50, CreatedAt: old, LastUsedAt: old})
	return d
}

// setup is the configuration of a test: the default, with retries 1ms
// apart.
type setup struct {
	cfg  config.Config
	goal gc.Goal
}

func newSetup(goal gc.Goal) *setup {
	cfg := config.Default()
	cfg.Failures.Retry.Backoff = time.Millisecond
	return &setup{cfg: cfg, goal: goal}
}

func (s *setup) volumes() *setup {
	on := true
	s.cfg.GC.Types[gc.Volume] = gc.TypeRule{Enabled: &on}
	return s
}

func (s *setup) collector(d *dockertest.Docker) *inventory.Collector {
	// A dockertest daemon is not local: no filesystem is measured.
	return inventory.NewCollector(d, nil, nil, inventory.Options{Disk: s.cfg.Disk, LargeLogBytes: s.cfg.LargeLogBytes, Volumes: s.cfg.Volumes})
}

// plan analyzes d and selects the deletion set, as orca gc --plan does.
func (s *setup) plan(t *testing.T, d *dockertest.Docker) gc.Plan {
	t.Helper()
	a, err := gc.NewService(s.collector(d), s.cfg.GC).Analyze(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.Select(s.goal)
	return a.Plan
}

// run executes p against d, as orca gc --execute does.
func (s *setup) run(t *testing.T, d *dockertest.Docker, p gc.Plan, mode string) ([]executor.Operation, executor.Report, error) {
	t.Helper()
	x := executor.New(d, executor.NewInspector(d), d, executor.NewPlanner(s.collector(d), s.cfg.GC), nil,
		jsonl.Dir(t.TempDir()), executor.Origin{Version: "test", Mode: mode}, s.cfg.Failures)
	ops, err := x.Run(context.Background(), p)
	return ops, x.Report(), err
}

// byName indexes operations by resource name.
func byName(ops []executor.Operation) map[string]executor.Operation {
	m := map[string]executor.Operation{}
	for _, op := range ops {
		m[op.Name] = op
	}
	return m
}

func selected(p gc.Plan) []string {
	byID := map[string]string{}
	for _, c := range p.Candidates {
		byID[c.ID] = c.Name
	}
	var names []string
	for _, id := range p.Selection.Candidates {
		names = append(names, byID[id])
	}
	return names
}

func images(t *testing.T, d *dockertest.Docker) []string {
	t.Helper()
	imgs, err := d.Images(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, i := range imgs {
		ids = append(ids, i.ID)
	}
	return ids
}

func containers(t *testing.T, d *dockertest.Docker) []string {
	t.Helper()
	cs, err := d.Containers(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range cs {
		ids = append(ids, c.ID)
	}
	return ids
}

func volumeNames(t *testing.T, d *dockertest.Docker) []string {
	t.Helper()
	vs, err := d.Volumes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, v := range vs {
		names = append(names, v.Name)
	}
	return names
}

func status(t *testing.T, ops map[string]executor.Operation, name string, want executor.Status, reason string) {
	t.Helper()
	op, ok := ops[name]
	if !ok {
		t.Errorf("no operation for %s", name)
		return
	}
	why := op.Reason + op.Error
	if op.Status != want || !strings.Contains(why, reason) {
		t.Errorf("%s: %s %q, want %s with %q", name, op.Status, why, want, reason)
	}
}

func TestMockImageDeletion(t *testing.T) {
	d := host()
	s := newSetup(gc.Goal{All: true})
	p := s.plan(t, d)
	if got := selected(p); !slices.Equal(got, []string{cache1, "old", dangling}) {
		t.Fatalf("deletion set %v", got)
	}
	ops, r, err := s.run(t, d, p, "execute")
	if err != nil || r.Outcome != executor.Success || r.Completed != 3 {
		t.Fatalf("err %v, report %+v", err, r)
	}
	if got := images(t, d); slices.Contains(got, "sha256:dangling") || len(got) != 4 {
		t.Errorf("images left %v", got)
	}
	status(t, byName(ops), dangling, executor.Completed, "")
}

func TestMockContainerDeletion(t *testing.T) {
	// The container before its image (remove_first); its volume stays.
	d := host()
	s := newSetup(gc.Goal{All: true, IncludeReview: true})
	p := s.plan(t, d)
	got := selected(p)
	if i, j := slices.Index(got, "old"), slices.Index(got, "app:1"); i < 0 || j < i {
		t.Fatalf("deletion set %v: old must come before app:1", got)
	}
	ops, r, err := s.run(t, d, p, "execute")
	if err != nil || r.Outcome != executor.Success {
		t.Fatalf("err %v, report %+v, ops %+v", err, r, ops)
	}
	if got := containers(t, d); !slices.Equal(got, []string{"c-web"}) {
		t.Errorf("containers left %v", got)
	}
	if got := images(t, d); slices.Contains(got, "sha256:app") {
		t.Errorf("images left %v", got)
	}
	if !slices.Contains(volumeNames(t, d), "data") {
		t.Error("the container's volume went with it (volumes are disabled)")
	}
}

func TestMockVolumeDeletion(t *testing.T) {
	// Volumes enabled (REVIEW, named): "orphan" goes; "data" only after
	// the container mounting it.
	d := host()
	s := newSetup(gc.Goal{All: true, IncludeReview: true}).volumes()
	p := s.plan(t, d)
	got := selected(p)
	if i, j := slices.Index(got, "old"), slices.Index(got, "data"); i < 0 || j < i || !slices.Contains(got, "orphan") {
		t.Fatalf("deletion set %v", got)
	}
	_, r, err := s.run(t, d, p, "execute")
	if err != nil || r.Outcome != executor.Success {
		t.Fatalf("err %v, report %+v", err, r)
	}
	if got := volumeNames(t, d); len(got) != 0 {
		t.Errorf("volumes left %v", got)
	}

	// Disabled (the default): no volume is ever in the set.
	d = host()
	for _, name := range selected(newSetup(gc.Goal{All: true, IncludeReview: true}).plan(t, d)) {
		if name == "orphan" || name == "data" {
			t.Errorf("volume %s selected with gc.volumes.enabled false", name)
		}
	}
}

func TestMockSharedLayers(t *testing.T) {
	// base:1 and app:1 share l1. Deleting base:1 alone frees nothing of
	// l1, which app:1 still holds: the plan says so, and Docker keeps it.
	d := host()
	s := newSetup(gc.Goal{All: true, IncludeReview: true})
	p := s.plan(t, d)
	var base gc.Candidate
	for _, c := range p.Candidates {
		if c.Name == "base:1" {
			base = c
		}
	}
	if base.ReclaimableSize != 0 {
		t.Errorf("base:1 reclaimable %d, want 0: its only layer is shared", base.ReclaimableSize)
	}
	before, _ := d.ImagesSize(context.Background())
	sub := p.Subset([]string{base.ID})
	if _, r, err := s.run(t, d, sub, "execute"); err != nil || r.Completed != 1 {
		t.Fatalf("err %v, report %+v", err, r)
	}
	after, _ := d.ImagesSize(context.Background())
	if before != after {
		t.Errorf("images size %d -> %d: removing base:1 freed shared bytes", before, after)
	}
	l, err := d.ImageLayers(context.Background(), "sha256:app")
	if err != nil || !slices.Contains(l.DiffIDs, "sha256:l1") {
		t.Errorf("app:1 lost its shared layer: %+v %v", l, err)
	}

	// Both images (and the container first): the shared layer is freed once.
	d = host()
	p = s.plan(t, d)
	before, _ = d.ImagesSize(context.Background())
	if _, r, err := s.run(t, d, p, "execute"); err != nil || r.Outcome != executor.Success {
		t.Fatalf("err %v, report %+v", err, r)
	}
	after, _ = d.ImagesSize(context.Background())
	if before-after != 1000+500+300 {
		t.Errorf("images size %d -> %d, want l1, l2 and l3 freed once each", before, after)
	}
}

func TestMockProtectedImages(t *testing.T) {
	d := host()
	s := newSetup(gc.Goal{All: true, IncludeReview: true}).volumes()
	p := s.plan(t, d)
	if slices.Contains(selected(p), "prot:1") || !slices.ContainsFunc(p.Candidates, func(c gc.Candidate) bool { return c.Name == "prot:1" && c.Class == gc.Protected }) {
		t.Fatalf("the protected image: selected %v", selected(p))
	}
	// A hand-edited plan adding it: the SAFE check stops it.
	c := gc.Candidate{ID: "image:sha256:prot", Type: gc.Image, Name: "prot:1", ResourceID: "sha256:prot", Class: gc.Safe,
		ReclaimableSize: 700, Deletion: &gc.Deletion{Enabled: true}}
	p.Candidates = append(p.Candidates, c)
	p.Selection.Candidates = append(p.Selection.Candidates, c.ID)
	ops, _, err := s.run(t, d, p, "execute")
	if err != nil {
		t.Fatal(err)
	}
	status(t, byName(ops), "prot:1", executor.Skipped, "not SAFE (not a GC root)")
	if !slices.Contains(images(t, d), "sha256:prot") {
		t.Error("the protected image was removed")
	}
}

func TestMockRunningContainers(t *testing.T) {
	d := host()
	s := newSetup(gc.Goal{All: true, IncludeReview: true})
	p := s.plan(t, d)
	for _, name := range selected(p) {
		if name == "web" || name == "web:1" {
			t.Fatalf("%s selected: the running container keeps itself and its image", name)
		}
	}

	// Started after the plan: skipped, and its image waits for it.
	d.SetState("c-old", "running")
	ops, r, err := s.run(t, d, p, "execute")
	if err != nil {
		t.Fatal(err)
	}
	m := byName(ops)
	status(t, m, "old", executor.Skipped, "not SAFE (not a GC root): now running")
	status(t, m, "app:1", executor.Skipped, "must be removed after container old, which is SKIPPED")
	if !slices.Contains(containers(t, d), "c-old") || !slices.Contains(images(t, d), "sha256:app") || r.Outcome != executor.Success {
		t.Errorf("containers %v, images %v, outcome %s", containers(t, d), images(t, d), r.Outcome)
	}

	// Started right before the removal call, after the checks: Docker
	// refuses, nothing is forced.
	d = host()
	p = s.plan(t, d)
	d.BeforeRemove(func(id string) {
		if id == "c-old" {
			d.SetState("c-old", "running")
		}
	})
	ops, _, err = s.run(t, d, p, "execute")
	if err != nil {
		t.Fatal(err)
	}
	status(t, byName(ops), "old", executor.Failed, "container is running")
	if !slices.Contains(containers(t, d), "c-old") {
		t.Error("the container started during the call was removed")
	}
}

func TestMockRaceConditions(t *testing.T) {
	s := newSetup(gc.Goal{All: true})

	// After the plan, a new container uses the untagged image: skipped.
	d := host()
	p := s.plan(t, d)
	d.AddContainer(engine.Container{ID: "c-late", Name: "late", ImageID: "sha256:dangling", State: "created", CreatedAt: time.Now()}, engine.ContainerDetails{})
	ops, _, err := s.run(t, d, p, "execute")
	if err != nil {
		t.Fatal(err)
	}
	status(t, byName(ops), dangling, executor.Skipped, "not SAFE (not reachable from a GC root): kept by container late")
	if !slices.Contains(images(t, d), "sha256:dangling") {
		t.Error("the image now in use was removed")
	}

	// During the removal call: Docker refuses it.
	d = host()
	p = s.plan(t, d)
	d.BeforeRemove(func(id string) {
		if id == "sha256:dangling" {
			d.AddContainer(engine.Container{ID: "c-late", Name: "late", ImageID: id, State: "created"}, engine.ContainerDetails{})
		}
	})
	ops, _, err = s.run(t, d, p, "execute")
	if err != nil {
		t.Fatal(err)
	}
	status(t, byName(ops), dangling, executor.Failed, "being used by container c-late")

	// Removed by someone else after the plan: nothing to do.
	d = host()
	p = s.plan(t, d)
	if _, err := d.RemoveBuildCache(context.Background(), "cache1"); err != nil {
		t.Fatal(err)
	}
	ops, r, err := s.run(t, d, p, "execute")
	if err != nil {
		t.Fatal(err)
	}
	if op := byName(ops)[cache1]; !op.Race || op.Status == executor.Failed {
		t.Errorf("cache1 removed by someone else: %+v", op)
	}
	if r.Failed != 0 {
		t.Errorf("report %+v", r)
	}
}

func TestMockFailedDeletion(t *testing.T) {
	// The container fails: its image waits (skipped), the rest goes on.
	d := host()
	s := newSetup(gc.Goal{All: true, IncludeReview: true})
	p := s.plan(t, d)
	d.Fail("c-old", errors.New("permission denied"))
	ops, r, err := s.run(t, d, p, "execute")
	if err != nil {
		t.Fatal(err)
	}
	m := byName(ops)
	status(t, m, "old", executor.Failed, "permission denied")
	status(t, m, "app:1", executor.Skipped, "must be removed after container old, which is FAILED")
	status(t, m, dangling, executor.Completed, "")
	if r.Outcome != executor.PartialSuccess || r.Failed != 1 {
		t.Errorf("report %+v", r)
	}

	// A transient failure is retried, checked again first.
	d = host()
	p = newSetup(gc.Goal{All: true}).plan(t, d)
	d.Fail("sha256:dangling", fmt.Errorf("%w: device or resource busy", engine.ErrTransient))
	ops, r, err = s.run(t, d, p, "execute")
	if err != nil || r.Outcome != executor.Success {
		t.Fatalf("err %v, report %+v", err, r)
	}
	if op := byName(ops)[dangling]; op.Status != executor.Completed || op.Attempts != 2 || len(op.FailedAttempts) != 1 {
		t.Errorf("retried operation %+v", op)
	}
}

func TestMockDaemonUnavailable(t *testing.T) {
	down := fmt.Errorf("%w: Cannot connect to the Docker daemon", engine.ErrUnavailable)
	s := newSetup(gc.Goal{All: true})

	// Before the run: refused, nothing touched.
	d := host()
	p := s.plan(t, d)
	d.Unavailable(down)
	if ops, _, err := s.run(t, d, p, "execute"); !errors.Is(err, engine.ErrUnavailable) || ops != nil {
		t.Errorf("ops %v, err %v", ops, err)
	}
	d.Unavailable(nil)
	if len(images(t, d)) != 5 || len(containers(t, d)) != 2 {
		t.Error("something was removed while the daemon was down")
	}

	// Gone during the run: the operation and the ones after it fail;
	// the first one stays done.
	d = host()
	p = s.plan(t, d)
	d.BeforeRemove(func(id string) {
		if id == "c-old" {
			d.Unavailable(down)
		}
	})
	ops, r, err := s.run(t, d, p, "execute")
	if err != nil {
		t.Fatal(err)
	}
	m := byName(ops)
	status(t, m, cache1, executor.Completed, "")
	status(t, m, "old", executor.Failed, "Cannot connect")
	if m[dangling].Status != executor.Failed || r.Outcome != executor.PartialSuccess {
		t.Errorf("after the daemon went: %+v, outcome %s", m[dangling], r.Outcome)
	}
}

func TestMockPartialFailure(t *testing.T) {
	// gc.on_error abort: the first failure stops the run, the rest is
	// ABORTED; what completed stays done.
	d := host()
	s := newSetup(gc.Goal{All: true})
	s.cfg.Failures.OnError = executor.Abort
	p := s.plan(t, d)
	d.Fail("c-old", errors.New("permission denied"))
	ops, r, err := s.run(t, d, p, "execute")
	if err != nil {
		t.Fatal(err)
	}
	m := byName(ops)
	status(t, m, cache1, executor.Completed, "")
	status(t, m, "old", executor.Failed, "permission denied")
	status(t, m, dangling, executor.Aborted, "")
	if r.Outcome != executor.PartialSuccess || r.Completed != 1 || r.Failed != 1 || r.Aborted != 1 {
		t.Errorf("report %+v", r)
	}
	if !slices.Contains(images(t, d), "sha256:dangling") {
		t.Error("an aborted operation removed its resource")
	}

	// A daemon run always stops at the first failure, whatever the policy.
	d = host()
	s.cfg.Failures.OnError = executor.Continue
	p = s.plan(t, d)
	d.Fail("c-old", errors.New("permission denied"))
	ops, _, err = s.run(t, d, p, executor.ModeDaemon)
	if err != nil {
		t.Fatal(err)
	}
	status(t, byName(ops), dangling, executor.Aborted, "")
}
