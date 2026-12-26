// Package dockertest is an in-memory Docker for tests: the guide's
// MockDockerClient (06 §38). Docker implements the read-only
// engine.Engine and the deletion contract remover.Remover, as the real
// driver (internal/drivers/docker.Client) does, so GC can run from
// inventory to removal without touching a machine.
//
// Its state stays consistent the way Docker's does: a container removed no
// longer holds its image or volumes, and every change is logged as the
// event Docker logs. Its removals refuse what Docker refuses without force;
// Contract checks that against real Docker in the integration tests.
//
// Only tests import it; bootstrap never wires it.
package dockertest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/remover"
)

var (
	_ engine.Engine   = (*Docker)(nil)
	_ remover.Remover = (*Docker)(nil)
)

// Layer is one image layer: its DiffID and size.
type Layer struct {
	DiffID string
	Size   int64
}

type image struct {
	engine.Image
	layers []Layer
}

type container struct {
	engine.Container
	details engine.ContainerDetails
	changes []engine.Change
	files   map[string]engine.PathStat
}

type volume struct {
	engine.Volume
	size int64
}

// Docker is the in-memory daemon. The zero value is not usable: call New.
// It is safe for concurrent use.
type Docker struct {
	mu         sync.Mutex
	info       engine.DaemonInfo
	images     []*image
	containers []*container
	volumes    []*volume
	networks   []engine.Network
	cache      []engine.CacheRecord
	events     []engine.Event
	notify     chan struct{}      // closed at the next event (WatchEvents)
	fail       map[string][]error // the next removals naming it fail with these, in turn
	down       error              // every call fails with it
	seq        int                // for anonymous volume names
	before     func(id string)    // called at the start of each removal
}

// New returns an empty daemon. Its address is not a Unix socket, so
// nothing measures a local data root.
func New() *Docker {
	return &Docker{
		info: engine.DaemonInfo{ID: "dockertest", Host: "dockertest://", ServerVersion: "29.2.1", APIVersion: "1.52", MaxAPIVersion: "1.52",
			OS: "Docker Engine (dockertest)", OSType: "linux", Architecture: "x86_64", StorageDriver: "overlay2", DataRoot: "/var/lib/docker"},
		fail: map[string][]error{},
	}
}

// emit logs an event now. Callers hold mu.
func (d *Docker) emit(typ, action, actor string) {
	d.events = append(d.events, engine.Event{Type: typ, Action: action, ActorID: actor, Time: time.Now()})
	d.signal()
}

// signal wakes the event watchers. Callers hold mu.
func (d *Docker) signal() {
	if d.notify != nil {
		close(d.notify)
		d.notify = nil
	}
}

// Emit logs ev, as the daemon would on something no other method does
// (a container start, a volume mount...); a zero Time is now. Events must
// come in time order.
func (d *Docker) Emit(ev engine.Event) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	d.events = append(d.events, ev)
	d.signal()
}

// AddImage adds an image made of layers, bottom first. A zero Size is the
// layers' total.
func (d *Docker) AddImage(img engine.Image, layers ...Layer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if img.Size == 0 {
		for _, l := range layers {
			img.Size += l.Size
		}
	}
	d.images = append(d.images, &image{Image: img, layers: layers})
	for range img.RepoTags {
		d.emit("image", "tag", img.ID)
	}
}

// AddContainer adds a container. Named volumes it mounts that don't exist
// are created, as Docker does; a volume mount without a name gets an
// anonymous volume.
func (d *Docker) AddContainer(c engine.Container, details engine.ContainerDetails) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c.Mounts = slices.Clone(c.Mounts)
	for i, m := range c.Mounts {
		if m.Type != engine.MountVolume {
			continue
		}
		if m.Name == "" {
			d.seq++
			c.Mounts[i].Name = fmt.Sprintf("%064x", d.seq)
		}
		if d.volume(c.Mounts[i].Name) < 0 {
			d.volumes = append(d.volumes, &volume{Volume: engine.Volume{Name: c.Mounts[i].Name, Driver: "local", Scope: "local", CreatedAt: time.Now()}})
			d.emit("volume", "create", c.Mounts[i].Name)
		}
	}
	d.containers = append(d.containers, &container{Container: c, details: details})
	d.emit("container", "create", c.ID)
	if c.State == "running" {
		d.emit("container", "start", c.ID)
	}
}

// SetState changes a container's state ("running", "exited"...), as
// starting or stopping it does.
func (d *Docker) SetState(id, state string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	i := d.container(id)
	if i < 0 {
		panic("dockertest: no container " + id)
	}
	d.containers[i].State = state
	if state == "running" {
		d.emit("container", "start", id)
	} else {
		d.emit("container", "die", id)
	}
}

