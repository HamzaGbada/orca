package telemetry

import (
	"cmp"
	"slices"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/usage"
)

const (
	// MinUses is the fewest uses that say how regularly a resource is used.
	MinUses = 3
	// MinSpan is the least time a log growth rate is measured over.
	MinSpan = 24 * time.Hour
)

// Intervals is how regularly each image and volume was used (uses oldest
// first): the median time between its uses, for those used at least
// MinUses times.
func Intervals(uses []Use) (images, volumes map[string]usage.Interval) {
	images, volumes = map[string]usage.Interval{}, map[string]usage.Interval{}
	for key, times := range useTimes(uses) {
		if len(times) < MinUses {
			continue
		}
		iv := usage.Interval{Every: median(times), Uses: len(times)}
		if key.kind == "image" {
			images[key.id] = iv
		} else {
			volumes[key.id] = iv
		}
	}
	return images, volumes
}

type useKey struct{ kind, id string }

func useTimes(uses []Use) map[useKey][]time.Time {
	times := map[useKey][]time.Time{}
	for _, u := range uses {
		k := useKey{u.Kind, u.ID}
		times[k] = append(times[k], u.Time)
	}
	return times
}

// median is the median time between consecutive times (at least two),
// the lower middle one of an even count.
func median(times []time.Time) time.Duration {
	gaps := make([]time.Duration, 0, len(times)-1)
	for i := 1; i < len(times); i++ {
		gaps = append(gaps, times[i].Sub(times[i-1]))
	}
	slices.Sort(gaps)
	return gaps[(len(gaps)-1)/2]
}

// LogRates is the measured growth per day of each container log, from its
// current size (current, at now; -1 unknown: no rate, as a shrink) and the
// first snapshot after it last shrank (rotated or truncated), over at
// least MinSpan.
func LogRates(snaps []Snapshot, now time.Time, current map[string]int64) map[string]int64 {
	rates := map[string]int64{}
	for id, size := range current {
		var base *Snapshot
		prev := int64(-1)
		for i := range snaps {
			l, ok := snaps[i].LogSizes[id]
			if !ok {
				continue
			}
			if base == nil || l.Size < prev {
				base = &snaps[i]
			}
			prev = l.Size
		}
		if base == nil || size < prev {
			continue // never recorded, or shrank since the last snapshot
		}
		if span := now.Sub(base.Time); span >= MinSpan {
			rates[id] = int64(float64(size-base.LogSizes[id].Size) / span.Hours() * 24)
		}
	}
	return rates
}

// Summary is the history of a window, for orca history.
type Summary struct {
	Snapshots int       `json:"snapshots"`
	From      time.Time `json:"from"` // the first snapshot's
	To        time.Time `json:"to"`   // the last one's
	// First and Last are the first and last snapshots, without per-volume
	// and per-log sizes.
	First Snapshot `json:"first"`
	Last  Snapshot `json:"last"`
	// Volumes and Logs are those that grew, the most first.
	Volumes []Growth   `json:"volumes"`
	Logs    []Growth   `json:"logs"`
	Uses    []UseTotal `json:"uses"`
}

// Growth is a volume's or a log's change between the first and the last
// snapshot holding it.
type Growth struct {
	Name   string `json:"name"`
	Then   int64  `json:"then"`
	Now    int64  `json:"now"`
	PerDay int64  `json:"per_day"`
}

// UseTotal is how an image or a volume was used in the window.
type UseTotal struct {
	Kind string    `json:"kind"`
	ID   string    `json:"id"`
	Name string    `json:"name"`
	Uses int       `json:"uses"`
	Last time.Time `json:"last_used"`
	// Every is the median time between uses; 0 below MinUses.
	Every time.Duration `json:"every"`
}

// Summarize describes snaps and uses, both oldest first.
func Summarize(snaps []Snapshot, uses []Use) Summary {
	s := Summary{Snapshots: len(snaps), Volumes: []Growth{}, Logs: []Growth{}, Uses: []UseTotal{}}
	if len(snaps) > 0 {
		s.First, s.Last = snaps[0], snaps[len(snaps)-1]
		s.From, s.To = s.First.Time, s.Last.Time
		s.Volumes = grown(snaps, func(sn Snapshot) map[string]Growth {
			m := map[string]Growth{}
			for name, size := range sn.VolumeSizes {
				m[name] = Growth{Name: name, Now: size}
			}
			return m
		})
		s.Logs = grown(snaps, func(sn Snapshot) map[string]Growth {
			m := map[string]Growth{}
			for id, l := range sn.LogSizes {
				m[id] = Growth{Name: l.Container, Now: l.Size}
			}
			return m
		})
		s.First.VolumeSizes, s.First.LogSizes, s.Last.VolumeSizes, s.Last.LogSizes = nil, nil, nil, nil
	}
	for key, times := range useTimes(uses) {
		t := UseTotal{Kind: key.kind, ID: key.id, Uses: len(times), Last: times[len(times)-1]}
		if len(times) >= MinUses {
			t.Every = median(times)
		}
		for _, u := range uses {
			if u.Kind == key.kind && u.ID == key.id && u.Name != "" {
				t.Name = u.Name // the latest
			}
		}
		s.Uses = append(s.Uses, t)
	}
	slices.SortFunc(s.Uses, func(a, b UseTotal) int {
		return cmp.Or(cmp.Compare(b.Uses, a.Uses), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return s
}

// grown compares each item of the last snapshot with the first snapshot
// holding it, and lists those that grew, the most first.
func grown(snaps []Snapshot, items func(Snapshot) map[string]Growth) []Growth {
	type first struct {
		size int64
		t    time.Time
	}
	firsts := map[string]first{}
	for _, sn := range snaps {
		for key, g := range items(sn) {
			if _, ok := firsts[key]; !ok {
				firsts[key] = first{g.Now, sn.Time}
			}
		}
	}
	last := snaps[len(snaps)-1]
	out := []Growth{}
	for key, g := range items(last) {
		f := firsts[key]
		if g.Now <= f.size {
			continue
		}
		g.Then = f.size // grown: first seen in an earlier snapshot
		g.PerDay = int64(float64(g.Now-g.Then) / last.Time.Sub(f.t).Hours() * 24)
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b Growth) int {
		return cmp.Or(cmp.Compare(b.Now-b.Then, a.Now-a.Then), cmp.Compare(a.Name, b.Name))
	})
	return out
}
