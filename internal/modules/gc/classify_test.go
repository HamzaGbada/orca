package gc

import (
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/volumes"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

func class(a *Analysis, id string) Class {
	if c := a.cand(id); c != nil {
		return c.Class
	}
	return ""
}

func TestAbsoluteRoots(t *testing.T) {
	f := newFixture().
		image("sha256:keep", []string{"k"}, tags("keep:1"), digest("k@sha256:1"), imgLabels("orca.gc.protected", "true"), sizes(10, 0)).
		image("sha256:typo", []string{"t"}, tags("typo:1"), digest("t@sha256:1"), imgLabels("orca.gc.protected", "yes"), sizes(10, 0)).
		image("sha256:off", []string{"o"}, tags("off:1"), digest("o@sha256:1"), imgLabels("orca.gc.protected", "false"), sizes(10, 0)).
		volume("pg_production").
		volume("db").
		container("dbc", "dbc", "sha256:off", "exited", daysAgo(40), volMount("db", "/var/lib/mysql")).
		container("paused", "paused", "sha256:off", "paused", now)

	a := analyze(t, f.build(), noReview())
	for id, want := range map[string]Class{
		"image:sha256:keep":    Protected, // orca.gc.protected=true
		"image:sha256:typo":    Protected, // a typo still protects (fail safe)
		"volume:pg_production": Protected, // protected name pattern
		"volume:db":            Protected, // mounted at a protected path
	} {
		if got := class(a, id); got != want {
			t.Errorf("%s: class %q, want %s", id, got, want)
		}
	}
	// "false" does not protect, but the paused container is live: it keeps
	// the image (in use, not protected).
	if c := a.cand("image:sha256:off"); c != nil || !a.mark.marked("image:sha256:off") {
		t.Errorf("image used by a paused container must be kept, got %+v", c)
	}
	if c := a.cand("container:paused"); c != nil {
		t.Errorf("a paused container is live, never a candidate: %+v", c)
	}
}

func TestProtectedIsNeverSafe(t *testing.T) {
	// Unused, huge, ancient, untagged: everything says "delete", but the
	// label protects it.
	f := newFixture().image("sha256:p", []string{"p"}, imgLabels("orca.gc.protected", "true"), created(daysAgo(900)), sizes(1<<40, 0))
	a := analyze(t, f.build(), DefaultPolicy())
	c := a.cand("image:sha256:p")
	if c == nil || c.Class != Protected || c.ReclaimableSize != 0 || c.Score != 0 {
		t.Fatalf("protected image = %+v, want PROTECTED with no reclaim and no score", c)
	}
}

func TestPolicyRootsAndOperatorOverrides(t *testing.T) {
	build := func() *fixture {
		return newFixture().
			image("sha256:latest", []string{"l"}, tags("quay.io/team/app:latest"), digest("l@sha256:1"), sizes(10, 0)).
			image("sha256:pinned", []string{"p"}, tags("app:1.2"), digest("p@sha256:2"), sizes(10, 0)).
			container("recent", "recent", "sha256:pinned", "exited", daysAgo(2)).
			buildCache("child", 5, daysAgo(1), "parent").
			buildCache("parent", 7, daysAgo(30)).
			buildCache("stale", 9, daysAgo(30)).
			image("sha256:proj", []string{"q"}, tags("proj:1"), digest("q@sha256:3"), imgLabels("com.orca.project", "med", "com.orca.retention", "30d"), sizes(10, 0)).
			container("projc", "projc", "sha256:proj", "exited", daysAgo(4)).
			labelContainer("projc", "com.orca.project", "med")
	}

	a := analyze(t, build().build(), noReview())
	for id, want := range map[string]Class{
		"image:sha256:latest": Protected, // *:latest matches across registry paths
		"container:recent":    Protected, // stopped 2 days ago, 7d retention
		"buildcache:child":    Protected, // used yesterday, 7d retention
		"buildcache:stale":    Safe,
		"image:sha256:proj":   Protected, // project med: retention 30d, activity 4 days ago
		"container:projc":     Protected,
	} {
		if got := class(a, id); got != want {
			t.Errorf("%s: class %q, want %s", id, got, want)
		}
	}
	// The kept cache record keeps its parent; the retained container keeps
	// its image.
	if !a.mark.marked("buildcache:parent") || !a.mark.marked("image:sha256:pinned") {
		t.Error("dependencies of policy roots must be kept")
	}
	if c := a.cand("image:sha256:proj"); !containsText(c.Reasons, "project med has com.orca.retention=30d, last activity 4 days ago") {
		t.Errorf("project retention reason missing: %v", c.Reasons)
	}

	// The operator disables every policy root category.
	p := noReview()
	p.ProtectedTags, p.StoppedContainerRetention, p.BuildCacheRetention, p.ProjectRetention = nil, 0, 0, false
	a = analyze(t, build().build(), p)
	for _, id := range []string{"image:sha256:latest", "container:recent", "buildcache:child", "buildcache:parent", "image:sha256:proj", "container:projc"} {
		if got := class(a, id); got != Safe {
			t.Errorf("with policy roots disabled, %s: class %q, want SAFE", id, got)
		}
	}
}

func TestProjectRetentionExpiredAndFailSafe(t *testing.T) {
	f := newFixture().
		image("sha256:old", []string{"o"}, tags("old:1"), digest("o@sha256:1"), imgLabels("com.orca.project", "legacy", "com.orca.retention", "7d"), sizes(10, 0)).
		container("legacyc", "legacyc", "sha256:old", "exited", daysAgo(20)).labelContainer("legacyc", "com.orca.project", "legacy").
		image("sha256:bad", []string{"b"}, tags("bad:1"), digest("b@sha256:1"), imgLabels("com.orca.project", "odd", "com.orca.retention", "forever"), sizes(10, 0))

	a := analyze(t, f.build(), noReview())
	if got := class(a, "image:sha256:old"); got != Safe {
		t.Errorf("retention elapsed 13 days ago: class %q, want SAFE", got)
	}
	c := a.cand("image:sha256:bad")
	if c == nil || c.Class != Protected || !containsText(c.Reasons, "not a duration: kept to be safe") {
		t.Errorf("unreadable retention must protect: %+v", c)
	}
}

func TestReviewHeuristics(t *testing.T) {
	f := newFixture().
		image("sha256:fresh", []string{"f"}, tags("fresh:1"), digest("f@sha256:1"), created(now.Add(-3*time.Hour)), sizes(10, 0)).
		image("sha256:huge", []string{"h"}, tags("huge:1"), digest("h@sha256:1"), sizes(20e9, 0)).
		image("sha256:local", []string{"lb"}, tags("mine:dev"), sizes(10, 0)).
		image("sha256:dangling", []string{"d"}, sizes(10, 0)).
		image("sha256:unknown", []string{"u"}, tags("u:1"), digest("u@sha256:1"), sizes(10, 11)).
		image("sha256:ambig", []string{"am"}, tags("am:1"), digest("am@sha256:1"), imgLabels("com.orca.project", "a", "com.docker.compose.project", "b"), sizes(10, 0)).
		volume("named").
		volume("scratch", "orca.gc.temporary", "true").
		container("zero", "zero", "sha256:dangling", "exited", daysAgo(30))

	inv := f.build()
	// The zero container has a known, empty writable layer and an unknown
	// (unmeasured) log: that must not count as "size unknown".
	for i := range inv.Containers {
		if inv.Containers[i].ID == "zero" {
			inv.Containers[i].SizeRw = 0
			inv.Containers[i].Log.Path = "/var/lib/docker/containers/zero/zero-json.log"
		}
	}
	a := analyze(t, inv, DefaultPolicy())

	for id, want := range map[string]string{
		"image:sha256:fresh":   "created or used 3 hours ago",
		"image:sha256:huge":    "large: would free 20GB",
		"image:sha256:local":   "built locally and never pushed",
		"image:sha256:unknown": "size unknown",
		"image:sha256:ambig":   "ambiguous project ownership",
		"volume:named":         "named volume: it may hold persistent data",
	} {
		c := a.cand(id)
		if c == nil || c.Class != Review || !containsText(c.Reasons, want) {
			t.Errorf("%s = %+v, want REVIEW because %q", id, c, want)
		}
	}
	for _, id := range []string{"image:sha256:dangling", "volume:scratch", "container:zero"} {
		if got := class(a, id); got != Safe {
			t.Errorf("%s: class %q, want SAFE (reasons: %v)", id, got, a.cand(id))
		}
	}
	if z := a.cand("container:zero"); z.ReclaimExact {
		t.Error("an unmeasured log makes the container's reclaim a lower bound")
	}
}

func TestDependencyPropagation(t *testing.T) {
	// The stopped container has a huge writable layer (REVIEW); its image
	// is SAFE on its own but can only go after the container, so it needs
	// review too.
	f := newFixture().
		image("sha256:img", []string{"i"}, tags("img:1"), digest("i@sha256:1"), sizes(10, 0)).
		container("c", "c", "sha256:img", "exited", daysAgo(40))
	inv := f.build()
	inv.Containers[0].SizeRw = 20e9

	a := analyze(t, inv, DefaultPolicy())
	img := a.cand("image:sha256:img")
	if class(a, "container:c") != Review || img.Class != Review {
		t.Fatalf("container %s, image %s; want both REVIEW", class(a, "container:c"), img.Class)
	}
	if len(img.RemoveFirst) != 1 || img.RemoveFirst[0] != "container:c" || !containsText(img.Reasons, "can only be removed after container c") {
		t.Errorf("image dependency not explained: RemoveFirst=%v reasons=%v", img.RemoveFirst, img.Reasons)
	}
}

func TestExternalVolume(t *testing.T) {
	a := analyze(t, newFixture().externalVolume("nfs-share").build(), noReview())
	if got := class(a, "volume:nfs-share"); got != External {
		t.Errorf("unused external volume: class %q, want EXTERNAL", got)
	}
}

func TestDeterministic(t *testing.T) {
	inv := sharedBase().build()
	var first bytes.Buffer
	if err := analyze(t, inv, DefaultPolicy()).Plan.WriteJSON(&first); err != nil {
		t.Fatal(err)
	}
	// Same inventory, any input order: byte-identical plan.
	for i := 0; i < 20; i++ {
		inv := sharedBase().build()
		r := rand.New(rand.NewSource(int64(i)))
		r.Shuffle(len(inv.Images), func(a, b int) { inv.Images[a], inv.Images[b] = inv.Images[b], inv.Images[a] })
		r.Shuffle(len(inv.Containers), func(a, b int) { inv.Containers[a], inv.Containers[b] = inv.Containers[b], inv.Containers[a] })
		r.Shuffle(len(inv.Layers), func(a, b int) { inv.Layers[a], inv.Layers[b] = inv.Layers[b], inv.Layers[a] })
		var again bytes.Buffer
		if err := analyze(t, inv, DefaultPolicy()).Plan.WriteJSON(&again); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first.Bytes(), again.Bytes()) {
			t.Fatalf("plan changed with input order (seed %d)", i)
		}
	}
}

