package gc

import (
	"strings"
	"testing"
)

func none(string) bool { return false }

func TestSafeHolds(t *testing.T) {
	a := analyze(t, recheckBase().build(), recheckPolicy())
	for _, id := range []string{"container:old", "image:sha256:y", "volume:" + strings.Repeat("a", 64)} {
		if u := a.Safe(id, none); u != nil {
			t.Errorf("%s: %v, want SAFE", id, u)
		}
	}
	// A REVIEW candidate can clear the floor: the class is the selection's
	// business.
	p := recheckPolicy()
	p.ReviewLarge = 4000
	a = analyze(t, recheckBase().build(), p)
	if a.cand("image:sha256:x").Class != Review {
		t.Fatalf("x is %s", a.cand("image:sha256:x").Class)
	}
	if u := a.Safe("image:sha256:x", func(id string) bool { return id == "container:old" }); u != nil {
		t.Errorf("REVIEW x once its container is removed: %v", u)
	}
}

func TestSafeClauses(t *testing.T) {
	base := func() (*fixture, Policy) { return recheckBase(), recheckPolicy() }
	for name, tt := range map[string]struct {
		setup  func(f *fixture, p *Policy) *Analysis
		id     string
		clause Clause
		why    string
	}{
		"a running container is a root": {func(f *fixture, p *Policy) *Analysis {
			return analyze(t, f.container("web", "web", "sha256:y", "running", now).build(), *p)
		}, "container:web", NotRoot, "container is running"},
		"a protected volume is a root": {func(f *fixture, p *Policy) *Analysis {
			f.volume("keep", "orca.gc.protected", "true")
			return analyze(t, f.build(), *p)
		}, "volume:keep", NotRoot, "protected: label orca.gc.protected"},
		"a build in use is a root": {func(f *fixture, p *Policy) *Analysis {
			inv := f.buildCache("c1", 10, now).build()
			inv.BuildCache[0].InUse = true
			return analyze(t, inv, *p)
		}, "buildcache:c1", NotRoot, "in use by a running build"},
		"an image a running container uses is reachable": {func(f *fixture, p *Policy) *Analysis {
			return analyze(t, f.container("web", "web", "sha256:y", "running", now).build(), *p)
		}, "image:sha256:y", NotReachable, "kept by container web (container is running)"},
		"an image a stopped container uses is referenced": {func(f *fixture, p *Policy) *Analysis {
			return analyze(t, f.build(), *p)
		}, "image:sha256:x", NoActiveRefs, "container old uses it"},
		"a volume a stopped container mounts is referenced": {func(f *fixture, p *Policy) *Analysis {
			return analyze(t, f.container("db", "db", "sha256:y", "exited", daysAgo(50), volMount("data", "/d")).volume("data").build(), *p)
		}, "volume:data", NoActiveRefs, "container db mounts it"},
		"the policy disables the type": {func(f *fixture, p *Policy) *Analysis {
			p.Types[Image] = TypeRule{Enabled: ptr(false)}
			return analyze(t, f.build(), *p)
		}, "image:sha256:y", PolicyPermits, "disabled by gc.images.enabled"},
		"the score is too low": {func(f *fixture, p *Policy) *Analysis {
			p.Types[Image] = TypeRule{Enabled: ptr(true), MinScore: ptr(100.0)}
			return analyze(t, f.build(), *p)
		}, "image:sha256:y", PolicyPermits, "score below 100"},
		"a bind mount is host data": {func(f *fixture, p *Policy) *Analysis {
			return analyze(t, f.container("dev", "dev", "sha256:y", "exited", daysAgo(50), bindMount("/home/me/src", "/src")).build(), *p)
		}, "bindmount:/home/me/src", TypeSupported, "orca never deletes a bindmount"},
		"an external volume is outside Docker": {func(f *fixture, p *Policy) *Analysis {
			return analyze(t, f.externalVolume("nfs").build(), *p)
		}, "volume:nfs", TypeSupported, "volume data lives outside Docker-managed storage"},
		"unknown to the look": {func(f *fixture, p *Policy) *Analysis {
			return analyze(t, f.build(), *p)
		}, "image:sha256:nope", Validated, "not in the latest look at Docker"},
	} {
		f, p := base()
		a := tt.setup(f, &p)
		u := a.Safe(tt.id, none)
		if u == nil || u.Clause != tt.clause || !strings.HasPrefix(u.Why, tt.why) {
			t.Errorf("%s: %+v, want %s: %s...", name, u, tt.clause, tt.why)
		}
	}
}

func TestSafeLayersAreNeverDeleted(t *testing.T) {
	a := analyze(t, recheckBase().build(), recheckPolicy())
	for id, r := range a.ix.res {
		if r.typ != Layer {
			continue
		}
		if u := a.Safe(id, none); u == nil || u.Clause != TypeSupported {
			t.Errorf("layer %s: %v", id, u)
		}
		return
	}
	t.Fatal("no layer in the fixture")
}

func TestSafeIgnoresWhatTheRunRemoved(t *testing.T) {
	// The look still shows container old using x; the run removed old.
	a := analyze(t, recheckBase().build(), recheckPolicy())
	removed := func(id string) bool { return id == "container:old" }
	if u := a.Safe("image:sha256:x", removed); u != nil {
		t.Errorf("after the run removed its container: %v", u)
	}
	// Project membership is grouping, not a reference.
	f := recheckBase()
	f.containers = nil
	f.container("c", "c", "sha256:y", "exited", daysAgo(50))
	f.labelContainer("c", "com.docker.compose.project", "shop")
	a = analyze(t, f.build(), recheckPolicy())
	if u := a.Safe("container:c", none); u != nil {
		t.Errorf("a project member: %v", u)
	}
}

func TestUnsafeError(t *testing.T) {
	u := &Unsafe{NoActiveRefs, "container old uses it"}
	if got := u.Error(); got != "not SAFE (no active references): container old uses it" {
		t.Errorf("Error() = %q", got)
	}
}

func TestDeletable(t *testing.T) {
	for typ, want := range map[Type]bool{Container: true, Image: true, Volume: true, BuildCache: true,
		BindMount: false, Layer: false, Log: false, Project: false} {
		if Deletable(typ) != want {
			t.Errorf("Deletable(%s) = %t", typ, !want)
		}
	}
}
