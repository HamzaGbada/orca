//go:build linux

package tests

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/go-units"

	"github.com/HamzaGbada/orca/internal/bootstrap"
	"github.com/HamzaGbada/orca/internal/config"
	"github.com/HamzaGbada/orca/internal/controller/cli"
	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/tests/ptytest"
)

// The first full GC cycle (06 §40), through the CLI as a person runs it,
// on the in-memory Docker: scan (orca report), orca gc --dry-run,
// orca gc --plan, review of the plan file, orca gc --execute with the
// typed confirmation on a terminal, then the report and Docker after it.
// tests/integration/e2e_test.go runs the same cycle with the orca binary
// on a real daemon.
func TestEndToEndCycleOnMockDocker(t *testing.T) {
	old := time.Now().Add(-60 * 24 * time.Hour)
	d := dockertest.New()
	d.AddImage(engine.Image{ID: "sha256:app", RepoTags: []string{"app:1"}, CreatedAt: old}, dockertest.Layer{DiffID: "sha256:l1", Size: 2000})
	d.AddImage(engine.Image{ID: "sha256:dangling", CreatedAt: old}, dockertest.Layer{DiffID: "sha256:l2", Size: 300})
	d.AddImage(engine.Image{ID: "sha256:prot", RepoTags: []string{"prot:1"}, CreatedAt: old, Labels: map[string]string{"orca.gc.protected": "true"}},
		dockertest.Layer{DiffID: "sha256:l3", Size: 700})
	d.AddImage(engine.Image{ID: "sha256:web", RepoTags: []string{"web:1"}, CreatedAt: old}, dockertest.Layer{DiffID: "sha256:l4", Size: 200})
	d.AddContainer(engine.Container{ID: "c-old", Name: "old", ImageID: "sha256:app", State: "exited", CreatedAt: old},
		engine.ContainerDetails{StartedAt: old, FinishedAt: old})
	d.AddContainer(engine.Container{ID: "c-web", Name: "web", ImageID: "sha256:web", State: "running", CreatedAt: old},
		engine.ContainerDetails{StartedAt: old})
	d.AddCache(engine.CacheRecord{ID: "cache1", Type: "regular", Size: 50, CreatedAt: old, LastUsedAt: old})

	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // never the user's configuration
	history := filepath.Join(t.TempDir(), "history")
	t.Chdir(t.TempDir()) // orca gc --plan writes its file here
	connect := func(_ context.Context, o cli.Options) (*cli.Services, error) {
		cfg, err := config.Load(o.ConfigPath, o.Overrides...)
		if err != nil {
			return nil, err
		}
		return bootstrap.Wire(cfg, d), nil
	}
	orca := func(stdin io.Reader, args ...string) (stdout, stderr string) {
		t.Helper()
		var out, errOut bytes.Buffer
		args = append(args, "--set", "history.dir="+history)
		if code := cli.Run(context.Background(), args, stdin, &out, &errOut, connect); code != 0 {
			t.Fatalf("orca %v: exit %d\n%s%s", args, code, out.String(), errOut.String())
		}
		return out.String(), errOut.String()
	}

	// Scan.
	out, _ := orca(nil, "report")
	if !strings.Contains(out, "Docker Storage Explorer") || !strings.Contains(out, "Reclaimable:      at least 300B") {
		t.Errorf("orca report:\n%s", out)
	}

	// The build cache, wired to the configured policy.
	if out, _ := orca(nil, "cache"); !strings.Contains(out, "cache1   regular   dead        50B    0      2 months ago   0         last used 60 days ago, beyond the 30d dead_after") {
		t.Errorf("orca cache:\n%s", out)
	}

	// Logs, with the configured rotation.
	if out, _ := orca(nil, "logs", "--rotation"); !strings.Contains(out, "# json-file rotation from logs.rotation: 10m × 3 files, at most 31.46MB per container.") {
		t.Errorf("orca logs --rotation:\n%s", out)
	}

	// Dry run: the plan, nothing written, nothing removed.
	out, _ = orca(nil, "gc", "--dry-run", "--all", "--include-review")
	for _, want := range []string{"ORCA GC PLAN", "DELETION SET", "frees 2.35kB", "Nothing was changed."} {
		if !strings.Contains(out, want) {
			t.Errorf("orca gc --dry-run lacks %q:\n%s", want, out)
		}
	}
	if files, _ := filepath.Glob("gc-plan-*"); len(files) != 0 {
		t.Errorf("--dry-run wrote %v", files)
	}

	// Plan, written to a file.
	_, errOut := orca(nil, "gc", "--plan", "--all", "--include-review")
	files, _ := filepath.Glob("gc-plan-*.yaml")
	if len(files) != 1 || !strings.Contains(errOut, "Plan written to "+files[0]) {
		t.Fatalf("plan files %v, stderr:\n%s", files, errOut)
	}

	// Review: what the file says will go, in order.
	f, err := os.Open(files[0])
	if err != nil {
		t.Fatal(err)
	}
	p, err := gc.ReadPlan(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"buildcache:cache1", "container:c-old", "image:sha256:dangling", "image:sha256:app"}
	if !slices.Equal(p.Selection.Candidates, want) {
		t.Fatalf("deletion set %v, want %v", p.Selection.Candidates, want)
	}

	// Execute, typing the phrase on a terminal.
	master, tty, err := ptytest.Open()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer master.Close()
	defer tty.Close()
	phrase := "DELETE " + units.HumanSize(float64(p.Selection.Recovered))
	if _, err := master.WriteString(phrase + "\n"); err != nil {
		t.Fatal(err)
	}
	out, errOut = orca(tty, "gc", "--execute", files[0])
	for _, want := range []string{"WARNING", "Orca will delete:", "    " + phrase + "\n", "Audit log: " + history} {
		if !strings.Contains(errOut, want) {
			t.Errorf("orca gc --execute: stderr lacks %q:\n%s", want, errOut)
		}
	}
	for _, want := range []string{"ORCA GC REPORT", "Result: SUCCESS", "Images:       2", "Containers:   1", "Build cache:  1"} {
		if !strings.Contains(out, want) {
			t.Errorf("orca gc --execute: report lacks %q:\n%s", want, out)
		}
	}

	// Verification: exactly the deletion set is gone.
	imgs, _ := d.Images(context.Background())
	cs, _ := d.Containers(context.Background(), false)
	recs, _ := d.BuildCache(context.Background())
	var left []string
	for _, i := range imgs {
		left = append(left, i.ID)
	}
	for _, c := range cs {
		left = append(left, c.ID)
	}
	if !slices.Equal(left, []string{"sha256:prot", "sha256:web", "c-web"}) || len(recs) != 0 {
		t.Errorf("left: %v, build cache %v", left, recs)
	}
	logs, _ := filepath.Glob(filepath.Join(history, "gc-run-*.jsonl"))
	if len(logs) != 1 {
		t.Errorf("audit logs %v", logs)
	}

	// The next plan: nothing left to delete.
	out, _ = orca(nil, "gc", "--dry-run", "--all", "--include-review")
	if strings.Contains(out, "frees") || !strings.Contains(out, "DELETION SET") {
		t.Errorf("after the run, the plan still frees something:\n%s", out)
	}
}
