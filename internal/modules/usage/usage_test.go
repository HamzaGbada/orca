package usage

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

const img = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func ev(typ, action, actor string, min int, attrs ...string) engine.Event {
	e := engine.Event{Type: typ, Action: action, ActorID: actor, Time: at(min), Attributes: map[string]string{}}
	for i := 0; i+1 < len(attrs); i += 2 {
		e.Attributes[attrs[i]] = attrs[i+1]
	}
	return e
}

// files keeps what the watcher saves.
type files struct {
	mu    sync.Mutex
	saved []byte
	err   error
}

func (f *files) save(b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.saved = b
	return nil
}

func (f *files) memory(t *testing.T) Memory {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := Parse(f.saved)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestHandle(t *testing.T) {
	d := dockertest.New()
	d.AddContainer(engine.Container{ID: "named", Name: "web", ImageID: img}, engine.ContainerDetails{})
	d.AddContainer(engine.Container{ID: "short", Name: "s", ImageID: "sha256:" + strings.Repeat("c", 64)}, engine.ContainerDetails{})
	var f files
	wake := make(chan struct{}, 1)
	w := NewWatcher(d, Memory{}, f.save, quiet(), wake)
	var told []string
	w.mem.Daemon = "d1"
	w.OnUse = func(u Use) {
		told = append(told, u.Daemon+" "+u.Kind+" "+u.ID[:min(len(u.ID), 9)]+" "+u.Name+" "+u.Time.Format("04"))
	}
	ctx := context.Background()
	for _, e := range []engine.Event{
		ev("container", "create", "named", 1, "image", "web:1"), // early disk check
		ev("container", "start", "named", 2, "image", "web:1"),  // image by inspection
		ev("volume", "mount", "data", 2, "container", "named"),
		ev("container", "die", "named", 5, "image", "web:1"), // known container
		ev("volume", "unmount", "data", 5, "container", "named"),
		ev("container", "destroy", "named", 6),
		ev("container", "start", "gone", 7, "image", "sha256:"+strings.Repeat("b", 64)), // --rm: the ID attribute
		ev("container", "start", "short", 7, "image", "sha256:cc"),                      // not a full ID: inspected
		ev("container", "die", "gone", 8, "image", "x:1"),                               // gone; its image from its start
		ev("container", "start", "gone2", 8, "image", "web:1"),                          // gone, a name: not recorded
		ev("container", "die", "unseen", 9, "image", img),                               // started before watching: last use only
		ev("volume", "unmount", "old", 9, "container", "x"),
		ev("volume", "mount", "data", 9, "container", "y"), // same time as others: each counts
		ev("network", "connect", "bridge", 10),
	} {
		w.handle(ctx, e)
	}
	select {
	case <-wake:
	default:
		t.Error("container create asked for no disk check")
	}
	wantTold := "d1 image sha256:aa web:1 02|d1 volume data data 02|d1 image sha256:bb sha256:" + strings.Repeat("b", 64) + " 07|d1 image sha256:cc sha256:cc 07|d1 volume data data 09"
	if strings.Join(told, "|") != wantTold {
		t.Errorf("told\n%s\nwant\n%s", strings.Join(told, "|"), wantTold)
	}
	if err := w.Save(); err != nil {
		t.Fatal(err)
	}
	m := f.memory(t)
	want := Memory{Version: 1, Daemon: "d1", Through: at(10),
		Images: map[string]Record{img: {LastUsed: at(9), Uses: 1}, "sha256:" + strings.Repeat("b", 64): {LastUsed: at(8), Uses: 1},
			"sha256:" + strings.Repeat("c", 64): {LastUsed: at(7), Uses: 1}},
		Volumes: map[string]Record{"data": {LastUsed: at(9), Uses: 2}, "old": {LastUsed: at(9)}}}
	if !equal(m, want) {
		t.Errorf("memory\n%+v\nwant\n%+v", m, want)
	}
	if len(w.images) != 2 || w.images["gone"] == "" { // started and not destroyed; named destroyed
		t.Errorf("containers mapped: %v", w.images)
	}

	// Removal forgets; nothing new, nothing written.
	w.handle(ctx, ev("image", "delete", img, 11))
	w.handle(ctx, ev("volume", "destroy", "old", 11))
	_ = w.Save()
	if m := f.memory(t); len(m.Images) != 2 || len(m.Volumes) != 1 {
		t.Errorf("after removal: %+v", m)
	}
	f.saved = nil
	if err := w.Save(); err != nil || f.saved != nil {
		t.Errorf("unchanged memory written again (%v)", err)
	}
	f.err = errors.New("disk full")
	w.handle(ctx, ev("volume", "mount", "data", 12))
	if err := w.Save(); err == nil {
		t.Error("save error lost")
	}
	f.err = nil
	if err := w.Save(); err != nil || f.saved == nil {
		t.Errorf("a failed save is retried: %v", err)
	}
}

func equal(a, b Memory) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

func TestEarlyEvents(t *testing.T) {
	d := dockertest.New()
	for kind, want := range map[string]bool{
		"image pull": true, "image load": true, "image import": true, "image create": true, "image tag": true,
		"container create": true, "volume create": true,
		"container start": false, "image delete": false, "volume mount": false, "network create": false,
	} {
		wake := make(chan struct{}, 1)
		w := NewWatcher(d, Memory{}, (&files{}).save, quiet(), wake)
		typ, action, _ := strings.Cut(kind, " ")
		w.handle(context.Background(), ev(typ, action, "x", 1))
		if got := len(wake) == 1; got != want {
			t.Errorf("%s: disk check %v, want %v", kind, got, want)
		}
	}
	// No wake channel: never blocks.
	NewWatcher(d, Memory{}, (&files{}).save, quiet(), nil).handle(context.Background(), ev("image", "pull", "x", 1))
}

func TestParse(t *testing.T) {
	if m, err := Parse(nil); err != nil || m.Version != 1 {
		t.Errorf("empty: %+v %v", m, err)
	}
	if _, err := Parse([]byte(`{"version":2}`)); err == nil || err.Error() != "usage.json: version 2, want 1" {
		t.Errorf("version: %v", err)
	}
	if _, err := Parse([]byte(`{`)); err == nil || !strings.HasPrefix(err.Error(), "usage.json: ") {
		t.Errorf("corrupt: %v", err)
	}
}

func TestPrune(t *testing.T) {
	m := Memory{
		Images:  map[string]Record{"kept": {LastUsed: at(1)}, "gone": {LastUsed: at(1)}, "new": {LastUsed: at(9)}},
		Volumes: map[string]Record{"v": {LastUsed: at(1)}, "w": {LastUsed: at(1)}},
	}
	if !m.Prune(map[string]bool{"kept": true}, map[string]bool{"v": true}, at(5)) {
		t.Error("pruned, yet unchanged")
	}
	if len(m.Images) != 2 || m.Images["gone"] != (Record{}) || len(m.Volumes) != 1 {
		t.Errorf("pruned: %+v", m)
	}
	if m.Prune(map[string]bool{"kept": true}, map[string]bool{"v": true}, at(5)) {
		t.Error("nothing pruned, yet changed")
	}
	w := NewWatcher(dockertest.New(), m, (&files{}).save, quiet(), nil)
	w.Prune(map[string]bool{}, map[string]bool{}, at(10))
	if !w.dirty || len(w.mem.Images)+len(w.mem.Volumes) != 0 {
		t.Errorf("watcher prune: %+v", w.mem)
	}
}

// Run: replays what happened since the memory's last event, follows the
// stream, and watches again after losing it.
func TestRun(t *testing.T) {
	d := dockertest.New()
	start := time.Now().Add(-time.Hour)
	d.Emit(engine.Event{Type: "volume", Action: "mount", ActorID: "before", Time: start.Add(-time.Minute)}) // recorded already
	d.Emit(engine.Event{Type: "volume", Action: "mount", ActorID: "missed", Time: start.Add(time.Minute)})  // while not watching
	var f files
	wake := make(chan struct{}, 1)
	var logs strings.Builder
	var logMu sync.Mutex
	w := NewWatcher(d, Memory{Daemon: "dockertest", Through: start}, f.save, slog.New(slog.NewTextHandler(&syncWriter{w: &logs, mu: &logMu}, nil)), wake)
	w.retry = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()

	waitFor(t, w, func(m Memory) bool { return m.Volumes["missed"].Uses == 1 })
	d.Emit(engine.Event{Type: "volume", Action: "mount", ActorID: "live"})
	waitFor(t, w, func(m Memory) bool { return m.Volumes["live"].Uses == 1 })

	d.Unavailable(errors.New("daemon restarting"))
	time.Sleep(20 * time.Millisecond)
	d.Unavailable(nil)
	select {
	case <-wake: // the lost stream asks for a disk check
	case <-time.After(5 * time.Second):
		t.Fatal("no disk check after the stream was lost")
	}
	d.Emit(engine.Event{Type: "volume", Action: "mount", ActorID: "after"})
	waitFor(t, w, func(m Memory) bool { return m.Volumes["after"].Uses == 1 })
	cancel()
	<-done

	m := w.snapshot()
	if _, ok := m.Volumes["before"]; ok || m.Volumes["live"].Uses != 1 {
		t.Errorf("memory %+v", m.Volumes)
	}
	logMu.Lock()
	defer logMu.Unlock()
	if !strings.Contains(logs.String(), "docker events lost; watching again") || !strings.Contains(logs.String(), "daemon restarting") {
		t.Errorf("logs:\n%s", logs.String())
	}
}

// A backlog as long as the daemon's history may lack events: logged.
func TestRunWarnsOfGaps(t *testing.T) {
	d := dockertest.New()
	start := time.Now().Add(-time.Hour)
	for i := range engine.EventHistory {
		d.Emit(engine.Event{Type: "network", Action: "connect", ActorID: "n", Time: start.Add(time.Duration(i+1) * time.Millisecond)})
	}
	var logs strings.Builder
	var logMu sync.Mutex
	w := NewWatcher(d, Memory{Daemon: "dockertest", Through: start}, (&files{}).save, slog.New(slog.NewTextHandler(&syncWriter{w: &logs, mu: &logMu}, nil)), nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	waitFor(t, w, func(m Memory) bool { return m.Through.After(start.Add(time.Second)) })
	cancel()
	<-done
	logMu.Lock()
	defer logMu.Unlock()
	if !strings.Contains(logs.String(), "usage may lack events: Docker keeps only its last 256") {
		t.Errorf("logs:\n%s", logs.String())
	}

	// One short of the history: no warning.
	d = dockertest.New()
	for i := range engine.EventHistory - 1 {
		d.Emit(engine.Event{Type: "network", Action: "connect", ActorID: "n", Time: start.Add(time.Duration(i+1) * time.Millisecond)})
	}
	logs.Reset()
	w = NewWatcher(d, Memory{Daemon: "dockertest", Through: start}, (&files{}).save, slog.New(slog.NewTextHandler(&syncWriter{w: &logs, mu: &logMu}, nil)), nil)
	ctx, cancel = context.WithCancel(context.Background())
	done = make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	waitFor(t, w, func(m Memory) bool { return m.Through.After(start.Add(time.Second)) })
	cancel()
	<-done
	if strings.Contains(logs.String(), "may lack") {
		t.Errorf("warned with %d events", engine.EventHistory-1)
	}
}

type syncWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (w *Watcher) snapshot() Memory {
	w.mu.Lock()
	defer w.mu.Unlock()
	data, _ := json.Marshal(w.mem)
	var m Memory
	_ = json.Unmarshal(data, &m)
	return m
}

func waitFor(t *testing.T, w *Watcher, ok func(Memory) bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if ok(w.snapshot()) {
			return
		}
	}
	t.Fatalf("timed out; memory %+v", w.snapshot())
}

// A memory recorded on another daemon says nothing about this one's
// images and volumes: watching starts over, from now.
func TestRunStartsOverOnAnotherDaemon(t *testing.T) {
	d := dockertest.New()
	start := time.Now().Add(-time.Hour)
	d.Emit(engine.Event{Type: "volume", Action: "mount", ActorID: "here", Time: start.Add(time.Minute)})
	var logs strings.Builder
	var logMu sync.Mutex
	w := NewWatcher(d, Memory{Daemon: "elsewhere", Through: start, Volumes: map[string]Record{"there": {Uses: 3}}},
		(&files{}).save, slog.New(slog.NewTextHandler(&syncWriter{w: &logs, mu: &logMu}, nil)), nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	waitFor(t, w, func(m Memory) bool { return m.Daemon == "dockertest" })
	d.Emit(engine.Event{Type: "volume", Action: "mount", ActorID: "live"})
	waitFor(t, w, func(m Memory) bool { return m.Volumes["live"].Uses == 1 })
	cancel()
	<-done
	if m := w.snapshot(); len(m.Volumes) != 1 || m.Through.Before(start.Add(time.Hour-time.Minute)) {
		t.Errorf("kept another daemon's usage or replayed its gap: %+v", m)
	}
	logMu.Lock()
	defer logMu.Unlock()
	if !strings.Contains(logs.String(), "usage was recorded on another Docker daemon; starting over") {
		t.Errorf("logs:\n%s", logs.String())
	}
}

// fixedClock is a daemon whose clock stands still at now.
type fixedClock struct {
	*dockertest.Docker
	now time.Time
}

func (f fixedClock) Info(ctx context.Context) (engine.DaemonInfo, error) {
	info, err := f.Docker.Info(ctx)
	info.SystemTime = f.now
	return info, err
}

// An event at the very time watching starts is in both the replay (up to
// now) and the stream (from now): counted once.
func TestRunCountsTheBoundaryOnce(t *testing.T) {
	d := dockertest.New()
	now := time.Now().Add(-time.Minute)
	d.Emit(engine.Event{Type: "volume", Action: "mount", ActorID: "edge", Time: now})
	w := NewWatcher(fixedClock{d, now}, Memory{Daemon: "dockertest", Through: now.Add(-time.Hour)}, (&files{}).save, quiet(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	waitFor(t, w, func(m Memory) bool { return m.Volumes["edge"].Uses > 0 })
	d.Emit(engine.Event{Type: "volume", Action: "mount", ActorID: "later"})
	waitFor(t, w, func(m Memory) bool { return m.Volumes["later"].Uses == 1 })
	cancel()
	<-done
	if n := w.snapshot().Volumes["edge"].Uses; n != 1 {
		t.Errorf("the boundary event counted %d times", n)
	}
}
