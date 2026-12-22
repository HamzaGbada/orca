//go:build integration

// Package integration checks Orca against a real Docker daemon, comparing its
// results with the docker CLI. Run with:
//
//	go test -tags integration ./tests/integration/
package integration

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/config"
	"github.com/HamzaGbada/orca/internal/drivers/docker"
	"github.com/HamzaGbada/orca/internal/drivers/filesystem"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/discovery"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/graph"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/layers"
)

func connect(t *testing.T) engine.Engine {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := docker.Connect(ctx, docker.Target{}, 5*time.Second)
	if err != nil {
		t.Skipf("no Docker daemon: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// dockerIDs runs a docker CLI listing command and returns the sorted, unique IDs.
func dockerIDs(t *testing.T, args ...string) []string {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not installed")
	}
	out, err := exec.Command("docker", args...).Output()
	if err != nil {
		t.Fatalf("docker %v: %v", args, err)
	}
	return uniqueSorted(strings.Fields(string(out)))
}

func uniqueSorted(ids []string) []string {
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s: orca found %d, docker CLI %d", what, len(got), len(want))
	}
}

func TestInfo(t *testing.T) {
	info, err := connect(t).Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.ServerVersion == "" || info.APIVersion == "" || info.StorageDriver == "" || info.DataRoot == "" {
		t.Errorf("incomplete daemon info: %+v", info)
	}
}

func TestContainersMatchCLI(t *testing.T) {
	svc := discovery.NewService(connect(t))
	ctx := context.Background()

	for _, tt := range []struct {
		state discovery.ContainerState
		args  []string
	}{
		{discovery.AllContainers, []string{"ps", "-aq", "--no-trunc"}},
		{discovery.RunningContainers, []string{"ps", "-q", "--no-trunc"}},
	} {
		cs, err := svc.Containers(ctx, tt.state, false)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, c := range cs {
			ids = append(ids, c.ID)
		}
		equal(t, "containers "+strings.Join(tt.args, " "), uniqueSorted(ids), dockerIDs(t, tt.args...))
	}
}

func TestImagesMatchCLI(t *testing.T) {
	imgs, err := discovery.NewService(connect(t)).Images(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	var all, dangling []string
	for _, img := range imgs {
		all = append(all, img.ID)
		if img.Kind == discovery.Dangling {
			dangling = append(dangling, img.ID)
		}
	}
	equal(t, "all images", uniqueSorted(all), dockerIDs(t, "images", "-aq", "--no-trunc"))
	equal(t, "dangling images", uniqueSorted(dangling),
		dockerIDs(t, "images", "-q", "--no-trunc", "--filter", "dangling=true"))
}

func TestLayerIndex(t *testing.T) {
	snap, err := layers.NewService(connect(t)).Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Images) == 0 {
		t.Skip("no images on this host")
	}
	for _, img := range snap.Images {
		if _, ok := snap.Index.ImageLayers[img.ID]; !ok {
			t.Errorf("image %s missing from the layer index", img.ID)
		}
	}
	t.Logf("%d images, %d unique layers, %d shared, %d stored in more than one directory",
		len(snap.Images), len(snap.Index.Layers), len(snap.Index.Shared()), len(snap.Index.MultiDir()))
}

func collect(t *testing.T) inventory.Inventory {
	t.Helper()
	cfg := config.Default()
	c := inventory.NewCollector(connect(t), filesystem.Measurer{}, filesystem.LayerDB{}, inventory.Options{
		Disk: cfg.Disk, LargeLogBytes: cfg.LargeLogBytes, Volumes: cfg.Volumes,
	})
	inv, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func TestInventoryMatchesCLI(t *testing.T) {
	inv := collect(t)
	if !inv.Consistent {
		t.Logf("snapshot not consistent (Docker state changed during collection): %v", inv.Warnings)
	}

	var containers, images, vols []string
	for _, c := range inv.Containers {
		containers = append(containers, c.ID)
	}
	for _, i := range inv.Images {
		images = append(images, i.ID)
	}
	for _, v := range inv.Volumes {
		vols = append(vols, v.Name)
		if v.State == "" || len(v.Reasons) == 0 {
			t.Errorf("volume %s has no classification or reason", v.Name)
		}
	}
	equal(t, "inventory containers", uniqueSorted(containers), dockerIDs(t, "ps", "-aq", "--no-trunc"))
	equal(t, "inventory images", uniqueSorted(images), dockerIDs(t, "images", "-aq", "--no-trunc"))
	equal(t, "inventory volumes", uniqueSorted(vols), dockerIDs(t, "volume", "ls", "-q"))

	if _, err := graph.FromInventory(inv); err != nil {
		t.Errorf("graph: %v", err)
	}
}

// The disk pressure percentage must agree with df(1), which rounds up.
func TestDiskPressureMatchesDf(t *testing.T) {
	inv := collect(t)
	if inv.Disk == nil {
		t.Skipf("disk not measured: %v", inv.Warnings)
	}
	out, err := exec.Command("df", "--output=pcent", inv.Host.DataRoot).Output()
	if err != nil {
		t.Skipf("df unavailable: %v", err)
	}
	fields := strings.Fields(string(out))
	dfPct, err := strconv.Atoi(strings.TrimSuffix(fields[len(fields)-1], "%"))
	if err != nil {
		t.Fatalf("parse df output %q: %v", out, err)
	}
	if got := int(math.Ceil(inv.Disk.UsedPercent)); got < dfPct-1 || got > dfPct+1 {
		t.Errorf("orca %.2f%% (ceil %d), df %d%%", inv.Disk.UsedPercent, got, dfPct)
	}
}

// fakeSSH puts an `ssh` on PATH that records its arguments and then runs
// `docker system dial-stdio` locally, so the ssh:// transport is exercised
// end to end against the local daemon without a real remote host.
func fakeSSH(t *testing.T) (argsFile string) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not installed")
	}
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	// DOCKER_HOST is cleared so the local docker CLI does not dial back
	// through this fake ssh when a test sets DOCKER_HOST=ssh://.
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\nunset DOCKER_HOST\nexec docker system dial-stdio\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argsFile
}

