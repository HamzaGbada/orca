package usage

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

// Source is what the watcher reads from the engine.
type Source interface {
	Info(ctx context.Context) (engine.DaemonInfo, error)
	Events(ctx context.Context, since, until time.Time) ([]engine.Event, error)
	WatchEvents(ctx context.Context, since time.Time, handle func(engine.Event)) error
	ContainerDetails(ctx context.Context, containerID string) (engine.ContainerDetails, error)
}

// early are the events that may take disk space at once: each asks for an
// early disk check (Watcher's wake).
var early = map[string]bool{
	"image pull": true, "image load": true, "image import": true, "image create": true, "image tag": true,
	"container create": true, "volume create": true,
}

// Watcher records usage from the Docker event stream into a Memory.
type Watcher struct {
	src   Source
	save  func([]byte) error
	log   *slog.Logger
	wake  chan<- struct{} // nil: no early disk checks
	retry time.Duration   // before watching a lost stream again

	// OnUse, when set before Run, is told of each use recorded: kind
	// "image" (a container start; name is the image as the container
	// names it) or "volume" (a mount).
	OnUse func(kind, id, name string, t time.Time)

	mu     sync.Mutex
	mem    Memory
	images map[string]string // container ID -> image ID, from its events
	dirty  bool              // changed since the last save
}

// NewWatcher continues mem. save writes the memory file; wake, when not
// nil, is sent to (never blocking) on an event that may take disk space
// and when events may have been missed.
func NewWatcher(src Source, mem Memory, save func([]byte) error, log *slog.Logger, wake chan<- struct{}) *Watcher {
	if mem.Images == nil {
		mem.Images = map[string]Record{}
	}
	if mem.Volumes == nil {
		mem.Volumes = map[string]Record{}
	}
	mem.Version = version
	return &Watcher{src: src, save: save, log: log, wake: wake, retry: 5 * time.Second, mem: mem, images: map[string]string{}}
}

// Run records usage until ctx is done. A lost stream is logged, a disk
// check asked for (what happened meanwhile may be replayed only in part),
// and the stream watched again from the last event recorded.
func (w *Watcher) Run(ctx context.Context) {
	for {
		err := w.watch(ctx)
		if ctx.Err() != nil {
			return
		}
		w.log.Warn("docker events lost; watching again", "error", err, "in", w.retry.String())
		w.poke()
		t := time.NewTimer(w.retry)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// watch replays the events after the last one recorded (the daemon keeps
// only its last EventHistory) up to now, then follows the stream after
// now: each event once, though several may share a time.
func (w *Watcher) watch(ctx context.Context) error {
	info, err := w.src.Info(ctx)
	if err != nil {
		return err
	}
	now := info.SystemTime
	w.mu.Lock()
	if w.mem.Daemon != info.ID {
		if w.mem.Daemon != "" {
			w.log.Info("usage was recorded on another Docker daemon; starting over", "daemon", info.ID)
		}
		w.mem = Memory{Version: version, Daemon: info.ID, Images: map[string]Record{}, Volumes: map[string]Record{}}
		w.images, w.dirty = map[string]string{}, true
	}
	since := w.mem.Through
	w.mu.Unlock()
	if !since.IsZero() && since.Before(now) {
		backlog, err := w.src.Events(ctx, since, now)
		if err != nil {
			return err
		}
		if len(backlog) >= engine.EventHistory {
			w.log.Warn("usage may lack events: Docker keeps only its last 256", "since", since.Format(time.RFC3339))
		}
		for _, ev := range backlog {
			if ev.Time.After(since) {
				w.handle(ctx, ev)
			}
		}
	}
	w.mu.Lock()
	if now.After(w.mem.Through) {
		w.mem.Through, w.dirty = now, true
	}
	w.mu.Unlock()
	return w.src.WatchEvents(ctx, now, func(ev engine.Event) {
		if ev.Time.After(now) {
			w.handle(ctx, ev)
		}
	})
}

// handle records one event.
func (w *Watcher) handle(ctx context.Context, ev engine.Event) {
	kind := ev.Type + " " + ev.Action
	var image string
	if kind == "container start" || kind == "container die" {
		w.mu.Lock()
		image = w.images[ev.ActorID]
		w.mu.Unlock()
		if image == "" {
			image = w.imageOf(ctx, ev)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.mem.Through, w.dirty = latest(w.mem.Through, ev.Time), true
	switch kind {
	case "container start":
		if image != "" {
			use(w.mem.Images, image, ev.Time)
			w.images[ev.ActorID] = image
			w.told("image", image, ev.Attributes["image"], ev.Time)
		}
	case "container die":
		if image != "" {
			touch(w.mem.Images, image, ev.Time)
		}
	case "container destroy":
		delete(w.images, ev.ActorID)
	case "volume mount":
		use(w.mem.Volumes, ev.ActorID, ev.Time)
		w.told("volume", ev.ActorID, ev.ActorID, ev.Time)
	case "volume unmount":
		touch(w.mem.Volumes, ev.ActorID, ev.Time)
	case "image delete":
		delete(w.mem.Images, ev.ActorID)
	case "volume destroy":
		delete(w.mem.Volumes, ev.ActorID)
	}
	if early[kind] {
		w.poke()
	}
}

// imageOf is the image ID of a container event: its image attribute when
// that is an ID, else the container's; "" when the container is gone.
func (w *Watcher) imageOf(ctx context.Context, ev engine.Event) string {
	if img := ev.Attributes["image"]; strings.HasPrefix(img, "sha256:") && len(img) == len("sha256:")+64 {
		return img
	}
	d, err := w.src.ContainerDetails(ctx, ev.ActorID)
	if err != nil {
		w.log.Debug("container use not recorded", "container", ev.ActorID, "error", err)
		return ""
	}
	return d.ImageID
}

func (w *Watcher) told(kind, id, name string, t time.Time) {
	if w.OnUse != nil {
		w.OnUse(kind, id, name, t)
	}
}

func (w *Watcher) poke() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Prune forgets the images and volumes that no longer exist (Memory.Prune).
func (w *Watcher) Prune(images, volumes map[string]bool, seen time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.mem.Prune(images, volumes, seen) {
		w.dirty = true
	}
}

// Save writes the memory, if it changed since the last save.
func (w *Watcher) Save() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.dirty {
		return nil
	}
	data, _ := json.MarshalIndent(w.mem, "", "  ") // plain data: never fails
	if err := w.save(append(data, '\n')); err != nil {
		return err
	}
	w.dirty = false
	return nil
}
