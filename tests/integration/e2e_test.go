//go:build integration && linux

package integration

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/docker/go-units"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/tests/ptytest"
)

// hostIDs lists every image, container and volume on the daemon.
func hostIDs(t *testing.T, e engine.Engine) map[string]bool {
	t.Helper()
	ctx := context.Background()
	ids := map[string]bool{}
	imgs, err := e.Images(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range imgs {
		ids[i.ID] = true
	}
	cs, err := e.Containers(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		ids[c.ID] = true
	}
	vs, err := e.Volumes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vs {
		ids[v.Name] = true
	}
	return ids
}

// The first full GC cycle (06 §40) with the orca binary on the real
// daemon, as a person runs it: orca report, orca gc --dry-run,
// orca gc --plan, review, orca gc --execute with the phrase typed on a
// terminal, then the report and Docker after it.
//
// The plan orca writes covers the whole host. The review cuts it down to
// the test's own throwaway resources, by Docker ID, writes it back, reads
// it back and refuses to go on unless every candidate left is the test's.
// After the run, everything that existed before must still be there, but
// the test's resources.
func TestEndToEndCycleOnRealDocker(t *testing.T) {
	e := connect(t)
	w := newThrowaway(t, e)
	cid, err := dockerCLI(t, "inspect", "-f", "{{.Id}}", w.container)
	if err != nil {
		t.Fatal(cid)
	}
	ours := map[string]bool{"image:" + w.image: true, "container:" + cid: true, "volume:" + w.volume: true}
	for _, id := range w.cache {
		ours["buildcache:"+id] = true
	}
	before := hostIDs(t, e)

	dir := t.TempDir()
	bin := filepath.Join(dir, "orca")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/orca").CombinedOutput(); err != nil {
		t.Fatalf("build orca: %v: %s", err, out)
	}
	work, state := t.TempDir(), t.TempDir()
	env := append(os.Environ(), "XDG_CONFIG_HOME="+t.TempDir(), "XDG_STATE_HOME="+state) // never the user's configuration or history
	// The test's resources are seconds old: no recent-review window, no
	// retention; volumes allowed.
	sets := []string{"--set", "gc.review.recent=0", "--set", "gc.stopped_container_retention=0",
		"--set", "gc.build_cache_retention=0", "--set", "gc.volumes.enabled=true"}
	orca := func(stdin *os.File, args ...string) (string, string) {
		t.Helper()
		cmd := exec.Command(bin, append(args, sets...)...)
		cmd.Dir, cmd.Env, cmd.Stdin = work, env, stdin
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		if err := cmd.Run(); err != nil {
			t.Fatalf("orca %v: %v\n%s%s", args, err, out.String(), errOut.String())
		}
		return out.String(), errOut.String()
	}

	// Scan, dry run: nothing written, nothing removed.
	if out, _ := orca(nil, "report"); !strings.Contains(out, "Docker Storage Explorer") {
		t.Errorf("orca report:\n%s", out)
	}
	// Planning skips the volume inode walk (only orca volumes shows inodes):
	// without root it would otherwise warn that it could not count them.
	if out, errOut := orca(nil, "gc", "--dry-run", "--all", "--include-review"); !strings.Contains(out, "Nothing was changed.") || strings.Contains(errOut, "inode") {
		t.Errorf("orca gc --dry-run:\n%s%s", out, errOut)
	}

	// Plan.
	_, errOut := orca(nil, "gc", "--plan", "--all", "--include-review")
	files, _ := filepath.Glob(filepath.Join(work, "gc-plan-*.yaml"))
	if len(files) != 1 {
		t.Fatalf("plan files %v, stderr:\n%s", files, errOut)
	}
	file := files[0]

	// Review: the test's resources only.
	readPlan := func() gc.Plan {
		t.Helper()
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		p, err := gc.ReadPlan(f)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := readPlan()
	var keep []string
	for _, id := range p.Selection.Candidates {
		if ours[id] {
			keep = append(keep, id)
		}
	}
	for _, want := range []string{"image:" + w.image, "container:" + cid, "volume:" + w.volume} {
		if !slices.Contains(keep, want) {
			t.Fatalf("%s is not in the plan's deletion set", want)
		}
	}
	var b bytes.Buffer
	if err := p.Subset(keep).WriteYAML(&b); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	p = readPlan()
	if len(p.Selection.Candidates) != len(keep) {
		t.Fatalf("refusing to run: the reviewed plan holds %v", p.Selection.Candidates)
	}
	for _, id := range p.Selection.Candidates { // the guard
		if !ours[id] {
			t.Fatalf("refusing to run: %s is not the test's", id)
		}
	}

	// Execute, typing the phrase on a terminal.
	master, tty, err := ptytest.Open()
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer master.Close()
	defer tty.Close()
	phrase := "DELETE " + units.HumanSize(float64(p.Selection.Recovered))
	if _, err := master.WriteString(phrase + "\n"); err != nil {
		t.Fatal(err)
	}
	out, errOut := orca(tty, "gc", "--execute", file)
	for _, want := range []string{"WARNING", "Orca will delete:", "    " + phrase + "\n", "Audit log: "} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	for _, want := range []string{"ORCA GC REPORT", "Result: SUCCESS", "Images:       1", "Containers:   1", "Volumes:      1"} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	t.Logf("orca gc --execute:\n%s", out)

	// Verification: the test's resources are gone, nothing else is.
	if !imageGone(t, e, w.image) {
		t.Error("the image is still there")
	}
	after := hostIDs(t, e)
	for _, id := range []string{cid, w.volume} {
		if after[id] {
			t.Errorf("%s is still there", id)
		}
	}
	for id := range before {
		if !after[id] && id != w.image && id != cid && id != w.volume {
			t.Errorf("%s disappeared, and it was not the test's", id)
		}
	}
	logs, _ := filepath.Glob(filepath.Join(state, "orca", "history", "gc-run-*.jsonl"))
	if len(logs) != 1 {
		t.Fatalf("audit logs %v", logs)
	}
	checkAuditLog(t, logs[0], filepath.Join(state, "orca", "history"), len(keep))
}
