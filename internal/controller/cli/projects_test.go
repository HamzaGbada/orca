package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/accounting"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
)

// projectHost: project shop (Compose) runs a stopped database on an
// unlabelled pg image and has an API image sharing its base layer with an
// unlabelled tools image nobody runs; project blog (com.orca.project) runs
// a web container.
func projectHost(mode accounting.Mode) Connector {
	old := time.Now().Add(-60 * 24 * time.Hour)
	shop := map[string]string{"com.docker.compose.project": "shop"}
	d := dockertest.New()
	d.AddImage(engine.Image{ID: "sha256:api", RepoTags: []string{"shop-api:1"}, Labels: shop, CreatedAt: old},
		dockertest.Layer{DiffID: "sha256:base", Size: 1000}, dockertest.Layer{DiffID: "sha256:api", Size: 300})
	d.AddImage(engine.Image{ID: "sha256:tools", RepoTags: []string{"tools:1"}, CreatedAt: old}, dockertest.Layer{DiffID: "sha256:base", Size: 1000})
	d.AddImage(engine.Image{ID: "sha256:pg", RepoTags: []string{"pg:16"}, CreatedAt: old}, dockertest.Layer{DiffID: "sha256:pg", Size: 500})
	d.AddImage(engine.Image{ID: "sha256:blog", RepoTags: []string{"blog:1"}, CreatedAt: old}, dockertest.Layer{DiffID: "sha256:blog", Size: 200})
	d.AddVolume(engine.Volume{Name: "shop_data", Driver: "local", Labels: shop, CreatedAt: old}, 2000)
	// An empty volume both projects' containers mount: a pool with nothing in it.
	d.AddVolume(engine.Volume{Name: "scratch", Driver: "local", CreatedAt: old}, 0)
	d.AddContainer(engine.Container{ID: "c-db", Name: "shop-db", ImageID: "sha256:pg", State: "exited", CreatedAt: old, SizeRw: 10, Labels: shop,
		Mounts: []engine.Mount{{Type: engine.MountVolume, Name: "shop_data", Destination: "/data"}, {Type: engine.MountVolume, Name: "scratch", Destination: "/tmp"}}},
		engine.ContainerDetails{StartedAt: old, FinishedAt: old})
	d.AddContainer(engine.Container{ID: "c-web", Name: "blog-web", ImageID: "sha256:blog", State: "running", CreatedAt: old,
		Labels: map[string]string{"com.orca.project": "blog"}, Mounts: []engine.Mount{{Type: engine.MountVolume, Name: "scratch", Destination: "/tmp"}}},
		engine.ContainerDetails{StartedAt: old})
	d.AddCache(engine.CacheRecord{ID: "cache1", Type: "regular", Size: 50, CreatedAt: old, LastUsedAt: old})
	col := inventory.NewCollector(d, nil, nil, inventory.Options{Disk: pressure.DefaultThresholds})
	return func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, GC: gc.NewService(col, gc.DefaultPolicy()), Accounting: mode}, nil
	}
}

func runProjects(t *testing.T, mode accounting.Mode, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Run(context.Background(), append([]string{"projects"}, args...), nil, &out, &errOut, projectHost(mode))
	return code, out.String(), errOut.String()
}

func TestProjectsJSON(t *testing.T) {
	code, out, errOut := runProjects(t, accounting.SharedPool, "--json")
	var r accounting.Report
	if err := json.Unmarshal([]byte(out), &r); code != exitOK || err != nil {
		t.Fatalf("exit %d, %v: %s%s", code, err, out, errOut)
	}
	var names []string
	for _, p := range r.Projects {
		names = append(names, p.Name)
	}
	if strings.Join(names, ",") != "shop,blog," { // by size, no project last
		t.Errorf("projects %q", names)
	}
	shop := r.Projects[0]
	if shop.Source != "compose" || shop.Usage.Images != 800 || shop.Usage.Containers != 10 || shop.Usage.Volumes != 2000 ||
		shop.Reclaimable.Safe < 10 {
		t.Errorf("shop: %+v", shop)
	}
	if r.Shared.Images != 1000 || len(r.Pools) != 2 || strings.Join(r.Pools[1].Projects, ",") != "shop," || r.Pools[1].Usage.Images != 1000 || r.BuildCache != 50 {
		t.Errorf("shared %+v, pools %+v, build cache %d", r.Shared, r.Pools, r.BuildCache)
	}

	_, out, _ = runProjects(t, accounting.SharedPool, "--json", "--sort", "name")
	if err := json.Unmarshal([]byte(out), &r); err != nil || r.Projects[0].Name != "blog" || r.Projects[2].Name != accounting.NoProject {
		t.Errorf("--sort name: %+v %v", r.Projects, err)
	}
	_, out, _ = runProjects(t, accounting.Logical, "--json")
	if err := json.Unmarshal([]byte(out), &r); err != nil || r.Mode != accounting.Logical || r.Projects[0].Usage.Images != 800+500 || r.Shared.Images != 0 {
		t.Errorf("logical: %+v %v", r, err)
	}
}