// AddVolume adds a volume holding size bytes.
func (d *Docker) AddVolume(v engine.Volume, size int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.volumes = append(d.volumes, &volume{Volume: v, size: size})
	d.emit("volume", "create", v.Name)
}

// AddNetwork adds a network.
func (d *Docker) AddNetwork(n engine.Network) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.networks = append(d.networks, n)
}

// AddCache adds a build cache record.
func (d *Docker) AddCache(r engine.CacheRecord) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cache = append(d.cache, r)
}

// Fail makes the next removals naming id (an image or container ID, a
// volume name, a build cache ID) fail with errs, one call each, before
// anything is checked or removed. Wrap engine.ErrTransient for a failure
// worth retrying.
func (d *Docker) Fail(id string, errs ...error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fail[id] = append(d.fail[id], errs...)
}

// Unavailable makes every call but Close fail with err, as a daemon that
// stopped answering; nil makes it answer again. Wrap engine.ErrUnavailable
// (or engine.ErrTransient) as the real driver does.
func (d *Docker) Unavailable(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down = err
	d.signal()
}

// BeforeRemove calls f with the resource named at the start of every
// removal, before anything is checked, without holding the daemon: f may
// change it (start a container, add one using an image...), as someone
// else could right before Orca's call.
func (d *Docker) BeforeRemove(f func(id string)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.before = f
}

// removing runs the BeforeRemove hook, then locks the daemon. Callers
// unlock it.
func (d *Docker) removing(id string) {
	d.mu.Lock()
	f := d.before
	d.mu.Unlock()
	if f != nil {
		f(id)
	}
	d.mu.Lock()
}

func (d *Docker) image(id string) int {
	return slices.IndexFunc(d.images, func(i *image) bool { return i.ID == id })
}

func (d *Docker) container(id string) int {
	return slices.IndexFunc(d.containers, func(c *container) bool { return c.ID == id })
}

func (d *Docker) volume(name string) int {
	return slices.IndexFunc(d.volumes, func(v *volume) bool { return v.Name == name })
}

func (d *Docker) mounting(name string) []*container {
	var out []*container
	for _, c := range d.containers {
		if slices.ContainsFunc(c.Mounts, func(m engine.Mount) bool { return m.Type == engine.MountVolume && m.Name == name }) {
			out = append(out, c)
		}
	}
	return out
}

// layerUsers counts, by DiffID, the images holding each layer.
func (d *Docker) layerUsers() map[string]int {
	n := map[string]int{}
	for _, img := range d.images {
		for _, l := range img.layers {
			n[l.DiffID]++
		}
	}
	return n
}

// imagesSize is the size of every layer, each counted once.
func (d *Docker) imagesSize() int64 {
	seen := map[string]bool{}
	var total int64
	for _, img := range d.images {
		for _, l := range img.layers {
			if !seen[l.DiffID] {
				seen[l.DiffID] = true
				total += l.Size
			}
		}
	}
	return total
}

func (d *Docker) Info(context.Context) (engine.DaemonInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return engine.DaemonInfo{}, d.down
	}
	info := d.info
	info.Containers, info.Images, info.SystemTime = len(d.containers), len(d.images), time.Now()
	for _, c := range d.containers {
		switch c.State {
		case "running":
			info.Running++
		case "paused":
			info.Paused++
		default:
			info.Stopped++
		}
	}
	return info, nil
}

func (d *Docker) Containers(_ context.Context, withSize bool) ([]engine.Container, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return nil, d.down
	}
	out := make([]engine.Container, 0, len(d.containers))
	for _, c := range d.containers {
		ct := c.Container
		ct.Labels, ct.Mounts, ct.Networks = maps.Clone(ct.Labels), slices.Clone(ct.Mounts), slices.Clone(ct.Networks)
		if !withSize {
			ct.SizeRw, ct.SizeRootFs = -1, -1
		}
		out = append(out, ct)
	}
	return out, nil
}

// Images lists the images; SharedSize is the part of each in layers other
// images hold too, as Docker computes it.
func (d *Docker) Images(context.Context) ([]engine.Image, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return nil, d.down
	}
	users := d.layerUsers()
	out := make([]engine.Image, 0, len(d.images))
	for _, img := range d.images {
		im := img.Image
		im.RepoTags, im.RepoDigests, im.Labels = slices.Clone(im.RepoTags), slices.Clone(im.RepoDigests), maps.Clone(im.Labels)
		im.SharedSize = 0
		for _, l := range img.layers {
			if users[l.DiffID] > 1 {
				im.SharedSize += l.Size
			}
		}
		out = append(out, im)
	}
	return out, nil
}

