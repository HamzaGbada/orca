// Package jsonl stores journals as JSON Lines files in a directory: one
// file per journal, one record per line.
package jsonl

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/HamzaGbada/orca/internal/extensions/journal"
)

// Dir is a directory of journal files. It is created (mode 0700) with the
// first journal; files are 0600, as they name the host's resources.
type Dir string

var _ journal.Store = Dir("")

func (d Dir) Create(name string) (journal.Journal, error) {
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(string(d), name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return file{f}, nil
}

type file struct{ f *os.File }

func (j file) Append(record any) error {
	b, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if _, err := j.f.Write(append(b, '\n')); err != nil {
		return err
	}
	return j.f.Sync()
}

func (j file) Path() string { return j.f.Name() }
func (j file) Close() error { return j.f.Close() }
