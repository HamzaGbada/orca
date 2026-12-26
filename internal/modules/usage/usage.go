// Package usage remembers how images and volumes are used, from the Docker
// event stream, while orca daemon runs. Docker forgets a use once the
// container is removed (docker run --rm): this memory keeps the time of
// the last use and how many uses there were. It only adds uses, so it can
// only make a resource look more recently used, never less.
package usage

import (
	"encoding/json"
	"fmt"
	"time"
)

// FileName is the memory's file, in the history directory.
const FileName = "usage.json"

// version is the file format's.
const version = 1

// Record is the recorded use of one image or volume.
type Record struct {
	LastUsed time.Time `json:"last_used"`
	// Uses counts container starts (an image) or mounts (a volume).
	Uses int `json:"uses"`
}

// Use is one use the watcher recorded: kind "image" (a container start;
// Name is the image as the container names it) or "volume" (a mount).
type Use struct {
	Daemon, Kind, ID, Name string
	Time                   time.Time
}

// Interval is how regularly a resource is used, from the uses telemetry
// recorded: the median time between them.
type Interval struct {
	Every time.Duration
	Uses  int
}

// Memory is what orca daemon recorded. Times are on the Docker daemon's
// clock.
type Memory struct {
	Version int `json:"version"`
	// Daemon is the ID of the Docker daemon it was recorded on: it says
	// nothing about another one's images and volumes.
	Daemon string `json:"daemon"`
	// Through is the last event recorded: watching starts again from it.
	Through time.Time         `json:"through"`
	Images  map[string]Record `json:"images,omitempty"`  // by image ID
	Volumes map[string]Record `json:"volumes,omitempty"` // by volume name
}

// Parse reads a memory file; empty data is an empty memory.
func Parse(data []byte) (Memory, error) {
	m := Memory{Version: version}
	if len(data) == 0 {
		return m, nil
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return Memory{}, fmt.Errorf("%s: %w", FileName, err)
	}
	if m.Version != version {
		return Memory{}, fmt.Errorf("%s: version %d, want %d", FileName, m.Version, version)
	}
	return m, nil
}

// use records one use starting at t; touch, a use going on until t (a
// container stopping, a volume unmounted), counted at its start.
func use(m map[string]Record, key string, t time.Time) {
	r := m[key]
	r.Uses++
	r.LastUsed = latest(r.LastUsed, t)
	m[key] = r
}

func touch(m map[string]Record, key string, t time.Time) {
	r := m[key]
	r.LastUsed = latest(r.LastUsed, t)
	m[key] = r
}

// Prune forgets the images and volumes that no longer exist (not in
// images, volumes) and were last used before seen, when they were listed:
// newer ones may have been created after that.
func (m *Memory) Prune(images, volumes map[string]bool, seen time.Time) bool {
	changed := false
	for _, p := range []struct {
		recs   map[string]Record
		exists map[string]bool
	}{{m.Images, images}, {m.Volumes, volumes}} {
		for key, r := range p.recs {
			if !p.exists[key] && r.LastUsed.Before(seen) {
				delete(p.recs, key)
				changed = true
			}
		}
	}
	return changed
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