func (d *Docker) ImageLayers(_ context.Context, id string) (engine.ImageLayers, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return engine.ImageLayers{}, d.down
	}
	i := d.image(id)
	if i < 0 {
		return engine.ImageLayers{}, fmt.Errorf("inspect image %s: %w", id, engine.ErrNotFound)
	}
	l := engine.ImageLayers{ImageID: id, RootFSType: "layers", StorageDriver: d.info.StorageDriver}
	for _, layer := range d.images[i].layers {
		l.DiffIDs = append(l.DiffIDs, layer.DiffID)
	}
	return l, nil
}

// ImageHistory has one build step per layer.
func (d *Docker) ImageHistory(_ context.Context, id string) ([]int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return nil, d.down
	}
	i := d.image(id)
	if i < 0 {
		return nil, fmt.Errorf("image history %s: %w", id, engine.ErrNotFound)
	}
	sizes := make([]int64, 0, len(d.images[i].layers))
	for _, l := range d.images[i].layers {
		sizes = append(sizes, l.Size)
	}
	return sizes, nil
}

// SetChanges sets what a container changed in its writable layer.
func (d *Docker) SetChanges(id string, changes ...engine.Change) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.containers[d.container(id)].changes = changes
}

// SetFile makes ContainerStat describe path in container id.
func (d *Docker) SetFile(id, path string, st engine.PathStat) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.containers[d.container(id)]
	if c.files == nil {
		c.files = map[string]engine.PathStat{}
	}
	c.files[path] = st
}

func (d *Docker) ContainerStat(_ context.Context, id, path string) (engine.PathStat, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return engine.PathStat{}, d.down
	}
	i := d.container(id)
	if i < 0 {
		return engine.PathStat{}, fmt.Errorf("stat %s in container %s: %w", path, id, engine.ErrNotFound)
	}
	st, ok := d.containers[i].files[path]
	if !ok {
		return engine.PathStat{}, fmt.Errorf("stat %s in container %s: %w", path, id, engine.ErrNotFound)
	}
	return st, nil
}

func (d *Docker) ContainerChanges(_ context.Context, id string) ([]engine.Change, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return nil, d.down
	}
	i := d.container(id)
	if i < 0 {
		return nil, fmt.Errorf("container changes %s: %w", id, engine.ErrNotFound)
	}
	return slices.Clone(d.containers[i].changes), nil
}

func (d *Docker) ContainerDetails(_ context.Context, id string) (engine.ContainerDetails, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return engine.ContainerDetails{}, d.down
	}
	i := d.container(id)
	if i < 0 {
		return engine.ContainerDetails{}, fmt.Errorf("inspect container %s: %w", id, engine.ErrNotFound)
	}
	det := d.containers[i].details
	det.ImageID = d.containers[i].ImageID
	det.LogOptions = maps.Clone(det.LogOptions)
	return det, nil
}

func (d *Docker) Volumes(context.Context) ([]engine.Volume, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return nil, d.down
	}
	out := make([]engine.Volume, 0, len(d.volumes))
	for _, v := range d.volumes {
		vol := v.Volume
		vol.Labels, vol.Options = maps.Clone(vol.Labels), maps.Clone(vol.Options)
		out = append(out, vol)
	}
	return out, nil
}

// VolumeUsage counts the containers mounting each volume, in any state.
func (d *Docker) VolumeUsage(context.Context) (map[string]engine.VolumeUsage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return nil, d.down
	}
	out := make(map[string]engine.VolumeUsage, len(d.volumes))
	for _, v := range d.volumes {
		out[v.Name] = engine.VolumeUsage{Size: v.size, RefCount: int64(len(d.mounting(v.Name)))}
	}
	return out, nil
}

func (d *Docker) Networks(context.Context) ([]engine.Network, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return nil, d.down
	}
	return slices.Clone(d.networks), nil
}

func (d *Docker) BuildCache(context.Context) ([]engine.CacheRecord, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return nil, d.down
	}
	return slices.Clone(d.cache), nil
}

func (d *Docker) DiskUsage(context.Context) (engine.DiskUsage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return engine.DiskUsage{}, d.down
	}
	u := engine.DiskUsage{ImagesSize: d.imagesSize()}
	for _, c := range d.containers {
		u.ContainersSize += max(c.SizeRw, 0)
	}
	for _, r := range d.cache {
		u.BuildCacheSize += r.Size
	}
	return u, nil
}

func (d *Docker) ImagesSize(context.Context) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return 0, d.down
	}
	return d.imagesSize(), nil
}

// Events returns the events logged between since and until, oldest first.
func (d *Docker) Events(_ context.Context, since, until time.Time) ([]engine.Event, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return nil, d.down
	}
	var out []engine.Event
	for _, ev := range d.events {
		if !ev.Time.Before(since) && !ev.Time.After(until) {
			out = append(out, ev)
		}
	}
	return out, nil
}

