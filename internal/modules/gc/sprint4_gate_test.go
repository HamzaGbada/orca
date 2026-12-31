package gc

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/usage"
	"github.com/HamzaGbada/orca/internal/modules/volumes"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// The Sprint 4 gate (07, Definition of Done): Sprint 4 adds intelligence,
// never a way around Sprint 2's classification or Sprint 3's policy.

// gateHost has something for each Sprint 4 refinement to act on: a running
// container with its image and volumes, a protected ICE image, a :latest tag,
// three versions of one repository, a dangling and a reused image, a
// project's old container, anonymous, named, production and external
// volumes, and
// build cache of several ages.
func gateHost(vp volumes.Policy) *fixture {
	f := newFixture().
		image("sha256:run", []string{"base", "run"}, tags("run:1"), digest("run@sha256:1"), sizes(30, 10)).
		image("sha256:prot", []string{"prot"}, tags("prot:1"), imgLabels("orca.gc.protected", "true"), created(daysAgo(300)), sizes(20, 0)).
		image("sha256:tool", []string{"tool"}, tags("tool:latest"), sizes(20, 0)).
		image("sha256:app1", []string{"base", "a1"}, tags("app:1"), digest("app@sha256:1"), created(daysAgo(300)), sizes(40, 10)).
		image("sha256:app2", []string{"base", "a2"}, tags("app:2"), digest("app@sha256:2"), created(daysAgo(200)), sizes(40, 10)).
		image("sha256:app3", []string{"base", "a3"}, tags("app:3"), digest("app@sha256:3"), created(daysAgo(100)), sizes(40, 10)).
		image("sha256:old", []string{"old"}, created(daysAgo(200)), sizes(50, 0)).
		image("sha256:reused", []string{"re"}, tags("reused:1"), digest("re@sha256:1"), created(daysAgo(200)), sizes(60, 0)).
		size([]string{"base"}, 10).size([]string{"base", "run"}, 20).size([]string{"prot"}, 20).size([]string{"tool"}, 20).
		size([]string{"base", "a1"}, 30).size([]string{"base", "a2"}, 30).size([]string{"base", "a3"}, 30).
		size([]string{"old"}, 50).size([]string{"re"}, 60).
		volume("data").volume(hexName64("a")).volume("named").volume("db_production").externalVolume("nfs").
		container("web", "web", "sha256:run", "running", now, volMount("data", "/data"), bindMount("/home/me/src", "/src")).
		container("shop-old", "shop-old", "sha256:app1", "exited", daysAgo(40)).labelContainer("shop-old", "com.docker.compose.project", "shop").
		container("stale", "stale", "sha256:app2", "exited", daysAgo(3)).
		buildCache("c-old", 70, daysAgo(200)).buildCache("c-mid", 80, daysAgo(20)).buildCache("c-new", 90, daysAgo(1))
	f.volumePolicy = vp
	return f
}

// withUsage is inv with usage the events subscriber recorded.
func withUsage(inv inventory.Inventory) inventory.Inventory {
	for i := range inv.Images {
		if inv.Images[i].ID == "sha256:reused" {
			inv.Images[i].Usage = usage.Record{LastUsed: daysAgo(2), Uses: 6}
		}
	}
	for i := range inv.Volumes {
		if inv.Volumes[i].Name == "named" {
			inv.Volumes[i].Usage, inv.Volumes[i].LastUsed = usage.Record{LastUsed: daysAgo(1), Uses: 3}, daysAgo(1)
		}
	}
	return inv
}

// orderOnly turns on the refinements that may only reorder candidates:
// heat, the build cache's category priority, and budget priority.
func orderOnly(t *testing.T, inv inventory.Inventory, p Policy) *Analysis {
	p.Weights.Heat = 0.9
	p.BuildCachePriority = map[string]int{"source.local": 4, "exec.cachemount": 3, "regular": 2, "frontend": 1}
	p.BuildCacheDeadAfter = 10 * duration.Day
	a := analyze(t, inv, p)
	pressure := map[string]BudgetPressure{}
	for i, c := range a.Plan.Candidates {
		pressure[c.ID] = BudgetPressure{Project: "p", Ratio: 1.5 + float64(i%3)} // over budget, unevenly
	}
	a.Prioritize(pressure)
	return a
}

// deletionSet is what a run at safety level 2 would delete: every SAFE and
// REVIEW candidate the deletion policy allows.
func deletionSet(a *Analysis) map[string]bool {
	set := map[string]bool{}
	for _, id := range a.Select(Goal{All: true, IncludeReview: true}).Candidates {
		set[id] = true
	}
	return set
}