func TestEveryCandidateIsExplained(t *testing.T) {
	a := analyze(t, sharedBase().build(), DefaultPolicy())
	if len(a.Plan.Candidates) == 0 {
		t.Fatal("expected candidates")
	}
	for _, c := range a.Plan.Candidates {
		if len(c.Reasons) == 0 || c.Summary == "" {
			t.Errorf("%s has no reason", c.ID)
		}
	}
}

// TestImageOriginByStore: a repository digest shows an image was pulled on
// the classic store only; the containerd image store gives local builds one
// too, so there a tagged image's origin is unknown: REVIEW.
func TestImageOriginByStore(t *testing.T) {
	f := newFixture().
		image("sha256:pulled", []string{"p"}, tags("pulled:1"), digest("docker.io/library/pulled@sha256:1")).
		image("sha256:dangling", []string{"d"})
	a := analyze(t, f.build(), DefaultPolicy())
	if c := a.cand("image:sha256:pulled"); c.Class != Safe || c.Risk != 2 || !containsText(c.Reasons, "can be pulled again from its registry") {
		t.Errorf("classic store: %+v, want SAFE, risk 2, can be pulled again", c)
	}

	f.containerd = true
	a = analyze(t, f.build(), DefaultPolicy())
	c := a.cand("image:sha256:pulled")
	if c.Class != Review || c.Summary != "origin unknown (containerd image store)" ||
		!containsText(c.Reasons, "needs review: origin unknown: the containerd image store gives local builds a repository digest too") ||
		containsText(c.Reasons, "can be pulled again") {
		t.Errorf("containerd store: %+v, want REVIEW, origin unknown", c)
	}
	if c.Risk != 10 {
		t.Errorf("containerd store: risk %d, want 10: a possible local build (5), doubled for REVIEW", c.Risk)
	}
	if got := class(a, "image:sha256:dangling"); got != Safe {
		t.Errorf("containerd store, dangling image: %s, want SAFE (no tag to lose)", got)
	}
}