// WatchEvents replays the events logged from since (zero: none), then
// waits for new ones, until ctx is done or the daemon is unavailable.
func (d *Docker) WatchEvents(ctx context.Context, since time.Time, handle func(engine.Event)) error {
	d.mu.Lock()
	next := len(d.events)
	if !since.IsZero() {
		next = 0
		for next < len(d.events) && d.events[next].Time.Before(since) {
			next++
		}
	}
	d.mu.Unlock()
	for {
		d.mu.Lock()
		if d.down != nil {
			err := d.down
			d.mu.Unlock()
			return err
		}
		evs := slices.Clone(d.events[next:])
		next = len(d.events)
		if d.notify == nil {
			d.notify = make(chan struct{})
		}
		wait := d.notify
		d.mu.Unlock()
		for _, ev := range evs {
			handle(ev)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-wait:
		}
	}
}

func (d *Docker) Close() error { return nil }

// failure returns the daemon's error or the next one injected for id.
// Callers hold mu.
func (d *Docker) failure(id string) error {
	if d.down != nil {
		return d.down
	}
	if errs := d.fail[id]; len(errs) > 0 {
		d.fail[id] = errs[1:]
		return errs[0]
	}
	return nil
}

// RemoveImage removes the image with this exact ID and all its tags. It
// refuses a tag or anything but an ID, an image a container uses (in any
// state) and an image another one is built on.
func (d *Docker) RemoveImage(_ context.Context, id string) error {
	d.removing(id)
	defer d.mu.Unlock()
	if err := d.failure(id); err != nil {
		return err
	}
	i := d.image(id)
	if i < 0 {
		for _, img := range d.images {
			if slices.Contains(img.RepoTags, id) || slices.Contains(img.RepoDigests, id) {
				return fmt.Errorf("image %s: Docker resolves it to image %s; refusing anything but an exact ID", id, img.ID)
			}
		}
		return fmt.Errorf("inspect image %s: %w", id, engine.ErrNotFound)
	}
	for _, c := range d.containers {
		if c.ImageID == id {
			return fmt.Errorf("remove image %s: conflict: unable to delete %s (must be forced) - image is being used by container %s", id, id, c.ID)
		}
	}
	for _, img := range d.images {
		if img.ParentID == id {
			return fmt.Errorf("remove image %s: conflict: unable to delete %s (cannot be forced) - image has dependent child images", id, id)
		}
	}
	for range d.images[i].RepoTags {
		d.emit("image", "untag", id)
	}
	d.images = slices.Delete(d.images, i, i+1)
	d.emit("image", "delete", id)
	return nil
}

// RemoveContainer removes a container that is not running, paused or
// restarting; its volumes stay.
func (d *Docker) RemoveContainer(_ context.Context, id string) error {
	d.removing(id)
	defer d.mu.Unlock()
	if err := d.failure(id); err != nil {
		return err
	}
	i := d.container(id)
	if i < 0 {
		return fmt.Errorf("remove container %s: %w", id, engine.ErrNotFound)
	}
	switch s := d.containers[i].State; s {
	case "running", "paused", "restarting":
		return fmt.Errorf("remove container %s: cannot remove container: container is %s: stop the container before removing or force remove", id, s)
	}
	d.containers = slices.Delete(d.containers, i, i+1)
	d.emit("container", "destroy", id)
	return nil
}

// RemoveVolume removes a volume no container mounts, in any state.
func (d *Docker) RemoveVolume(_ context.Context, name string) error {
	d.removing(name)
	defer d.mu.Unlock()
	if err := d.failure(name); err != nil {
		return err
	}
	i := d.volume(name)
	if i < 0 {
		return fmt.Errorf("remove volume %s: %w", name, engine.ErrNotFound)
	}
	if users := d.mounting(name); len(users) > 0 {
		return fmt.Errorf("remove volume %s: volume is in use - [%s]", name, users[0].ID)
	}
	d.volumes = slices.Delete(d.volumes, i, i+1)
	d.emit("volume", "destroy", name)
	return nil
}

// RemoveBuildCache removes a record not in use and returns its size, as
// the builder reports it reclaimed.
func (d *Docker) RemoveBuildCache(_ context.Context, id string) (int64, error) {
	d.removing(id)
	defer d.mu.Unlock()
	if err := d.failure(id); err != nil {
		return 0, err
	}
	i := slices.IndexFunc(d.cache, func(r engine.CacheRecord) bool { return r.ID == id })
	if i < 0 {
		return 0, fmt.Errorf("build cache %s: %w", id, engine.ErrNotFound)
	}
	if d.cache[i].InUse {
		return 0, fmt.Errorf("remove build cache %s: the builder kept it (in use?)", id)
	}
	size := d.cache[i].Size
	d.cache = slices.Delete(d.cache, i, i+1)
	d.emit("builder", "prune", id)
	return size, nil
}
