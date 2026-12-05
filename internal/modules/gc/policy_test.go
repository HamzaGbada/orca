package gc

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/shared/duration"
)

func f64(v float64) *float64 { return &v }

func TestDeletionPrecedence(t *testing.T) {
	base := func() Policy { return DefaultPolicy() }
	tests := []struct {
		name       string
		policy     func() Policy
		typ        Type
		project    string
		enabled    bool
		enabledBy  string
		minScore   *float64
		minScoreBy string
	}{
		{"defaults: images enabled", base, Image, "", true, "gc.images.enabled", nil, ""},
		{"defaults: volumes need an opt-in", base, Volume, "", false, "gc.volumes.enabled", nil, ""},
		{"global min score", func() Policy { p := base(); p.MinScore = f64(10); return p },
			Image, "", true, "gc.images.enabled", f64(10), "gc.min_score"},
		{"type beats global", func() Policy {
			p := base()
			p.MinScore = f64(10)
			p.Types[Image] = TypeRule{Enabled: ptr(true), MinScore: f64(60)}
			return p
		}, Image, "web", true, "gc.images.enabled", f64(60), "gc.images.min_score"},
		{"project beats type", func() Policy {
			p := base()
			p.Types[Image] = TypeRule{Enabled: ptr(true), MinScore: f64(60)}
			p.Projects = map[string]ProjectPolicy{"web": {Types: map[Type]TypeRule{Image: {MinScore: f64(80)}}}}
			return p
		}, Image, "web", true, "gc.images.enabled", f64(80), "projects.web.images.min_score"},
		{"project enables volumes", func() Policy {
			p := base()
			p.Projects = map[string]ProjectPolicy{"test": {Types: map[Type]TypeRule{Volume: {Enabled: ptr(true)}}}}
			return p
		}, Volume, "test", true, "projects.test.volumes.enabled", nil, ""},
		{"another project's rule does not apply", func() Policy {
			p := base()
			p.Projects = map[string]ProjectPolicy{"test": {Types: map[Type]TypeRule{Volume: {Enabled: ptr(true)}}}}
			return p
		}, Volume, "prod", false, "gc.volumes.enabled", nil, ""},
		{"project disables images", func() Policy {
			p := base()
			p.Projects = map[string]ProjectPolicy{"web": {Types: map[Type]TypeRule{Image: {Enabled: ptr(false)}}}}
			return p
		}, Image, "web", false, "projects.web.images.enabled", nil, ""},
	}
	for _, tt := range tests {
		d := tt.policy().deletionRule(tt.typ, tt.project)
		if d.Enabled != tt.enabled || d.EnabledBy != tt.enabledBy {
			t.Errorf("%s: enabled %v by %q, want %v by %q", tt.name, d.Enabled, d.EnabledBy, tt.enabled, tt.enabledBy)
		}
		if (d.MinScore == nil) != (tt.minScore == nil) || (d.MinScore != nil && *d.MinScore != *tt.minScore) || d.MinScoreBy != tt.minScoreBy {
			t.Errorf("%s: min score %v by %q, want %v by %q", tt.name, d.MinScore, d.MinScoreBy, tt.minScore, tt.minScoreBy)
		}
	}
}

func TestDeletionPolicyNeverChangesClass(t *testing.T) {
	f := newFixture().
		image("sha256:app", []string{"a"}, tags("app:1"), digest("a@sha256:1"), sizes(100, 0)).
		image("sha256:keep", []string{"k"}, tags("keep:1"), imgLabels("orca.gc.protected", "true"), sizes(10, 0)).
		volume("tmp", "orca.gc.temporary", "true")

	p := noReview()
	p.Types[Image] = TypeRule{Enabled: ptr(true), MinScore: f64(1000)}
	a := analyze(t, f.build(), p)

	img := a.cand("image:sha256:app")
	if img == nil || img.Class != Safe || img.Deletion == nil || !strings.HasPrefix(img.Deletion.Skip, "score below 1000 (gc.images.min_score)") {
		t.Errorf("image under the minimum score: want SAFE and skipped, got %+v / %+v", img, img.Deletion)
	}
	vol := a.cand("volume:tmp")
	if vol == nil || vol.Class != Safe || vol.Deletion == nil || vol.Deletion.Skip != "disabled by gc.volumes.enabled" {
		t.Errorf("volume with deletion disabled by default: want SAFE and skipped, got %+v", vol)
	}
	if c := a.cand("image:sha256:keep"); c == nil || c.Class != Protected || c.Deletion != nil {
		t.Errorf("explicit protection comes first: PROTECTED, no deletion policy at all; got %+v", c)
	}

	p.Types[Image] = TypeRule{Enabled: ptr(true)}
	p.Types[Volume] = TypeRule{Enabled: ptr(true)}
	a = analyze(t, f.build(), p)
	for _, id := range []string{"image:sha256:app", "volume:tmp"} {
		if c := a.cand(id); c.Class != Safe || c.Deletion == nil || c.Deletion.Skip != "" {
			t.Errorf("%s: allowed by policy, got %+v", id, c.Deletion)
		}
	}
}

