package jsonl

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "orca", "history")
	j, err := Dir(dir).Create("run.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []any{map[string]int{"a": 1}, struct {
		B string `json:"b"`
	}{"x"}} {
		if err := j.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if j.Path() != filepath.Join(dir, "run.jsonl") {
		t.Errorf("path %q", j.Path())
	}
	b, err := os.ReadFile(j.Path())
	if err != nil || string(b) != "{\"a\":1}\n{\"b\":\"x\"}\n" {
		t.Errorf("content %q %v", b, err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, j.Path(): 0o600} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: mode %v %v, want %v", path, st.Mode().Perm(), err, want)
		}
	}
	// Never reused.
	if _, err := Dir(dir).Create("run.jsonl"); !errors.Is(err, os.ErrExist) {
		t.Errorf("second create: %v", err)
	}
	if b2, _ := os.ReadFile(j.Path()); string(b2) != string(b) {
		t.Error("the existing journal changed")
	}
	// Not a directory: refused.
	if _, err := Dir(j.Path()).Create("x.jsonl"); err == nil {
		t.Error("created a journal under a file")
	}
}
