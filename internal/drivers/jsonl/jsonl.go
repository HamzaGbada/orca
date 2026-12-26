// Package jsonl stores journals as JSON Lines files in a directory: one
// file per journal, one record per line. The same directory holds small
// state files that are replaced whole (Replace), such as orca daemon's
// metrics.
package jsonl

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/HamzaGbada/orca/internal/extensions/journal"
)

// Dir is a directory of journal files. It is created (mode 0700) with the
// first journal; files are 0600, as they name the host's resources. A
// journal in use holds an exclusive flock on its file, which the system
// releases when the process ends, even if it is killed.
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
	if err := lock(f); err != nil {
		f.Close()
		return nil, err
	}
	return file{f}, nil
}

func (d Dir) Names() ([]string, error) {
	entries, err := os.ReadDir(string(d))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

func (d Dir) Open(name string) (journal.Journal, [][]byte, error) {
	f, err := os.OpenFile(filepath.Join(string(d), name), os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return nil, nil, err
	}
	if err := lock(f); err != nil {
		f.Close()
		return nil, nil, err
	}
	records, err := read(f)
	if err != nil {
		f.Close()
		return nil, nil, fmt.Errorf("%s: %w", f.Name(), err)
	}
	return file{f}, records, nil
}

func (d Dir) Read(name string) ([][]byte, error) {
	b, err := os.ReadFile(filepath.Join(string(d), name))
	if err != nil {
		return nil, err
	}
	lines := bytes.Split(b, []byte("\n"))
	var records [][]byte
	for _, l := range lines[:len(lines)-1] { // the last one has no newline yet
		if json.Valid(l) {
			records = append(records, l)
		}
	}
	return records, nil
}

// Replace writes the file name whole (mode 0600), atomically: a reader
// sees the old content or the new one, never a part. It writes a
// temporary file in the directory, then renames it over name.
func (d Dir) Replace(name string, data []byte) error {
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(string(d), "."+name+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(string(d), name))
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// Append adds one record (one line, without its newline) at the end of the
// file name, created (mode 0600) if missing. It takes no lock: one writer
// at a time, as orca daemon's telemetry.
func (d Dir) Append(name string, record []byte) error {
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(string(d), name), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(record, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Remove deletes the file name.
func (d Dir) Remove(name string) error {
	return os.Remove(filepath.Join(string(d), name))
}

// Lock holds the file name (created empty if missing) with an flock.
func (d Dir) Lock(name string) (io.Closer, error) {
	if err := os.MkdirAll(string(d), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(string(d), name), os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lock(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func lock(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return fmt.Errorf("%s: %w", f.Name(), journal.ErrBusy)
	}
	return err
}

// read returns the records of f. A line that is not JSON is a record cut
// short by a crash: it is left out, now and in later reads. If it is the
// last line, its newline is written, so the next record starts on a line
// of its own.
func read(f *os.File) ([][]byte, error) {
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	lines := bytes.Split(b, []byte("\n"))
	if last := lines[len(lines)-1]; len(last) > 0 {
		if _, err := f.Write([]byte("\n")); err != nil {
			return nil, err
		}
	}
	var records [][]byte
	for _, l := range lines[:len(lines)-1] {
		if json.Valid(l) {
			records = append(records, l)
		}
	}
	return records, nil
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
