package gc

import (
	"slices"
	"strings"
	"testing"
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
