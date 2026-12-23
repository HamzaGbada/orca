// Package remover defines the only contract through which Orca may change
// a container engine: deleting one resource at a time (ADR 0002).
//
// It is kept apart from the read-only engine contract on purpose. Only the
// executor module (internal/modules/executor), the composition root
// (internal/bootstrap) and drivers may import this package; every other
// command (plan, report, explain, graph...) cannot reach it.
// tests/architecture_test.go enforces this.
package remover

import "context"

// Remover deletes single resources through the engine's API, never by
// touching its storage.
//
// Every method removes exactly the resource named and nothing else, and
// never forces: the engine's own refusal (a resource in use, an image with
// dependent children) is returned as an error, never overridden. A
// resource that no longer exists is reported as engine.ErrNotFound
// (wrapped), a failure that may pass by itself as engine.ErrTransient.
//
// Adding a method is a reviewed decision: TestRemoverContract lists them.
type Remover interface {
	// RemoveImage removes one image by ID, with its tags. Only an ID, never
	// a name: a tag can move to another image between a check and the
	// call. Docker refuses an ID tagged in several repositories without
	// force, so the tags of all repositories but one are removed first,
	// each only while it still names this image. No other image is ever
	// deleted: untagged parents are kept (no pruning of children).
	RemoveImage(ctx context.Context, imageID string) error

	// RemoveContainer removes one stopped container. Docker refuses a
	// running one. Its volumes, anonymous ones included, are kept.
	RemoveContainer(ctx context.Context, containerID string) error

	// RemoveVolume removes one volume by name. Docker refuses a volume
	// that a container uses.
	RemoveVolume(ctx context.Context, name string) error

	// RemoveBuildCache removes one build cache record by ID and returns the
	// bytes the builder reports reclaimed. The builder keeps a record in
	// use.
	RemoveBuildCache(ctx context.Context, id string) (int64, error)
}
