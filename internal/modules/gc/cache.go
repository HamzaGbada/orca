package gc

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// Stage is where a build cache record is in its lifecycle (07 §5.1).
type Stage string

const (
	// StageCreated: used once, within its retention.
	StageCreated Stage = "created"
	// StageUsed: reused (two uses or more), within its retention.
	StageUsed Stage = "used"
	// StageStale: not used within its retention, but reused, or still
	// needed by a record that isn't dead.
	StageStale Stage = "stale"
	// StageDead: unlikely to match a future build: not used for
	// gc.build_cache.dead_after, or stale and never reused.
	StageDead Stage = "dead"
)

// Stages are the lifecycle stages, in the order they are removed (dead
// first); created and used records are within their retention.
var Stages = []Stage{StageDead, StageStale, StageUsed, StageCreated}

// CacheCategories are the build cache record types BuildKit reports.
var CacheCategories = []string{"regular", "source.local", "source.git.checkout", "exec.cachemount", "frontend", "internal"}

// DefaultCacheDeadAfter is the default gc.build_cache.dead_after.
const DefaultCacheDeadAfter = 30 * duration.Day

// DefaultCachePriority is the default gc.build_cache.priority: the order in
// which categories are removed, 1 first. Unlisted categories go last.
func DefaultCachePriority() map[string]int {
	return map[string]int{"source.local": 1, "exec.cachemount": 2, "regular": 3, "frontend": 4}
}

// Lifecycle is a record's stage and why.
type Lifecycle struct {
	Stage  Stage
	Reason string
}

// CacheRetention is how long records of a category are kept after their
// last use: gc.build_cache.max_age, else gc.build_cache_retention.
func (p Policy) CacheRetention(category string) time.Duration {
	if d, ok := p.BuildCacheMaxAge[category]; ok {
		return d
	}
	return p.BuildCacheRetention
}

// CachePriority is the removal order of a category (1 first); 0 when
// unlisted, which goes last.
func (p Policy) CachePriority(category string) int {
	return p.BuildCachePriority[category]
}

// CacheStages gives every record its lifecycle stage at now. A record's
// age runs from its last use, else its creation. A record that would be
// dead stays stale while a record depending on it (a child) isn't dead:
// some records are only useful together with their ancestors.
func (p Policy) CacheStages(records []inventory.CacheEntry, now time.Time) map[string]Lifecycle {
	children := map[string][]string{}
	for _, r := range records {
		for _, parent := range r.Parents {
			children[parent] = append(children[parent], r.ID)
		}
	}
	out := make(map[string]Lifecycle, len(records))
	for _, r := range records {
		out[r.ID] = p.cacheStage(r, now)
	}
	// Demote dead parents of records that aren't dead, until nothing
	// changes (a demoted record demotes its own parents in turn).
	for changed := true; changed; {
		changed = false
		for _, r := range records {
			l := out[r.ID]
			if l.Stage != StageDead {
				continue
			}
			i := slices.IndexFunc(children[r.ID], func(id string) bool {
				c, ok := out[id]
				return ok && c.Stage != StageDead
			})
			if i >= 0 {
				out[r.ID] = Lifecycle{StageStale, fmt.Sprintf("%s, but record %s, not dead, depends on it", l.Reason, shortCacheID(children[r.ID][i]))}
				changed = true
			}
		}
	}
	return out
}