// A project's per-type retention replaces the global one for the
// project's own resources only, shorter or longer; volume retention keeps
// recent volumes; a com.orca.retention label longer than
// gc.retention_bounds.max is capped at it.
func TestRetentionOverrides(t *testing.T) {
	f := newFixture().
		image("sha256:base", []string{"base"}, tags("base:1"), digest("base@sha256:1"), sizes(10, 0)).
		container("ci-old", "ci-old", "sha256:base", "exited", daysAgo(3)).labelContainer("ci-old", "com.docker.compose.project", "ci").
		container("free", "free", "sha256:base", "exited", daysAgo(3)).
		container("web-old", "web-old", "sha256:base", "exited", daysAgo(8)).labelContainer("web-old", "com.orca.project", "web").
		image("sha256:ci", []string{"ci"}, tags("ci:1"), digest("ci@sha256:1"), imgLabels("com.docker.compose.project", "ci"), created(daysAgo(5)), sizes(10, 0)).
		image("sha256:other", []string{"ot"}, tags("other:1"), digest("ot@sha256:1"), sizes(10, 0)).
		volume("vold").
		volume("vci", "com.docker.compose.project", "ci").
		image("sha256:long", []string{"lo"}, tags("long:1"), digest("lo@sha256:1"), imgLabels("com.orca.project", "long", "com.orca.retention", "365d"), sizes(10, 0)).
		container("long-c", "long-c", "sha256:long", "exited", daysAgo(20)).labelContainer("long-c", "com.orca.project", "long").
		image("sha256:fresh", []string{"fr"}, tags("fresh:1"), digest("fr@sha256:1"), imgLabels("com.orca.project", "fresh", "com.orca.retention", "365d"), sizes(10, 0)).
		container("fresh-c", "fresh-c", "sha256:fresh", "exited", daysAgo(5)).labelContainer("fresh-c", "com.orca.project", "fresh")

	p := noReview()
	p.VolumeRetention = 60 * duration.Day
	p.RetentionMax = 10 * duration.Day
	p.Projects = map[string]ProjectPolicy{
		"ci":  {Retentions: map[Type]time.Duration{Container: duration.Day, Image: 9 * duration.Day, Volume: 7 * duration.Day}},
		"web": {Retentions: map[Type]time.Duration{Container: 10 * duration.Day}},
	}
	a := analyze(t, f.build(), p)
	for _, tt := range []struct {
		id, reason string // reason "": not kept by a retention
	}{
		{"container:ci-old", ""}, // 3 days > ci's 1d
		{"container:free", "last used 3 days ago, within the 7d retention for stopped containers"},
		{"container:web-old", "last used 8 days ago, within the 10d retention for stopped containers of project web (projects.web.containers.retention)"},
		{"image:sha256:ci", "created 5 days ago, within the 9d image retention of project ci (projects.ci.images.retention)"},
		{"image:sha256:other", ""}, // gc.images.retention is 0
		{"volume:vold", "created 30 days ago, within the 60d volume retention"},
		{"volume:vci", ""},        // 30 days > ci's 7d
		{"image:sha256:long", ""}, // 365d label capped at 10d; last activity 20 days ago
		{"image:sha256:fresh", "project fresh has com.orca.retention=365d, capped at gc.retention_bounds.max: 10d, last activity 5 days ago"},
	} {
		c := a.cand(tt.id)
		switch {
		case c == nil:
			t.Errorf("%s: not a candidate", tt.id)
		case tt.reason == "" && c.Class == Protected:
			t.Errorf("%s: protected (%v), want no retention to keep it", tt.id, c.Reasons)
		case tt.reason != "" && (c.Class != Protected || !containsText(c.Reasons, tt.reason)):
			t.Errorf("%s: %s %v, want protected: %q", tt.id, c.Class, c.Reasons, tt.reason)
		}
	}
	if got := a.Plan.Policy.Projects["ci"].Retentions; got[Container] != "1d" || got[Volume] != "7d" || a.Plan.Policy.RetentionMax != "10d" || a.Plan.Policy.VolumeRetention != "60d" {
		t.Errorf("plan policy: %+v, ci %+v", a.Plan.Policy, got)
	}
}

