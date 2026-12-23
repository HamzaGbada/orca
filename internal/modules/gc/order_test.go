package gc

import (
	"slices"
	"strings"
	"testing"

	"github.com/HamzaGbada/orca/internal/modules/inventory"
)

// mixedSet has one candidate of each deletable type, plus an image whose
// stopped container must go first and a larger independent image.
func mixedSet() *fixture {
	f := newFixture().
		image("sha256:x", []string{"x"}, tags("x:1"), digest("x@sha256:1"), sizes(5000, 0)).
		container("old", "old", "sha256:x", "exited", daysAgo(60)).
		image("sha256:big", []string{"g"}, tags("big:1"), digest("g@sha256:1"), sizes(9000, 0)).
		buildCache("cache1", 10, daysAgo(200))
	f.volume(strings.Repeat("a", 64))
	return f
}

func TestDeletionOrder(t *testing.T) {
	p := noReview()
	p.Types[Volume] = TypeRule{Enabled: ptr(true)}
	a := analyze(t, mixedSet().build(), p)
	s := a.Select(Goal{All: true})
	// Build cache, then the container, then images by rank (big scores
	// higher than x), then volumes; the container is before its image.
	want := []string{"buildcache:cache1", "container:old", "image:sha256:big", "image:sha256:x", "volume:" + strings.Repeat("a", 64)}
	if !slices.Equal(s.Candidates, want) {
		t.Errorf("order = %v\nwant    %v", s.Candidates, want)
	}
	if err := a.Plan.CheckOrder(); err != nil {
		t.Errorf("CheckOrder: %v", err)
	}
	if got := a.SelectionStatus("image:sha256:x"); got != "selected: number 4 of 5 in the deletion order" {
		t.Errorf("status = %q", got)
	}
}

func TestDeletionOrderDependencyBeatsTypeOrder(t *testing.T) {
	// The type order puts containers before images; a dependency the other
	// way round wins over it.
	a := analyze(t, mixedSet().build(), noReview())
	a.cands["container:old"].RemoveFirst = []string{"image:sha256:big"}
	ordered, cyclic := a.deletionOrder([]string{"container:old", "image:sha256:big"})
	if len(cyclic) != 0 || !slices.Equal(ordered, []string{"image:sha256:big", "container:old"}) {
		t.Errorf("ordered %v cyclic %v, want the image first", ordered, cyclic)
	}
}

func TestDeletionOrderWaitsForEveryDependent(t *testing.T) {
	// big must wait for the build cache and the volume; the volume comes
	// last by type, so big is only ready after it.
	p := noReview()
	p.Types[Volume] = TypeRule{Enabled: ptr(true)}
	a := analyze(t, mixedSet().build(), p)
	vol := "volume:" + strings.Repeat("a", 64)
	a.cands["image:sha256:big"].RemoveFirst = []string{"buildcache:cache1", vol}
	ordered, cyclic := a.deletionOrder([]string{"image:sha256:big", "buildcache:cache1", vol})
	if len(cyclic) != 0 || !slices.Equal(ordered, []string{"buildcache:cache1", vol, "image:sha256:big"}) {
		t.Errorf("ordered %v cyclic %v, want the image after both", ordered, cyclic)
	}
}

func TestDeletionOrderDetectsCycles(t *testing.T) {
	a := analyze(t, mixedSet().build(), noReview())
	// A cycle cannot come out of a Docker inventory; inject one.
	a.cands["image:sha256:x"].RemoveFirst = []string{"container:old"}
	a.cands["container:old"].RemoveFirst = []string{"image:sha256:x"}

	ordered, cyclic := a.deletionOrder([]string{"buildcache:cache1", "container:old", "image:sha256:x"})
	if !slices.Equal(ordered, []string{"buildcache:cache1"}) || !slices.Equal(cyclic, []string{"container:old", "image:sha256:x"}) {
		t.Errorf("ordered %v cyclic %v", ordered, cyclic)
	}

	// The selection refuses the whole set and says why.
	s := a.Select(Goal{All: true})
	if len(s.Candidates) != 0 || s.Recovered != 0 || s.Reached ||
		!strings.Contains(s.Note, "BUG: dependency cycle between container old, image x:1") {
		t.Errorf("selection with a cycle: %+v", s)
	}
	if !slices.ContainsFunc(a.Plan.Warnings, func(w string) bool { return strings.Contains(w, "dependency cycle") }) {
		t.Errorf("no warning for the cycle: %v", a.Plan.Warnings)
	}
}

