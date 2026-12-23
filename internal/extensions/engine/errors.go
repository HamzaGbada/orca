package engine

import "errors"

// ErrUnavailable is returned (wrapped) when the engine daemon cannot be
// reached: socket missing, permission denied, daemon stopped, or timeout.
var ErrUnavailable = errors.New("container engine unavailable")

// ErrNotFound is returned (wrapped) when a resource does not exist, for
// example because it was removed between listing and inspecting it.
var ErrNotFound = errors.New("resource not found")

// ErrTransient is returned (wrapped) by a removal that failed in a way
// that can pass by itself (the daemon or its connection, a busy mount), so
// it may be retried. Other failures are permanent.
var ErrTransient = errors.New("temporary failure")
