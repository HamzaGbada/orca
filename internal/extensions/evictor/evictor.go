// Package evictor defines the contract for evicting single image layers:
// freeing a layer's disk space while images keep it, and restoring it later
// (ORCA-S3-026). It prepares the Sprint 5 research on selective layer
// eviction (06 §41) and implements nothing: ordinary GC removes whole
// resources through Docker (remover.Remover) and never touches a layer
// directly.
//
// The only implementation, drivers/docker.LayerEvictor, answers
// NotImplemented. Nothing wires it; tests/architecture_test.go allows only
// drivers to import this package.
package evictor

import (
	"context"
	"errors"
)

// ErrNotImplemented is the answer of every eviction and restore until
// Sprint 5.
var ErrNotImplemented = errors.New("layer eviction is not implemented: analysis only")

// LayerInfo is the layer to evict or restore.
type LayerInfo struct {
	ChainID string
	DiffID  string
	Size    int64
	// Images are the IDs of the images holding the layer.
	Images []string
	// Repository is a registry it could be pulled again from; empty when
	// none is known (see layers.Rehydration).
	Repository string
}

// Verdict is the outcome of CanEvict.
type Verdict string

// NotImplemented: no eviction is ever allowed yet.
const NotImplemented Verdict = "NOT_IMPLEMENTED"

// Decision says whether a layer may be evicted, and why.
type Decision struct {
	Verdict Verdict `json:"verdict"`
	Reason  string  `json:"reason"`
}

// LayerEvictor evicts and restores single layers.
type LayerEvictor interface {
	CanEvict(ctx context.Context, layer LayerInfo) Decision
	Evict(ctx context.Context, layer LayerInfo) error
	Restore(ctx context.Context, layer LayerInfo) error
}
