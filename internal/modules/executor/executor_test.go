package executor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// fakeDocker is the Docker host of these tests: a Remover and an Inspector
// over a set of live resources. It records every call, in order.
type fakeDocker struct {
	live       map[string]Snapshot // by Docker ID
	refuse     map[string]error    // removal fails with this error
	stays      map[string]bool     // removal "succeeds" but the resource stays
	vanish     map[string]bool     // gone just before removal: ErrNotFound
	inspectErr map[string]error
	calls      []string
	onCall     func(call string)
}

func newDocker(ids ...string) *fakeDocker {
	d := &fakeDocker{live: map[string]Snapshot{}, refuse: map[string]error{}, stays: map[string]bool{},
		vanish: map[string]bool{}, inspectErr: map[string]error{}}
	for _, id := range ids {
		d.live[id] = Snapshot{Names: []string{id + "-name"}, Size: 100}
	}
	return d
}

func (d *fakeDocker) record(call string) {
	d.calls = append(d.calls, call)
	if d.onCall != nil {
		d.onCall(call)
	}
}

func (d *fakeDocker) Inspect(ctx context.Context, t gc.Type, id string) (Snapshot, error) {
	if err := ctx.Err(); err != nil { // as a real API call would
		return Snapshot{}, err
	}
	d.record("inspect " + id)
	if err := d.inspectErr[id]; err != nil {
		return Snapshot{}, err
	}
	s, ok := d.live[id]
	if !ok {
		return Snapshot{}, fmt.Errorf("%s %s: %w", t, id, engine.ErrNotFound)
	}
	return s, nil
}

func (d *fakeDocker) remove(ctx context.Context, kind, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.record(kind + " " + id)
	if d.vanish[id] {
		delete(d.live, id)
		return fmt.Errorf("%s: %w", id, engine.ErrNotFound)
	}
	if err := d.refuse[id]; err != nil {
		return err
	}
	if !d.stays[id] {
		delete(d.live, id)
	}
	return nil
}

func (d *fakeDocker) RemoveImage(ctx context.Context, ref string) error {
	return d.remove(ctx, "rmi", ref)
}
func (d *fakeDocker) RemoveContainer(ctx context.Context, id string) error {
	return d.remove(ctx, "rm", id)
}
func (d *fakeDocker) RemoveVolume(ctx context.Context, name string) error {
	return d.remove(ctx, "volume-rm", name)
}
func (d *fakeDocker) RemoveBuildCache(ctx context.Context, id string) error {
	return d.remove(ctx, "cache-rm", id)
}

func (d *fakeDocker) removals() []string {
	var out []string
	for _, c := range d.calls {
		if !strings.HasPrefix(c, "inspect ") {
			out = append(out, c)
		}
	}
	return out
}

var t0 = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func newExecutor(d *fakeDocker) *Executor {
	e := New(d, d)
	tick := t0
	e.now = func() time.Time { tick = tick.Add(time.Second); return tick }
	return e
}

func cand(t gc.Type, dockerID string, removeFirst ...string) gc.Candidate {
	return gc.Candidate{ID: string(t) + ":" + dockerID, Type: t, Name: dockerID + "-name", ResourceID: dockerID,
		Class: gc.Safe, ReclaimableSize: 100, Score: 50, RemoveFirst: removeFirst,
		Deletion: &gc.Deletion{Enabled: true}}
}

// mixedPlan: build cache, a stopped container and its image, a volume, in
// deletion order.
func mixedPlan() gc.Plan {
	cs := []gc.Candidate{
		cand(gc.BuildCache, "c1"),
		cand(gc.Container, "old"),
		cand(gc.Image, "img", "container:old"),
		cand(gc.Volume, "vol"),
	}
	p := gc.Plan{Candidates: cs, Selection: &gc.Selection{}}
	for _, c := range cs {
		p.Selection.Candidates = append(p.Selection.Candidates, c.ID)
	}
	return p
}

func statuses(ops []Operation) string {
	var s []string
	for _, op := range ops {
		s = append(s, op.Name+"="+string(op.Status))
	}
	return strings.Join(s, " ")
}

