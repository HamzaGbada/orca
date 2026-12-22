package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/gc"
)

func writePlanFile(t *testing.T, name string, cands ...gc.Candidate) string {
	t.Helper()
	p := gc.Plan{Format: gc.FormatVersion, GeneratedAt: time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC), Candidates: cands}
	path := filepath.Join(t.TempDir(), name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := p.WriteJSON(f); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPlanDiffIsOffline(t *testing.T) {
	old := writePlanFile(t, "old.json", gc.Candidate{ID: "image:a", Type: gc.Image, Name: "a:1", Class: gc.Safe, ReclaimableSize: 10})
	cur := writePlanFile(t, "new.json",
		gc.Candidate{ID: "image:a", Type: gc.Image, Name: "a:1", Class: gc.Review, ReclaimableSize: 10},
		gc.Candidate{ID: "volume:v", Type: gc.Volume, Name: "v", Class: gc.Safe, ReclaimableSize: 5})

	code, stdout, stderr := run(mustNotConnect(t), "plan", "diff", old, cur)
	if code != exitOK {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	for _, want := range []string{"+ volume", "~ image", "SAFE → REVIEW"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("diff output missing %q:\n%s", want, stdout)
		}
	}

	// Flags may appear between the arguments.
	code, stdout, _ = run(mustNotConnect(t), "plan", "diff", old, "--json", cur)
	var d gc.Diff
	if code != exitOK || json.Unmarshal([]byte(stdout), &d) != nil || len(d.Added) != 1 || len(d.Changed) != 1 {
		t.Errorf("--json diff: exit %d, output %q", code, stdout)
	}
}

func TestPlanDiffErrors(t *testing.T) {
	old := writePlanFile(t, "old.json")
	if code, _, stderr := run(mustNotConnect(t), "plan", "diff", old); code != exitUsage || !strings.Contains(stderr, "expected <old.json> <new.json>") {
		t.Errorf("one argument: exit %d, stderr %q", code, stderr)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(bad, []byte(`{"format":"orca.plan/v9"}`), 0o644)
	if code, _, stderr := run(mustNotConnect(t), "plan", "diff", old, bad); code != exitError || !strings.Contains(stderr, "unsupported plan format") {
		t.Errorf("future format: exit %d, stderr %q", code, stderr)
	}
}

func TestGCRequiresDryRun(t *testing.T) {
	connect := func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }}, nil // no GC service: planning would panic
	}
	code, _, stderr := run(connect, "gc")
	if code != exitUsage || !strings.Contains(stderr, "cannot delete anything") {
		t.Errorf("orca gc: exit %d, stderr %q", code, stderr)
	}
}

func TestExplainNeedsAResource(t *testing.T) {
	if code, _, stderr := run(mustNotConnect(t), "explain"); code != exitUsage || !strings.Contains(stderr, "expected <resource>") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	if code, _, _ := run(mustNotConnect(t), "plan", "extra"); code != exitUsage {
		t.Errorf("plan with an argument: exit %d, want usage error", code)
	}
}

func TestPlanShowsDeletionPolicy(t *testing.T) {
	sixty := 60.0
	p := gc.Plan{Candidates: []gc.Candidate{
		{ID: "volume:a", Type: gc.Volume, Name: "a", Class: gc.Safe, ReclaimableSize: 1000, ReclaimExact: true,
			Deletion: &gc.Deletion{EnabledBy: "gc.volumes.enabled", Skip: "disabled by gc.volumes.enabled"}},
		{ID: "volume:b", Type: gc.Volume, Name: "b", Class: gc.Review, ReclaimableSize: 2000, ReclaimExact: true,
			Deletion: &gc.Deletion{EnabledBy: "gc.volumes.enabled", Skip: "disabled by gc.volumes.enabled"}},
		{ID: "image:i", Type: gc.Image, Name: "i:1", Class: gc.Safe, ReclaimableSize: 5000, ReclaimExact: true, Score: 40,
			Deletion: &gc.Deletion{Enabled: true, EnabledBy: "gc.images.enabled", MinScore: &sixty, MinScoreBy: "projects.web.images.min_score",
				Skip: "score below 60 (projects.web.images.min_score)"}},
		{ID: "image:ok", Type: gc.Image, Name: "ok:1", Class: gc.Safe, ReclaimableSize: 7000, ReclaimExact: true,
			Deletion: &gc.Deletion{Enabled: true, EnabledBy: "gc.images.enabled"}},
	}}
	var b strings.Builder
	writePlan(&b, p)
	writePlanDetails(&b, p)
	out := b.String()
	for _, want := range []string{
		"SKIPPED by the deletion policy",
		"1 image                        5kB        — score below 60 (projects.web.images.min_score)",
		"2 volumes                      3kB        — disabled by gc.volumes.enabled", // SAFE and REVIEW together
		"; skipped: disabled by gc.volumes.enabled",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("plan output missing %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "; skipped:"); n != 3 {
		t.Errorf("%d detail rows marked skipped, want 3 (the allowed image is not):\n%s", n, out)
	}

	// Nothing skipped: no section.
	b.Reset()
	writePlan(&b, gc.Plan{Candidates: p.Candidates[3:]})
	if strings.Contains(b.String(), "SKIPPED") {
		t.Errorf("no skipped candidates, but the section is shown:\n%s", b.String())
	}
}

func TestExplainShowsDeletionPolicy(t *testing.T) {
	sixty := 60.0
	c := gc.Candidate{Type: gc.Image, Name: "i:1", Class: gc.Safe, Score: 40, Reasons: []string{"no container uses it"},
		Deletion: &gc.Deletion{Enabled: true, EnabledBy: "gc.images.enabled", MinScore: &sixty, MinScoreBy: "projects.web.images.min_score",
			Skip: "score below 60 (projects.web.images.min_score)"}}
	var b strings.Builder
	writeExplanation(&b, gc.Explanation{Type: gc.Image, Name: "i:1", ResourceID: "i:1", Size: -1, Status: gc.StatusCandidate, Candidate: &c}, false)
	for _, want := range []string{
		"deletion enabled: yes (gc.images.enabled)",
		"minimum score: 60 (projects.web.images.min_score); this candidate scores 40.0",
		"orca gc would skip it: score below 60",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("explain output missing %q:\n%s", want, b.String())
		}
	}
}