func TestStrictProjectProtection(t *testing.T) {
	f := newFixture().
		image("sha256:base", []string{"b"}, tags("base:1"), digest("b@sha256:1"), sizes(10, 0)).
		image("sha256:med", []string{"m"}, tags("med:1"), digest("m@sha256:1"), imgLabels("com.orca.project", "med"), sizes(10, 0)).
		container("api", "api", "sha256:base", "exited", daysAgo(60), volMount("medvol", "/data")).labelContainer("api", "com.orca.project", "med").
		volume("medvol", "com.orca.project", "med").
		volume("tmp", "orca.gc.temporary", "true")

	p := noReview()
	p.Projects = map[string]ProjectPolicy{"med": {Protection: ProtectStrict}}
	a := analyze(t, f.build(), p)

	for _, id := range []string{"container:api", "image:sha256:med", "volume:medvol"} {
		c := a.cand(id)
		if c == nil || c.Class != Protected || c.Summary != "project protection" || !containsText(c.Reasons, "projects.med.protection") {
			t.Errorf("%s: want PROTECTED by the project, got %+v", id, c)
		}
	}
	// The project's container uses base: a dependency of a protected
	// resource is kept, not deleted.
	if c := a.cand("image:sha256:base"); c != nil || !a.mark.marked("image:sha256:base") {
		t.Errorf("dependency of a protected project must be kept, got %+v", c)
	}
	if got := class(a, "volume:tmp"); got != Safe {
		t.Errorf("resources outside the project are unaffected: %q", got)
	}

	// Without the rule, the same resources are candidates.
	a = analyze(t, f.build(), noReview())
	if got := class(a, "container:api"); got != Safe {
		t.Errorf("without strict protection: container %q, want SAFE", got)
	}
}

func TestImageRetention(t *testing.T) {
	f := newFixture().
		image("sha256:new", []string{"n"}, tags("new:1"), digest("n@sha256:1"), created(daysAgo(3)), sizes(10, 0)).
		image("sha256:old", []string{"o"}, tags("old:1"), digest("o@sha256:1"), created(daysAgo(60)), sizes(10, 0)).
		image("sha256:used", []string{"u"}, tags("used:1"), digest("u@sha256:1"), created(daysAgo(60)), sizes(10, 0)).
		container("c", "c", "sha256:used", "exited", daysAgo(2))

	p := noReview()
	p.StoppedContainerRetention = 0 // let the container go, keep the image by its last use
	p.ImageRetention = 7 * duration.Day
	a := analyze(t, f.build(), p)

	if c := a.cand("image:sha256:new"); c == nil || c.Class != Protected || !containsText(c.Reasons, "created 3 days ago, within the 7d image retention") {
		t.Errorf("recent image: want PROTECTED by image retention, got %+v", c)
	}
	if c := a.cand("image:sha256:used"); c == nil || c.Class != Protected || !containsText(c.Reasons, "last used by a container") {
		t.Errorf("recently used image: want PROTECTED, got %+v", c)
	}
	if c := a.cand("image:sha256:old"); c == nil || c.Class != Safe || !containsText(c.Reasons, "outside the 7d image retention") {
		t.Errorf("old image: want SAFE outside the retention, got %+v", c)
	}

	p.ImageRetention = 0
	if got := class(analyze(t, f.build(), p), "image:sha256:new"); got != Safe {
		t.Errorf("retention 0 turns the root off: %q, want SAFE", got)
	}
}