func TestRunRemovesInDeletionOrder(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=COMPLETED img-name=COMPLETED vol-name=COMPLETED" {
		t.Errorf("statuses: %s", got)
	}
	if want := []string{"cache-rm c1", "rm old", "rmi img", "volume-rm vol"}; !slices.Equal(d.removals(), want) {
		t.Errorf("removals %v, want %v", d.removals(), want)
	}
	if len(d.live) != 0 {
		t.Errorf("still live: %v", d.live)
	}
	img := ops[2]
	if img.ID != "op-003" || img.Action != "remove_image" || img.DockerID != "img" || img.ResourceID != "image:img" ||
		img.ExpectedSize != 100 || img.Score != 50 || !slices.Equal(img.After, []string{"op-002"}) {
		t.Errorf("image operation: %+v", img)
	}
	// Timestamps come from the clock; the snapshot is taken during
	// validation, before the removal.
	if img.StartedAt.IsZero() || img.CompletedAt == nil || !img.CompletedAt.After(img.StartedAt) {
		t.Errorf("timestamps: started %v completed %v", img.StartedAt, img.CompletedAt)
	}
	if s := img.Snapshot; s == nil || !slices.Equal(s.Names, []string{"img-name"}) || s.Size != 100 ||
		!s.CapturedAt.After(img.StartedAt) || !s.CapturedAt.Before(*img.CompletedAt) {
		t.Errorf("snapshot: %+v", s)
	}
}

func TestRunIsTransactionLike(t *testing.T) {
	// Each operation is validated, removed and verified before the next one
	// starts: never a bulk loop of removals.
	d := newDocker("c1", "old", "img", "vol")
	if _, err := newExecutor(d).Run(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"inspect c1", "cache-rm c1", "inspect c1",
		"inspect old", "rm old", "inspect old",
		"inspect img", "rmi img", "inspect img",
		"inspect vol", "volume-rm vol", "inspect vol",
	}
	if !slices.Equal(d.calls, want) {
		t.Errorf("calls:\n got  %v\n want %v", d.calls, want)
	}
}

func TestRunSkipsDependentsOfAFailure(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.refuse["old"] = errors.New("conflict: container is running")
	ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	// The container failed; its image is kept; independent ones go on.
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=FAILED img-name=SKIPPED vol-name=COMPLETED" {
		t.Errorf("statuses: %s", got)
	}
	if ops[1].Error != "conflict: container is running" {
		t.Errorf("container error = %q", ops[1].Error)
	}
	if ops[2].Reason != "must be removed after container old-name, which is FAILED" || ops[2].Snapshot != nil || !ops[2].StartedAt.IsZero() {
		t.Errorf("image: %+v", ops[2])
	}
	if slices.Contains(d.calls, "inspect img") || slices.Contains(d.calls, "rmi img") {
		t.Errorf("the image was touched: %v", d.calls)
	}
}

func TestRunSkipsAcrossChains(t *testing.T) {
	// A skipped operation also stops what waits for it.
	cs := []gc.Candidate{cand(gc.Container, "a"), cand(gc.Image, "child", "container:a"), cand(gc.Image, "parent", "image:child")}
	p := gc.Plan{Candidates: cs, Selection: &gc.Selection{Candidates: []string{"container:a", "image:child", "image:parent"}}}
	d := newDocker("a", "child", "parent")
	d.refuse["a"] = errors.New("refused")
	ops, err := newExecutor(d).Run(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(ops); got != "a-name=FAILED child-name=SKIPPED parent-name=SKIPPED" {
		t.Errorf("statuses: %s", got)
	}
	if ops[2].Reason != "must be removed after image child-name, which is SKIPPED" {
		t.Errorf("parent reason = %q", ops[2].Reason)
	}
}

func TestRunVerifiesRemoval(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.stays["old"] = true // Docker said yes, but the container is still there
	ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if ops[1].Status != Failed || ops[1].Error != "verification: still present after removal" || ops[2].Status != Skipped {
		t.Errorf("container %+v\nimage %+v", ops[1], ops[2])
	}

	d = newDocker("c1", "old", "img", "vol")
	d.onCall = func(call string) {
		if call == "cache-rm c1" {
			d.inspectErr["c1"] = errors.New("daemon timeout")
		}
	}
	ops, _ = newExecutor(d).Run(context.Background(), mixedPlan())
	if ops[0].Status != Failed || ops[0].Error != "verification: daemon timeout" {
		t.Errorf("unverifiable removal: %+v", ops[0])
	}
}

func TestRunResourceAlreadyGone(t *testing.T) {
	// The container is gone before validation; the image then vanishes
	// between validation and removal. Neither is a failure, nothing was
	// deleted by Orca, and what waits for them goes on.
	d := newDocker("c1", "img", "vol")
	d.vanish["img"] = true
	ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=SKIPPED img-name=SKIPPED vol-name=COMPLETED" {
		t.Errorf("statuses: %s", got)
	}
	for _, op := range ops[1:3] {
		if op.Reason != alreadyGone || op.Error != "" {
			t.Errorf("%s: reason %q error %q", op.Name, op.Reason, op.Error)
		}
	}
	if slices.Contains(d.calls, "rm old") {
		t.Error("removed a container that was already gone")
	}

	// A dependency already gone lets its dependent go on.
	d = newDocker("c1", "img", "vol")
	ops, _ = newExecutor(d).Run(context.Background(), mixedPlan())
	if ops[1].Status != Skipped || ops[2].Status != Completed {
		t.Errorf("container gone first: %s", statuses(ops))
	}
}