func TestCheckOrderRejectsEditedPlans(t *testing.T) {
	p := noReview()
	p.ReviewLarge = 15000
	f := mixedSet().
		image("sha256:rev", []string{"r"}, tags("rev:1"), digest("r@sha256:1"), sizes(20000, 0)). // large: REVIEW
		image("sha256:keep", []string{"k"}, tags("keep:1"), digest("k@sha256:1"), imgLabels("orca.gc.protected", "true"), sizes(10, 0))
	a := analyze(t, f.build(), p)
	a.Select(Goal{All: true})
	if err := a.Plan.CheckOrder(); err != nil {
		t.Fatalf("unedited plan: %v", err)
	}
	good := slices.Clone(a.Plan.Selection.Candidates)

	for name, tt := range map[string]struct {
		edit func(pl *Plan)
		want string
	}{
		"image before its container": {func(pl *Plan) {
			pl.Selection.Candidates = []string{"image:sha256:x", "container:old"}
		}, "image x:1 comes before container old, which must be removed first"},
		"container dropped": {func(pl *Plan) {
			pl.Selection.Candidates = []string{"image:sha256:x"}
		}, "image x:1 can only be removed after container old, which is not in the set"},
		"listed twice": {func(pl *Plan) {
			pl.Selection.Candidates = append(pl.Selection.Candidates, "buildcache:cache1")
		}, "listed twice"},
		"unknown id": {func(pl *Plan) {
			pl.Selection.Candidates = []string{"image:sha256:nope"}
		}, "image:sha256:nope is not a candidate"},
		"protected": {func(pl *Plan) {
			pl.Selection.Candidates = []string{"image:sha256:keep"}
		}, "image keep:1 is PROTECTED"},
		"review not included": {func(pl *Plan) {
			pl.Selection.Candidates = []string{"image:sha256:rev"}
		}, "image rev:1 needs review"},
		"skipped by policy": {func(pl *Plan) {
			pl.Selection.Candidates = []string{"buildcache:cache1"}
			for i := range pl.Candidates {
				if pl.Candidates[i].ID == "buildcache:cache1" {
					pl.Candidates[i].Deletion = &Deletion{Skip: "disabled by gc.build_cache.enabled"}
				}
			}
		}, "does not allow deleting buildcache regular cache1"},
	} {
		pl := a.Plan
		sel := *a.Plan.Selection
		pl.Selection = &sel
		pl.Candidates = slices.Clone(a.Plan.Candidates)
		tt.edit(&pl)
		err := pl.CheckOrder()
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tt.want)
		}
	}
	if !slices.Equal(a.Plan.Selection.Candidates, good) {
		t.Fatal("the cases changed the original plan")
	}

	// REVIEW is fine when the selection includes it.
	a.Select(Goal{All: true, IncludeReview: true})
	if !slices.Contains(a.Plan.Selection.Candidates, "image:sha256:rev") {
		t.Fatalf("include-review set: %v", a.Plan.Selection.Candidates)
	}
	if err := a.Plan.CheckOrder(); err != nil {
		t.Errorf("include-review set: %v", err)
	}
	if err := (Plan{}).CheckOrder(); err != nil {
		t.Errorf("a plan without a selection: %v", err)
	}
}

// recheckBase: image x with its stopped container, image y, an anonymous
// volume; all SAFE, all selected.
func recheckBase() *fixture {
	f := newFixture().
		image("sha256:x", []string{"x"}, tags("x:1"), digest("x@sha256:1"), sizes(5000, 0)).
		container("old", "old", "sha256:x", "exited", daysAgo(60)).
		image("sha256:y", []string{"y"}, tags("y:1"), digest("y@sha256:1"), sizes(3000, 0))
	f.volume(strings.Repeat("a", 64))
	return f
}

func recheckPolicy() Policy {
	p := noReview()
	p.Types[Volume] = TypeRule{Enabled: ptr(true)}
	return p
}

func planned(t *testing.T, inv inventory.Inventory, p Policy) map[string]Candidate {
	t.Helper()
	a := analyze(t, inv, p)
	a.Select(Goal{All: true, IncludeReview: true})
	out := map[string]Candidate{}
	for _, id := range a.Plan.Selection.Candidates {
		out[id] = *a.cand(id)
	}
	if len(out) != 4 {
		t.Fatalf("selected %v, want 4", a.Plan.Selection.Candidates)
	}
	return out
}

func TestRecheckUnchanged(t *testing.T) {
	plan := planned(t, recheckBase().build(), recheckPolicy())
	now := analyze(t, recheckBase().build(), recheckPolicy())
	for id, c := range plan {
		if why := now.Recheck(c); why != "" {
			t.Errorf("%s: %q, want no change", id, why)
		}
	}
	// Orca removed the container itself: the image's remove_first shrinks.
	f := recheckBase()
	f.containers = nil
	if why := analyze(t, f.build(), recheckPolicy()).Recheck(plan["image:sha256:x"]); why != "" {
		t.Errorf("after its container was removed: %q", why)
	}
}

