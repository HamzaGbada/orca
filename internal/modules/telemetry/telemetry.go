// Package telemetry keeps orca daemon's history when telemetry.enabled:
// each use of an image or volume, and a snapshot of storage at most every
// SnapshotEvery, in JSON Lines files in the history directory, one per
// kind and month; months older than the retention are removed. It is fully
// optional: without it, Orca only lacks what history gives (measured log
// growth, time between uses, orca history).
package telemetry

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// Store is the history directory (jsonl.Dir).
type Store interface {
	Append(name string, record []byte) error
	Names() ([]string, error)
	Read(name string) ([][]byte, error)
	Remove(name string) error
}

const (
	usesFile      = "telemetry-uses-"
	snapshotsFile = "telemetry-snapshots-"

	// DefaultRetention is how long telemetry is kept (telemetry.retention).
	DefaultRetention = 90 * duration.Day
	// SnapshotEvery is the least time between two snapshots.
	SnapshotEvery = time.Hour
)

// Settings say whether orca daemon records telemetry, and for how long it
// is kept (telemetry.enabled, telemetry.retention).
type Settings struct {
	Enabled   bool
	Retention time.Duration
}

// DefaultSettings: off, 90 days.
var DefaultSettings = Settings{Retention: DefaultRetention}

func (s Settings) Validate() error {
	if s.Retention < duration.Day {
		return fmt.Errorf("telemetry.retention (%s) must be at least 1d", duration.Format(s.Retention))
	}
	return nil
}

// Use is one use of an image (a container started from it) or a volume (a
// mount). Times are on the Docker daemon's clock.
type Use struct {
	Time   time.Time `json:"time"`
	Daemon string    `json:"daemon"`
	Kind   string    `json:"kind"` // image or volume
	ID     string    `json:"id"`   // image ID, volume name
	Name   string    `json:"name,omitempty"`
}

// Snapshot is the storage at one time; sizes are bytes, -1 when not
// measured.
type Snapshot struct {
	Time       time.Time `json:"time"`
	Daemon     string    `json:"daemon"`
	DiskUsed   int64     `json:"disk_used"`
	DiskTotal  int64     `json:"disk_total"`
	Images     int64     `json:"images"`
	Containers int64     `json:"containers"` // writable layers
	Volumes    int64     `json:"volumes"`
	BuildCache int64     `json:"build_cache"`
	Logs       int64     `json:"logs"`
	// VolumeSizes are the measured volumes, by name; LogSizes the measured
	// container logs, by container ID.
	VolumeSizes map[string]int64 `json:"volume_sizes,omitempty"`
	LogSizes    map[string]Log   `json:"log_sizes,omitempty"`
}

// Log is a container log's size.
type Log struct {
	Container string `json:"container"`
	Size      int64  `json:"size"`
}

// NewSnapshot is inv's storage, at the daemon's time of collection.
func NewSnapshot(inv inventory.Inventory) Snapshot {
	s := Snapshot{Time: inv.DaemonTime, Daemon: inv.Host.ID, DiskUsed: -1, DiskTotal: -1, Images: inv.ImagesSize,
		VolumeSizes: map[string]int64{}, LogSizes: map[string]Log{}}
	if s.Time.IsZero() {
		s.Time = inv.CollectedAt
	}
	if d := inv.Disk; d != nil {
		s.DiskUsed, s.DiskTotal = d.UsedBytes, d.TotalBytes
	}
	for _, c := range inv.Containers {
		s.Containers += max(c.SizeRw, 0)
		if c.Log.Size >= 0 {
			s.Logs += c.Log.Size
			s.LogSizes[c.ID] = Log{Container: c.Name, Size: c.Log.Size}
		}
	}
	for _, v := range inv.Volumes {
		if v.Size >= 0 {
			s.Volumes += v.Size
			s.VolumeSizes[v.Name] = v.Size
		}
	}
	for _, r := range inv.BuildCache {
		s.BuildCache += r.Size
	}
	return s
}

// Recorder appends uses and snapshots. It is safe for concurrent use.
type Recorder struct {
	store Store
	mu    sync.Mutex
	last  time.Time // of the last snapshot recorded
}

func NewRecorder(s Store) *Recorder { return &Recorder{store: s} }

// Use records u.
func (r *Recorder) Use(u Use) error { return r.append(usesFile, u.Time, u) }

// Snapshot records s, unless the last one recorded is less than
// SnapshotEvery older; it reports whether it did.
func (r *Recorder) Snapshot(s Snapshot) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.last.IsZero() && s.Time.Sub(r.last) < SnapshotEvery {
		return false, nil
	}
	if err := r.append(snapshotsFile, s.Time, s); err != nil {
		return false, err
	}
	r.last = s.Time
	return true, nil
}

func (r *Recorder) append(prefix string, t time.Time, v any) error {
	b, _ := json.Marshal(v) // plain data: never fails
	return r.store.Append(prefix+t.UTC().Format("2006-01")+".jsonl", b)
}

// month is the month of a telemetry file's name.
func month(name, prefix string) (time.Time, bool) {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return time.Time{}, false
	}
	m, ok := strings.CutSuffix(rest, ".jsonl")
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01", m)
	return t, err == nil
}

// Trim removes the telemetry files of the months that ended before
// now - retention, and returns their names.
func Trim(s Store, now time.Time, retention time.Duration) ([]string, error) {
	names, err := s.Names()
	if err != nil {
		return nil, err
	}
	var removed []string
	for _, name := range names {
		for _, prefix := range []string{usesFile, snapshotsFile} {
			if m, ok := month(name, prefix); ok && m.AddDate(0, 1, 0).Before(now.Add(-retention)) {
				if err := s.Remove(name); err != nil {
					return removed, err
				}
				removed = append(removed, name)
			}
		}
	}
	return removed, nil
}

// ReadUses returns the uses recorded on daemon since since, oldest first.
func ReadUses(s Store, daemon string, since time.Time) ([]Use, error) {
	return read(s, usesFile, since, func(u Use) (time.Time, bool) { return u.Time, u.Daemon == daemon })
}

// ReadSnapshots returns the snapshots of daemon since since, oldest first.
func ReadSnapshots(s Store, daemon string, since time.Time) ([]Snapshot, error) {
	return read(s, snapshotsFile, since, func(sn Snapshot) (time.Time, bool) { return sn.Time, sn.Daemon == daemon })
}

// read decodes the records of the files named with prefix that may hold
// some since since; a record that does not decode is skipped.
func read[T any](s Store, prefix string, since time.Time, keep func(T) (time.Time, bool)) ([]T, error) {
	names, err := s.Names()
	if err != nil {
		return nil, err
	}
	type timed struct {
		t time.Time
		v T
	}
	var all []timed
	for _, name := range names {
		m, ok := month(name, prefix)
		if !ok || m.AddDate(0, 1, 0).Before(since) {
			continue
		}
		recs, err := s.Read(name)
		if err != nil {
			return nil, err
		}
		for _, rec := range recs {
			var v T
			if json.Unmarshal(rec, &v) != nil {
				continue
			}
			if t, ok := keep(v); ok && !t.Before(since) {
				all = append(all, timed{t, v})
			}
		}
	}
	slices.SortStableFunc(all, func(a, b timed) int { return a.t.Compare(b.t) })
	out := make([]T, len(all))
	for i, x := range all {
		out[i] = x.v
	}
	return out, nil
}
