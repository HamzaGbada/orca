package dockertest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

// memFixture makes the contract's resources in memory.
type memFixture struct {
	d      *Docker
	n      int
	layers map[string][]Layer // by image ID
}

func (f *memFixture) id() string { f.n++; return fmt.Sprintf("sha256:%064x", f.n) }

func (f *memFixture) Image(_ *testing.T, tags ...string) string {
	id := f.id()
	f.layers[id] = []Layer{{DiffID: "diff-" + id, Size: 1 << 20}}
	f.d.AddImage(engine.Image{ID: id, RepoTags: tags, CreatedAt: time.Now()}, f.layers[id]...)
	return id
}

func (f *memFixture) Child(_ *testing.T, parent, tag string) string {
	id := f.id()
	f.layers[id] = append(slices.Clone(f.layers[parent]), Layer{DiffID: "diff-" + id, Size: 10})
	f.d.AddImage(engine.Image{ID: id, ParentID: parent, RepoTags: []string{tag}, CreatedAt: time.Now()}, f.layers[id]...)
	return id
}

func (f *memFixture) Container(_ *testing.T, name, image string, running bool, volumes ...string) string {
	id := strings.TrimPrefix(f.id(), "sha256:")
	c := engine.Container{ID: id, Name: name, ImageID: image, State: "created", CreatedAt: time.Now()}
	if running {
		c.State = "running"
	}
	for _, v := range volumes {
		name, dest, _ := strings.Cut(v, ":")
		c.Mounts = append(c.Mounts, engine.Mount{Type: engine.MountVolume, Name: name, Destination: dest})
	}
	f.d.AddContainer(c, engine.ContainerDetails{})
	return id
}

func (f *memFixture) Volume(_ *testing.T, name string) {
	f.d.AddVolume(engine.Volume{Name: name, Driver: "local", Scope: "local"}, 0)
}

func (f *memFixture) CacheRecord(*testing.T) string {
	id := f.id()
	f.d.AddCache(engine.CacheRecord{ID: id, Type: "regular", Size: 100})
	return id
}

func TestContract(t *testing.T) {
	d := New()
	Contract(t, d, d, &memFixture{d: d, layers: map[string][]Layer{}}, "contract")
}

func TestImages(t *testing.T) {
	d := New()
	d.AddImage(engine.Image{ID: "base"}, Layer{"l1", 100})
	d.AddImage(engine.Image{ID: "app", ParentID: "base"}, Layer{"l1", 100}, Layer{"l2", 50})
	imgs, _ := d.Images(context.Background())
	if imgs[0].Size != 100 || imgs[0].SharedSize != 100 || imgs[1].Size != 150 || imgs[1].SharedSize != 100 {
		t.Errorf("sizes %+v", imgs)
	}
	if n, _ := d.ImagesSize(context.Background()); n != 150 {
		t.Errorf("images size %d, want 150: each layer once", n)
	}
	if h, _ := d.ImageHistory(context.Background(), "app"); len(h) != 2 || h[1] != 50 {
		t.Errorf("history %v", h)
	}
	if err := d.RemoveImage(context.Background(), "base"); err == nil || !strings.Contains(err.Error(), "dependent child images") {
		t.Errorf("parent image: %v", err)
	}
	if err := d.RemoveImage(context.Background(), "app"); err != nil {
		t.Fatal(err)
	}
	imgs, _ = d.Images(context.Background())
	if len(imgs) != 1 || imgs[0].SharedSize != 0 {
		t.Errorf("after removing app: %+v", imgs)
	}
	if err := d.RemoveImage(context.Background(), "base"); err != nil {
		t.Errorf("parent without its child: %v", err)
	}
}

func TestContainers(t *testing.T) {
	d := New()
	mounts := []engine.Mount{{Type: engine.MountVolume, Name: "data"}, {Type: engine.MountVolume}, {Type: engine.MountBind, Source: "/srv"}}
	d.AddContainer(engine.Container{ID: "c1", State: "running", SizeRw: 10, Mounts: mounts}, engine.ContainerDetails{RestartPolicy: "always"})
	if mounts[1].Name != "" {
		t.Errorf("the caller's mounts were changed: %+v", mounts)
	}
	vols, _ := d.Volumes(context.Background())
	if len(vols) != 2 || vols[0].Name != "data" || len(vols[1].Name) != 64 {
		t.Errorf("volumes made for the mounts: %+v", vols)
	}
	if cs, _ := d.Containers(context.Background(), false); cs[0].SizeRw != -1 || cs[0].Mounts[1].Name != vols[1].Name {
		t.Errorf("without sizes: %+v", cs[0])
	}
	if cs, _ := d.Containers(context.Background(), true); cs[0].SizeRw != 10 {
		t.Errorf("with sizes: %+v", cs[0])
	}
	if det, _ := d.ContainerDetails(context.Background(), "c1"); det.RestartPolicy != "always" {
		t.Errorf("details %+v", det)
	}
	if u, _ := d.DiskUsage(context.Background()); u.ContainersSize != 10 {
		t.Errorf("disk usage %+v", u)
	}
	for _, s := range []string{"paused", "restarting"} {
		d.SetState("c1", s)
		if err := d.RemoveContainer(context.Background(), "c1"); err == nil || !strings.Contains(err.Error(), "container is "+s) {
			t.Errorf("%s: %v", s, err)
		}
	}
	since := time.Now()
	d.SetState("c1", "exited")
	if info, _ := d.Info(context.Background()); info.Containers != 1 || info.Stopped != 1 || info.Running != 0 {
		t.Errorf("info %+v", info)
	}
	if err := d.RemoveContainer(context.Background(), "c1"); err != nil {
		t.Fatal(err)
	}
	evs, _ := d.Events(context.Background(), since, time.Now())
	if len(evs) != 2 || evs[0].Action != "die" || evs[1].Action != "destroy" {
		t.Errorf("events %+v", evs)
	}
	if u, _ := d.VolumeUsage(context.Background()); u["data"].RefCount != 0 {
		t.Errorf("usage after the container went: %+v", u)
	}
}

