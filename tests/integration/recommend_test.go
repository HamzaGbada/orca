//go:build integration

package integration

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/recommend"
)

// The volume recommendation engine on real Docker change lists: a
// throwaway container gets files copied into its writable layer (docker
// cp: the image has no shell) under a data directory, under a data
// directory a volume covers, a 3MB file elsewhere, and a 2MB file over the
// image's own 1MB file (a copy-up: docker diff lists it as modified).
func TestRecommendOnRealDocker(t *testing.T) {
	e := connect(t)
	w := newThrowaway(t, e)
	name := w.token + "-rec"
	t.Cleanup(func() { _, _ = dockerCLI(t, "rm", "-f", "-v", name) })
	if out, err := dockerCLI(t, "create", "--name", name, "-v", "/var/lib/mysql", w.tags[0], "/none"); err != nil {
		t.Fatal(out)
	}
	tree := t.TempDir()
	for path, n := range map[string]int{"var/lib/redis/dump.rdb": 10, "var/lib/mysql/ibdata1": 10, "out/big": 3 << 20, w.token: 2 << 20} {
		p := filepath.Join(tree, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := dockerCLI(t, "cp", tree+"/.", name+":/"); err != nil {
		t.Fatal(out)
	}

	inv := collect(t)
	r, err := recommend.NewService(e, recommend.Options{LargeLayer: 2 << 20}).Recommend(context.Background(), inv)
	if err != nil {
		t.Fatal(err)
	}
	var persistent, large []recommend.Recommendation
	for _, rec := range r.Recommendations {
		if rec.Container != name {
			continue
		}
		switch rec.Kind {
		case recommend.Persistent:
			persistent = append(persistent, rec)
		case recommend.LargeLayer:
			large = append(large, rec)
		}
	}
	if len(persistent) != 1 || persistent[0].Path != "/var/lib/redis" || persistent[0].Recommended != "named volume at /var/lib/redis" ||
		len(persistent[0].Written) != 1 || persistent[0].Written[0] != (recommend.Dir{Path: "/var/lib/redis/dump.rdb", Changes: 1}) {
		t.Errorf("persistent: %+v, want /var/lib/redis only (/var/lib/mysql is a volume)", persistent)
	}
	// The image's size is Docker's: its 1MB layer on overlay2, about twice
	// that on the containerd image store (the stored layer and its
	// unpacked snapshot), as on the CI runner.
	var imageSize int64
	for _, img := range inv.Images {
		if img.ID == w.image {
			imageSize = img.Size
		}
	}
	if len(large) != 1 || large[0].WritableLayer < 3<<20 || large[0].ImageSize != imageSize || imageSize < 1<<20 ||
		large[0].WritableLayer < imageSize {
		t.Errorf("large: %+v, want the 3MB+ writable layer over the image (%d bytes)", large, imageSize)
	}
	t.Logf("%d containers checked, %d recommendations, %d warnings", r.Checked, len(r.Recommendations), len(r.Warnings))

	// Copy-on-write, through the stat call on the stopped container; only
	// the test's container, so no other container is examined.
	for _, c := range inv.Containers {
		if c.Name == name {
			inv.Containers = []inventory.Container{c}
			break
		}
	}
	if r, err = recommend.NewService(e, recommend.Options{LargeLayer: 1 << 40, CoWFile: 1 << 20}).Recommend(context.Background(), inv); err != nil {
		t.Fatal(err)
	}
	var cow []recommend.Recommendation
	for _, rec := range r.Recommendations {
		if rec.Kind == recommend.CopyOnWrite {
			cow = append(cow, rec)
		}
	}
	if len(cow) != 1 || len(cow[0].Files) != 1 || cow[0].Files[0].Path != "/"+w.token || cow[0].Files[0].Size != 2<<20 || len(r.Warnings) != 0 {
		t.Errorf("copy-on-write: %+v, warnings %v; want /%s, 2MB", cow, r.Warnings, w.token)
	}
}
