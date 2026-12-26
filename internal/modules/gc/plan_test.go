package gc

import (
	"bytes"
	"strings"
	"testing"
)

func TestMatchTag(t *testing.T) {
	for _, tt := range []struct {
		pattern, ref string
		want         bool
	}{
		{"*:latest", "nginx:latest", true},
		{"*:latest", "quay.io/minio/mc:latest", true}, // * crosses "/"
		{"*:latest", "nginx:1.27", false},
		{"*:latest", "nginx:latest-alpine", false},
		{"postgres:1?", "postgres:16", true},
		{"postgres:1?", "postgres:9", false},
		{"registry.local/*", "registry.local/team/app:2", true},
		{"*", "anything:goes", true},
		{"app:*-prod", "app:2026-10-prod", true},
		{"app:*-prod", "app:2026-10-dev", false},
	} {
		if got := matchTag(tt.pattern, tt.ref); got != tt.want {
			t.Errorf("matchTag(%q, %q) = %t, want %t", tt.pattern, tt.ref, got, tt.want)
		}
	}
}

func TestScoring(t *testing.T) {
	f := newFixture().
		image("sha256:big", []string{"b"}, tags("big:1"), digest("b@sha256:1"), created(daysAgo(200)), sizes(5000, 0)).
		image("sha256:small", []string{"s"}, tags("small:1"), digest("s@sha256:1"), created(daysAgo(200)), sizes(50, 0)).
		image("sha256:young", []string{"y"}, tags("young:1"), digest("y@sha256:1"), created(daysAgo(10)), sizes(5000, 0)).
		image("sha256:active", []string{"a"}, tags("active:1"), digest("a@sha256:1"), created(daysAgo(200)),
			imgLabels("com.orca.project", "live"), sizes(5000, 0)).
		image("sha256:other", []string{"o"}, tags("other:1"), digest("o@sha256:1"), sizes(1, 0)).
		container("livec", "livec", "sha256:other", "running", now).labelContainer("livec", "com.orca.project", "live")

	a := analyze(t, f.build(), noReview())
	big, small, young, active := a.cand("image:sha256:big"), a.cand("image:sha256:small"), a.cand("image:sha256:young"), a.cand("image:sha256:active")
	if !(big.Score > small.Score) {
		t.Errorf("more reclaim must score higher: big %.1f, small %.1f", big.Score, small.Score)
	}
	if !(big.Score > young.Score) {
		t.Errorf("older must score higher: big %.1f, young %.1f", big.Score, young.Score)
	}
	if !(big.Score > active.Score) || active.ScoreBreakdown.Activity != 1 {
		t.Errorf("an active project must lower the score: big %.1f, active %.1f (%+v)", big.Score, active.Score, active.ScoreBreakdown)
	}
	// Breakdown for big: reclaim 1 (the largest), age 1 (200 days > 90),
	// heat 1 (ICE), so a reclaim score of 100; a pullable image has risk 2,
	// so safety 50; score 100 × 50 / 100 = 50.
	if b := big.ScoreBreakdown; b.Reclaim != 1 || b.Age != 1 || b.Heat != 1 || big.Heat != HeatIce || big.ReclaimScore != 100 || big.SafetyScore != 50 || big.Score != 50 {
		t.Errorf("big breakdown %+v, reclaim %.1f, safety %.1f, score %.1f; want 1, 1, 100, 50, 50", b, big.ReclaimScore, big.SafetyScore, big.Score)
	}
	// The active project (activity 1) lowers safety by the activity weight:
	// 50 × (1 − 0.2) = 40. It also makes the image at least WARM (heat 1/3):
	// reclaim 100 × (0.5 + 0.3 + 0.3/3) / 1.1 = 81.8; score 81.8 × 40 / 100.
	if active.SafetyScore != 40 || active.ReclaimScore != 81.8 || active.Score != 32.7 || active.Heat != HeatWarm || active.ScoreBreakdown.Heat != 0.333 {
		t.Errorf("active: reclaim %.1f, safety %.1f, score %.1f, heat %s; want 81.8, 40, 32.7, WARM", active.ReclaimScore, active.SafetyScore, active.Score, active.Heat)
	}
	if big.Risk != 2 || big.Efficiency != 2500 {
		t.Errorf("pullable image risk/efficiency = %d/%.0f, want 2/2500", big.Risk, big.Efficiency)
	}

	// Weights change the order, never the class.
	p := noReview()
	p.Weights = Weights{Reclaim: 0, Age: 0, Activity: 5, Ambiguity: 5}
	b := analyze(t, f.build(), p)
	for _, c := range a.Plan.Candidates {
		if got := class(b, c.ID); got != c.Class {
			t.Errorf("%s: weights changed the class from %s to %s", c.ID, c.Class, got)
		}
	}
}