func ids(a *Analysis) []string {
	var out []string
	for _, c := range a.Plan.Candidates {
		out = append(out, c.ID)
	}
	return out
}

// Heat, budget priority and the cache's lifecycle and priority change the
// order only: every candidate keeps its class and deletion decision.
func TestSprint4OrderOnlyRefinements(t *testing.T) {
	inv := gateHost(volumes.DefaultPolicy).build()
	off := DefaultPolicy()
	off.Weights.Heat = 0
	a, b := analyze(t, inv, off), orderOnly(t, inv, off)
	if slices.Equal(ids(a), ids(b)) {
		t.Fatalf("the refinements changed no order, the test proves nothing: %v", ids(a))
	}
	if got, want := slices.Sorted(slices.Values(ids(b))), slices.Sorted(slices.Values(ids(a))); !slices.Equal(got, want) {
		t.Fatalf("candidates %v, want %v", got, want)
	}
	// Both views: the plan's candidates (what Select and the executor read)
	// and the analysis's own (what Explain and Recheck read).
	inPlan := map[string]*Candidate{}
	for i := range b.Plan.Candidates {
		inPlan[b.Plan.Candidates[i].ID] = &b.Plan.Candidates[i]
	}
	for _, c := range a.Plan.Candidates {
		for _, d := range []*Candidate{inPlan[c.ID], b.cand(c.ID)} {
			if d.Class != c.Class || (d.Deletion == nil) != (c.Deletion == nil) || (d.Deletion != nil && d.Deletion.Skip != c.Deletion.Skip) {
				t.Errorf("%s: %s %+v, was %s %+v", c.ID, d.Class, d.Deletion, c.Class, c.Deletion)
			}
		}
	}
}

// Sprint 4's keeping rules on top of the defaults (keep-latest, a
// project's retention, stricter volume types, recorded usage) with the
// order-only refinements: nothing becomes deletable that wasn't.
func TestSprint4DeletesNothingNew(t *testing.T) {
	off := DefaultPolicy()
	off.Weights.Heat = 0
	before := deletionSet(analyze(t, gateHost(volumes.DefaultPolicy).build(), off))

	strict := volumes.DefaultPolicy
	strict.Types = map[volumes.Type]volumes.Rule{volumes.TypeAnonymous: volumes.RuleReview, volumes.TypeNamed: volumes.RuleProtect}
	on := off
	on.ImageKeepLatest = 2
	on.Projects = map[string]ProjectPolicy{"shop": {Retention: 90 * duration.Day}}
	after := deletionSet(orderOnly(t, withUsage(gateHost(strict).build()), on))

	for id := range after {
		if !before[id] {
			t.Errorf("%s became deletable", id)
		}
	}
	if len(after) >= len(before) {
		t.Errorf("the keeping rules kept nothing, the test proves nothing: %v", slices.Sorted(maps.Keys(after)))
	}
}

// The most aggressive Sprint 4 settings (the shortest retentions, per
// category and per project; volumes on; every refinement) still never
// delete what Sprint 2's classification keeps or protects: what a running
// container uses, protected labels, :latest tags, production and
// external volumes, bind mounts.
func TestSprint4KeepsWhatClassificationKeeps(t *testing.T) {
	inv := withUsage(gateHost(volumes.DefaultPolicy).build())
	sprint2 := noReview()
	sprint2.StoppedContainerRetention, sprint2.ImageRetention, sprint2.VolumeRetention, sprint2.BuildCacheRetention = 0, 0, 0, 0
	sprint2.ProjectRetention = false
	sprint2.Types[Volume] = TypeRule{Enabled: ptr(true)}
	base := analyze(t, inv, sprint2)
	kept := map[string]bool{}
	for _, id := range base.ix.ids {
		if c := base.cand(id); c == nil || c.Class == Protected || c.Class == External {
			kept[id] = true
		}
	}
	for _, id := range []string{"image:sha256:run", "image:sha256:prot", "image:sha256:tool", "volume:data", "volume:db_production", "volume:nfs", "container:web"} {
		if !kept[id] {
			t.Fatalf("the fixture should have Sprint 2 keep %s", id)
		}
	}

	p := sprint2
	p.BuildCacheMaxAge = map[string]time.Duration{"regular": duration.Day}
	p.Projects = map[string]ProjectPolicy{"shop": {Retentions: map[Type]time.Duration{Container: duration.Day, Image: duration.Day}}}
	del := deletionSet(orderOnly(t, inv, p))
	for id := range del {
		if kept[id] {
			t.Errorf("%s: kept by classification, yet in the deletion set", id)
		}
	}
	if len(del) == 0 {
		t.Error("nothing deletable, the test proves nothing")
	}
}
