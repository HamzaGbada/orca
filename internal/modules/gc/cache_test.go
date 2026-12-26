package gc

import (
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

func rec(id, typ string, uses int, lastUsed time.Time, parents ...string) inventory.CacheEntry {
	return inventory.CacheEntry{CacheRecord: engine.CacheRecord{ID: id, Type: typ, UsageCount: uses, CreatedAt: daysAgo(90), LastUsedAt: lastUsed, Parents: parents}}
}

// Defaults: 7d retention, 30d dead_after.
func TestCacheStages(t *testing.T) {
	p := DefaultPolicy()
	p.BuildCacheMaxAge = map[string]time.Duration{"exec.cachemount": 20 * duration.Day}
	records := []inventory.CacheEntry{
		rec("new", "regular", 1, daysAgo(2)),
		rec("hot", "regular", 2, daysAgo(2)),
		rec("reused", "regular", 3, daysAgo(10)),
		rec("once", "regular", 1, daysAgo(10)),
		rec("old", "regular", 9, daysAgo(31)),
		rec("mount", "exec.cachemount", 3, daysAgo(15)), // within its 20d max age
		rec("mount-once", "exec.cachemount", 1, daysAgo(21)),
		{CacheRecord: engine.CacheRecord{ID: "unused", Type: "regular", CreatedAt: daysAgo(3)}}, // no last use: its creation counts
		// A dead chain under a live record: base <- mid <- top.
		rec("base", "regular", 1, daysAgo(60)),
		rec("mid", "regular", 1, daysAgo(60), "base"),
		rec("top", "regular", 2, daysAgo(1), "mid"),
		// A dead parent of a dead child stays dead.
		rec("gone", "regular", 1, daysAgo(60)),
		rec("gone-child", "regular", 1, daysAgo(50), "gone"),
	}
	got := p.CacheStages(records, now)
	for id, want := range map[string]Stage{
		"new": StageCreated, "hot": StageUsed, "reused": StageStale, "once": StageDead, "old": StageDead,
		"mount": StageUsed, "mount-once": StageDead, "unused": StageCreated,
		"base": StageStale, "mid": StageStale, "top": StageUsed, "gone": StageDead, "gone-child": StageDead,
	} {
		if got[id].Stage != want {
			t.Errorf("%s: %s (%s), want %s", id, got[id].Stage, got[id].Reason, want)
		}
	}
	for id, want := range map[string]string{
		"new":        "last used 2 days ago, used once",
		"hot":        "last used 2 days ago, used 2 times",
		"reused":     "last used 10 days ago, outside its 7d retention, used 3 times",
		"once":       "last used 10 days ago, outside its 7d retention, never reused",
		"old":        "last used 31 days ago, beyond the 30d dead_after",
		"mount-once": "last used 21 days ago, outside its 20d retention, never reused",
		"unused":     "created 3 days ago, used once",
		"mid":        "last used 60 days ago, beyond the 30d dead_after, but record top, not dead, depends on it",
		"base":       "last used 60 days ago, beyond the 30d dead_after, but record mid, not dead, depends on it",
	} {
		if got[id].Reason != want {
			t.Errorf("%s: %q, want %q", id, got[id].Reason, want)
		}
	}
}

func TestCacheStagesAtTheEdges(t *testing.T) {
	p := DefaultPolicy()
	at := func(age time.Duration, uses int) Stage {
		return p.CacheStages([]inventory.CacheEntry{rec("r", "regular", uses, now.Add(-age))}, now)["r"].Stage
	}
	if s := at(7*duration.Day, 1); s != StageCreated {
		t.Errorf("exactly at the retention: %s, want created (retention keeps it)", s)
	}
	if s := at(30*duration.Day, 2); s != StageStale {
		t.Errorf("exactly at dead_after: %s, want stale", s)
	}
	if s := at(30*duration.Day+time.Second, 2); s != StageDead {
		t.Errorf("past dead_after: %s, want dead", s)
	}
}

func TestValidateCache(t *testing.T) {
	for _, tt := range []struct {
		name string
		edit func(*Policy)
		want string
	}{
		{"dead_after off", func(p *Policy) { p.BuildCacheDeadAfter = 0 }, "gc.build_cache.dead_after must be positive"},
		{"dead_after within retention", func(p *Policy) { p.BuildCacheDeadAfter = 7 * duration.Day },
			"gc.build_cache.dead_after (7d) must be longer than gc.build_cache_retention (7d)"},
		{"dead_after within a max age", func(p *Policy) { p.BuildCacheMaxAge = map[string]time.Duration{"regular": 30 * duration.Day} },
			"gc.build_cache.dead_after (30d) must be longer than gc.build_cache.max_age.regular (30d)"},
		{"unknown max_age category", func(p *Policy) { p.BuildCacheMaxAge = map[string]time.Duration{"layers": duration.Day} },
			"gc.build_cache.max_age.layers: unknown build cache category (regular, source.local, source.git.checkout, exec.cachemount, frontend, internal)"},
		{"zero max age", func(p *Policy) { p.BuildCacheMaxAge = map[string]time.Duration{"regular": 0} }, "gc.build_cache.max_age.regular must be positive"},
		{"unknown priority category", func(p *Policy) { p.BuildCachePriority["layers"] = 1 }, "gc.build_cache.priority.layers: unknown build cache category"},
		{"zero priority", func(p *Policy) { p.BuildCachePriority["regular"] = 0 }, "gc.build_cache.priority.regular must be 1 or more (1 is removed first)"},
	} {
		p := DefaultPolicy()
		tt.edit(&p)
		if err := p.Validate(); err == nil || !strings.HasPrefix(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
	p := DefaultPolicy()
	p.BuildCacheRetention = 0 // retention off: dead_after only needs to be positive
	p.BuildCacheMaxAge = map[string]time.Duration{"exec.cachemount": 29 * duration.Day}
	if err := p.Validate(); err != nil {
		t.Errorf("valid: %v", err)
	}
}

// In a plan, build cache candidates are ordered among their own positions:
// dead first, then by category priority (unlisted last); the other
// candidates don't move. Classes never change.
func TestCacheOrderInPlan(t *testing.T) {
	f := newFixture().
		image("sha256:old", []string{"o"}, created(daysAgo(60))).size([]string{"o"}, 50).
		buildCache("stale-src", 10, daysAgo(10)).
		buildCache("dead-regular", 10, daysAgo(40)).
		buildCache("dead-src", 10, daysAgo(40)).
		buildCache("dead-git", 10, daysAgo(40)).
		buildCache("kept", 10, daysAgo(1))
	for i := range f.cache {
		switch f.cache[i].ID {
		case "stale-src":
			f.cache[i].Type, f.cache[i].UsageCount = "source.local", 4
		case "dead-src":
			f.cache[i].Type = "source.local"
		case "dead-git":
			f.cache[i].Type = "source.git.checkout"
		}
	}
	a := analyze(t, f.build(), noReview())
	var order []string
	imageAt := -1
	for i, c := range a.Plan.Candidates {
		switch c.Type {
		case BuildCache:
			if c.Class == Safe {
				order = append(order, c.ResourceID+"/"+string(c.Lifecycle))
			}
		case Image:
			imageAt = i
		}
	}
	want := "dead-src/dead dead-regular/dead dead-git/dead stale-src/stale"
	if strings.Join(order, " ") != want {
		t.Errorf("order %v, want %s", order, want)
	}
	if c := a.cand("buildcache:kept"); c.Class != Protected || c.Lifecycle != StageCreated {
		t.Errorf("kept: %s %s", c.Class, c.Lifecycle)
	}
	if c := a.cand("buildcache:dead-src"); c.CachePriority != 1 || !containsText(c.Reasons, "lifecycle dead: last used 40 days ago, beyond the 30d dead_after") {
		t.Errorf("dead-src: %d %v", c.CachePriority, c.Reasons)
	}
	if a.cand("buildcache:dead-git").CachePriority != 0 {
		t.Error("an unlisted category has priority 0")
	}

	// The image keeps its score position among SAFE candidates.
	if imageAt < 0 {
		t.Fatal("no image candidate")
	}
	img := a.Plan.Candidates[imageAt]
	for i, c := range a.Plan.Candidates {
		if c.Class == Safe && ((i < imageAt && c.Score < img.Score) || (i > imageAt && c.Score > img.Score)) {
			t.Errorf("image (score %g) at %d, but %s (score %g) at %d", img.Score, imageAt, c.ID, c.Score, i)
		}
	}
	if a.Plan.Policy.BuildCacheDeadAfter != "30d" || a.Plan.Policy.BuildCachePriority["source.local"] != 1 {
		t.Errorf("plan policy: %+v", a.Plan.Policy)
	}
}

// gc.build_cache.max_age replaces the retention for one category, as a
// policy root and in the reasons.
func TestCacheMaxAge(t *testing.T) {
	f := newFixture().buildCache("mount", 10, daysAgo(15)).buildCache("layer", 10, daysAgo(15))
	f.cache[0].Type = "exec.cachemount"
	p := noReview()
	p.BuildCacheMaxAge = map[string]time.Duration{"exec.cachemount": 20 * duration.Day, "regular": 10 * duration.Day}
	a := analyze(t, f.build(), p)
	if c := a.cand("buildcache:mount"); c.Class != Protected ||
		!containsText(c.Reasons, "last used 15 days ago, within the 20d max age of exec.cachemount records (gc.build_cache.max_age)") {
		t.Errorf("mount: %s %v", c.Class, c.Reasons)
	}
	if c := a.cand("buildcache:layer"); c.Class != Safe || !containsText(c.Reasons, "outside the 10d max age of regular records (gc.build_cache.max_age)") {
		t.Errorf("layer: %s %v", c.Class, c.Reasons)
	}
	if got := a.Plan.Policy.BuildCacheMaxAge; got["exec.cachemount"] != "20d" {
		t.Errorf("plan policy max age: %v", got)
	}
	if formatDurations(nil) != nil {
		t.Error("no max age: nil in the plan")
	}
}
