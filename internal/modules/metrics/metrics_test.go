package metrics

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/accounting"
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
	m := Compute(a, h, accounting.SharedPool)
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
# HELP orca_project_storage_bytes Bytes each project holds, logs included (project_accounting); (none), (shared), (unattributed images) and (build cache) are the rest.
# TYPE orca_project_storage_bytes gauge
orca_project_storage_bytes{project="(none)"} 7040
orca_project_storage_bytes{project="(shared)"} 0
orca_project_storage_bytes{project="(build cache)"} 50
# HELP orca_project_reclaimable_bytes Bytes the GC plan could reclaim of each project, by class.
# TYPE orca_project_reclaimable_bytes gauge
orca_project_reclaimable_bytes{project="(none)",class="safe"} 340
orca_project_reclaimable_bytes{project="(none)",class="review"} 6000
orca_project_reclaimable_bytes{project="(shared)",class="safe"} 0
orca_project_reclaimable_bytes{project="(shared)",class="review"} 0
orca_project_reclaimable_bytes{project="(build cache)",class="safe"} 50
orca_project_reclaimable_bytes{project="(build cache)",class="review"} 0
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

func TestProjects(t *testing.T) {
	r := accounting.Report{
		Mode: accounting.SharedPool,
		Projects: []accounting.Project{
			{Name: "medical-ai", Usage: accounting.Usage{Images: 100, Containers: 10, Logs: 5, Volumes: 1000}, Reclaimable: accounting.Reclaimable{Safe: 10, Review: 1000}},
			{Name: `we"ird\\` + "\n", Usage: accounting.Usage{Images: 1}},
			{Name: accounting.NoProject, Usage: accounting.Usage{Volumes: 7}, Reclaimable: accounting.Reclaimable{Review: 7}},
		},
		Shared: accounting.Usage{Images: 300}, SharedReclaimable: accounting.Reclaimable{Safe: 30, Review: 3},
		UnattributedImages: 90, BuildCache: 60, BuildCacheReclaimable: accounting.Reclaimable{Safe: 60, Review: 6},
	}
	want := []Project{
		{"medical-ai", 1115, Classes{10, 1000}}, {`we"ird\\` + "\n", 1, Classes{}}, {Unowned, 7, Classes{0, 7}},
		{Shared, 300, Classes{30, 3}}, {UnattributedImages, 90, Classes{}}, {BuildCache, 60, Classes{60, 6}},
	}
	if got := projects(r); !reflect.DeepEqual(got, want) {
		t.Errorf("shared-pool:\n%+v\nwant\n%+v", got, want)
	}
	// Logical splits what several hold: no (shared); nothing unattributed.
	r.Mode, r.Shared, r.SharedReclaimable, r.UnattributedImages = accounting.Logical, accounting.Usage{}, accounting.Reclaimable{}, 0
	want = append(want[:3:3], want[5])
	if got := projects(r); !reflect.DeepEqual(got, want) {
		t.Errorf("logical:\n%+v\nwant\n%+v", got, want)
	}

	var b strings.Builder
	_ = Metrics{GCRuns: map[string]int{}, Projects: want[1:2]}.WriteText(&b)
	if !strings.Contains(b.String(), `orca_project_storage_bytes{project="we\"ird\\\\\n"} 1`+"\n"+
		"# HELP") || !strings.Contains(b.String(), `orca_project_reclaimable_bytes{project="we\"ird\\\\\n",class="review"} 0`) {
		t.Errorf("escaped:\n%s", b.String())
	}
	if strings.Contains(b.String(), "orca_daemon") {
		t.Errorf("daemon metrics outside the daemon:\n%s", b.String())
	}
}

func TestDaemonMetrics(t *testing.T) {
	text := func(d *Daemon) string {
		var b strings.Builder
		_ = Metrics{GCRuns: map[string]int{}, Daemon: d}.WriteText(&b)
		return b.String()[strings.Index(b.String(), "# HELP orca_project_reclaimable_bytes"):]
	}
	head := `# HELP orca_project_reclaimable_bytes Bytes the GC plan could reclaim of each project, by class.
# TYPE orca_project_reclaimable_bytes gauge
# HELP orca_daemon_cycles_total Cycles orca daemon finished since it started.
# TYPE orca_daemon_cycles_total counter
`
	if got := text(&Daemon{}); got != head+"orca_daemon_cycles_total 0\n" {
		t.Errorf("before the first cycle:\n%s", got)
	}
	at := time.Unix(1798675200, 0)
	want := head + `orca_daemon_cycles_total 4
# HELP orca_daemon_last_cycle_timestamp_seconds When orca daemon's last cycle ended, in seconds since 1970.
# TYPE orca_daemon_last_cycle_timestamp_seconds gauge
orca_daemon_last_cycle_timestamp_seconds 1798675200
# HELP orca_daemon_last_cycle_success 1 if orca daemon's last cycle ended without error and its run, if any, succeeded; else 0.
# TYPE orca_daemon_last_cycle_success gauge
orca_daemon_last_cycle_success 1
`
	if got := text(&Daemon{Cycles: 4, LastCycle: &at, LastSuccess: true}); got != want {
		t.Errorf("after:\n%s\nwant:\n%s", got, want)
	}
	if got := text(&Daemon{Cycles: 4, LastCycle: &at}); !strings.HasSuffix(got, "orca_daemon_last_cycle_success 0\n") {
		t.Errorf("failed:\n%s", got)
	}
}
