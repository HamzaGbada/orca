package gc

import (
	"slices"
	"strings"
	"testing"

	"github.com/HamzaGbada/orca/internal/extensions/fsmeasure"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
)

// onDisk sets the data-root filesystem of an inventory.
func onDisk(inv inventory.Inventory, used, avail int64) inventory.Inventory {
	c := fsmeasure.Capacity{TotalBytes: used + avail, UsedBytes: used, AvailBytes: avail}
	st := pressure.Evaluate(c, pressure.DefaultThresholds)
	inv.Disk = &st
	return inv
}

// threeImages are SAFE images of 1000, 500 and 100 bytes: the larger, the
// higher the score.
func threeImages() *fixture {
	return newFixture().
		image("sha256:a", []string{"a"}, tags("a:1"), digest("a@sha256:1"), sizes(1000, 0)).
		image("sha256:b", []string{"b"}, tags("b:1"), digest("b@sha256:1"), sizes(500, 0)).
		image("sha256:c", []string{"c"}, tags("c:1"), digest("c@sha256:1"), sizes(100, 0))
}

func TestRequired(t *testing.T) {
	for _, tt := range []struct {
		used, avail int64
		target      float64
		want        int64
	}{
		{80, 20, 65, 15},
		{60, 40, 65, 0},   // already below
		{65, 35, 65, 0},   // exactly at the target
		{90, 0, 50, 45},   // a full disk
		{0, 0, 65, 0},     // empty filesystem
		{999, 1, 99.9, 0}, // 99.9% of 1000 is 999
	} {
		c := fsmeasure.Capacity{UsedBytes: tt.used, AvailBytes: tt.avail}
		if got := required(c, tt.target); got != tt.want {
			t.Errorf("required(used %d, avail %d, %g%%) = %d, want %d", tt.used, tt.avail, tt.target, got, tt.want)
		}
	}
}

func TestSelectGreedyStopsAtTarget(t *testing.T) {
	p := noReview()
	p.DiskTarget = 90 // 10000 bytes used of 10000: free 1000
	a := analyze(t, onDisk(threeImages().build(), 10000, 0), p)
	s := a.Select(Goal{})
	if !slices.Equal(s.Candidates, []string{"image:sha256:a"}) || !s.Reached || s.Recovered != 1000 || s.Required != 1000 {
		t.Errorf("target 90%%: got %+v, want only the highest-scored image", s)
	}
	if s.DiskAfter == nil || *s.DiskAfter != 90 {
		t.Errorf("disk after = %v, want 90", s.DiskAfter)
	}
	if got := a.SelectionStatus("image:sha256:b"); got != "not selected: the goal is met by higher-ranked candidates" {
		t.Errorf("status of b = %q", got)
	}
	if got := a.SelectionStatus("image:sha256:a"); got != "selected: number 1 of 1 in the deletion order" {
		t.Errorf("status of a = %q", got)
	}

	p.DiskTarget = 85 // free 1500: a, then b
	s = analyze(t, onDisk(threeImages().build(), 10000, 0), p).Select(Goal{})
	if !slices.Equal(s.Candidates, []string{"image:sha256:a", "image:sha256:b"}) || !s.Reached {
		t.Errorf("target 85%%: got %v", s.Candidates)
	}

	p.DiskTarget = 50 // free 5000: everything is not enough
	s = analyze(t, onDisk(threeImages().build(), 10000, 0), p).Select(Goal{})
	if len(s.Candidates) != 3 || s.Reached || !strings.Contains(s.Note, "short of the 5kB needed") {
		t.Errorf("target 50%%: got %+v, want all three and the goal not reached", s)
	}
}