func TestExplainAndWhyNot(t *testing.T) {
	a := analyze(t, sharedBase().build(), noReview())

	// A kept layer: why is it not a candidate? Because the running web
	// container uses app, which contains it.
	id, err := a.Resolve(strings.TrimPrefix(layerID("base"), "layer:sha256:")[:12])
	if err != nil {
		t.Fatal(err)
	}
	e, err := a.Explain(id)
	if err != nil {
		t.Fatal(err)
	}
	if e.Status != StatusKept || e.KeptBy == nil || e.KeptBy.Root.Category != RootRunning {
		t.Fatalf("base layer explanation = %+v", e)
	}
	var path []string
	for _, l := range e.KeptBy.Path {
		path = append(path, l.Name)
	}
	if got := strings.Join(path, " > "); got != "web > app:1 > "+shortID(strings.TrimPrefix(id, "layer:")) {
		t.Errorf("kept-by path = %q", got)
	}

	// A candidate, resolved by tag.
	id, err = a.Resolve("tool:1")
	if err != nil {
		t.Fatal(err)
	}
	e, _ = a.Explain(id)
	if e.Status != StatusCandidate || e.Candidate.Class != Safe || e.KeptBy != nil {
		t.Errorf("tool explanation = %+v", e)
	}

	// A layer only tool uses: freed with it.
	e, _ = a.Explain(layerID("base", "tool"))
	if e.Status != StatusFreedWith || !containsText(e.Notes, "freed when image tool:1 is removed") {
		t.Errorf("tool layer explanation = %+v", e)
	}

	// Resolution: container name, volume name, unknown, ambiguous.
	for ref, want := range map[string]string{"old": "container:old", "data": "volume:data", "/home/me/src": "bindmount:/home/me/src"} {
		if got, err := a.Resolve(ref); err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v; want %s", ref, got, err, want)
		}
	}
	if _, err := a.Resolve("nothing-here"); err == nil {
		t.Error("an unknown reference must fail")
	}
}

func TestResolveAmbiguous(t *testing.T) {
	f := newFixture().
		image("sha256:abc111", []string{"x"}, sizes(1, 0)).
		image("sha256:abc222", []string{"y"}, sizes(1, 0))
	a := analyze(t, f.build(), noReview())
	if _, err := a.Resolve("abc"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("err = %v, want ambiguity", err)
	}
	if id, err := a.Resolve("abc2"); err != nil || id != "image:sha256:abc222" {
		t.Errorf("Resolve(abc2) = %s, %v", id, err)
	}
}

