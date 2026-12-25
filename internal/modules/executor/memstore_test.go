package executor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/HamzaGbada/orca/internal/extensions/journal"
)

// memStore is an in-memory store of earlier runs' logs.
type memStore struct {
	logs    map[string][][]byte
	busy    map[string]bool  // held by another process
	openErr map[string]error // Open fails
	failAt  int              // this Append (1-based, all journals) fails
	appends int
	held    int // journals and locks held now
	locks   int // locks taken
}

func newMemStore() *memStore {
	return &memStore{logs: map[string][][]byte{}, busy: map[string]bool{}, openErr: map[string]error{}}
}

var _ journal.Store = (*memStore)(nil)

// add stores a log of these records.
func (m *memStore) add(name string, records ...any) {
	for _, r := range records {
		b, err := json.Marshal(r)
		if err != nil {
			panic(err)
		}
		m.logs[name] = append(m.logs[name], b)
	}
}

// records returns a log's records, decoded.
func (m *memStore) records(name string) []map[string]any {
	var out []map[string]any
	for _, b := range m.logs[name] {
		var r map[string]any
		if err := json.Unmarshal(b, &r); err != nil {
			panic(err)
		}
		out = append(out, r)
	}
	return out
}

func (m *memStore) Create(name string) (journal.Journal, error) {
	if _, ok := m.logs[name]; ok {
		return nil, errors.New("exists")
	}
	m.logs[name] = nil
	m.held++
	return &memJournal{m, name}, nil
}

func (m *memStore) Lock(name string) (io.Closer, error) {
	if m.busy[name] {
		return nil, fmt.Errorf("%s: %w", name, journal.ErrBusy)
	}
	m.held++
	m.locks++
	return closer{m}, nil
}

type closer struct{ m *memStore }

func (c closer) Close() error { c.m.held--; return nil }

func (m *memStore) Names() ([]string, error) {
	var names []string
	for n := range m.logs {
		names = append(names, n)
	}
	slices.Sort(names)
	return names, nil
}

func (m *memStore) Open(name string) (journal.Journal, [][]byte, error) {
	if m.busy[name] {
		return nil, nil, fmt.Errorf("%s: %w", name, journal.ErrBusy)
	}
	if err := m.openErr[name]; err != nil {
		return nil, nil, err
	}
	m.held++
	return &memJournal{m, name}, slices.Clone(m.logs[name]), nil
}

func (m *memStore) Read(name string) ([][]byte, error) {
	if err := m.openErr[name]; err != nil {
		return nil, err
	}
	return slices.Clone(m.logs[name]), nil
}

type memJournal struct {
	m    *memStore
	name string
}

func (j *memJournal) Append(r any) error {
	if j.m.appends++; j.m.appends == j.m.failAt {
		return errors.New("disk full")
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	j.m.logs[j.name] = append(j.m.logs[j.name], b)
	return nil
}

func (j *memJournal) Path() string { return "/history/" + j.name }
func (j *memJournal) Close() error { j.m.held--; return nil }
