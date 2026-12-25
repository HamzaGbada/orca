package accounting

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/discovery"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/layers"
	"github.com/HamzaGbada/orca/internal/modules/project"
	"github.com/HamzaGbada/orca/internal/modules/volumes"
)

var (
	compose = func(n string) project.Ref { return project.Ref{Name: n, Source: project.Compose} }
	label   = func(n string) project.Ref { return project.Ref{Name: n, Source: project.Label} }
)

func ctr(id, image string, p project.Ref, rw, log int64) inventory.Container {
	return inventory.Container{Container: engine.Container{ID: id, ImageID: image, SizeRw: rw}, Project: p, Log: inventory.Log{Size: log}}
}

// img is an image; unique is the part no other image shares (-1: unknown).
func img(id string, p project.Ref, unique int64) inventory.Image {
	return inventory.Image{Image: discovery.Image{Image: engine.Image{ID: id}}, Project: p, UniqueSize: unique}
}

func layer(id string, size int64, images ...string) *layers.Layer {
	return &layers.Layer{ChainID: id, Size: size, Images: images}
}

func vol(name string, p project.Ref, size int64, containers ...string) inventory.Volume {
	return inventory.Volume{Volume: engine.Volume{Name: name}, Classification: volumes.Classification{Project: p}, Size: size, Containers: containers}
}

// host: projects A (Compose) and B (com.orca.project) share a base layer,
// run the same unlabelled postgres image and mount the same unlabelled
// volume; an unlabelled python image nobody runs shares a layer with A's
// image; an unlabelled container runs an unlabelled image. Some sizes are
// unknown.
func host() inventory.Inventory {
	return inventory.Inventory{
		Containers: []inventory.Container{
			ctr("ca1", "imgA", compose("A"), 10, 5),
			ctr("cpa", "pg", compose("A"), 0, 0),
			ctr("cb1", "imgB", label("B"), 20, -1),
			ctr("cpb", "pg", label("B"), 0, 0),
			ctr("cn", "solo", project.Ref{}, 0, 0),
		},
		Images: []inventory.Image{
			img("imgA", compose("A"), 100), img("imgB", label("B"), -1), // imgB's layers count one by one
			img("pg", project.Ref{}, 500), img("py", project.Ref{}, 300), img("solo", project.Ref{}, 40),
		},
		ImagesSize: 2200 + 90, // Docker knows lu's 90 bytes; Orca doesn't
		Layers: []*layers.Layer{
			layer("base", 1000, "imgA", "imgB"),
			layer("la", 100, "imgA"),
			layer("lb", 200, "imgB"),
			layer("lu", -1, "imgB"),
			layer("lpg", 500, "pg"),
			layer("lpy", 300, "py"),
			layer("lapy", 60, "imgA", "py"),
			layer("lsolo", 40, "solo"),
		},
		Volumes: []inventory.Volume{
			vol("vA", compose("A"), 4000, "ca1"),
			vol("vShared", project.Ref{}, 700, "ca1", "cb1"),
			vol("vOrphan", project.Ref{}, 50),
			vol("vB", label("B"), -1),
			vol("vBc", compose("B"), 0), // B is labelled com.orca.project too: label wins
		},
		BuildCache: []inventory.CacheEntry{
			{CacheRecord: engine.CacheRecord{ID: "c1", Size: 30}},
			{CacheRecord: engine.CacheRecord{ID: "c2", Size: 70}},
		},
	}
}

// measured is everything with a known size on host(), and the image bytes
// only Docker's total knows (unattributed).
const measured = 2200 + 30 + 5 + 4750 + 100 + 90