func TestProjectsTable(t *testing.T) {
	code, out, errOut := runProjects(t, accounting.SharedPool)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"PROJECT", "SOURCE", "+REVIEW", "\nshop ", "compose", "\nblog ", "label", "\n(no project) ", "\nshared ",
		"\nbuild cache ", "\nTOTAL ", "Shared by", "1kB", "shop, (no project)", "Accounting: shared-pool (project_accounting)"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "blog, shop") {
		t.Errorf("an empty pool is listed:\n%s", out)
	}
	if strings.Index(out, "\nshop ") > strings.Index(out, "\nblog ") {
		t.Errorf("not largest first:\n%s", out)
	}
	if _, out, _ := runProjects(t, accounting.Logical); strings.Contains(out, "\nshared ") || strings.Contains(out, "Shared by") ||
		!strings.Contains(out, "Accounting: logical") {
		t.Errorf("logical:\n%s", out)
	}
}

func TestProjectsOneProject(t *testing.T) {
	code, out, errOut := runProjects(t, accounting.SharedPool, "shop")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"Project: shop (compose)\n", "Images:           800B", "Volumes:          2kB", "Reclaimable:",
		"Shared with other projects (not included above)\n  1kB        with (no project)", "Containers (1)\n  shop-db",
		"Images (2)\n  shop-api:1", "pg:16", "Volumes (2)\n  scratch\n  shop_data"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if _, out, _ := runProjects(t, accounting.Physical, "shop"); !strings.Contains(out, "not included (physical accounting)") {
		t.Errorf("physical:\n%s", out)
	}
	var p accounting.Project
	if _, out, _ := runProjects(t, accounting.SharedPool, "blog", "--json"); json.Unmarshal([]byte(out), &p) != nil || p.Name != "blog" || p.Source != "label" {
		t.Errorf("--json: %s", out)
	}
}

func TestProjectsErrors(t *testing.T) {
	for _, tt := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"nope"}, exitError, `no project "nope" (orca projects lists them)`},
		{[]string{"a", "b"}, exitUsage, "orca projects: expected nothing or <project>"},
		{[]string{"--sort", "age"}, exitUsage, `unknown sort key "age" (valid: name, reclaimable, size)`},
	} {
		if code, _, errOut := runProjects(t, accounting.SharedPool, tt.args...); code != tt.code || !strings.Contains(errOut, tt.want) {
			t.Errorf("%v: exit %d, stderr %q", tt.args, code, errOut)
		}
	}
}

func TestProjectsBudgets(t *testing.T) {
	if _, out, _ := runProjects(t, accounting.SharedPool, "--budgets"); !strings.Contains(out, "No project budgets (set projects.<name>.max_storage") {
		t.Errorf("no budgets:\n%s", out)
	}
	if code, _, errOut := runProjects(t, accounting.SharedPool, "--budgets", "shop"); code != exitUsage || !strings.Contains(errOut, "--budgets lists every budget; leave out <project>") {
		t.Errorf("--budgets <project>: exit %d, %q", code, errOut)
	}

	budgeted := func(ctx context.Context, o Options) (*Services, error) {
		s, err := projectHost(accounting.SharedPool)(ctx, o)
		s.Budgets = map[string]int64{"shop": 1000, "blog": 1_000_000}
		return s, err
	}
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"projects", "--budgets", "--json"}, nil, &out, &errOut, budgeted); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var bs []accounting.Budget
	if err := json.Unmarshal(out.Bytes(), &bs); err != nil || len(bs) != 2 || bs[0].Project != "shop" || !bs[0].Over() || bs[1].Project != "blog" || bs[1].Over() {
		t.Errorf("--json: %s %v", out.String(), err)
	}
	out.Reset()
	Run(context.Background(), []string{"projects", "--budgets"}, nil, &out, &errOut, budgeted)
	for _, want := range []string{"\nshop ", "over budget", "\nblog ", "within budget", "project_accounting: shared-pool", "2 sizes unknown: usage is a lower bound"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("lacks %q:\n%s", want, out.String())
		}
	}
}
