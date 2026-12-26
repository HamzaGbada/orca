//go:build integration

package integration

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/usage"
)

// The usage watcher on the real event stream: a throwaway container runs
// with a throwaway volume, then is removed (as docker run --rm would);
// its image's run and its volume's mount stay recorded. Then the watcher
// is stopped and started again: what happened meanwhile is replayed.
func TestUsageWatcherOnRealDocker(t *testing.T) {
	e := connect(t)
	f := newRealFixture(t, e)
	tag := f.token + "-u:1"
	img := f.Image(t, tag)
	vol := f.token + "-uv"
	f.Volume(t, vol)

	var mu sync.Mutex
	var saved []byte
	save := func(b []byte) error { mu.Lock(); defer mu.Unlock(); saved = b; return nil }
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	wake := make(chan struct{}, 1)
	w := usage.NewWatcher(e, usage.Memory{}, save, log, wake)
	var told []usage.Use // for telemetry
	w.OnUse = func(u usage.Use) {
		if u.ID == img || u.ID == vol {
			told = append(told, u)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()

	// The watcher connects first: its own start is Through.
	memory := func() usage.Memory {
		t.Helper()
		if err := w.Save(); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		m, err := usage.Parse(saved)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	wait := func(what string, ok func(usage.Memory) bool) usage.Memory {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if m := memory(); ok(m) {
				return m
			}
		}
		t.Fatalf("%s: memory %+v", what, memory())
		return usage.Memory{}
	}
	wait("connected", func(m usage.Memory) bool { return !m.Through.IsZero() })

	name := f.token + "-urun"
	f.Container(t, name, tag, true, vol+":/data") // by tag: the image ID comes from inspecting the container
	if out, err := dockerCLI(t, "rm", "-f", name); err != nil {
		t.Fatal(out)
	}
	m := wait("run recorded", func(m usage.Memory) bool { return m.Images[img].Uses == 1 && m.Volumes[vol].Uses == 1 })
	if since := time.Since(m.Images[img].LastUsed); since < -time.Minute || since > time.Minute || time.Since(m.Volumes[vol].LastUsed) > time.Minute {
		t.Errorf("last uses: %+v", m)
	}
	info, err := e.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// told is written holding the watcher; wait's Save took it since.
	if len(told) != 2 || told[0].Daemon != info.ID || told[0].Name != tag && told[1].Name != tag {
		t.Errorf("told %+v", told)
	}
	select {
	case <-wake: // container create: an early disk check
	default:
		t.Error("no early disk check for the container's creation")
	}

	// Stopped, a second run, started again from the saved memory.
	cancel()
	<-done
	again := f.token + "-urun2"
	f.Container(t, again, img, true, vol+":/data") // by ID: the event names it
	if out, err := dockerCLI(t, "rm", "-f", again); err != nil {
		t.Fatal(out)
	}
	w = usage.NewWatcher(e, memory(), save, log, nil)
	ctx, cancel = context.WithCancel(context.Background())
	done = make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	wait("replayed", func(m usage.Memory) bool { return m.Images[img].Uses == 2 && m.Volumes[vol].Uses == 2 })
}