func TestGoalFlagErrors(t *testing.T) {
	connect := func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }}, nil // no GC service: planning would panic
	}
	for _, args := range [][]string{
		{"plan", "--all", "--free", "1GB"},
		{"plan", "--free", "lots"},
		{"plan", "--free", "0"},
		{"gc", "--dry-run", "--free", "-5GB"},
		{"explain", "x", "--all", "--free", "1GB"},
	} {
		if code, _, stderr := run(connect, args...); code != exitUsage || !strings.Contains(stderr, "--") {
			t.Errorf("orca %v: exit %d, stderr %q, want a usage error", args, code, stderr)
		}
	}
}

func TestPlanShowsSelection(t *testing.T) {
	used, after := 85.3, 69.7
	p := gc.Plan{Candidates: []gc.Candidate{
		{ID: "image:a", Type: gc.Image, Name: "a:1", Class: gc.Safe, ReclaimableSize: 4000, ReclaimExact: true},
		{ID: "container:c", Type: gc.Container, Name: "c", Class: gc.Safe, ReclaimableSize: 1000, ReclaimExact: true},
		{ID: "image:b", Type: gc.Image, Name: "b:1", Class: gc.Safe, ReclaimableSize: 500, ReclaimExact: true},
	}}
	p.Selection = &gc.Selection{Goal: gc.GoalTarget, DiskTarget: 65, DiskUsed: &used, Required: 9000,
		Candidates: []string{"container:c", "image:a"}, Recovered: 7000, DiskAfter: &after,
		Note: "the allowed candidates free at least 7kB, short of the 9kB needed",
		Held: []gc.Held{{ID: "image:b", Kind: gc.HeldCapped, Reason: "over"}}, MaxDeletion: 7000}
	var b strings.Builder
	writePlan(&b, p)
	writePlanDetails(&b, p)
	out := b.String()
	for _, want := range []string{
		"DELETION SET (what orca gc would delete, highest score first):",
		"goal: bring the disk from 85.3% to the 65% target: free 9kB",
		"1 image                        4kB",
		"1 container                    1kB",
		"+ layers shared between them   2kB",
		"frees at least 7kB → disk about 69.7% used",
		"goal NOT reached: the allowed candidates free at least 7kB",
		"1 allowed candidate(s) left out to stay within gc.max_deletion (7kB)",
		"; deletion order #1", "; deletion order #2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "blocked") {
		t.Errorf("no candidate is blocked:\n%s", out)
	}

	b.Reset()
	p.Selection = &gc.Selection{Goal: gc.GoalTarget, DiskTarget: 65, Candidates: []string{}, Reached: true, Note: "the disk is 50.0% used, already below the 65% target"}
	writePlan(&b, p)
	if !strings.Contains(b.String(), "DELETION SET: nothing (goal: bring the disk down to the 65% target)\n  the disk is 50.0% used") {
		t.Errorf("empty selection:\n%s", b.String())
	}
}

func TestExplainShowsScoreParts(t *testing.T) {
	c := gc.Candidate{Type: gc.Image, Name: "i:1", Class: gc.Safe, Score: 37.5, ReclaimScore: 75, SafetyScore: 50, Risk: 2,
		ScoreBreakdown: &gc.ScoreBreakdown{Reclaim: 0.8, Age: 0.667, Activity: 0, Ambiguity: 0}}
	var b strings.Builder
	writeExplanation(&b, gc.Explanation{Type: gc.Image, Name: "i:1", ResourceID: "i:1", Size: -1, Status: gc.StatusCandidate, Candidate: &c}, false)
	for _, want := range []string{
		"Score 37.5 = reclaim 75.0 × safety 50.0 / 100",
		"reclaim: size 0.800, age 0.667",
		"safety:  risk 2, project activity 0.000, ambiguity 0",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("explain output missing %q:\n%s", want, b.String())
		}
	}
}
