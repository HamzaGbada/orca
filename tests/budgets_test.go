package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/bootstrap"
	"github.com/HamzaGbada/orca/internal/config"
	"github.com/HamzaGbada/orca/internal/controller/cli"
	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// Project budgets (07 §2, step 93) from the configuration to the plan, as
// a person runs them: orca projects --budgets reports; only with
// gc.budget_priority does the plan take the over-budget project's own
// candidates first, and then within their class only.
func TestBudgetPriorityThroughTheCLI(t *testing.T) {
	old := time.Now().Add(-60 * 24 * time.Hour)
	shop := map[string]string{"com.docker.compose.project": "shop"}
	d := dockertest.New()
	// big: no project's, the largest SAFE image; shop-api:0: shop's old,
	// small image; shop-api:1 runs.
	d.AddImage(engine.Image{ID: "sha256:big", RepoTags: []string{"big:1"}, RepoDigests: []string{"big@sha256:1"}, CreatedAt: old},
		dockertest.Layer{DiffID: "sha256:lbig", Size: 5000})
	d.AddImage(engine.Image{ID: "sha256:old", RepoTags: []string{"shop-api:0"}, RepoDigests: []string{"shop-api@sha256:0"}, Labels: shop, CreatedAt: old},
		dockertest.Layer{DiffID: "sha256:lold", Size: 300})
	d.AddImage(engine.Image{ID: "sha256:new", RepoTags: []string{"shop-api:1"}, RepoDigests: []string{"shop-api@sha256:1"}, Labels: shop, CreatedAt: old},
		dockertest.Layer{DiffID: "sha256:lnew", Size: 1000})
	d.AddContainer(engine.Container{ID: "c-api", Name: "shop-api", ImageID: "sha256:new", State: "running", CreatedAt: old, Labels: shop},
		engine.ContainerDetails{StartedAt: old})

	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // never the user's configuration
	connect := func(_ context.Context, o cli.Options) (*cli.Services, error) {
		cfg, err := config.Load(o.ConfigPath, o.Overrides...)
		if err != nil {
			return nil, err
		}
		return bootstrap.Wire(cfg, d), nil
	}
	orca := func(args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		args = append(args, "--set", "projects.shop.max_storage=1kB")
		if code := cli.Run(context.Background(), args, nil, &out, &errOut, connect); code != 0 {
			t.Fatalf("orca %v: exit %d\n%s%s", args, code, out.String(), errOut.String())
		}
		return out.String()
	}
	first := func(args ...string) gc.Candidate {
		t.Helper()
		var p gc.Plan
		if err := json.Unmarshal([]byte(orca(append([]string{"plan", "--json", "--free", "1"}, args...)...)), &p); err != nil || p.Selection == nil || len(p.Selection.Candidates) == 0 {
			t.Fatalf("plan: %+v, %v", p.Selection, err)
		}
		for _, c := range p.Candidates {
			if c.ID == p.Selection.Candidates[0] {
				return c
			}
		}
		t.Fatalf("%s is selected but no candidate", p.Selection.Candidates[0])
		return gc.Candidate{}
	}

	out := orca("projects", "--budgets")
	for _, want := range []string{"PROJECT", "BUDGET", "\nshop ", "1kB", "1.3kB", "130%", "over budget", "gc.budget_priority is off"} {
		if !strings.Contains(out, want) {
			t.Errorf("orca projects --budgets lacks %q:\n%s", want, out)
		}
	}
	if out := orca("projects", "shop"); !strings.Contains(out, "Budget:           1kB, 130% used (over budget)") {
		t.Errorf("orca projects shop:\n%s", out)
	}

	if c := first(); c.ID != "image:sha256:big" || c.Budget != nil {
		t.Errorf("without gc.budget_priority, first %s %+v: want the highest score, big:1", c.ID, c.Budget)
	}
	c := first("--set", "gc.budget_priority=true")
	if c.ID != "image:sha256:old" || c.Class != gc.Safe || c.Budget == nil || c.Budget.Project != "shop" || c.Budget.Ratio != 1.3 {
		t.Errorf("with gc.budget_priority, first %s %s %+v: want shop's own SAFE image", c.ID, c.Class, c.Budget)
	}
	out = orca("explain", "image:sha256:old", "--set", "gc.budget_priority=true")
	if !strings.Contains(out, "Ranked before other SAFE candidates: it belongs to project shop alone, which uses 130% of its budget (gc.budget_priority).") {
		t.Errorf("orca explain:\n%s", out)
	}
	if out := orca("projects", "--budgets", "--set", "gc.budget_priority=true"); !strings.Contains(out, "gc.budget_priority is on") {
		t.Errorf("orca projects --budgets, priority on:\n%s", out)
	}
}
