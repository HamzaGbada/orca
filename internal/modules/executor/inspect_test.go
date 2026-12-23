package executor

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
)

// listEngine answers the four list calls the inspector makes; any other
// engine call panics (nil embedded interface).
type listEngine struct {
	engine.Engine
	images     []engine.Image
	containers []engine.Container
	volumes    []engine.Volume
	cache      []engine.CacheRecord
	err        error
}

func (l listEngine) Images(context.Context) ([]engine.Image, error) { return l.images, l.err }
func (l listEngine) Containers(context.Context, bool) ([]engine.Container, error) {
	return l.containers, l.err
}
func (l listEngine) Volumes(context.Context) ([]engine.Volume, error) { return l.volumes, l.err }
func (l listEngine) BuildCache(context.Context) ([]engine.CacheRecord, error) {
	return l.cache, l.err
}

func TestInspector(t *testing.T) {
	l := listEngine{
		images:     []engine.Image{{ID: "sha256:a", RepoTags: []string{"a:1", "a:2"}, Size: 500, Labels: map[string]string{"k": "v"}}},
		containers: []engine.Container{{ID: "c1", Name: "web", State: "exited", Labels: map[string]string{"p": "q"}}},
		volumes:    []engine.Volume{{Name: "data", Labels: map[string]string{"x": "y"}}},
		cache:      []engine.CacheRecord{{ID: "r1", Description: "RUN make", Size: 70, InUse: true}},
	}
	in := NewInspector(l)
	for _, tt := range []struct {
		typ  gc.Type
		id   string
		want Snapshot
	}{
		{gc.Image, "sha256:a", Snapshot{Names: []string{"a:1", "a:2"}, Size: 500, Labels: map[string]string{"k": "v"}}},
		{gc.Container, "c1", Snapshot{Names: []string{"web"}, Size: -1, State: "exited", Labels: map[string]string{"p": "q"}}},
		{gc.Volume, "data", Snapshot{Names: []string{"data"}, Size: -1, Labels: map[string]string{"x": "y"}}},
		{gc.BuildCache, "r1", Snapshot{Names: []string{"RUN make"}, Size: 70, State: "in use"}},
	} {
		got, err := in.Inspect(context.Background(), tt.typ, tt.id)
		if err != nil || !slices.Equal(got.Names, tt.want.Names) || got.Size != tt.want.Size || got.State != tt.want.State ||
			len(got.Labels) != len(tt.want.Labels) {
			t.Errorf("%s %s: %+v, %v; want %+v", tt.typ, tt.id, got, err, tt.want)
		}
		// Another resource of the same type, or the same ID under another
		// type, is not found.
		if _, err := in.Inspect(context.Background(), tt.typ, "missing"); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("%s missing: %v, want ErrNotFound", tt.typ, err)
		}
	}
	if _, err := in.Inspect(context.Background(), gc.Container, "sha256:a"); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("an image ID inspected as a container: %v", err)
	}
	if _, err := in.Inspect(context.Background(), gc.BindMount, "/srv"); err == nil || errors.Is(err, engine.ErrNotFound) {
		t.Errorf("bind mount: %v, want an error other than not found", err)
	}
	broken := NewInspector(listEngine{err: errors.New("daemon gone")})
	if _, err := broken.Inspect(context.Background(), gc.Image, "sha256:a"); err == nil || errors.Is(err, engine.ErrNotFound) {
		t.Errorf("engine error: %v, want it passed on, not read as not found", err)
	}
}

func TestPlanner(t *testing.T) {
	collect := func(inv inventory.Inventory, err error) func(context.Context) (inventory.Inventory, error) {
		return func(context.Context) (inventory.Inventory, error) { return inv, err }
	}
	good := inventory.Inventory{Consistent: true, DaemonTime: t0}

	c, since, err := collectorPlanner{collect(good, nil), gc.DefaultPolicy()}.Plan(context.Background())
	if err != nil || !since.Equal(t0) {
		t.Fatalf("plan: %v, since %v", err, since)
	}
	if _, ok := c.(*gc.Analysis); !ok {
		t.Errorf("checker is %T, want the fresh *gc.Analysis", c)
	}

	for name, tt := range map[string]struct {
		inv  inventory.Inventory
		err  error
		want error
	}{
		"collection fails":    {err: errors.New("boom")},
		"inconsistent":        {inv: inventory.Inventory{DaemonTime: t0}, want: errKeptChanging},
		"daemon has no clock": {inv: inventory.Inventory{Consistent: true}},
	} {
		_, _, err := collectorPlanner{collect(tt.inv, tt.err), gc.DefaultPolicy()}.Plan(context.Background())
		if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
