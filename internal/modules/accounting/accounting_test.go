package accounting

import (
	"reflect"
	"testing"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/discovery"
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

func img(id string, p project.Ref) inventory.Image {
	return inventory.Image{Image: discovery.Image{Image: engine.Image{ID: id}}, Project: p}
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
			img("imgA", compose("A")), img("imgB", label("B")),
			img("pg", project.Ref{}), img("py", project.Ref{}), img("solo", project.Ref{}),
		},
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

// measured is everything with a known size on host().
const measured = 2200 + 30 + 5 + 4750 + 100

func TestAccountMembers(t *testing.T) {
	r := Account(host(), SharedPool)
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
		r := Account(host(), tt.mode)
		if r.Mode != tt.mode || r.BuildCache != 100 || r.Shared != tt.shared || !reflect.DeepEqual(r.Pools, tt.pools) {
			t.Errorf("%s: mode %s, build cache %d, shared %+v, pools %+v", tt.mode, r.Mode, r.BuildCache, r.Shared, r.Pools)
		}
		total := r.Shared.Total() + r.BuildCache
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
		Images: []inventory.Image{img("x", label("X")), img("y", label("Y")), img("z", label("Z"))},
		Layers: []*layers.Layer{layer("l", 100, "x", "y", "z"), layer("u", -1, "x", "y")},
	}
	r := Account(inv, Logical)
	var got []Usage
	for _, p := range r.Projects {
		got = append(got, p.Usage)
	}
	want := []Usage{{Images: 34, Unmeasured: 1}, {Images: 33, Unmeasured: 1}, {Images: 33}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("shares %+v, want %+v (the byte that doesn't divide goes to the first)", got, want)
	}
}

func TestAccountEmpty(t *testing.T) {
	r := Account(inventory.Inventory{}, DefaultMode)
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