func TestAccountMembers(t *testing.T) {
	r := Account(host(), nil, SharedPool)
	want := []Project{
		{Name: "A", Source: project.Compose, Containers: []string{"ca1", "cpa"}, Images: []string{"imgA", "pg"}, Volumes: []string{"vA", "vShared"}},
		{Name: "B", Source: project.Label, Containers: []string{"cb1", "cpb"}, Images: []string{"imgB", "pg"}, Volumes: []string{"vB", "vBc", "vShared"}},
		{Name: NoProject, Containers: []string{"cn"}, Images: []string{"py", "solo"}, Volumes: []string{"vOrphan"}},
	}
	for i := range r.Projects {
		r.Projects[i].Usage = Usage{}
	}
	if !reflect.DeepEqual(r.Projects, want) {
		t.Errorf("projects\n%+v\nwant\n%+v", r.Projects, want)
	}
}

func TestAccountModes(t *testing.T) {
	exclusive := map[string]Usage{
		"A":       {Images: 100, Containers: 10, Logs: 5, Volumes: 4000},
		"B":       {Images: 200, Containers: 20, Unmeasured: 3}, // lu, cb1's log, vB
		NoProject: {Images: 340, Volumes: 50},
	}
	for _, tt := range []struct {
		mode     Mode
		projects map[string]Usage
		shared   Usage
		pools    []Pool
	}{
		{Physical, exclusive, Usage{Images: 1560, Volumes: 700}, nil},
		{SharedPool, exclusive, Usage{Images: 1560, Volumes: 700}, []Pool{
			{Projects: []string{"A", NoProject}, Usage: Usage{Images: 60}},
			{Projects: []string{"A", "B"}, Usage: Usage{Images: 1500, Volumes: 700}},
		}},
		{Logical, map[string]Usage{
			"A":       {Images: 100 + 500 + 250 + 30, Containers: 10, Logs: 5, Volumes: 4000 + 350},
			"B":       {Images: 200 + 500 + 250, Containers: 20, Volumes: 350, Unmeasured: 3},
			NoProject: {Images: 340 + 30, Volumes: 50},
		}, Usage{}, nil},
	} {
		r := Account(host(), nil, tt.mode)
		if r.Mode != tt.mode || r.BuildCache != 100 || r.Shared != tt.shared || !reflect.DeepEqual(r.Pools, tt.pools) {
			t.Errorf("%s: mode %s, build cache %d, shared %+v, pools %+v", tt.mode, r.Mode, r.BuildCache, r.Shared, r.Pools)
		}
		if r.UnattributedImages != 90 {
			t.Errorf("%s: unattributed images %d, want 90 (lu)", tt.mode, r.UnattributedImages)
		}
		total := r.Shared.Total() + r.BuildCache + r.UnattributedImages
		for _, p := range r.Projects {
			if p.Usage != tt.projects[p.Name] {
				t.Errorf("%s: project %q usage %+v, want %+v", tt.mode, p.Name, p.Usage, tt.projects[p.Name])
			}
			total += p.Usage.Total()
		}
		if total != measured {
			t.Errorf("%s: total %d, want everything measured, %d", tt.mode, total, measured)
		}
	}
}

func TestLogicalSplitAddsUp(t *testing.T) {
	inv := inventory.Inventory{
		Images: []inventory.Image{img("x", label("X"), 0), img("y", label("Y"), 0), img("z", label("Z"), 0)},
		Layers: []*layers.Layer{layer("l", 100, "x", "y", "z"), layer("u", -1, "x", "y")},
	}
	r := Account(inv, nil, Logical)
	var got []Usage
	for _, p := range r.Projects {
		got = append(got, p.Usage)
	}
	want := []Usage{{Images: 34, Unmeasured: 1}, {Images: 33, Unmeasured: 1}, {Images: 33}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("shares %+v, want %+v (the byte that doesn't divide goes to the first)", got, want)
	}
	if r.UnattributedImages != 0 {
		t.Errorf("unattributed %d: never negative, even when Docker's image total (0 here) is below what is attributed", r.UnattributedImages)
	}
}