func TestRecheckDetectsChanges(t *testing.T) {
	vol := "volume:" + strings.Repeat("a", 64)
	plan := planned(t, recheckBase().build(), recheckPolicy())
	for name, tt := range map[string]struct {
		id     string
		change func(f *fixture, p *Policy) inventory.Inventory
		want   string
	}{
		"now in use": {"image:sha256:y", func(f *fixture, _ *Policy) inventory.Inventory {
			return f.container("web", "web", "sha256:y", "running", now).build()
		}, "no longer a candidate: kept by "},
		"gone": {"image:sha256:y", func(f *fixture, _ *Policy) inventory.Inventory {
			f.images, f.sets = f.images[:1], f.sets[:1]
			return f.build()
		}, "no longer in Docker"},
		"recreated": {vol, func(f *fixture, _ *Policy) inventory.Inventory {
			inv := f.build()
			inv.Volumes[0].CreatedAt = now
			return inv
		}, "recreated since the plan"},
		"less safe": {"image:sha256:x", func(f *fixture, p *Policy) inventory.Inventory {
			p.ReviewLarge = 4000
			return f.build()
		}, "now REVIEW: "},
		"policy": {"image:sha256:y", func(f *fixture, p *Policy) inventory.Inventory {
			p.Types[Image] = TypeRule{Enabled: ptr(false)}
			return f.build()
		}, "the deletion policy now skips it: disabled by gc.images.enabled"},
		"new dependent": {"image:sha256:y", func(f *fixture, _ *Policy) inventory.Inventory {
			return f.container("late", "late", "sha256:y", "exited", daysAgo(50)).build()
		}, "now must be removed after container late, which the plan doesn't hold"},
	} {
		p := recheckPolicy()
		inv := tt.change(recheckBase(), &p)
		why := analyze(t, inv, p).Recheck(plan[tt.id])
		if !strings.HasPrefix(why, tt.want) {
			t.Errorf("%s: %q, want %q", name, why, tt.want)
		}
	}
}

func TestRecheckAllowsSaferNow(t *testing.T) {
	// Planned as REVIEW (with --include-review), SAFE now: still removable.
	p := recheckPolicy()
	p.ReviewLarge = 4000
	plan := planned(t, recheckBase().build(), p)
	if plan["image:sha256:x"].Class != Review {
		t.Fatalf("x planned as %s", plan["image:sha256:x"].Class)
	}
	if why := analyze(t, recheckBase().build(), recheckPolicy()).Recheck(plan["image:sha256:x"]); why != "" {
		t.Errorf("REVIEW to SAFE: %q", why)
	}
}

func TestRecheckDaemon(t *testing.T) {
	a := analyze(t, recheckBase().build(), recheckPolicy())
	same := a.Plan.Daemon
	if why := a.RecheckDaemon(same); why != "" {
		t.Fatalf("same daemon: %q", why)
	}
	for name, tt := range map[string]struct {
		change func(d *DaemonRef)
		want   string
	}{
		"older plan":     {func(d *DaemonRef) { d.ID = "" }, "made by an older orca"},
		"other daemon":   {func(d *DaemonRef) { d.ID = "daemon-2" }, "another Docker daemon (daemon-2 at"},
		"data root":      {func(d *DaemonRef) { d.DataRoot = "/srv/docker" }, "data root changed since the plan (/srv/docker, now /var/lib/docker)"},
		"storage driver": {func(d *DaemonRef) { d.StorageDriver = "btrfs" }, "storage driver changed since the plan (btrfs, now overlay2)"},
	} {
		d := same
		tt.change(&d)
		if why := a.RecheckDaemon(d); !strings.Contains(why, tt.want) {
			t.Errorf("%s: %q, want %q", name, why, tt.want)
		}
	}
	// A new daemon version or address (same daemon) is fine.
	d := same
	d.Version, d.Address = "30.0.0", "tcp://127.0.0.1:2375"
	if why := a.RecheckDaemon(d); why != "" {
		t.Errorf("upgraded daemon: %q", why)
	}
}

func TestSubset(t *testing.T) {
	p := noReview()
	p.Types[Volume] = TypeRule{Enabled: ptr(true)}
	a := analyze(t, mixedSet().build(), p)
	a.Select(Goal{All: true})
	vol := "volume:" + strings.Repeat("a", 64)
	sub := a.Plan.Subset([]string{vol, "image:sha256:big", "buildcache:cache1"})
	want := []string{"buildcache:cache1", "image:sha256:big", vol} // the plan's order, not the argument's
	if !slices.Equal(sub.Selection.Candidates, want) {
		t.Errorf("subset = %v, want %v", sub.Selection.Candidates, want)
	}
	var sum int64
	for _, id := range want {
		sum += a.cand(id).ReclaimableSize
	}
	if s := sub.Selection; s.Recovered != sum || s.RecoveredExact || s.DiskAfter != nil {
		t.Errorf("recovered %d exact %v disk after %v, want %d as a lower bound", s.Recovered, s.RecoveredExact, s.DiskAfter, sum)
	}
	if err := sub.CheckOrder(); err != nil {
		t.Errorf("CheckOrder: %v", err)
	}
	if len(a.Plan.Selection.Candidates) != 5 {
		t.Errorf("the original plan changed: %v", a.Plan.Selection.Candidates)
	}
	// Leaving out what must be removed first is caught.
	if err := a.Plan.Subset([]string{"image:sha256:x"}).CheckOrder(); err == nil || !strings.Contains(err.Error(), "can only be removed after container") {
		t.Errorf("CheckOrder of an image without its container: %v", err)
	}
}