func TestBuildCacheInUse(t *testing.T) {
	d := New()
	d.AddCache(engine.CacheRecord{ID: "r1", InUse: true, Size: 7})
	if _, err := d.RemoveBuildCache(context.Background(), "r1"); err == nil || errors.Is(err, engine.ErrNotFound) {
		t.Errorf("in use: %v", err)
	}
	if u, _ := d.DiskUsage(context.Background()); u.BuildCacheSize != 7 {
		t.Errorf("disk usage %+v", u)
	}
}

func TestFail(t *testing.T) {
	d := New()
	d.AddVolume(engine.Volume{Name: "v"}, 5)
	busy := fmt.Errorf("%w: device or resource busy", engine.ErrTransient)
	d.Fail("v", busy, errors.New("permission denied"))
	if err := d.RemoveVolume(context.Background(), "v"); !errors.Is(err, engine.ErrTransient) {
		t.Errorf("first call: %v", err)
	}
	if err := d.RemoveVolume(context.Background(), "v"); err == nil || errors.Is(err, engine.ErrTransient) {
		t.Errorf("second call: %v", err)
	}
	if err := d.RemoveVolume(context.Background(), "v"); err != nil {
		t.Errorf("third call: %v", err)
	}
}

func TestUnavailable(t *testing.T) {
	d := New()
	d.AddVolume(engine.Volume{Name: "v"}, 0)
	down := fmt.Errorf("%w: Cannot connect to the Docker daemon", engine.ErrUnavailable)
	d.Unavailable(down)
	ctx := context.Background()
	calls := map[string]error{"RemoveVolume": d.RemoveVolume(ctx, "v"), "RemoveImage": d.RemoveImage(ctx, "i"), "RemoveContainer": d.RemoveContainer(ctx, "c")}
	_, calls["RemoveBuildCache"] = d.RemoveBuildCache(ctx, "r")
	_, calls["Info"] = d.Info(ctx)
	_, calls["Containers"] = d.Containers(ctx, false)
	_, calls["Images"] = d.Images(ctx)
	_, calls["ImageLayers"] = d.ImageLayers(ctx, "i")
	_, calls["ImageHistory"] = d.ImageHistory(ctx, "i")
	_, calls["ContainerDetails"] = d.ContainerDetails(ctx, "c")
	_, calls["ContainerChanges"] = d.ContainerChanges(ctx, "c")
	_, calls["ContainerStat"] = d.ContainerStat(ctx, "c", "/f")
	_, calls["Volumes"] = d.Volumes(ctx)
	_, calls["VolumeUsage"] = d.VolumeUsage(ctx)
	_, calls["Networks"] = d.Networks(ctx)
	_, calls["BuildCache"] = d.BuildCache(ctx)
	_, calls["DiskUsage"] = d.DiskUsage(ctx)
	_, calls["ImagesSize"] = d.ImagesSize(ctx)
	_, calls["Events"] = d.Events(ctx, time.Time{}, time.Now())
	for name, err := range calls {
		if !errors.Is(err, engine.ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	d.Unavailable(nil)
	if vs, err := d.Volumes(ctx); err != nil || len(vs) != 1 {
		t.Errorf("answering again: %v %v", vs, err)
	}
}

func TestReadsAreCopies(t *testing.T) {
	d := New()
	d.AddImage(engine.Image{ID: "i", RepoTags: []string{"a:1"}, Labels: map[string]string{"k": "v"}})
	imgs, _ := d.Images(context.Background())
	imgs[0].RepoTags[0], imgs[0].Labels["k"] = "changed", "changed"
	imgs, _ = d.Images(context.Background())
	if imgs[0].RepoTags[0] != "a:1" || imgs[0].Labels["k"] != "v" {
		t.Errorf("a caller changed the daemon's state: %+v", imgs[0])
	}
}

func TestBeforeRemove(t *testing.T) {
	d := New()
	d.AddImage(engine.Image{ID: "i"})
	d.AddVolume(engine.Volume{Name: "v"}, 0)
	var seen []string
	d.BeforeRemove(func(id string) {
		seen = append(seen, id)
		if id == "i" { // a container now uses the image: Docker refuses
			d.AddContainer(engine.Container{ID: "late", ImageID: "i", State: "created"}, engine.ContainerDetails{})
		}
	})
	if err := d.RemoveImage(context.Background(), "i"); err == nil || !strings.Contains(err.Error(), "being used by container late") {
		t.Errorf("image used since: %v", err)
	}
	if err := d.RemoveVolume(context.Background(), "v"); err != nil {
		t.Error(err)
	}
	if len(seen) != 2 || seen[0] != "i" || seen[1] != "v" {
		t.Errorf("hook saw %v", seen)
	}
}