func TestAccountEmpty(t *testing.T) {
	r := Account(inventory.Inventory{}, nil, DefaultMode)
	if len(r.Projects) != 0 || r.Shared != (Usage{}) || r.Pools != nil || r.BuildCache != 0 || r.Mode != SharedPool {
		t.Errorf("%+v", r)
	}
}

func TestModeValid(t *testing.T) {
	for _, m := range []Mode{Physical, Logical, SharedPool} {
		if !m.Valid() {
			t.Errorf("%s not valid", m)
		}
	}
	if Mode("split").Valid() || Mode("").Valid() {
		t.Error("unknown mode valid")
	}
}

func cand(t gc.Type, id string, class gc.Class, size int64) gc.Candidate {
	return gc.Candidate{Type: t, ResourceID: id, Class: class, ReclaimableSize: size}
}

// Reclaimable follows the same owners and mode as usage: a candidate
// container counts for its project, an image or volume for its holders,
// build cache apart; PROTECTED and EXTERNAL candidates count nothing.
func TestAccountReclaimable(t *testing.T) {
	cands := []gc.Candidate{
		cand(gc.Container, "ca1", gc.Safe, 10),
		cand(gc.Image, "imgB", gc.Review, 200),
		cand(gc.Image, "pg", gc.Safe, 501), // A and B
		cand(gc.Image, "py", gc.Safe, 300), // no project
		cand(gc.Volume, "vShared", gc.Review, 700),
		cand(gc.Volume, "vA", gc.Protected, 4000),
		cand(gc.BindMount, "/srv", gc.External, 0),
		cand(gc.BuildCache, "c1", gc.Safe, 30),
		cand(gc.BuildCache, "c2", gc.Review, 70),
	}
	for _, tt := range []struct {
		mode     Mode
		projects map[string]Reclaimable
		shared   Reclaimable
		pools    map[string]Reclaimable
	}{
		{Physical, map[string]Reclaimable{"A": {Safe: 10}, "B": {Review: 200}, NoProject: {Safe: 300}}, Reclaimable{Safe: 501, Review: 700}, nil},
		{SharedPool, map[string]Reclaimable{"A": {Safe: 10}, "B": {Review: 200}, NoProject: {Safe: 300}}, Reclaimable{Safe: 501, Review: 700},
			map[string]Reclaimable{"A B": {Safe: 501, Review: 700}, "A ": {}}},
		{Logical, map[string]Reclaimable{"A": {Safe: 10 + 251, Review: 350}, "B": {Safe: 250, Review: 200 + 350}, NoProject: {Safe: 300}}, Reclaimable{}, nil},
	} {
		r := Account(host(), cands, tt.mode)
		for _, p := range r.Projects {
			if p.Reclaimable != tt.projects[p.Name] {
				t.Errorf("%s: project %q reclaimable %+v, want %+v", tt.mode, p.Name, p.Reclaimable, tt.projects[p.Name])
			}
		}
		if r.SharedReclaimable != tt.shared || r.BuildCacheReclaimable != (Reclaimable{Safe: 30, Review: 70}) {
			t.Errorf("%s: shared %+v, build cache %+v", tt.mode, r.SharedReclaimable, r.BuildCacheReclaimable)
		}
		for _, pool := range r.Pools {
			key := strings.Join(pool.Projects, " ")
			if pool.Reclaimable != tt.pools[key] {
				t.Errorf("%s: pool %q reclaimable %+v, want %+v", tt.mode, key, pool.Reclaimable, tt.pools[key])
			}
		}
		if base := Account(host(), nil, tt.mode); !reflect.DeepEqual(usages(r), usages(base)) {
			t.Errorf("%s: candidates changed the usage", tt.mode)
		}
	}
}

func usages(r Report) []Usage {
	out := []Usage{r.Shared}
	for _, p := range r.Projects {
		out = append(out, p.Usage)
	}
	return out
}

