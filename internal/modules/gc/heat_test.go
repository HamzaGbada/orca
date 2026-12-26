package gc

import (
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/discovery"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/project"
	"github.com/HamzaGbada/orca/internal/modules/usage"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

func TestHeatTiers(t *testing.T) {
	p := DefaultPolicy() // hot 1d, warm 7d, cold 90d
	ix := &index{now: now, projects: map[string]time.Time{"live": daysAgo(0.5), "idle": daysAgo(3)}}
	img := func(containers int) *inventory.Image {
		return &inventory.Image{Image: discovery.Image{Containers: make([]string, containers)}}
	}
	vol := func(containers int) *inventory.Volume {
		return &inventory.Volume{Containers: make([]string, containers)}
	}
	cache := func(uses int) *inventory.CacheEntry {
		return &inventory.CacheEntry{CacheRecord: engine.CacheRecord{UsageCount: uses}}
	}
	for _, tt := range []struct {
		name string
		r    resource
		want Heat
		why  string
	}{
		{"used today", resource{typ: Container, lastUsed: daysAgo(1)}, HeatHot, "last used 1 day ago"},
		{"just past hot", resource{typ: Container, lastUsed: daysAgo(1.01)}, HeatWarm, ""},
		{"at warm", resource{typ: Container, lastUsed: daysAgo(7)}, HeatWarm, ""},
		{"at cold", resource{typ: Container, lastUsed: daysAgo(90)}, HeatCold, ""},
		{"past cold", resource{typ: Container, lastUsed: daysAgo(91)}, HeatIce, ""},
		{"never used: creation", resource{typ: Image, created: daysAgo(100), image: img(0)}, HeatIce, "created 100 days ago"},
		{"age unknown", resource{typ: Container}, HeatCold, "age unknown"},
		{"image used by 2 containers", resource{typ: Image, created: daysAgo(100), image: img(2)}, HeatCold, "created 100 days ago; reused (2 containers): one tier warmer"},
		{"image used by 1", resource{typ: Image, created: daysAgo(100), image: img(1)}, HeatIce, ""},
		{"as many runs as containers", resource{typ: Image, created: daysAgo(100),
			image: &inventory.Image{Image: discovery.Image{Containers: make([]string, 2)}, Usage: usage.Record{Uses: 2}}}, HeatCold, "reused (2 containers)"},
		{"volume used by 3", resource{typ: Volume, lastUsed: daysAgo(30), volume: vol(3)}, HeatWarm, "reused (3 containers)"},
		{"cache reused", resource{typ: BuildCache, lastUsed: daysAgo(3), cache: cache(2)}, HeatHot, "reused (2 uses)"},
		{"cache used once", resource{typ: BuildCache, lastUsed: daysAgo(3), cache: cache(1)}, HeatWarm, ""},
		{"hot stays hot", resource{typ: BuildCache, lastUsed: daysAgo(0), cache: cache(9)}, HeatHot, "last used just now"},
		{"active project", resource{typ: Container, lastUsed: daysAgo(200), project: project.Ref{Name: "live"}}, HeatWarm,
			"last used 200 days ago; project live active 12 hours ago: at least WARM"},
		{"idle project", resource{typ: Container, lastUsed: daysAgo(200), project: project.Ref{Name: "idle"}}, HeatIce, ""},
		{"active project, already warm", resource{typ: Container, lastUsed: daysAgo(3), project: project.Ref{Name: "live"}}, HeatWarm, "last used 3 days ago"},
		{"unknown project", resource{typ: Container, lastUsed: daysAgo(200), project: project.Ref{Name: "gone"}}, HeatIce, ""},
	} {
		h := ix.heat(&tt.r, p)
		if h.Tier != tt.want || !strings.Contains(h.Reason, tt.why) || (tt.name == "active project, already warm" && strings.Contains(h.Reason, "project")) {
			t.Errorf("%s: %s (%s), want %s (…%s…)", tt.name, h.Tier, h.Reason, tt.want, tt.why)
		}
	}
	if n, _ := reuse(&resource{typ: Container}); n != 0 || !heated(Volume) || heated(Layer) || heated(BindMount) {
		t.Error("only containers, images, volumes and build cache have heat; containers have no reuse count")
	}
	for h, want := range map[Heat]float64{HeatHot: 0, HeatWarm: 1.0 / 3, HeatCold: 2.0 / 3, HeatIce: 1, "": 0} {
		if heatTerm(h) != want {
			t.Errorf("heatTerm(%q) = %g, want %g", h, heatTerm(h), want)
		}
	}
}

func TestValidateHeat(t *testing.T) {
	for _, edit := range []func(*Policy){
		func(p *Policy) { p.HeatHot = 0 },
		func(p *Policy) { p.HeatWarm = p.HeatHot },
		func(p *Policy) { p.HeatCold = p.HeatWarm },
		func(p *Policy) { p.Weights.Heat = -1 },
	} {
		p := DefaultPolicy()
		edit(&p)
		if p.Validate() == nil {
			t.Errorf("accepted %+v", p.Weights)
		}
	}
	p := DefaultPolicy()
	p.HeatWarm = 2 * duration.Day
	if err := p.Validate(); err != nil {
		t.Errorf("valid: %v", err)
	}
	p.HeatWarm = 0
	if err := p.Validate(); err == nil || err.Error() != "gc.heat: hot (1d) < warm (0) < cold (90d) must all be positive and increasing" {
		t.Errorf("message: %v", err)
	}
}

// In a plan: heat on every container, image, volume and build cache entry,
// a reason line for candidates, the score term, explain and the totals.
func TestHeatInPlan(t *testing.T) {
	f := newFixture().
		image("sha256:old", []string{"o"}, created(daysAgo(200))).
		image("sha256:new", []string{"n"}, created(daysAgo(10))).
		image("sha256:run", []string{"r"}, created(daysAgo(300))).
		container("web", "web", "sha256:run", "running", now).
		buildCache("rec", 10, daysAgo(40))
	inv := f.build()
	a := analyze(t, inv, noReview())
	old, young := a.cand("image:sha256:old"), a.cand("image:sha256:new")
	if old.Heat != HeatIce || young.Heat != HeatCold || a.cand("buildcache:rec").Heat != HeatCold {
		t.Errorf("heat old %s, new %s, rec %s", old.Heat, young.Heat, a.cand("buildcache:rec").Heat)
	}
	if !containsText(old.Reasons, "heat ICE: created 200 days ago") || old.ScoreBreakdown.Heat != 1 || young.ScoreBreakdown.Heat != 0.667 {
		t.Errorf("old: %v %+v; new %+v", old.Reasons, old.ScoreBreakdown, young.ScoreBreakdown)
	}
	x, err := a.Explain("image:sha256:run") // kept: heat all the same
	if err != nil || x.Heat == nil || x.Heat.Tier != HeatHot {
		t.Errorf("explain kept: %+v %v", x.Heat, err)
	}
	for _, id := range a.ix.ids {
		if a.ix.res[id].typ == Layer {
			if x, _ := a.Explain(id); x.Heat != nil {
				t.Errorf("a layer has no heat: %+v", x.Heat)
			}
			break
		}
	}

	// The weight: 0 leaves the reclaim score to size and age.
	p := noReview()
	p.Weights.Heat = 0
	b := analyze(t, inv, p)
	if c := b.cand("image:sha256:new"); c.ReclaimScore == young.ReclaimScore {
		t.Errorf("weight 0 should change the new image's reclaim score (%g)", c.ReclaimScore)
	}
	if a.Plan.Policy.HeatWarm != "7d" || a.Plan.Policy.Weights.Heat != 0.3 {
		t.Errorf("plan policy %+v", a.Plan.Policy)
	}

	got, err := noReview().HeatTiers(inv)
	want := []HeatTotal{{HeatHot, 2}, {HeatCold, 2}, {HeatIce, 1}} // web and run; new and rec; old
	if err != nil || len(got) != len(want) {
		t.Fatalf("tiers %v %v, want %v", got, err, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("tiers %v, want %v", got, want)
		}
	}
}

// Usage recorded by orca daemon: a later last use, and runs or mounts
// counted as reuse when more than the containers now present.
func TestRecordedUsage(t *testing.T) {
	inv := newFixture().
		image("sha256:old", []string{"o"}, created(daysAgo(200))).
		image("sha256:few", []string{"f"}, created(daysAgo(200))).
		volume("cache").
		build()
	inv.Images[0].Usage = usage.Record{LastUsed: daysAgo(3), Uses: 5}
	inv.Images[1].Usage = usage.Record{LastUsed: daysAgo(300), Uses: 1} // older than creation: no effect
	inv.Volumes[0].Usage = usage.Record{LastUsed: daysAgo(40), Uses: 3}
	inv.Volumes[0].LastUsed = daysAgo(40) // the collector merges it
	a := analyze(t, inv, noReview())
	old := a.cand("image:sha256:old")
	if old.Heat != HeatHot || !containsText(old.Reasons, "heat HOT: last used 3 days ago; reused (5 runs recorded): one tier warmer") {
		t.Errorf("old: %s %v", old.Heat, old.Reasons)
	}
	if few := a.cand("image:sha256:few"); few.Heat != HeatIce {
		t.Errorf("few: %s %v", few.Heat, few.Reasons)
	}
	x, err := a.Explain("volume:cache")
	if err != nil || x.Usage == nil || *x.Usage != inv.Volumes[0].Usage || x.Heat.Reason != "last used 40 days ago; reused (3 mounts recorded): one tier warmer" {
		t.Errorf("explain volume: %+v %+v %v", x.Usage, x.Heat, err)
	}
	if x, _ := a.Explain("image:sha256:few"); x.Usage == nil || x.Usage.Uses != 1 {
		t.Errorf("explain few: %+v", x.Usage)
	}
	for _, id := range a.ix.ids {
		if typ := a.ix.res[id].typ; typ == Layer {
			if x, _ := a.Explain(id); x.Usage != nil {
				t.Errorf("a layer has no recorded usage: %+v", x.Usage)
			}
			break
		}
	}
}

// Used regularly (telemetry): at least WARM while the next use is due.
func TestHeatRegularUse(t *testing.T) {
	p := DefaultPolicy() // cold 90d
	ix := &index{now: now}
	monthly := usage.Interval{Every: 30 * duration.Day, Uses: 5}
	img := func(iv usage.Interval) *inventory.Image { return &inventory.Image{Interval: iv} }
	for _, tt := range []struct {
		name string
		r    resource
		want Heat
		why  string
	}{
		{"monthly, 35 days", resource{typ: Image, lastUsed: daysAgo(35), image: img(monthly)}, HeatWarm,
			"last used 35 days ago; used every ~30 days (5 uses recorded), next use due: at least WARM"},
		{"monthly, 60 days", resource{typ: Image, lastUsed: daysAgo(60), image: img(monthly)}, HeatWarm, "used every ~30 days"},
		{"monthly, 61 days", resource{typ: Image, lastUsed: daysAgo(61), image: img(monthly)}, HeatCold, ""},
		{"volume weekly, 100 days", resource{typ: Volume, lastUsed: daysAgo(100), volume: &inventory.Volume{Interval: usage.Interval{Every: 7 * duration.Day, Uses: 9}}}, HeatIce, ""},
		{"volume 60-daily, 100 days", resource{typ: Volume, lastUsed: daysAgo(100), volume: &inventory.Volume{Interval: usage.Interval{Every: 60 * duration.Day, Uses: 3}}}, HeatWarm, "used every ~60 days (3 uses"},
		{"every 91 days: beyond cold", resource{typ: Image, lastUsed: daysAgo(100), image: img(usage.Interval{Every: 91 * duration.Day, Uses: 3})}, HeatIce, ""},
		{"every 90 days", resource{typ: Image, lastUsed: daysAgo(100), image: img(usage.Interval{Every: 90 * duration.Day, Uses: 3})}, HeatWarm, ""},
		{"never used, created long ago", resource{typ: Image, created: daysAgo(35), image: img(monthly)}, HeatCold, ""},
		{"already warm", resource{typ: Image, lastUsed: daysAgo(3), image: img(monthly)}, HeatWarm, "last used 3 days ago"},
	} {
		h := ix.heat(&tt.r, p)
		if h.Tier != tt.want || !strings.Contains(h.Reason, tt.why) || (tt.name == "already warm" && strings.Contains(h.Reason, "every")) ||
			(tt.want != HeatWarm && strings.Contains(h.Reason, "every")) {
			t.Errorf("%s: %s (%s), want %s (…%s…)", tt.name, h.Tier, h.Reason, tt.want, tt.why)
		}
	}
	if interval(&resource{typ: Container}) != (usage.Interval{}) {
		t.Error("containers have no interval")
	}
}