func TestSelectNothingNeeded(t *testing.T) {
	a := analyze(t, onDisk(threeImages().build(), 100, 900), noReview()) // 10% used
	s := a.Select(Goal{})
	if len(s.Candidates) != 0 || !s.Reached || !strings.Contains(s.Note, "already below the 65% target") {
		t.Errorf("below target: %+v", s)
	}
	if got := a.SelectionStatus("image:sha256:a"); !strings.Contains(got, "already below") {
		t.Errorf("status = %q, want the reason nothing was selected", got)
	}

	// --all and --free ignore the target.
	if s := a.Select(Goal{All: true}); len(s.Candidates) != 3 || !s.Reached || s.Goal != GoalAll {
		t.Errorf("--all: %+v", s)
	}
	if s := a.Select(Goal{Free: 1200}); len(s.Candidates) != 2 || !s.Reached || s.Goal != GoalFree {
		t.Errorf("--free 1200: %+v", s.Candidates)
	}
}

func TestSelectRemoteDaemon(t *testing.T) {
	a := analyze(t, threeImages().build(), noReview()) // no disk information
	s := a.Select(Goal{})
	if len(s.Candidates) != 0 || s.Reached || s.DiskUsed != nil || !strings.Contains(s.Note, "unknown") {
		t.Errorf("remote: %+v, want nothing selected and a note", s)
	}
	if s := a.Select(Goal{Free: 1}); len(s.Candidates) != 1 || s.DiskAfter != nil {
		t.Errorf("remote --free: %+v", s)
	}
}

func TestSelectDependencyUnit(t *testing.T) {
	build := func() inventory.Inventory {
		return onDisk(newFixture().
			image("sha256:x", []string{"x"}, tags("x:1"), digest("x@sha256:1"), sizes(5000, 0)).
			container("old", "old", "sha256:x", "exited", daysAgo(60)).
			build(), 10000, 0)
	}
	p := noReview()
	p.DiskTarget = 80
	a := analyze(t, build(), p)
	s := a.Select(Goal{})
	// The image ranks first, but its container must go before it.
	if !slices.Equal(s.Candidates, []string{"container:old", "image:sha256:x"}) {
		t.Errorf("order = %v, want the container before its image", s.Candidates)
	}

	p.Types[Container] = TypeRule{Enabled: ptr(false)}
	a = analyze(t, build(), p)
	s = a.Select(Goal{})
	if len(s.Candidates) != 0 || len(s.Held) != 1 || s.Held[0].Kind != HeldBlocked ||
		!strings.Contains(s.Held[0].Reason, "must be removed after container old, which is skipped by the deletion policy") {
		t.Errorf("container deletion disabled: %+v, want the image blocked", s)
	}
	if got := a.SelectionStatus("image:sha256:x"); !strings.HasPrefix(got, "not selected: must be removed after container old") {
		t.Errorf("status = %q", got)
	}
}

func TestSelectIncludeReview(t *testing.T) {
	inv := onDisk(newFixture().
		image("sha256:safe", []string{"s"}, tags("safe:1"), digest("s@sha256:1"), sizes(100, 0)).
		image("sha256:local", []string{"l"}, tags("local:1"), sizes(9000, 0)). // built locally: REVIEW
		build(), 10000, 0)
	p := noReview()
	p.DiskTarget = 50
	a := analyze(t, inv, p)

	s := a.Select(Goal{})
	if !slices.Equal(s.Candidates, []string{"image:sha256:safe"}) || s.Reached || !strings.Contains(s.Note, "--include-review would add 1") {
		t.Errorf("default: %+v, want SAFE only and a hint", s)
	}
	s = a.Select(Goal{IncludeReview: true})
	// SAFE first, even though the REVIEW image scores higher.
	if !slices.Equal(s.Candidates, []string{"image:sha256:safe", "image:sha256:local"}) || !s.Reached {
		t.Errorf("--include-review: %v", s.Candidates)
	}
}