// Without root, Orca often can't size layers, but Docker still reports each
// image's unique size: that is what the image's projects are given.
func TestUniqueSizeWithoutLayerSizes(t *testing.T) {
	inv := inventory.Inventory{
		Images:     []inventory.Image{img("x", label("X"), 400), img("y", label("Y"), 0)},
		Layers:     []*layers.Layer{layer("own", -1, "x"), layer("both", -1, "x", "y")},
		ImagesSize: 400 + 250,
	}
	r := Account(inv, nil, Physical)
	if x := r.Projects[0]; x.Name != "X" || x.Usage != (Usage{Images: 400}) {
		t.Errorf("X: %+v, want 400 bytes of images, all measured", x)
	}
	if r.Shared != (Usage{Unmeasured: 1}) || r.UnattributedImages != 250 {
		t.Errorf("shared %+v, unattributed %d: want the shared layer unmeasured, its 250 bytes unattributed", r.Shared, r.UnattributedImages)
	}
}

// A budget compares a project's usage with its limit; only the candidates
// a project holds alone are its own, and only an over-budget project's
// own candidates get pressure: never one it shares, never another's.
func TestBudgetsAndPressure(t *testing.T) {
	cands := []gc.Candidate{
		{ID: "container:ca1", Type: gc.Container, ResourceID: "ca1", Class: gc.Safe, ReclaimableSize: 10},
		{ID: "image:pg", Type: gc.Image, ResourceID: "pg", Class: gc.Safe, ReclaimableSize: 501}, // A and B
		{ID: "image:imgB", Type: gc.Image, ResourceID: "imgB", Class: gc.Review, ReclaimableSize: 200},
		{ID: "volume:vA", Type: gc.Volume, ResourceID: "vA", Class: gc.Protected},
		{ID: "cache:c1", Type: gc.BuildCache, ResourceID: "c1", Class: gc.Safe, ReclaimableSize: 30},
	}
	r := Account(host(), cands, SharedPool)
	a, b := r.Projects[0], r.Projects[1]
	if a.Name != "A" || !slices.Equal(a.Candidates, []string{"container:ca1"}) || !slices.Equal(b.Candidates, []string{"image:imgB"}) {
		t.Fatalf("A %+v, B %+v: want each project's own SAFE and REVIEW candidates", a, b)
	}
	limits := map[string]int64{"A": a.Usage.Total() / 2, "B": b.Usage.Total(), "gone": 100}
	bs := Budgets(r, limits)
	if len(bs) != 3 || bs[0].Project != "A" || bs[1].Project != "B" || bs[2].Project != "gone" {
		t.Fatalf("budgets %+v, want the most over budget first", bs)
	}
	if !bs[0].Over() || bs[0].Ratio != float64(a.Usage.Total())/float64(limits["A"]) || bs[0].Reclaimable != (Reclaimable{Safe: 10}) || bs[0].Used != a.Usage.Total() {
		t.Errorf("A: %+v", bs[0])
	}
	if bs[1].Over() || bs[1].Ratio != 1 || bs[1].Unmeasured != b.Usage.Unmeasured || bs[1].Unmeasured == 0 {
		t.Errorf("B, exactly at its limit: %+v, want within budget", bs[1])
	}
	if bs[2].Over() || bs[2].Used != 0 || bs[2].Ratio != 0 {
		t.Errorf("a budget for a project Docker holds nothing of: %+v", bs[2])
	}
	if p := Pressure(r, limits); len(p) != 1 || p["container:ca1"] != (gc.BudgetPressure{Project: "A", Ratio: bs[0].Ratio}) {
		t.Errorf("pressure %+v, want only A's own candidate", p)
	}
	limits["B"] = 1
	if p := Pressure(r, limits); len(p) != 2 || p["image:imgB"].Project != "B" || p["image:pg"] != (gc.BudgetPressure{}) {
		t.Errorf("pressure %+v, want A's and B's own candidates, not the image they share", p)
	}
}
