package docker

import (
	"context"
	"errors"
	"testing"

	"github.com/HamzaGbada/orca/internal/extensions/evictor"
)

func TestLayerEvictorIsAnalysisOnly(t *testing.T) {
	var e evictor.LayerEvictor = LayerEvictor{}
	l := evictor.LayerInfo{ChainID: "sha256:abc", Size: 100, Repository: "docker.io/library/redis"}
	if d := e.CanEvict(context.Background(), l); d.Verdict != evictor.NotImplemented || d.Reason == "" {
		t.Errorf("CanEvict: %+v", d)
	}
	if err := e.Evict(context.Background(), l); !errors.Is(err, evictor.ErrNotImplemented) {
		t.Errorf("Evict: %v", err)
	}
	if err := e.Restore(context.Background(), l); !errors.Is(err, evictor.ErrNotImplemented) {
		t.Errorf("Restore: %v", err)
	}
}
