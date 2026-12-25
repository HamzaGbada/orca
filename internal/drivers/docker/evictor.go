package docker

import (
	"context"

	"github.com/HamzaGbada/orca/internal/extensions/evictor"
)

// LayerEvictor is the guide's DockerLayerEvictor: analysis only. It holds
// no client, so it can't reach Docker or its storage; every eviction and
// restore answers evictor.ErrNotImplemented.
type LayerEvictor struct{}

var _ evictor.LayerEvictor = LayerEvictor{}

func (LayerEvictor) CanEvict(context.Context, evictor.LayerInfo) evictor.Decision {
	return evictor.Decision{Verdict: evictor.NotImplemented,
		Reason: "analysis only: Orca never evicts a single layer (Sprint 5 research); ordinary GC removes whole resources through Docker"}
}

func (LayerEvictor) Evict(context.Context, evictor.LayerInfo) error { return evictor.ErrNotImplemented }

func (LayerEvictor) Restore(context.Context, evictor.LayerInfo) error {
	return evictor.ErrNotImplemented
}
