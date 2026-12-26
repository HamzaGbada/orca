package jsonl

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/journal"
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

func TestDirLocksJournals(t *testing.T) {
	dir := Dir(t.TempDir())
	j, err := dir.Create("run.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	// Held until Close.
	if _, _, err := dir.Open("run.jsonl"); !errors.Is(err, journal.ErrBusy) {
		t.Fatalf("open while held: %v, want busy", err)
	}
	if err := j.Append(map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	j.Close()
	j2, records, err := dir.Open("run.jsonl")
	if err != nil || len(records) != 1 || string(records[0]) != `{"a":1}` {
		t.Fatalf("open: %q %v", records, err)
	}
	if _, _, err := dir.Open("run.jsonl"); !errors.Is(err, journal.ErrBusy) {
		t.Errorf("second open: %v, want busy", err)
	}
	if err := j2.Append(map[string]int{"b": 2}); err != nil {
		t.Fatal(err)
	}
	j2.Close()
	if b, _ := os.ReadFile(j.Path()); string(b) != "{\"a\":1}\n{\"b\":2}\n" {
		t.Errorf("appended: %q", b)
	}
}

func TestDirLockOfAnotherProcess(t *testing.T) {
	if os.Getenv("JSONL_HOLD") != "" { // the other process: hold, then die
		if _, err := Dir(os.Getenv("JSONL_HOLD")).Create("run.jsonl"); err != nil {
			os.Exit(2)
		}
		fmt.Println("held")
		time.Sleep(time.Minute)
		return
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestDirLockOfAnotherProcess$")
	cmd.Env = append(os.Environ(), "JSONL_HOLD="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != "held\n" {
		t.Fatalf("child: %q", line)
	}
	if _, _, err := Dir(dir).Open("run.jsonl"); !errors.Is(err, journal.ErrBusy) {
		t.Errorf("held by a live process: %v, want busy", err)
	}
	// Killed: the system releases the lock.
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	j, _, err := Dir(dir).Open("run.jsonl")
	if err != nil {
		t.Fatalf("after the holder died: %v", err)
	}
	j.Close()
}

func TestDirReadsAfterACrash(t *testing.T) {
	dir := Dir(t.TempDir())
	path := filepath.Join(string(dir), "run.jsonl")
	// The last record was cut short.
	if err := os.WriteFile(path, []byte("{\"a\":1}\n{\"b\":"), 0o600); err != nil {
		t.Fatal(err)
	}
	j, records, err := dir.Open("run.jsonl")
	if err != nil || len(records) != 1 || string(records[0]) != `{"a":1}` {
		t.Fatalf("records %q %v", records, err)
	}
	if err := j.Append(map[string]int{"c": 3}); err != nil {
		t.Fatal(err)
	}
	j.Close()
	if b, _ := os.ReadFile(path); string(b) != "{\"a\":1}\n{\"b\":\n{\"c\":3}\n" {
		t.Errorf("content %q: the new record must start a line", b)
	}
	// Reopened: the cut record, now a line of its own, is still left out.
	j, records, err = dir.Open("run.jsonl")
	if err != nil || len(records) != 2 || string(records[1]) != `{"c":3}` {
		t.Errorf("reopen: %q %v", records, err)
	}
	j.Close()
	if b, _ := os.ReadFile(path); string(b) != "{\"a\":1}\n{\"b\":\n{\"c\":3}\n" {
		t.Errorf("a complete log changed when read: %q", b)
	}
	// Names: journals only, sorted; none for a directory not made yet.
	if err := os.Mkdir(filepath.Join(string(dir), "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Create("a.jsonl"); err != nil {
		t.Fatal(err)
	}
	if names, err := dir.Names(); err != nil || !slices.Equal(names, []string{"a.jsonl", "run.jsonl"}) {
		t.Errorf("names %v %v", names, err)
	}
	if names, err := Dir(filepath.Join(string(dir), "none")).Names(); err != nil || names != nil {
		t.Errorf("missing dir: %v %v", names, err)
	}
	if _, _, err := dir.Open("missing.jsonl"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("open missing: %v", err)
	}
}

func TestDirLock(t *testing.T) {
	dir := Dir(filepath.Join(t.TempDir(), "history"))
	l, err := dir.Lock("gc.lock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Lock("gc.lock"); !errors.Is(err, journal.ErrBusy) {
		t.Errorf("second lock: %v, want busy", err)
	}
	l.Close()
	l, err = dir.Lock("gc.lock")
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	l.Close()
	if st, err := os.Stat(filepath.Join(string(dir), "gc.lock")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("lock file: %v %v", st, err)
	}
}

func TestDirReadWhileHeld(t *testing.T) {
	d := Dir(t.TempDir())
	j, err := d.Create("run.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close() // held while read
	for _, r := range []string{"a", "b"} {
		if err := j.Append(map[string]string{"r": r}); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(j.Path(), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"r":"c"`); err != nil { // a record still being written
		t.Fatal(err)
	}
	f.Close()
	before, _ := os.ReadFile(j.Path())
	records, err := d.Read("run.jsonl")
	if err != nil || len(records) != 2 || string(records[1]) != `{"r":"b"}` {
		t.Fatalf("records %q, err %v", records, err)
	}
	if after, _ := os.ReadFile(j.Path()); string(after) != string(before) {
		t.Errorf("Read wrote to the journal: %q -> %q", before, after)
	}
	if _, err := d.Read("missing.jsonl"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing journal: %v", err)
	}
}

func TestDirReplace(t *testing.T) {
	d := Dir(filepath.Join(t.TempDir(), "history"))
	for _, content := range []string{"first\n", "second\n"} {
		if err := d.Replace("metrics.txt", []byte(content)); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(string(d), "metrics.txt"))
		if err != nil || string(b) != content {
			t.Fatalf("content %q, err %v, want %q", b, err, content)
		}
	}
	st, err := os.Stat(filepath.Join(string(d), "metrics.txt"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, err %v", st.Mode(), err)
	}
	if names, _ := d.Names(); !slices.Equal(names, []string{"metrics.txt"}) {
		t.Errorf("files left %v: no temporary file may stay", names)
	}
}

func TestDirAppendRemove(t *testing.T) {
	d := Dir(filepath.Join(t.TempDir(), "history"))
	for _, rec := range []string{`{"a":1}`, `{"a":2}`} {
		if err := d.Append("t.jsonl", []byte(rec)); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := d.Read("t.jsonl")
	if err != nil || len(recs) != 2 || string(recs[1]) != `{"a":2}` {
		t.Fatalf("%q %v", recs, err)
	}
	if st, err := os.Stat(filepath.Join(string(d), "t.jsonl")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v %v", st.Mode(), err)
	}
	if err := d.Remove("t.jsonl"); err != nil {
		t.Fatal(err)
	}
	if names, _ := d.Names(); len(names) != 0 {
		t.Errorf("left %v", names)
	}
	if err := Dir("/proc/orca-nowhere").Append("t.jsonl", nil); err == nil {
		t.Error("no error for an unwritable directory")
	}
}