func TestSelectMaxDeletionCountsSharedLayers(t *testing.T) {
	// Two images of 100 exclusive bytes each share a 1000-byte layer that
	// only goes when both do.
	inv := onDisk(newFixture().
		image("sha256:one", []string{"s", "one"}, tags("one:1"), digest("o@sha256:1"), sizes(1100, 1000)).
		image("sha256:two", []string{"s", "two"}, tags("two:1"), digest("t@sha256:1"), sizes(1100, 1000)).
		size([]string{"s"}, 1000).size([]string{"s", "one"}, 100).size([]string{"s", "two"}, 100).
		build(), 10000, 0)
	p := noReview()
	p.DiskTarget = 1

	s := analyze(t, inv, p).Select(Goal{})
	if len(s.Candidates) != 2 || s.Recovered != 1200 || !s.RecoveredExact {
		t.Errorf("no cap: %+v, want both images and the shared layer (1200)", s)
	}

	p.MaxDeletion = 500
	s = analyze(t, inv, p).Select(Goal{})
	if len(s.Candidates) != 1 || s.Recovered != 100 || s.HeldCount(HeldCapped) != 1 {
		t.Errorf("cap 500: %+v, want one image: the second frees 1100 more with the shared layer", s)
	}
	if s.Recovered > p.MaxDeletion {
		t.Errorf("recovered %d exceeds the cap %d", s.Recovered, p.MaxDeletion)
	}
}

func TestSelectNeverPicksProtectedOrSkipped(t *testing.T) {
	inv := onDisk(newFixture().
		image("sha256:keep", []string{"k"}, tags("keep:1"), imgLabels("orca.gc.protected", "true"), sizes(9000, 0)).
		image("sha256:low", []string{"l"}, tags("low:1"), digest("l@sha256:1"), sizes(10, 0)).
		volume("tmp", "orca.gc.temporary", "true").
		build(), 10000, 0)
	p := noReview()
	p.Types[Image] = TypeRule{Enabled: ptr(true), MinScore: f64(1000)}
	s := analyze(t, inv, p).Select(Goal{All: true})
	if len(s.Candidates) != 0 {
		t.Errorf("selected %v: protected, below the minimum score, or of a disabled type", s.Candidates)
	}
}

// Budget pressure (gc.budget_priority) orders candidates within a class
// only: an over-budget project's small image is selected before larger
// ones, the most over budget first, but a REVIEW candidate stays after
// every SAFE one however far over budget, and a ratio of 1 changes nothing.
func TestPrioritize(t *testing.T) {
	p := noReview()
	p.ReviewLarge = 1000 // a (1000 bytes) is REVIEW
	f := threeImages().image("sha256:d", []string{"d"}, tags("d:1"), digest("d@sha256:1"), sizes(300, 0))
	a := analyze(t, f.build(), p)
	a.Prioritize(map[string]BudgetPressure{
		"image:sha256:a": {"huge", 9},
		"image:sha256:c": {"small", 1.5},
		"image:sha256:b": {"mid", 1.2},
		"image:sha256:d": {"full", 1}, // at its limit, not over
	})
	var order []string
	for _, c := range a.Plan.Candidates {
		order = append(order, c.ID)
	}
	if want := []string{"image:sha256:c", "image:sha256:b", "image:sha256:d", "image:sha256:a"}; !slices.Equal(order, want) {
		t.Errorf("order %v, want %v", order, want)
	}
	if c := a.Plan.Candidates[0]; c.Class != Safe || c.Budget == nil || *c.Budget != (BudgetPressure{"small", 1.5}) {
		t.Errorf("first: %+v", c)
	}
	if a.cands["image:sha256:d"].Budget != nil || a.cands["image:sha256:a"].Class != Review || a.cands["image:sha256:c"].Budget == nil {
		t.Errorf("candidates: d %+v, a %+v, c %+v", a.cands["image:sha256:d"].Budget, a.cands["image:sha256:a"], a.cands["image:sha256:c"].Budget)
	}
	if s := a.Select(Goal{Free: 100}); !slices.Equal(s.Candidates, []string{"image:sha256:c"}) {
		t.Errorf("selection %v, want the over-budget image first, though the smallest", s.Candidates)
	}
}

