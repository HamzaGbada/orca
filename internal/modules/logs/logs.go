// Package logs analyses container logs (07 §7): how much each takes, how it
// is rotated, and how fast an unlimited one grows. It only reads; Orca
// never truncates or deletes a log: rotation configuration is the fix.
package logs

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/docker/go-units"

	"github.com/HamzaGbada/orca/internal/modules/inventory"
)

// Storage is where Docker keeps a container's log.
type Storage string

const (
	// Unlimited: json-file without max-size, growing with no cap.
	Unlimited Storage = "unlimited"
	// Rotated: json-file with max-size, or the local driver.
	Rotated Storage = "rotated"
	// External: another driver (journald, syslog, fluentd...); Docker keeps
	// no log file of its own to measure.
	External Storage = "external"
	// None: the none driver, nothing is logged.
	None Storage = "none"
)

// Horizon is how far ahead Projected looks.
const Horizon = 30 * 24 * time.Hour

// minAge is the youngest container whose growth is averaged: younger, the
// average says little.
const minAge = time.Hour

// Entry is the analysis of one container's log.
type Entry struct {
	ContainerID string  `json:"container_id"`
	Container   string  `json:"container"`
	Project     string  `json:"project,omitempty"`
	Driver      string  `json:"driver"`
	Storage     Storage `json:"storage"`
	// Size includes rotated files; -1 when not measured.
	Size int64 `json:"size"`
	// MaxSize and MaxFile are the rotation (Rotated); Cap = MaxSize ×
	// MaxFile is the most the log takes, -1 when an option can't be read.
	MaxSize int64 `json:"max_size,omitempty"`
	MaxFile int   `json:"max_file,omitempty"`
	Cap     int64 `json:"cap,omitempty"`
	// PerDay is the growth per day of an unlimited log of known size:
	// measured by telemetry when it has a rate (Measured), else the average
	// since the container was created (at least an hour old); -1 otherwise.
	PerDay   int64 `json:"per_day"`
	Measured bool  `json:"measured,omitempty"`
	// Projected is the size in Horizon: Size + PerDay × 30 when unlimited,
	// Cap when rotated; -1 when unknown.
	Projected int64 `json:"projected"`
	Large     bool  `json:"large"`
}

// Analyze describes the log of every container of inv at now, the largest
// projection first, then the largest size, then by name. measured are the
// growth rates per day telemetry measured, by container ID (nil: none).
func Analyze(inv inventory.Inventory, now time.Time, measured map[string]int64) []Entry {
	out := make([]Entry, 0, len(inv.Containers))
	for _, c := range inv.Containers {
		e := Entry{ContainerID: c.ID, Container: c.Name, Project: c.Project.Name, Driver: c.Log.Driver,
			Size: c.Log.Size, PerDay: -1, Projected: -1, Large: c.Log.Large}
		switch {
		case c.Log.Unlimited:
			e.Storage = Unlimited
			if rate, ok := measured[c.ID]; ok && e.Size >= 0 {
				e.PerDay, e.Measured = rate, true
			} else if age := now.Sub(c.CreatedAt); e.Size >= 0 && age >= minAge {
				e.PerDay = int64(float64(e.Size) / age.Hours() * 24)
			}
			if e.PerDay >= 0 {
				e.Projected = e.Size + e.PerDay*int64(Horizon/(24*time.Hour))
			}
		case c.Log.Driver == "json-file" || c.Log.Driver == "local":
			e.Storage = Rotated
			e.MaxSize, e.MaxFile, e.Cap = rotation(c.Log.Driver, c.Log.Options)
			e.Projected = e.Cap
		case c.Log.Driver == "none":
			e.Storage = None
		default:
			e.Storage = External
		}
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b Entry) int {
		return cmp.Or(cmp.Compare(b.Projected, a.Projected), cmp.Compare(b.Size, a.Size), cmp.Compare(a.Container, b.Container))
	})
	return out
}

// Projected30 sums the projections of unlimited logs: what they will take
// in Horizon at their average rates; 0 when none is known.
func Projected30(entries []Entry) int64 {
	var n int64
	for _, e := range entries {
		if e.Storage == Unlimited && e.Projected > 0 {
			n += e.Projected
		}
	}
	return n
}

// rotation reads a rotated log's options with Docker's defaults: json-file
// keeps one file, local keeps five of 20MB. Sizes use Docker's units
// (10m = 10 MiB). Cap is -1 when an option can't be read.
func rotation(driver string, opts map[string]string) (maxSize int64, maxFile int, capacity int64) {
	maxSize, maxFile = 20<<20, 5
	if driver == "json-file" {
		maxFile = 1
	}
	if s, ok := opts["max-size"]; ok {
		n, err := units.RAMInBytes(s)
		if err != nil || n <= 0 {
			return 0, 0, -1
		}
		maxSize = n
	}
	if s, ok := opts["max-file"]; ok {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return 0, 0, -1
		}
		maxFile = n
	}
	return maxSize, maxFile, maxSize * int64(maxFile)
}

// Rotation is the suggested json-file rotation (logs.rotation), in
// Docker's own units ("10m").
type Rotation struct {
	MaxSize string
	MaxFile int
}

// DefaultRotation keeps at most 30 MiB per container.
var DefaultRotation = Rotation{MaxSize: "10m", MaxFile: 3}

// Validate checks the rotation as Docker would read it.
func (r Rotation) Validate() error {
	if n, err := units.RAMInBytes(r.MaxSize); err != nil || n <= 0 {
		return fmt.Errorf("logs.rotation.max_size: %q is not a size Docker accepts (e.g. 10m, 1g)", r.MaxSize)
	}
	if r.MaxFile < 1 {
		return fmt.Errorf("logs.rotation.max_file must be 1 or more")
	}
	return nil
}

// Cap is the most a log rotated this way takes.
func (r Rotation) Cap() int64 {
	n, _ := units.RAMInBytes(r.MaxSize) // validated
	return n * int64(r.MaxFile)
}
