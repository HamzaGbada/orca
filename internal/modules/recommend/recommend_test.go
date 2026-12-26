package recommend

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/discovery"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/project"
)

// fake answers change lists by container ID, and stats by "id:path"
// (ErrNotFound when absent, statFail when set), and records what was asked.
type fake struct {
	changes  map[string][]engine.Change
	fail     map[string]error
	asked    []string
	files    map[string]engine.PathStat
	statFail map[string]error
	stats    []string
}

func (f *fake) ContainerChanges(_ context.Context, id string) ([]engine.Change, error) {
	f.asked = append(f.asked, id)
	return f.changes[id], f.fail[id]
}

func (f *fake) ContainerStat(_ context.Context, id, p string) (engine.PathStat, error) {
	k := id + ":" + p
	f.stats = append(f.stats, k)
	if err := f.statFail[k]; err != nil {
		return engine.PathStat{}, err
	}
	st, ok := f.files[k]
	if !ok {
		return engine.PathStat{}, engine.ErrNotFound
	}
	return st, nil
}

func modified(paths ...string) []engine.Change {
	out := make([]engine.Change, len(paths))
	for i, p := range paths {
		out[i] = engine.Change{Path: p, Kind: engine.ChangeModified}
	}
	return out
}

func add(paths ...string) []engine.Change {
	out := make([]engine.Change, len(paths))
	for i, p := range paths {
		out[i] = engine.Change{Path: p, Kind: engine.ChangeAdded}
	}
	return out
}

func ctr(id, image string, sizeRw int64, mounts ...string) inventory.Container {
	c := inventory.Container{Container: engine.Container{ID: id, Name: id + "-name", ImageID: image, SizeRw: sizeRw}}
	for _, m := range mounts {
		c.Mounts = append(c.Mounts, engine.Mount{Type: engine.MountVolume, Destination: m})
	}
	return c
}

func img(id string, size int64) inventory.Image {
	return inventory.Image{Image: discovery.Image{Image: engine.Image{ID: id, Size: size}}}
}

const gb = 1000 * 1000 * 1000

func host() inventory.Inventory {
	db := ctr("db", "small", 5000)
	db.Project = project.Ref{Name: "shop"}
	return inventory.Inventory{
		Images: []inventory.Image{img("small", 100), img("big", 3*gb)},
		Containers: []inventory.Container{
			db, // postgres data in the writable layer
			ctr("pgvol", "small", 5000, "/var/lib/postgresql/data/pgdata"), // the same, in a volume
			ctr("trainer", "small", 2*gb),                                  // large and generated
			ctr("huge", "small", 4*gb),                                     // larger still
			ctr("fat", "big", 2*gb),                                        // smaller than its image
			ctr("mid", "small", gb-1),                                      // under the threshold
			ctr("unknown", "small", -1),                                    // size unknown: read anyway
			ctr("empty", "small", 0),                                       // nothing written: not read
			ctr("custom", "small", 10),                                     // a configured data path
		},
	}
}

func changes() map[string][]engine.Change {
	return map[string][]engine.Change{
		"db": append(add("/var", "/var/lib", "/var/lib/postgresql/data/base/1", "/var/lib/postgresql/data/pg_wal/0001", "/var/lib/postgresql/x"),
			engine.Change{Path: "/var/lib/mysql/old", Kind: engine.ChangeDeleted}), // deleted: no data written
		// Docker lists the mount point and the directories leading to it;
		// a path inside the mount is the volume's, never the layer's.
		"pgvol": append(add("/var/lib/postgresql/data/pgdata", "/var/lib/postgresql/data/pgdata/PG_VERSION"),
			engine.Change{Path: "/var/lib/postgresql/data", Kind: engine.ChangeModified}),
		"trainer": add("/app/out/a", "/app/out/b", "/app/out/c", "/tmp/x", "/tmp/y", "/root/.cache/z", "/etc/hosts.d/q"),
		"unknown": add("/var/lib/redis/dump.rdb"),
		"custom":  add("/srv/app-data/state.json", "/var/lib/mysql/ibdata1"),
	}
}