// gc.images.keep_latest keeps the N newest images of each repository,
// those in use counting toward N; a registry port is not a tag.
func TestKeepLatest(t *testing.T) {
	img := func(f *fixture, id, tag string, days float64) *fixture {
		return f.image("sha256:"+id, []string{id}, tags(tag), digest(tag+"@sha256:1"), created(daysAgo(days)), sizes(10, 0))
	}
	f := newFixture()
	img(f, "a1", "app:1", 90)
	img(f, "a2", "app:2", 60)
	img(f, "a3", "app:3", 30)
	img(f, "a4", "app:4", 10)
	f.container("web", "web", "sha256:a4", "running", now)
	img(f, "s1", "reg:5000/svc:a", 50)
	img(f, "s2", "reg:5000/svc:b", 40)
	img(f, "s3", "reg:5000/svc:c", 20)
	img(f, "o1", "reg:5000/other:x", 5)
	img(f, "t1", "tie:1", 7) // equal creation times: by ID
	img(f, "t2", "tie:2", 7)
	img(f, "t3", "tie:3", 7)
	f.image("sha256:dang", []string{"dang"}, created(daysAgo(1)))

	p := noReview()
	p.ProtectedTags = nil
	p.ImageKeepLatest = 2
	a := analyze(t, f.build(), p)
	for id, kept := range map[string]bool{"a1": false, "a2": false, "a3": true, "s1": false, "s2": true, "s3": true, "o1": true, "t1": true, "t2": true, "t3": false, "dang": false} {
		c := a.cand("image:sha256:" + id)
		if got := c.Class == Protected; got != kept {
			t.Errorf("%s: %s %v, kept %v", id, c.Class, c.Reasons, kept)
		}
	}
	if c := a.cand("image:sha256:a3"); !containsText(c.Reasons, "one of the 2 newest images of repository app (gc.images.keep_latest)") {
		t.Errorf("a3: %v", c.Reasons)
	}
	if a.Plan.Policy.ImageKeepLatest != 2 {
		t.Errorf("plan policy: %+v", a.Plan.Policy)
	}

	p.ImageKeepLatest = 0
	a = analyze(t, f.build(), p)
	for _, id := range []string{"a3", "s3"} {
		if got := class(a, "image:sha256:"+id); got != Safe {
			t.Errorf("keep_latest 0, %s: %s, want SAFE", id, got)
		}
	}
}