func TestPlanRoundTripAndFormat(t *testing.T) {
	a := analyze(t, sharedBase().build(), DefaultPolicy())
	var buf bytes.Buffer
	if err := a.Plan.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"format": "orca.plan/v1"`) || !strings.Contains(buf.String(), `"reclaimable_size"`) {
		t.Fatalf("unexpected plan JSON:\n%s", buf.String()[:300])
	}
	p, err := ReadPlan(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if d := DiffPlans(a.Plan, p); !d.Empty() || !d.SameSnapshot || !d.SamePolicy {
		t.Errorf("a plan must equal itself after a round trip: %+v", d)
	}

	for _, bad := range []string{`{"format":"orca.plan/v9"}`, `{"format":"something"}`, `not json`} {
		if _, err := ReadPlan(strings.NewReader(bad)); err == nil {
			t.Errorf("ReadPlan(%s) should fail", bad)
		}
	}
}

func TestDiffPlans(t *testing.T) {
	oldPlan := analyze(t, sharedBase().build(), noReview()).Plan

	// Later: the old container is gone, a new dangling image appeared and
	// the tool image became REVIEW (the operator now reviews large ones).
	f := sharedBase().image("sha256:new", []string{"n"}, sizes(10, 0))
	f.containers = f.containers[:1]
	p := noReview()
	p.ReviewLarge = 1
	newPlan := analyze(t, f.build(), p).Plan

	d := DiffPlans(oldPlan, newPlan)
	if d.SameSnapshot || d.SamePolicy {
		t.Errorf("both snapshot and policy changed: %+v", d)
	}
	if len(d.Added) != 1 || d.Added[0].ID != "image:sha256:new" {
		t.Errorf("added = %+v", d.Added)
	}
	if len(d.Removed) != 1 || d.Removed[0].ID != "container:old" {
		t.Errorf("removed = %+v", d.Removed)
	}
	if len(d.Changed) != 1 || d.Changed[0].ID != "image:sha256:tool" || d.Changed[0].OldClass != Safe || d.Changed[0].NewClass != Review {
		t.Errorf("changed = %+v", d.Changed)
	}
}

func TestSafetyRanksEqualReclaim(t *testing.T) {
	// Same size, same age: the easier a resource is to get back, the safer,
	// and the higher it ranks.
	f := newFixture().
		image("sha256:pull", []string{"p"}, tags("pull:1"), digest("p@sha256:1"), created(daysAgo(200)), sizes(500, 0)).
		image("sha256:dang", []string{"d"}, created(daysAgo(200)), sizes(500, 0)).
		buildCache("cache1", 500, daysAgo(200))
	f.volume("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") // a 64-hex name: anonymous
	inv := f.build()
	inv.Volumes[0].Size = 500
	inv.Volumes[0].CreatedAt = daysAgo(200)
	a := analyze(t, inv, noReview())

	want := map[string]float64{
		"buildcache:cache1": 100, // risk 1: rebuilt by the next build
		"image:sha256:dang": 100, // risk 1: untagged
		"image:sha256:pull": 50,  // risk 2: pull again
		"volume:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa": 25, // risk 4: anonymous, its data is gone
	}
	for id, safety := range want {
		c := a.cand(id)
		if c == nil || c.SafetyScore != safety || c.ReclaimScore != 100 || c.Score != safety {
			t.Errorf("%s: %+v, want safety %.0f, reclaim 100, score %.0f", id, c, safety, safety)
		}
	}
}

func TestSafetyStaysWithinBounds(t *testing.T) {
	// Weights above 1 would make a safety factor negative: it stops at 0.
	f := newFixture().
		image("sha256:a", []string{"a"}, tags("a:1"), digest("a@sha256:1"), imgLabels("com.orca.project", "live"), sizes(10, 0)).
		image("sha256:o", []string{"o"}, tags("o:1"), digest("o@sha256:1"), sizes(1, 0)).
		container("livec", "livec", "sha256:o", "running", now).labelContainer("livec", "com.orca.project", "live")
	p := noReview()
	p.Weights = Weights{Reclaim: 0, Age: 0, Activity: 5, Ambiguity: 5}
	c := analyze(t, f.build(), p).cand("image:sha256:a")
	if c.SafetyScore != 0 || c.ReclaimScore != 0 || c.Score != 0 {
		t.Errorf("extreme weights: reclaim %.1f, safety %.1f, score %.1f; want 0, 0, 0", c.ReclaimScore, c.SafetyScore, c.Score)
	}
}

func TestPlanYAML(t *testing.T) {
	a := analyze(t, recheckBase().build(), recheckPolicy())
	a.Select(Goal{All: true})
	p := a.Plan
	// Strings YAML would read as something else, or must quote.
	p.Candidates[0].Reasons = []string{"true", "123", "null", "2026-01-02", "a: b", "- x", "#c", "two\nlines", ""}
	p.Candidates[0].Name = "on"
	var y bytes.Buffer
	if err := p.WriteYAML(&y); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(y.String(), "format: orca.plan/v1\ngenerated_at: ") || strings.Contains(y.String(), "{") ||
		!strings.Contains(y.String(), "\ndaemon:\n  id: daemon-1\n") {
		t.Fatalf("not a block YAML plan:\n%.400s", y.String())
	}
	var j bytes.Buffer
	if err := p.WriteJSON(&j); err != nil {
		t.Fatal(err)
	}
	fromYAML, err := ReadPlan(bytes.NewReader(y.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	fromJSON, err := ReadPlan(bytes.NewReader(j.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	var a1, a2 bytes.Buffer
	_ = fromYAML.WriteJSON(&a1)
	_ = fromJSON.WriteJSON(&a2)
	if a1.String() != a2.String() || a2.String() != j.String() {
		t.Errorf("YAML and JSON read back differently:\n%s\n---\n%s", a1.String(), a2.String())
	}

	// A person may add comments while reviewing it.
	commented := "# reviewed\n" + strings.Replace(y.String(), "\ncandidates:\n", "\ncandidates: # all of them\n", 1)
	if q, err := ReadPlan(strings.NewReader(commented)); err != nil || len(q.Candidates) != len(p.Candidates) {
		t.Errorf("commented plan: %v", err)
	}

	for bad, want := range map[string]string{
		"format: orca.plan/v9\n":            "unsupported plan format",
		"format: something\n":               "not an Orca plan",
		"- a list\n":                        "not an Orca plan",
		"format: [unclosed\n":               "not an Orca plan",
		"format: orca.plan/v1\nformat: x\n": "not an Orca plan", // duplicate key
	} {
		if _, err := ReadPlan(strings.NewReader(bad)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ReadPlan(%q) = %v, want %q", bad, err, want)
		}
	}
}