func (p Policy) validateCache() error {
	if p.BuildCacheDeadAfter <= 0 {
		return fmt.Errorf("gc.build_cache.dead_after must be positive")
	}
	if p.BuildCacheDeadAfter <= p.BuildCacheRetention {
		return fmt.Errorf("gc.build_cache.dead_after (%s) must be longer than gc.build_cache_retention (%s)",
			duration.Format(p.BuildCacheDeadAfter), duration.Format(p.BuildCacheRetention))
	}
	for _, cat := range sortedKeys(p.BuildCacheMaxAge) {
		key, d := "gc.build_cache.max_age."+cat, p.BuildCacheMaxAge[cat]
		switch {
		case !slices.Contains(CacheCategories, cat):
			return unknownCategory(key)
		case d <= 0:
			return fmt.Errorf("%s must be positive", key)
		case p.BuildCacheDeadAfter <= d:
			return fmt.Errorf("gc.build_cache.dead_after (%s) must be longer than %s (%s)",
				duration.Format(p.BuildCacheDeadAfter), key, duration.Format(d))
		}
	}
	for _, cat := range sortedKeys(p.BuildCachePriority) {
		key := "gc.build_cache.priority." + cat
		if !slices.Contains(CacheCategories, cat) {
			return unknownCategory(key)
		}
		if p.BuildCachePriority[cat] < 1 {
			return fmt.Errorf("%s must be 1 or more (1 is removed first)", key)
		}
	}
	return nil
}

func unknownCategory(key string) error {
	return fmt.Errorf("%s: unknown build cache category (%s)", key, strings.Join(CacheCategories, ", "))
}

func (p Policy) cacheStage(r inventory.CacheEntry, now time.Time) Lifecycle {
	ref, what := r.LastUsedAt, "last used"
	if ref.IsZero() {
		ref, what = r.CreatedAt, "created"
	}
	age := now.Sub(ref)
	when := what + " " + duration.Ago(now, ref)
	ret := p.CacheRetention(r.Type)
	switch {
	case age > p.BuildCacheDeadAfter:
		return Lifecycle{StageDead, fmt.Sprintf("%s, beyond the %s dead_after", when, duration.Format(p.BuildCacheDeadAfter))}
	case age > ret && r.UsageCount <= 1:
		return Lifecycle{StageDead, fmt.Sprintf("%s, outside its %s retention, never reused", when, duration.Format(ret))}
	case age > ret:
		return Lifecycle{StageStale, fmt.Sprintf("%s, outside its %s retention, used %d times", when, duration.Format(ret), r.UsageCount)}
	case r.UsageCount >= 2:
		return Lifecycle{StageUsed, fmt.Sprintf("%s, used %d times", when, r.UsageCount)}
	default:
		return Lifecycle{StageCreated, when + ", used once"}
	}
}

// formatDurations formats the max ages of a plan's policy; nil for none.
func formatDurations(m map[string]time.Duration) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, d := range m {
		out[k] = duration.Format(d)
	}
	return out
}

// cacheRetentionName names the retention that applies to a category.
func cacheRetentionName(p Policy, category string) string {
	if _, ok := p.BuildCacheMaxAge[category]; ok {
		return "max age of " + category + " records (gc.build_cache.max_age)"
	}
	return "build cache retention"
}

func shortCacheID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// orderCache reorders the build cache candidates of each class among
// their own positions: dead before stale, then by category priority, then
// as before. Other candidates keep their positions, so the order across
// types (score) is unchanged.
func orderCache(cs []Candidate) {
	rank := map[Stage]int{StageDead: 0, StageStale: 1, StageUsed: 2, StageCreated: 2}
	byClass := map[Class][]int{}
	for i, c := range cs {
		if c.Type == BuildCache {
			byClass[c.Class] = append(byClass[c.Class], i)
		}
	}
	for _, slots := range byClass {
		group := make([]Candidate, len(slots))
		for i, s := range slots {
			group[i] = cs[s]
		}
		sort.SliceStable(group, func(i, j int) bool {
			gi, gj := group[i], group[j]
			if ri, rj := rank[gi.Lifecycle], rank[gj.Lifecycle]; ri != rj {
				return ri < rj
			}
			return priorityKey(gi.CachePriority) < priorityKey(gj.CachePriority)
		})
		for i, s := range slots {
			cs[s] = group[i]
		}
	}
}

// priorityKey sorts unlisted categories (0) last.
func priorityKey(p int) int {
	if p == 0 {
		return int(^uint(0) >> 1)
	}
	return p
}
