package dockertest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/remover"
)

// Fixture makes the contract's resources on a Docker, real or in memory.
// Each method fails the test if it can't, and leaves cleanup to t.
type Fixture interface {
	// Image makes a new image, tagged with tags, that a container can run,
	// and returns its ID.
	Image(t *testing.T, tags ...string) string
	// Child makes a new image one layer on top of parent (built on it),
	// tagged tag, and returns its ID.
	Child(t *testing.T, parent, tag string) string
	// Container makes a container of image, running or never started,
	// mounting the named volumes ("name:/path"), and returns its ID.
	Container(t *testing.T, name, image string, running bool, volumes ...string) string
	// Volume makes a local volume.
	Volume(t *testing.T, name string)
	// CacheRecord makes a build cache record nothing uses, and returns its
	// ID.
	CacheRecord(t *testing.T) string
}

// Contract checks that e and r read and remove as Docker 29 does: what the
// lists report, what a removal without force refuses, that a removal takes
// the resource and only it, is logged as an event, and that removing it
// again is engine.ErrNotFound. It runs against Docker (the integration
// tests) and against the in-memory Docker, so that the two can't drift
// apart. Every name it makes starts with prefix.
func Contract(t *testing.T, e engine.Engine, r remover.Remover, f Fixture, prefix string) {
	t.Helper()
	ctx := context.Background()
	tags := []string{prefix + "-a:1", prefix + "-b:1"} // two repositories
	img := f.Image(t, tags...)
	imgRun := f.Image(t, prefix+"-r:1")
	vol := prefix + "-v"
	f.Volume(t, vol)
	run := f.Container(t, prefix+"-run", imgRun, true)
	stopped := f.Container(t, prefix+"-c", img, false, vol+":/data")

	// The lists.
	cs := containers(t, e)
	if c := cs[run]; c.Name != prefix+"-run" || c.State != "running" || c.ImageID != imgRun {
		t.Errorf("running container: %+v", c)
	}
	if c := cs[stopped]; c.State != "created" || c.ImageID != img || !mounts(c, vol) {
		t.Errorf("stopped container: %+v", c)
	}
	if got := tagsOf(t, e, img); !slices.Equal(got, tags) {
		t.Errorf("image tags %v, want %v", got, tags)
	}
	usage, err := e.VolumeUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := usage[vol]; !ok || u.RefCount != 1 {
		t.Errorf("volume usage %+v (listed: %v), want 1 container", u, ok)
	}

	// Refused without force: nothing changes.
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || errors.Is(err, engine.ErrNotFound) {
			t.Errorf("%s: %v, want a refusal", what, err)
		}
	}
	refused("a running container", r.RemoveContainer(ctx, run))
	refused("the image of a running container", r.RemoveImage(ctx, imgRun))
	refused("the image of a stopped container", r.RemoveImage(ctx, img))
	refused("an image by tag", r.RemoveImage(ctx, tags[0]))
	refused("a volume a stopped container mounts", r.RemoveVolume(ctx, vol))
	if c, ok := containers(t, e)[run]; !ok || c.State != "running" {
		t.Errorf("after the refusals, the running container: %+v (listed: %v)", c, ok)
	}
	if got := tagsOf(t, e, img); !slices.Equal(got, tags) {
		t.Errorf("after the refusals, image tags %v, want %v: nothing may be untagged", got, tags)
	}

	// Removed, once.
	notFound := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("%s: %v, want engine.ErrNotFound", what, err)
		}
	}
	since := daemonNow(t, e)
	if err := r.RemoveContainer(ctx, stopped); err != nil {
		t.Fatalf("remove the stopped container: %v", err)
	}
	if _, ok := containers(t, e)[stopped]; ok {
		t.Error("the container is still listed")
	}
	_, err = e.ContainerDetails(ctx, stopped)
	notFound("inspecting the removed container", err)
	notFound("removing the container again", r.RemoveContainer(ctx, stopped))
	if !hasVolume(t, e, vol) {
		t.Error("the container's volume went with it")
	}

	if err := r.RemoveVolume(ctx, vol); err != nil {
		t.Fatalf("remove the volume: %v", err)
	}
	if hasVolume(t, e, vol) {
		t.Error("the volume is still listed")
	}
	notFound("removing the volume again", r.RemoveVolume(ctx, vol))

	if err := r.RemoveImage(ctx, img); err != nil {
		t.Fatalf("remove the image: %v", err)
	}
	_, err = e.ImageLayers(ctx, img)
	notFound("inspecting the removed image", err)
	if tagsOf(t, e, img) != nil {
		t.Error("the image is still listed")
	}
	notFound("removing the image again", r.RemoveImage(ctx, img))
	if _, ok := containers(t, e)[run]; !ok || tagsOf(t, e, imgRun) == nil {
		t.Error("a removal took the running container or its image")
	}

	// An image another is built on, and the child. The classic store
	// refuses the parent while the child exists, so the two go top first:
	// Docker lists the layers it deletes with the image, and they are no
	// other image. The containerd image store keeps no parent records: the
	// parent goes first, and the child still holds the layers they share.
	parent := f.Image(t, prefix+"-p:1")
	child := f.Child(t, parent, prefix+"-l:1")
	info, err := e.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	order := []string{child, parent}
	if info.ContainerdImageStore() {
		order = []string{parent, child}
	} else {
		refused("an image another is built on", r.RemoveImage(ctx, parent))
	}
	for _, id := range order {
		if err := r.RemoveImage(ctx, id); err != nil {
			t.Fatalf("remove image %s: %v", id, err)
		}
		if tagsOf(t, e, id) != nil {
			t.Errorf("image %s is still listed", id)
		}
	}

	id := f.CacheRecord(t)
	if freed, err := r.RemoveBuildCache(ctx, id); err != nil || freed < 0 {
		t.Fatalf("remove build cache %s: %d bytes, %v", id, freed, err)
	}
	recs, err := e.BuildCache(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(recs, func(r engine.CacheRecord) bool { return r.ID == id }) {
		t.Error("the build cache record is still listed")
	}
	_, err = r.RemoveBuildCache(ctx, id)
	notFound("removing the build cache record again", err)

	// Each removal is logged.
	evs, err := e.Events(ctx, since, daemonNow(t, e))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []engine.Event{{Type: "container", Action: "destroy", ActorID: stopped},
		{Type: "volume", Action: "destroy", ActorID: vol}, {Type: "image", Action: "delete", ActorID: img}} {
		if !slices.ContainsFunc(evs, func(ev engine.Event) bool {
			return ev.Type == want.Type && ev.Action == want.Action && ev.ActorID == want.ActorID
		}) {
			t.Errorf("no %s %s event for %s in %+v", want.Type, want.Action, want.ActorID, evs)
		}
	}
}

func containers(t *testing.T, e engine.Engine) map[string]engine.Container {
	t.Helper()
	cs, err := e.Containers(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]engine.Container, len(cs))
	for _, c := range cs {
		out[c.ID] = c
	}
	return out
}

func mounts(c engine.Container, vol string) bool {
	return slices.ContainsFunc(c.Mounts, func(m engine.Mount) bool { return m.Type == engine.MountVolume && m.Name == vol })
}

// tagsOf returns the image's tags, sorted; nil if it is not listed.
func tagsOf(t *testing.T, e engine.Engine, id string) []string {
	t.Helper()
	imgs, err := e.Images(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, img := range imgs {
		if img.ID == id {
			return append([]string{}, slices.Sorted(slices.Values(img.RepoTags))...) // not nil when untagged
		}
	}
	return nil
}

func hasVolume(t *testing.T, e engine.Engine, name string) bool {
	t.Helper()
	vs, err := e.Volumes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(vs, func(v engine.Volume) bool { return v.Name == name })
}

// daemonNow is the daemon's clock, for an events window.
func daemonNow(t *testing.T, e engine.Engine) time.Time {
	t.Helper()
	info, err := e.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return info.SystemTime
}