func TestSSHTransport(t *testing.T) {
	argsFile := fakeSSH(t)
	const target = "ssh://tester@fake-host:2222"

	c, err := docker.Connect(context.Background(), docker.Target{URL: target}, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	info, err := c.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.ServerVersion == "" || info.Host != target || info.Local() {
		t.Errorf("info over ssh: version=%q host=%q local=%t", info.ServerVersion, info.Host, info.Local())
	}
	if _, err := c.Images(context.Background()); err != nil {
		t.Errorf("list images over ssh: %v", err)
	}

	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := string(raw)
	for _, want := range []string{"-l\ntester\n", "-p\n2222\n", "--\nfake-host\n", "docker system dial-stdio"} {
		if !strings.Contains(args, want) {
			t.Errorf("ssh args %q missing %q", args, want)
		}
	}
}

func TestSSHFromDockerHostEnv(t *testing.T) {
	fakeSSH(t)
	t.Setenv("DOCKER_HOST", "ssh://fake-host")

	c, err := docker.Connect(context.Background(), docker.Target{}, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if info, err := c.Info(context.Background()); err != nil || info.Host != "ssh://fake-host" {
		t.Errorf("DOCKER_HOST=ssh://: host=%q err=%v", info.Host, err)
	}
}

func TestInventoryOverSSHSkipsLocalDisk(t *testing.T) {
	fakeSSH(t)
	c, err := docker.Connect(context.Background(), docker.Target{URL: "ssh://fake-host"}, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	cfg := config.Default()
	inv, err := inventory.NewCollector(c, filesystem.Measurer{}, filesystem.LayerDB{}, inventory.Options{
		Disk: cfg.Disk, LargeLogBytes: cfg.LargeLogBytes, Volumes: cfg.Volumes,
	}).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if inv.Disk != nil || inv.Host.Address != "ssh://fake-host" {
		t.Errorf("remote inventory: disk=%v address=%q; the local disk must not be measured", inv.Disk, inv.Host.Address)
	}
}

// The GC plan of the live host must respect the planner's invariants.
func TestPlanInvariants(t *testing.T) {
	inv := collect(t)
	a, err := gc.Analyze(inv, config.Default().GC)
	if err != nil {
		t.Fatal(err)
	}
	p := a.Plan
	for _, w := range p.Warnings {
		if strings.Contains(w, "BUG") {
			t.Errorf("plan warning: %s", w)
		}
	}
	var images int64
	for _, c := range p.Candidates {
		if len(c.Reasons) == 0 {
			t.Errorf("%s has no reason", c.ID)
		}
		if c.Class == gc.Safe || c.Class == gc.Review {
			if c.Type == gc.Image {
				images += c.ReclaimableSize
			}
		} else if c.ReclaimableSize != 0 {
			t.Errorf("%s is %s but plans to reclaim %d", c.ID, c.Class, c.ReclaimableSize)
		}
		if _, err := a.Explain(c.ID); err != nil {
			t.Errorf("explain %s: %v", c.ID, err)
		}
	}
	images += p.Totals.SharedLayersSafeAndReview
	if images > inv.ImagesSize {
		t.Errorf("image reclaim %d exceeds Docker's image total %d", images, inv.ImagesSize)
	}
	if p.Totals.Safe > p.Totals.SafeAndReview {
		t.Errorf("SAFE total %d exceeds SAFE+REVIEW %d", p.Totals.Safe, p.Totals.SafeAndReview)
	}

	// The real host's deletion sets are in a dependency-safe order and
	// pass the check an executor runs on a plan file.
	for _, g := range []gc.Goal{{All: true}, {All: true, IncludeReview: true}} {
		s := a.Select(g)
		if err := a.Plan.CheckOrder(); err != nil {
			t.Errorf("deletion set %+v: %v", g, err)
		}
		if strings.Contains(s.Note, "BUG") {
			t.Errorf("deletion set %+v: %s", g, s.Note)
		}
	}
	a.Plan.Selection = nil // the plan compared below has no selection

	again, err := gc.Analyze(inv, config.Default().GC)
	if err != nil {
		t.Fatal(err)
	}
	if d := gc.DiffPlans(p, again.Plan); !d.Empty() {
		t.Errorf("same inventory, different plan: %+v", d)
	}
	t.Logf("%d candidates; SAFE %d bytes (exact=%t); layer sizes: %s", len(p.Candidates), p.Totals.Safe, p.Totals.SafeExact, inv.LayerSizes)
}

// The executor's read side against the real daemon (S3-009/010): the
// daemon's clock, its event history, and a fresh look that, when Docker
// did not change, re-validates every operation of the plan. Nothing is
// removed: the executor itself is not run.
func TestExecutorReadsRealDocker(t *testing.T) {
	e := connect(t)
	ctx := context.Background()
	info, err := e.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.SystemTime.IsZero() {
		t.Fatal("the daemon reports no clock")
	}
	if skew := time.Since(info.SystemTime).Abs(); info.Local() && skew > time.Minute {
		t.Errorf("local daemon clock is %s off", skew)
	}
	start := time.Now()
	if _, err := e.Events(ctx, info.SystemTime.Add(-time.Hour), info.SystemTime); err != nil {
		t.Fatalf("events: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("a past events window took %s: the stream did not end at until", d)
	}

	cfg := config.Default()
	c := inventory.NewCollector(e, filesystem.Measurer{}, filesystem.LayerDB{}, inventory.Options{
		Disk: cfg.Disk, LargeLogBytes: cfg.LargeLogBytes, Volumes: cfg.Volumes,
	})
	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := gc.Analyze(inv, cfg.GC)
	if err != nil {
		t.Fatal(err)
	}
	sel := plan.Select(gc.Goal{All: true, IncludeReview: true})

	checker, since, err := executor.NewPlanner(c, cfg.GC).Plan(ctx)
	if err != nil {
		t.Fatalf("fresh look: %v", err)
	}
	if since.Before(info.SystemTime) {
		t.Errorf("fresh look since %v, before the earlier Info %v", since, info.SystemTime)
	}
	fresh := checker.(*gc.Analysis)
	if fresh.Plan.Inventory.Snapshot != plan.Plan.Inventory.Snapshot {
		t.Skip("Docker changed between the two looks; re-run on a quiet daemon")
	}
	byID := map[string]gc.Candidate{}
	for _, cand := range plan.Plan.Candidates {
		byID[cand.ID] = cand
	}
	in := executor.NewInspector(e)
	for _, id := range sel.Candidates {
		cand := byID[id]
		if why := checker.Recheck(cand); why != "" {
			t.Errorf("%s: nothing changed, yet re-validation says %q", id, why)
		}
		if _, err := in.Inspect(ctx, cand.Type, cand.ResourceID); err != nil {
			t.Errorf("inspect %s: %v", id, err)
		}
	}
	t.Logf("%d operations re-validated; daemon clock %s", len(sel.Candidates), info.SystemTime.Format(time.RFC3339Nano))
}