// disk.min_free: the deletion set also frees enough to get back above it.
func TestSelectMinFree(t *testing.T) {
	p := noReview()
	p.DiskTarget, p.MinFree = 95, 1400 // 95%: 500 to free; 1400 free: 1400
	s := analyze(t, onDisk(threeImages().build(), 10000, 0), p).Select(Goal{})
	if s.Required != 1400 || !slices.Equal(s.Candidates, []string{"image:sha256:a", "image:sha256:b"}) ||
		s.DiskFree == nil || *s.DiskFree != 0 {
		t.Errorf("min_free 1400: %+v", s)
	}
	p.MinFree = 400 // the target asks more
	if s := analyze(t, onDisk(threeImages().build(), 10000, 0), p).Select(Goal{}); s.Required != 500 {
		t.Errorf("target over min_free: required %d, want 500", s.Required)
	}
	p.DiskTarget, p.MinFree = 65, 1000 // 10% used, 900 free: 100 to free
	if s := analyze(t, onDisk(threeImages().build(), 100, 900), p).Select(Goal{}); s.Required != 100 || len(s.Candidates) != 1 || *s.DiskFree != 900 {
		t.Errorf("below the target, short of min_free: %+v", s)
	}
	p.MinFree = 900 // exactly free enough
	if s := analyze(t, onDisk(threeImages().build(), 100, 900), p).Select(Goal{}); s.Required != 0 || !s.Reached {
		t.Errorf("min_free met: %+v", s)
	}
	if a := analyze(t, onDisk(threeImages().build(), 100, 900), p); a.Plan.Policy.MinFree != 900 {
		t.Errorf("plan policy min_free %d", a.Plan.Policy.MinFree)
	}
}

// scheduler.max_objects: at most N candidates, a unit whole or not at all.
func TestSelectMaxObjects(t *testing.T) {
	inv := onDisk(newFixture().
		image("sha256:x", []string{"x"}, tags("x:1"), digest("x@sha256:1"), sizes(5000, 0)).
		container("old", "old", "sha256:x", "exited", daysAgo(60)).
		image("sha256:b", []string{"b"}, tags("b:1"), digest("b@sha256:1"), sizes(500, 0)).
		image("sha256:c", []string{"c"}, tags("c:1"), digest("c@sha256:1"), sizes(100, 0)).
		build(), 10000, 0)
	a := analyze(t, inv, noReview())
	s := a.Select(Goal{All: true, MaxObjects: 1})
	// x needs its container first: two objects, held; b fits, then neither
	// c nor the container alone does.
	if !slices.Equal(s.Candidates, []string{"image:sha256:b"}) || s.MaxObjects != 1 || s.HeldCount(HeldObjects) != 3 {
		t.Errorf("max 1: %+v", s)
	}
	if got := a.SelectionStatus("image:sha256:c"); got != "not selected: selecting it would exceed scheduler.max_objects (1 per orca daemon cycle)" {
		t.Errorf("status %q", got)
	}
	if s := a.Select(Goal{All: true, MaxObjects: 2}); !slices.Equal(s.Candidates, []string{"container:old", "image:sha256:x"}) {
		t.Errorf("max 2: %v", s.Candidates)
	}
	if s := a.Select(Goal{All: true, MaxObjects: 4}); len(s.Candidates) != 4 || len(s.Held) != 0 {
		t.Errorf("max 4: %+v", s)
	}
	p := noReview()
	p.DiskTarget = 1 // all of it is not enough anyway
	s = analyze(t, inv, p).Select(Goal{MaxObjects: 3})
	if len(s.Candidates) != 3 || s.Reached || !strings.Contains(s.Note, "; scheduler.max_objects (3) held back 1 candidate(s)") {
		t.Errorf("target, max 3: %+v", s)
	}
}