func TestRunValidationError(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.inspectErr["old"] = errors.New("permission denied")
	ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if ops[1].Status != Failed || ops[1].Error != "validation: permission denied" || ops[2].Status != Skipped {
		t.Errorf("statuses %s, container %+v", statuses(ops), ops[1])
	}
	if slices.Contains(d.calls, "rm old") {
		t.Error("removed a container it could not validate")
	}
}

func TestRunAborts(t *testing.T) {
	// Cancelled during a removal: that operation finishes, verification
	// included, and nothing after it starts.
	ctx, cancel := context.WithCancel(context.Background())
	d := newDocker("c1", "old", "img", "vol")
	d.onCall = func(call string) {
		if call == "rm old" {
			cancel()
		}
	}
	ops, err := newExecutor(d).Run(ctx, mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=COMPLETED img-name=ABORTED vol-name=ABORTED" {
		t.Errorf("statuses: %s", got)
	}
	if ops[2].Reason != "the run was stopped" || ops[3].CompletedAt == nil {
		t.Errorf("aborted: %+v", ops[2])
	}
	if want := []string{"cache-rm c1", "rm old"}; !slices.Equal(d.removals(), want) {
		t.Errorf("removals %v, want %v", d.removals(), want)
	}
	if !slices.Contains(d.calls[slices.Index(d.calls, "rm old"):], "inspect old") {
		t.Errorf("the removal was not verified after the cancel: %v", d.calls)
	}

	// Cancelled during validation: no removal call is made for it.
	ctx, cancel = context.WithCancel(context.Background())
	d = newDocker("c1", "old", "img", "vol")
	d.onCall = func(call string) {
		if call == "inspect old" {
			cancel()
		}
	}
	ops, _ = newExecutor(d).Run(ctx, mixedPlan())
	if ops[1].Status != Aborted || ops[1].Snapshot == nil || slices.Contains(d.calls, "rm old") {
		t.Errorf("aborted in validation: %+v, calls %v", ops[1], d.calls)
	}
	defer cancel()
}

func TestRunRefusesBadPlans(t *testing.T) {
	bindmount := cand(gc.BindMount, "/srv/data")
	for name, p := range map[string]gc.Plan{
		"no deletion set": {Candidates: mixedPlan().Candidates},
		"image before its container": func() gc.Plan {
			p := mixedPlan()
			p.Selection.Candidates = []string{"buildcache:c1", "image:img", "container:old", "volume:vol"}
			return p
		}(),
		"a type orca cannot remove": {Candidates: []gc.Candidate{bindmount}, Selection: &gc.Selection{Candidates: []string{bindmount.ID}}},
	} {
		d := newDocker("c1", "old", "img", "vol", "/srv/data")
		ops, err := newExecutor(d).Run(context.Background(), p)
		if err == nil || ops != nil || len(d.calls) != 0 {
			t.Errorf("%s: err %v, %d operations, calls %v; want a refusal before any call", name, err, len(ops), d.calls)
		}
	}
}

func TestStateMachine(t *testing.T) {
	all := []Status{Pending, Validating, Executing, Verifying, Completed, Failed, Skipped, Aborted}
	legal := map[[2]Status]bool{}
	for from, tos := range transitions {
		for _, to := range tos {
			legal[[2]Status{from, to}] = true
		}
	}
	// The guide's path, and every way out before the removal call.
	for _, pair := range [][2]Status{
		{Pending, Validating}, {Validating, Executing}, {Executing, Verifying}, {Verifying, Completed},
		{Pending, Skipped}, {Pending, Aborted}, {Validating, Skipped}, {Validating, Failed}, {Validating, Aborted},
		{Executing, Failed}, {Executing, Skipped}, {Verifying, Failed},
	} {
		if !legal[pair] {
			t.Errorf("%s -> %s must be legal", pair[0], pair[1])
		}
	}
	if len(legal) != 12 {
		t.Errorf("%d legal transitions, want 12", len(legal))
	}
	// Once the removal call is made, there is no aborting it.
	for _, s := range []Status{Executing, Verifying} {
		if legal[[2]Status{s, Aborted}] {
			t.Errorf("%s -> ABORTED must be illegal", s)
		}
	}
	for _, from := range all {
		for _, to := range all {
			op := &Operation{ID: "op-001", Status: from}
			func() {
				defer func() {
					if r := recover(); (r != nil) == legal[[2]Status{from, to}] {
						t.Errorf("%s -> %s: panic %v, legal %t", from, to, r, legal[[2]Status{from, to}])
					}
				}()
				op.to(to, t0)
			}()
		}
	}
	for _, s := range all {
		final := s == Completed || s == Failed || s == Skipped || s == Aborted
		if s.Final() != final {
			t.Errorf("%s.Final() = %t", s, s.Final())
		}
	}
}
