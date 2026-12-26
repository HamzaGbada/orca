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
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/recommend"
)

// recommendHost: db (project shop) wrote postgres data into its writable
// layer; job wrote 5kB of output over a 1kB image.
func recommendHost(withData bool) Connector {
	old := time.Now().Add(-24 * time.Hour)
	d := dockertest.New()
	d.AddImage(engine.Image{ID: "sha256:img", RepoTags: []string{"app:1"}, CreatedAt: old}, dockertest.Layer{DiffID: "sha256:l", Size: 1000})
	d.AddContainer(engine.Container{ID: "c-db", Name: "shop-db", ImageID: "sha256:img", State: "exited", CreatedAt: old, SizeRw: 300,
		Labels: map[string]string{"com.docker.compose.project": "shop"}}, engine.ContainerDetails{StartedAt: old, FinishedAt: old})
	d.AddContainer(engine.Container{ID: "c-job", Name: "job", ImageID: "sha256:img", State: "exited", CreatedAt: old, SizeRw: 5000},
		engine.ContainerDetails{StartedAt: old, FinishedAt: old})
	if withData {
		d.SetChanges("c-db", engine.Change{Path: "/var/lib/postgresql/data", Kind: engine.ChangeAdded},
			engine.Change{Path: "/var/lib/postgresql/data/PG_VERSION", Kind: engine.ChangeAdded})
		d.SetChanges("c-job", engine.Change{Path: "/out/result.bin", Kind: engine.ChangeAdded})
	}
	large := int64(2000)
	if !withData {
		large = 1 << 40
	}
	col := inventory.NewCollector(d, nil, nil, inventory.Options{Disk: pressure.DefaultThresholds})
	return func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, Inventory: col, Recommend: recommend.NewService(d, recommend.Options{LargeLayer: large})}, nil
	}
}

func TestRecommendCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"recommend"}, nil, &out, &errOut, recommendHost(true)); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	for _, want := range []string{
		"1. shop-db (project shop): this data appears persistent.\n   It writes under /var/lib/postgresql, which no volume covers",
		"   Most written: /var/lib/postgresql/data (2)\n   Current: container writable layer\n   Recommended: named volume at /var/lib/postgresql\n",
		"2. job: large generated data detected.\n   Writable layer 5kB, its image 1kB.\n   Most written: /out/result.bin (1)",
		"Recommended: bind mount or dedicated volume", "2 containers checked. Orca never moves data",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("lacks %q:\n%s", want, out.String())
		}
	}

	out.Reset()
	Run(context.Background(), []string{"recommend", "--json"}, nil, &out, &errOut, recommendHost(true))
	var r recommend.Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || len(r.Recommendations) != 2 || r.Recommendations[0].Kind != recommend.Persistent || r.Checked != 2 {
		t.Errorf("--json: %s %v", out.String(), err)
	}

	out.Reset()
	Run(context.Background(), []string{"recommend"}, nil, &out, &errOut, recommendHost(false))
	if !strings.Contains(out.String(), "No recommendations: no container keeps persistent-looking, copied-up or large data in its writable layer (2 checked).") {
		t.Errorf("none:\n%s", out.String())
	}
}

// The copy-on-write kind, through the fake daemon: model modified a 6.2GB
// file of its image, and deleted two.
func TestRecommendCopyOnWrite(t *testing.T) {
	old := time.Now().Add(-24 * time.Hour)
	d := dockertest.New()
	d.AddImage(engine.Image{ID: "sha256:img", RepoTags: []string{"trainer:1"}, CreatedAt: old}, dockertest.Layer{DiffID: "sha256:l", Size: 9e9})
	d.AddContainer(engine.Container{ID: "c-model", Name: "model-training", ImageID: "sha256:img", State: "exited", CreatedAt: old, SizeRw: 8.4e9},
		engine.ContainerDetails{StartedAt: old, FinishedAt: old})
	d.SetChanges("c-model", engine.Change{Path: "/models", Kind: engine.ChangeModified}, engine.Change{Path: "/models/model.bin", Kind: engine.ChangeModified},
		engine.Change{Path: "/usr/a", Kind: engine.ChangeDeleted}, engine.Change{Path: "/usr/b", Kind: engine.ChangeDeleted})
	d.SetFile("c-model", "/models/model.bin", engine.PathStat{Size: 6.2e9, Regular: true, ModTime: time.Now().Add(-72 * time.Hour)})
	col := inventory.NewCollector(d, nil, nil, inventory.Options{Disk: pressure.DefaultThresholds})
	host := func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, Inventory: col,
			Recommend: recommend.NewService(d, recommend.Options{LargeLayer: 1e12, CoWFile: 1e8})}, nil
	}
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"recommend"}, nil, &out, &errOut, host); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	want := "1. model-training: large files of its image were modified (copy-on-write).\n" +
		"   Writable layer 8.4GB. A change to a file of the image copies the whole file into it:\n" +
		"     /models/model.bin  6.2GB, modified 3 days ago\n" +
		"   It deleted 2 files of its image: they still take space in the image (deleting in a container frees nothing).\n" +
		"   Current: container writable layer\n   Recommended: volume or bind mount for mutable large data\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}
