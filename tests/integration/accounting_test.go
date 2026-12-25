//go:build integration

package integration

import (
	"slices"
	"strings"
	"testing"

	"github.com/HamzaGbada/orca/internal/config"
	"github.com/HamzaGbada/orca/internal/modules/accounting"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
)

// Project accounting on the real daemon (07 §1, step 91): every resource is
// in a project or NoProject, every measured byte is counted exactly once
// in every mode, and the projects are those the labels name. A container
// of the test, labelled com.orca.project, makes the test's unlabelled
// image shared between that project and NoProject (the test's other,
// unlabelled container uses it too).
func TestProjectAccountingOnRealDocker(t *testing.T) {
	e := connect(t)
	w := newThrowaway(t, e)
	proj := w.token + "-p"
	labelled := w.token + "-lc"
	t.Cleanup(func() { _, _ = dockerCLI(t, "rm", "-f", labelled) })
	if out, err := dockerCLI(t, "create", "--name", labelled, "--label", "com.orca.project="+proj, w.tags[0], "/none"); err != nil {
		t.Fatal(out)
	}
	inv := collect(t)
	measured := measuredBytes(inv)
	a, err := gc.Analyze(inv, config.Default().GC)
	if err != nil {
		t.Fatal(err)
	}
	var want accounting.Reclaimable // the plan's own per-candidate sums
	for _, c := range a.Plan.Candidates {
		switch c.Class {
		case gc.Safe:
			want.Safe += c.ReclaimableSize
		case gc.Review:
			want.Review += c.ReclaimableSize
		}
	}

	for _, mode := range []accounting.Mode{accounting.Physical, accounting.Logical, accounting.SharedPool} {
		r := accounting.Account(inv, a.Plan.Candidates, mode)
		total := r.Shared.Total() + r.BuildCache + r.UnattributedImages
		reclaim := r.SharedReclaimable
		reclaim.Safe += r.BuildCacheReclaimable.Safe
		reclaim.Review += r.BuildCacheReclaimable.Review
		ctrs := map[string]int{}
		var names []string
		for _, p := range r.Projects {
			total += p.Usage.Total()
			reclaim.Safe += p.Reclaimable.Safe
			reclaim.Review += p.Reclaimable.Review
			names = append(names, p.Name)
			for _, id := range p.Containers {
				ctrs[id]++
			}
		}
		if total != measured {
			t.Errorf("%s: %d bytes attributed, %d measured", mode, total, measured)
		}
		if reclaim != want {
			t.Errorf("%s: reclaimable %+v attributed, the plan's candidates sum to %+v", mode, reclaim, want)
		}
		for _, c := range inv.Containers {
			if ctrs[c.ID] != 1 {
				t.Errorf("%s: container %s in %d projects, want 1", mode, c.ID, ctrs[c.ID])
			}
		}
		for _, want := range labelledProjects(t) {
			if !slices.Contains(names, want) {
				t.Errorf("%s: project %q (from the labels) missing; projects %q", mode, want, names)
			}
		}

		// The test's image: its unlabelled container and the labelled one.
		holders := 0
		for _, p := range r.Projects {
			if slices.Contains(p.Images, w.image) {
				holders++
				if p.Name != proj && p.Name != accounting.NoProject {
					t.Errorf("%s: the test's image is in project %q", mode, p.Name)
				}
			}
		}
		if holders != 2 {
			t.Errorf("%s: the test's image is in %d projects, want %s and no project", mode, holders, proj)
		}
		if mode == accounting.SharedPool {
			found := false
			for _, pool := range r.Pools {
				found = found || slices.Equal(pool.Projects, []string{proj, accounting.NoProject})
			}
			if !found {
				t.Errorf("no pool shared by %s and no project: %+v", proj, r.Pools)
			}
		}
		t.Logf("%s: %d projects, shared %d bytes, build cache %d bytes, %d bytes in all", mode, len(r.Projects), r.Shared.Total(), r.BuildCache, total)
	}
}

// measuredBytes sums every known size of inv: images as Docker counts
// them (each layer once), containers' writable layers and logs, volumes,
// build cache.
func measuredBytes(inv inventory.Inventory) int64 {
	n := inv.ImagesSize
	for _, c := range inv.Containers {
		n += max(c.SizeRw, 0) + max(c.Log.Size, 0)
	}
	for _, v := range inv.Volumes {
		n += max(v.Size, 0)
	}
	for _, c := range inv.BuildCache {
		n += max(c.Size, 0)
	}
	return n
}

// labelledProjects lists, through the docker CLI, the projects containers
// are labelled with: com.orca.project, else the Compose project.
func labelledProjects(t *testing.T) []string {
	t.Helper()
	out, err := dockerCLI(t, "ps", "-a", "--format", `{{.Label "com.orca.project"}}|{{.Label "com.docker.compose.project"}}`)
	if err != nil {
		t.Fatal(out)
	}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		explicit, compose, _ := strings.Cut(line, "|")
		if name := explicit; name != "" || compose != "" {
			if name == "" {
				name = compose
			}
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}
