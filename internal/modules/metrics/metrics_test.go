package metrics

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
)

func TestCompute(t *testing.T) {
	old := time.Now().Add(-60 * 24 * time.Hour)
	d := dockertest.New()
	d.AddImage(engine.Image{ID: "sha256:app", RepoTags: []string{"app:1"}, CreatedAt: old}, dockertest.Layer{DiffID: "sha256:l1", Size: 2000})
	d.AddImage(engine.Image{ID: "sha256:dangling", CreatedAt: old}, dockertest.Layer{DiffID: "sha256:l2", Size: 300})
	d.AddImage(engine.Image{ID: "sha256:prot", RepoTags: []string{"prot:1"}, CreatedAt: old, Labels: map[string]string{"orca.gc.protected": "true"}},
		dockertest.Layer{DiffID: "sha256:l3", Size: 700})
	d.AddContainer(engine.Container{ID: "c-old", Name: "old", ImageID: "sha256:app", State: "exited", CreatedAt: old, SizeRw: 40},
		engine.ContainerDetails{StartedAt: old, FinishedAt: old})
	d.AddVolume(engine.Volume{Name: "orphan", Driver: "local", CreatedAt: old}, 4000)
	d.AddCache(engine.CacheRecord{ID: "cache1", Type: "regular", Size: 50, CreatedAt: old, LastUsedAt: old})
	inv, err := inventory.NewCollector(d, nil, nil, inventory.Options{Disk: pressure.DefaultThresholds}).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a, err := gc.Analyze(inv, gc.DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	h := executor.History{Runs: map[string]int{executor.Success: 2, executor.Unfinished: 1}, Recovered: 1234, Failed: 1}
	m := Compute(a, h)
	if m.StorageBytes != 3000+40+4000+50 || m.StorageUsageRatio != nil {
		t.Errorf("storage %d, ratio %v", m.StorageBytes, m.StorageUsageRatio)
	}
	var b strings.Builder
	if err := m.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	want := `# HELP orca_storage_bytes Bytes Docker uses: image layers (each counted once), container writable layers, volumes, build cache.
# TYPE orca_storage_bytes gauge
orca_storage_bytes 7090
# HELP orca_reclaimable_bytes Bytes the GC plan could reclaim, by class.
# TYPE orca_reclaimable_bytes gauge
orca_reclaimable_bytes{class="safe"} 390
orca_reclaimable_bytes{class="review"} 6000
# HELP orca_candidates_total GC candidates in the plan, by class.
# TYPE orca_candidates_total gauge
orca_candidates_total{class="safe"} 3
orca_candidates_total{class="review"} 2
# HELP orca_protected_objects Resources the plan protects: never touched.
# TYPE orca_protected_objects gauge
orca_protected_objects 1
# HELP orca_gc_runs_total Deleting runs in the audit logs, by outcome.
# TYPE orca_gc_runs_total counter
orca_gc_runs_total{outcome="success"} 2
orca_gc_runs_total{outcome="partial_success"} 0
orca_gc_runs_total{outcome="failed"} 0
orca_gc_runs_total{outcome="unfinished"} 1
# HELP orca_gc_reclaimed_bytes Bytes the deleting runs freed, as measured.
# TYPE orca_gc_reclaimed_bytes counter
orca_gc_reclaimed_bytes 1234
# HELP orca_gc_failed_operations Failed removals in the deleting runs.
# TYPE orca_gc_failed_operations counter
orca_gc_failed_operations 1
`
	if b.String() != want {
		t.Errorf("text:\n%s\nwant:\n%s", b.String(), want)
	}

	// A local daemon's disk: the ratio.
	m.StorageUsageRatio = new(float64)
	*m.StorageUsageRatio = 0.9123456
	b.Reset()
	_ = m.WriteText(&b)
	if !strings.Contains(b.String(), "# TYPE orca_storage_usage_ratio gauge\norca_storage_usage_ratio 0.9123\n") {
		t.Errorf("ratio:\n%s", b.String())
	}
}
