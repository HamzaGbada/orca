// Package journal is the storage contract of the audit log: append-only
// journals of records, each one durable before Append returns, so that a
// crash leaves an exact trace of what was done.
package journal

// Store creates journals.
type Store interface {
	// Create starts a new journal called name. It never opens an existing
	// one: two runs never share a journal.
	Create(name string) (Journal, error)
}

// Journal is one append-only journal.
type Journal interface {
	// Append writes one record, as a line of JSON, and syncs it to stable
	// storage before returning.
	Append(record any) error
	// Path tells people where the journal is, e.g. a file path.
	Path() string
	Close() error
}