func TestProjectRetentionFromConfig(t *testing.T) {
	// The project was last active 20 days ago.
	build := func(label string) *fixture {
		kv := []string{"com.orca.project", "shop"}
		if label != "" {
			kv = append(kv, "com.orca.retention", label)
		}
		return newFixture().
			image("sha256:shop", []string{"s"}, tags("shop:1"), digest("s@sha256:1"), imgLabels(kv...), sizes(10, 0)).
			container("shopc", "shopc", "sha256:shop", "exited", daysAgo(20)).labelContainer("shopc", "com.orca.project", "shop")
	}
	tests := []struct {
		label      string
		configured time.Duration
		want       Class
		reason     string
	}{
		{"", 30 * duration.Day, Protected, "projects.shop.retention: 30d, last activity"},
		{"", 10 * duration.Day, Safe, ""},
		{"10d", 30 * duration.Day, Protected, "projects.shop.retention: 30d (longer than its com.orca.retention=10d, which is ignored)"},
		{"30d", 10 * duration.Day, Protected, "com.orca.retention=30d (longer than projects.shop.retention: 10d, which is ignored)"},
		{"10d", 0, Safe, ""},
	}
	for _, tt := range tests {
		p := noReview()
		p.StoppedContainerRetention = 0
		if tt.configured > 0 {
			p.Projects = map[string]ProjectPolicy{"shop": {Retention: tt.configured}}
		}
		c := analyze(t, build(tt.label).build(), p).cand("image:sha256:shop")
		if c == nil || c.Class != tt.want || (tt.reason != "" && !containsText(c.Reasons, tt.reason)) {
			t.Errorf("label %q, configured %v: got %+v, want %s with %q", tt.label, tt.configured, c, tt.want, tt.reason)
		}
	}
}

func TestPolicyValidateConflicts(t *testing.T) {
	tests := map[string]func(p *Policy){
		"strict and enabled": func(p *Policy) {
			p.Projects = map[string]ProjectPolicy{"med": {Protection: ProtectStrict, Types: map[Type]TypeRule{Volume: {Enabled: ptr(true)}}}}
		},
		"retention while project retention is off": func(p *Policy) {
			p.ProjectRetention = false
			p.Projects = map[string]ProjectPolicy{"web": {Retention: duration.Day}}
		},
		"unknown protection":  func(p *Policy) { p.Projects = map[string]ProjectPolicy{"web": {Protection: "loose"}} },
		"empty project name":  func(p *Policy) { p.Projects = map[string]ProjectPolicy{"": {}} },
		"NaN global score":    func(p *Policy) { p.MinScore = f64(math.NaN()) },
		"infinite type score": func(p *Policy) { p.Types[Image] = TypeRule{Enabled: ptr(true), MinScore: f64(math.Inf(1))} },
		"NaN project score": func(p *Policy) {
			p.Projects = map[string]ProjectPolicy{"web": {Types: map[Type]TypeRule{Image: {MinScore: f64(math.NaN())}}}}
		},
	}
	for name, mutate := range tests {
		p := DefaultPolicy()
		mutate(&p)
		if err := p.Validate(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}

	// Strict protection with deletion explicitly disabled is consistent.
	p := DefaultPolicy()
	p.Projects = map[string]ProjectPolicy{"med": {Protection: ProtectStrict, Types: map[Type]TypeRule{Volume: {Enabled: ptr(false)}}}}
	if err := p.Validate(); err != nil {
		t.Errorf("strict + enabled: false: %v", err)
	}
}

func TestPolicyVersionCoversDeletionRules(t *testing.T) {
	a, b := DefaultPolicy(), DefaultPolicy()
	if a.Version() != b.Version() {
		t.Fatal("equal policies must have equal versions")
	}
	b.Projects = map[string]ProjectPolicy{"web": {Types: map[Type]TypeRule{Image: {MinScore: f64(5)}}}}
	if a.Version() == b.Version() {
		t.Error("a project rule must change the policy version")
	}
	b = DefaultPolicy()
	b.Types[Volume] = TypeRule{Enabled: ptr(true)}
	if a.Version() == b.Version() {
		t.Error("a type rule must change the policy version")
	}
}