// volumes.types decides what an unused volume becomes in the plan: a
// review rule sends a disposable type to REVIEW, protect makes it a
// protected root; classes follow, never the other way round.
func TestVolumeTypeRules(t *testing.T) {
	f := newFixture().
		volume(hexName64("a")).
		volume("scratch", "orca.gc.temporary", "true").
		volume("data")
	a := analyze(t, f.build(), noReview())
	for id, want := range map[string]Class{"volume:" + hexName64("a"): Safe, "volume:scratch": Safe, "volume:data": Review} {
		if got := class(a, id); got != want {
			t.Errorf("defaults, %s: %s, want %s", id, got, want)
		}
	}

	f.volumePolicy.Types = map[volumes.Type]volumes.Rule{volumes.TypeAnonymous: volumes.RuleReview, volumes.TypeTemporary: volumes.RuleProtect, volumes.TypeNamed: volumes.RuleProtect}
	a = analyze(t, f.build(), noReview())
	c := a.cand("volume:" + hexName64("a"))
	if c.Class != Review || c.Summary != "anonymous volume, review required by volumes.types.anonymous" {
		t.Errorf("anonymous under review: %s %q", c.Class, c.Summary)
	}
	for _, id := range []string{"volume:scratch", "volume:data"} {
		if c := a.cand(id); c.Class != Protected || !containsText(c.Reasons, "protected by volumes.types.") {
			t.Errorf("%s under protect: %s %v", id, c.Class, c.Reasons)
		}
	}
}

// hexName64 is a generated-looking anonymous volume name.
func hexName64(seed string) string {
	return strings.Repeat(fmt.Sprintf("%x", seed[0]), 32)
}