func TestRecommend(t *testing.T) {
	f := &fake{changes: changes()}
	s := NewService(f, Options{LargeLayer: gb, DataPaths: []string{"/srv/app-data", "/var/lib/mysql"}})
	r, err := s.Recommend(context.Background(), host())
	if err != nil {
		t.Fatal(err)
	}
	type key struct {
		kind      Kind
		container string
		path      string
	}
	var got []key
	for _, rec := range r.Recommendations {
		got = append(got, key{rec.Kind, rec.ContainerID, rec.Path})
	}
	want := []key{ // persistent first, largest layer first, then by name and path
		{Persistent, "db", "/var/lib/postgresql"},
		{Persistent, "custom", "/srv/app-data"},
		{Persistent, "custom", "/var/lib/mysql"}, // configured and built in: once
		{Persistent, "unknown", "/var/lib/redis"},
		{LargeLayer, "huge", ""},
		{LargeLayer, "trainer", ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("recommendations\n got  %v\n want %v", got, want)
	}
	db := r.Recommendations[0]
	if db.Container != "db-name" || db.Project != "shop" || db.WritableLayer != 5000 || db.ImageSize != 100 || db.Recommended != "named volume at /var/lib/postgresql" ||
		!reflect.DeepEqual(db.Written, []Dir{{"/var/lib/postgresql/data", 2}, {"/var/lib/postgresql/x", 1}}) {
		t.Errorf("db: %+v", db)
	}
	tr := r.Recommendations[5]
	if tr.Recommended != "bind mount or dedicated volume for the directories it writes" ||
		!reflect.DeepEqual(tr.Written, []Dir{{"/app/out", 3}, {"/etc/hosts.d", 1}, {"/root/.cache", 1}}) {
		t.Errorf("trainer: %+v", tr)
	}
	if r.Checked != 8 || len(f.asked) != 8 || len(r.Warnings) != 0 {
		t.Errorf("checked %d, asked %v, warnings %v: want every container but the empty one", r.Checked, f.asked, r.Warnings)
	}
	if n := s.LargeLayers(host()); n != 2 {
		t.Errorf("large layers %d, want 2 (huge, trainer)", n)
	}
}

func TestRecommendUnreadableChanges(t *testing.T) {
	f := &fake{fail: map[string]error{"huge": errors.New("no such container")}}
	inv := inventory.Inventory{Images: []inventory.Image{img("small", 100)}, Containers: []inventory.Container{ctr("huge", "small", 4*gb)}}
	r, err := NewService(f, Options{LargeLayer: gb}).Recommend(context.Background(), inv)
	if err != nil || r.Checked != 0 || len(r.Warnings) != 1 || r.Warnings[0] != "container huge-name: changes not read: no such container" {
		t.Fatalf("%+v %v", r, err)
	}
	if len(r.Recommendations) != 1 || r.Recommendations[0].Kind != LargeLayer || len(r.Recommendations[0].Written) != 0 {
		t.Errorf("the size alone still says large: %+v", r.Recommendations)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.fail["huge"] = ctx.Err()
	if _, err := NewService(f, Options{LargeLayer: gb}).Recommend(ctx, inv); !errors.Is(err, context.Canceled) {
		t.Errorf("interrupted: %v, want the cancellation", err)
	}
}

func TestCountDirsKeepsThree(t *testing.T) {
	got := countDirs([]string{"/a/x/1", "/a/x/2", "/b/y/1", "/b/y/2", "/b/y/3", "/c/z/1", "/d/w/1", "/d/w/2", "/x"}, "/")
	if want := []Dir{{"/b/y", 3}, {"/a/x", 2}, {"/d/w", 2}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v (two levels below /, most first, then by path)", got, want)
	}
	got = countDirs([]string{"/a", "/a/x/1", "/a/x/2", "/a/y", "/ab/z", "/b/1"}, "/a")
	if want := []Dir{{"/a/x", 2}, {"/a/y", 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v (one level below /a, /a itself and /ab left out)", got, want)
	}
}

const mb = 1000 * 1000

// model modified a 6.2GB model file of its image: copied whole into its
// writable layer. Directories Docker lists as modified, paths in or
// leading to a mount, added files and files gone since are never sized.
func TestCopyOnWrite(t *testing.T) {
	when := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	model := ctr("model", "small", 8400*mb, "/data")
	f := &fake{
		changes: map[string][]engine.Change{
			"model": slices.Concat(
				modified("/models", "/models/model.bin", "/etc", "/etc/app.conf", "/opt/big.dat", "/opt/link", "/var/gone", "/data/x", "/models/sub"),
				add("/models/sub/new", "/tmp/new"),
				[]engine.Change{{Path: "/usr/share/doc/a", Kind: engine.ChangeDeleted}, {Path: "/usr/share/doc/b", Kind: engine.ChangeDeleted},
					{Path: "/data/y", Kind: engine.ChangeDeleted}}),
			"small": modified("/big.bin"),
			"edge":  modified("/e.bin"),
		},
		files: map[string]engine.PathStat{
			"model:/models/model.bin": {Size: 6200 * mb, Regular: true, ModTime: when},
			"model:/etc/app.conf":     {Size: 100, Regular: true},
			"model:/opt/big.dat":      {Size: 100 * mb, Regular: true}, // exactly the threshold
			"model:/opt/link":         {Size: 900 * mb},                // not a regular file
			"small:/big.bin":          {Size: 40 * mb, Regular: true},
		},
	}
	inv := inventory.Inventory{Images: []inventory.Image{img("small", 100)}, Containers: []inventory.Container{model, ctr("small", "small", 99*mb), ctr("edge", "small", 100*mb)}}
	r, err := NewService(f, Options{LargeLayer: gb, CoWFile: 100 * mb}).Recommend(context.Background(), inv)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Recommendations) != 2 || r.Recommendations[0].Kind != CopyOnWrite || r.Recommendations[1].Kind != LargeLayer {
		t.Fatalf("copy-on-write before the large layer: %+v", r.Recommendations)
	}
	cow := r.Recommendations[0]
	want := []File{{"/models/model.bin", 6200 * mb, when}, {"/opt/big.dat", 100 * mb, time.Time{}}}
	if !reflect.DeepEqual(cow.Files, want) || cow.Recommended != "volume or bind mount for mutable large data" || cow.Deleted != 2 || r.Recommendations[1].Deleted != 2 {
		t.Errorf("cow: %+v", cow)
	}
	wantStats := []string{"model:/models/model.bin", "model:/etc/app.conf", "model:/opt/big.dat", "model:/opt/link", "model:/var/gone",
		"edge:/e.bin"} // a layer exactly at the threshold is examined
	if !reflect.DeepEqual(f.stats, wantStats) || len(r.Warnings) != 0 {
		t.Errorf("stats %v, want %v (small is under the threshold); warnings %v", f.stats, wantStats, r.Warnings)
	}
}

func TestCopyOnWriteLimits(t *testing.T) {
	var many []string
	for i := range MaxStats + 5 {
		many = append(many, fmt.Sprintf("/f/%03d", i))
	}
	f := &fake{changes: map[string][]engine.Change{"c": modified(many...)}, files: map[string]engine.PathStat{"c:/f/000": {Size: gb, Regular: true}},
		statFail: map[string]error{"c:/f/002": errors.New("daemon busy")}}
	inv := inventory.Inventory{Containers: []inventory.Container{ctr("c", "x", 500*mb)}}
	s := NewService(f, Options{LargeLayer: 100 * gb, CoWFile: 100 * mb})
	r, err := s.Recommend(context.Background(), inv)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Recommendations) != 1 || len(r.Recommendations[0].Files) != 1 || len(f.stats) != 3 {
		t.Errorf("a failure stops the container, files found so far kept: %+v, stats %v", r.Recommendations, f.stats)
	}
	if want := []string{"container c-name: 105 modified files; the first 100 checked for copy-on-write",
		"container c-name: copy-on-write check stopped: daemon busy"}; !reflect.DeepEqual(r.Warnings, want) {
		t.Errorf("warnings %q, want %q", r.Warnings, want)
	}

	delete(f.statFail, "c:/f/002")
	f.stats = nil
	if r, _ = s.Recommend(context.Background(), inv); len(f.stats) != MaxStats {
		t.Errorf("%d stats, want %d", len(f.stats), MaxStats)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Recommend(ctx, inv); !errors.Is(err, context.Canceled) {
		t.Errorf("interrupted: %v, want the cancellation", err)
	}
}
