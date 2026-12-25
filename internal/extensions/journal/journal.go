// Package journal is the storage contract of the audit log: append-only
// journals of records, each one durable before Append returns, so that a
// crash leaves an exact trace of what was done.
package journal

import (
	"errors"
	"io"
)

// ErrBusy is returned (wrapped) by Open when another process holds the
// journal: its run is still going.
var ErrBusy = errors.New("journal in use by another process")

// Store creates journals, and reopens them after a crash.
type Store interface {
	// Create starts a new journal called name. It never opens an existing
	// one: two runs never share a journal. The journal is held (locked)
	// until Close, or until the process ends, however it ends.
	Create(name string) (Journal, error)
	// Names lists the store's journals, sorted. A store not created yet
	// has none.
	Names() ([]string, error)
	// Open holds an existing journal, as Create does, to append to it,
	// and returns the records it holds (one JSON value each). A record
	// cut short by a crash is left out, then and in later reads, and the
	// next record starts after it. ErrBusy if another process holds it.
	Open(name string) (Journal, [][]byte, error)
	// Read returns the records of an existing journal without holding
	// it, even while another process appends to it: a last record not
	// complete yet is left out, as is one cut short by a crash. It never
	// writes.
	Read(name string) ([][]byte, error)
	// Lock takes the lock called name, until Close or the end of the
	// process; ErrBusy if another process holds it.
	Lock(name string) (io.Closer, error)
}

// Journal is one append-only journal.
type Journal interface {
	// Append writes one record, as a line of JSON, and syncs it to stable
	// storage before returning.
	Append(record any) error
	// Path tells people where the journal is, e.g. a file path.
	Path() string
	// Close releases the journal.
	Close() error
}
