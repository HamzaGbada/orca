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

// fakeDocker is the Docker host of these tests: a Remover, an Inspector
// and an event source over a set of live resources. It records every call,
// in order. Its clock runs 1h ahead of Orca's, and each removal logs the
// events Docker logs.
type fakeDocker struct {
	live       map[string]Snapshot // by Docker ID
	refuse     map[string]error    // removal fails with this error
	stays      map[string]bool     // removal "succeeds" but the resource stays
	vanish     map[string]bool     // gone just before removal: ErrNotFound
	flaky      map[string][]error  // the next removal calls fail with these, in turn
	tookEffect map[string]bool     // a flaky call removes the resource all the same
	waits      []time.Duration     // the executor's waits before a retry
	inspectErr map[string]error
	calls      []string
	onCall     func(call string)

	free      int64 // the disk's free bytes: a removal frees the resource's Size
	used      int64
	freeErr   error
	clock     time.Time // the daemon's clock, advanced by tick
	log       []engine.Event
	eventsErr error
	windows   [][2]time.Time // every Events call's since and until

	audit *fakeAudit
}

const daemonAhead = time.Hour

// tick advances both clocks: Orca's (the executor's now) and the daemon's.
func (d *fakeDocker) tick() time.Time {
	d.clock = d.clock.Add(time.Second)
	return d.clock.Add(-daemonAhead)
}

// emit logs an event at the daemon's current time.
func (d *fakeDocker) emit(typ, action, actor string) {
	d.log = append(d.log, engine.Event{Type: typ, Action: action, ActorID: actor, Time: d.clock})
}

func (d *fakeDocker) Events(_ context.Context, since, until time.Time) ([]engine.Event, error) {
	d.windows = append(d.windows, [2]time.Time{since, until})
	if d.eventsErr != nil {
		return nil, d.eventsErr
	}
	var out []engine.Event
	for _, ev := range d.log {
		if !ev.Time.Before(since) && !ev.Time.After(until) {
			out = append(out, ev)
		}
	}
	return out, nil
}

// fakePlanner returns checker (nil: everything still allowed) and counts
// its fresh looks; before is called at each one.
type fakePlanner struct {
	d       *fakeDocker
	checker fakeChecker
	err     error
	plans   int
	before  func(n int)
}

// fakeChecker: candidate ID, or "daemon" -> why not; "unsafe:" + ID -> why
// it is a GC root; "refs:" + ID -> the candidate referencing it until the
// run removes that one.
type fakeChecker map[string]string

func (c fakeChecker) Safe(id string, removed func(string) bool) *gc.Unsafe {
	if why := c["unsafe:"+id]; why != "" {
		return &gc.Unsafe{Clause: gc.NotRoot, Why: why}
	}
	if dep := c["refs:"+id]; dep != "" && !removed(dep) {
		return &gc.Unsafe{Clause: gc.NoActiveRefs, Why: dep + " uses it"}
	}
	return nil
}
func (c fakeChecker) Recheck(cand gc.Candidate) string  { return c[cand.ID] }
func (c fakeChecker) RecheckDaemon(gc.DaemonRef) string { return c["daemon"] }

func (p *fakePlanner) Plan(context.Context) (Checker, time.Time, error) {
	p.plans++
	if p.before != nil {
		p.before(p.plans)
	}
	if p.err != nil {
		return nil, time.Time{}, p.err
	}
	return p.checker, p.d.clock, nil
}

func newDocker(ids ...string) *fakeDocker {
	d := &fakeDocker{live: map[string]Snapshot{}, refuse: map[string]error{}, stays: map[string]bool{},
		vanish: map[string]bool{}, inspectErr: map[string]error{}, flaky: map[string][]error{},
		tookEffect: map[string]bool{}, clock: t0.Add(daemonAhead)}
	d.audit = &fakeAudit{d: d, memStore: newMemStore()}
	for _, id := range ids {
		d.live[id] = Snapshot{Names: []string{id + "-name"}, Size: 100, State: "exited"}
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
	if errs := d.flaky[id]; len(errs) > 0 {
		d.flaky[id] = errs[1:]
		if d.tookEffect[id] {
			delete(d.live, id)
		}
		return errs[0]
	}
	if !d.stays[id] {
		d.free += d.live[id].Size
		d.used -= d.live[id].Size
		delete(d.live, id)
		switch kind { // what Docker logs for a removal
		case "rmi":
			d.emit("image", "untag", id)
			d.emit("image", "delete", id)
		case "rm":
			d.emit("container", "destroy", id)
		case "volume-rm":
			d.emit("volume", "destroy", id)
		case "cache-rm":
			d.emit("builder", "prune", "")
		}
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
func (d *fakeDocker) RemoveBuildCache(ctx context.Context, id string) (int64, error) {
	size := d.live[id].Size - 30 // the builder counts less than the disk shows
	return size, d.remove(ctx, "cache-rm", id)
}

func (d *fakeDocker) Usage(ctx context.Context) (DiskUsage, error) {
	if err := ctx.Err(); err != nil {
		return DiskUsage{}, err
	}
	return DiskUsage{Used: d.used, Free: d.free}, d.freeErr
}

func (d *fakeDocker) removals() []string {
	var out []string
	for _, c := range d.calls {
		if !strings.HasPrefix(c, "inspect ") && !strings.HasPrefix(c, "audit ") {
			out = append(out, c)
		}
	}
	return out
}

var t0 = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

func newExecutor(d *fakeDocker) *Executor {
	e, _ := newExecutorPlanner(d)
	return e
}

func newExecutorPlanner(d *fakeDocker) (*Executor, *fakePlanner) {
	p := &fakePlanner{d: d, checker: fakeChecker{}}
	e := New(d, d, d, p, d, d.audit, testOrigin, testPolicy(Continue))
	e.now, e.sleep = d.tick, d.sleep
	return e, p
}

// testPolicy has DefaultPolicy's retries.
func testPolicy(onError ErrorPolicy) Policy {
	return Policy{OnError: onError, Retry: DefaultPolicy.Retry}
}

// sleep records the wait; it returns false if ctx is already cancelled, as
// a real wait would.
func (d *fakeDocker) sleep(ctx context.Context, w time.Duration) bool {
	d.waits = append(d.waits, w)
	return ctx.Err() == nil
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
	docker := slices.DeleteFunc(slices.Clone(d.calls), func(c string) bool { return strings.HasPrefix(c, "audit ") })
	if !slices.Equal(docker, want) {
		t.Errorf("calls:\n got  %v\n want %v", docker, want)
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
		if op.Reason != alreadyGone || op.Error != "" || !op.Race {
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
		// A retry after a transient failure, and a resource found gone
		// while checking before a retry.
		{Verifying, Validating}, {Validating, Verifying},
	} {
		if !legal[pair] {
			t.Errorf("%s -> %s must be legal", pair[0], pair[1])
		}
	}
	if len(legal) != 14 {
		t.Errorf("%d legal transitions, want 14", len(legal))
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

func TestRunPlansOnceWhenDockerIsQuiet(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	if _, err := e.Run(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	// Orca's own removals log events too; they change nothing.
	if p.plans != 1 {
		t.Errorf("%d fresh looks, want 1", p.plans)
	}
	// One check after the look (Check), then one per operation, on the
	// daemon's clock (1h ahead), each window starting where the previous
	// one ended: no event can fall between two checks.
	if len(d.windows) != 1+4 || e.offset != daemonAhead {
		t.Fatalf("windows %v, offset %v", d.windows, e.offset)
	}
	for i, w := range d.windows {
		if !w[1].After(w[0]) {
			t.Errorf("window %d is empty: %v", i, w)
		}
		if i > 0 && !w[0].Equal(d.windows[i-1][1]) {
			t.Errorf("gap between windows %d and %d: %v", i-1, i, d.windows)
		}
	}
}

func TestRunReplansWhenDockerChanges(t *testing.T) {
	// While Orca removes the container, someone starts a container from the
	// image: the next fresh look no longer allows removing it.
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	d.onCall = func(call string) {
		if call == "rm old" {
			d.emit("container", "start", "web")
		}
	}
	p.before = func(n int) {
		if n == 2 {
			p.checker = fakeChecker{"image:img": "no longer a candidate: kept by running container web"}
		}
	}
	ops, err := e.Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=COMPLETED img-name=SKIPPED vol-name=COMPLETED" {
		t.Errorf("statuses: %s", got)
	}
	img := ops[2]
	if !img.Race || img.Reason != "not SAFE (pre-delete validation succeeds): changed since the plan: no longer a candidate: kept by running container web" || img.Snapshot == nil {
		t.Errorf("image: %+v", img)
	}
	if p.plans != 2 || slices.Contains(d.calls, "rmi img") {
		t.Errorf("%d fresh looks, calls %v", p.plans, d.calls)
	}
}

func TestRunWatchesOnTheDaemonClock(t *testing.T) {
	// The daemon's clock is 1h ahead: an event it logs right after the
	// fresh look must still be seen.
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	d.onCall = func(call string) {
		if call == "inspect c1" && p.plans == 1 {
			d.emit("image", "tag", "img")
		}
	}
	if _, err := e.Run(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	if p.plans != 2 {
		t.Errorf("%d fresh looks, want 2: the tag event was missed", p.plans)
	}
}

func TestRunIgnoresHarmlessEvents(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	d.onCall = func(call string) {
		if call == "inspect c1" {
			for _, a := range []string{"health_status: healthy", "exec_start", "exec_die", "destroy", "untag", "prune", "top", "attach"} {
				d.emit("container", a, "x")
			}
		}
	}
	if _, err := e.Run(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	if p.plans != 1 {
		t.Errorf("%d fresh looks, want 1", p.plans)
	}
	// Any other action, an unknown one included, counts.
	for _, a := range []string{"create", "start", "die", "tag", "pull", "mount", "commit", "reload", "something-new"} {
		if !relevant(engine.Event{Action: a}) {
			t.Errorf("%s must be relevant", a)
		}
	}
}

func TestRunFullEventHistoryCountsAsChange(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	d.onCall = func(call string) {
		if call == "inspect c1" && p.plans == 1 {
			for range engine.EventHistory {
				d.emit("container", "exec_start", "x") // harmless, but older events may be lost
			}
		}
	}
	if _, err := e.Run(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	if p.plans != 2 {
		t.Errorf("%d fresh looks, want 2", p.plans)
	}
}

func TestRunDockerKeepsChanging(t *testing.T) {
	// From the start: the run is refused, nothing is touched.
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	p.before = func(int) { d.emit("container", "start", "busy") } // a change at every look
	ops, err := e.Run(context.Background(), mixedPlan())
	if !errors.Is(err, errKeptChanging) || ops != nil || len(d.removals()) != 0 {
		t.Errorf("err %v, %d operations, removals %v; want a refusal", err, len(ops), d.removals())
	}
	if p.plans != maxPlans {
		t.Errorf("%d fresh looks, want %d", p.plans, maxPlans)
	}

	// After the first removal: what is left is skipped, as a race.
	d = newDocker("c1", "old", "img", "vol")
	e, p = newExecutorPlanner(d)
	d.onCall = func(call string) {
		if call == "inspect c1" {
			d.emit("container", "start", "busy")
		}
	}
	p.before = func(n int) {
		if n > 1 {
			d.emit("container", "start", "busy")
		}
	}
	if ops, err = e.Run(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	if got := statuses(ops); got != "c1-name=COMPLETED old-name=SKIPPED img-name=SKIPPED vol-name=SKIPPED" {
		t.Errorf("statuses: %s", got)
	}
	for _, i := range []int{1, 3} {
		if op := ops[i]; !op.Race || op.Reason != errKeptChanging.Error() {
			t.Errorf("%s: %+v", op.Name, op)
		}
	}
	if want := []string{"cache-rm c1"}; !slices.Equal(d.removals(), want) {
		t.Errorf("removals %v, want %v", d.removals(), want)
	}
	if p.plans != 1+2*maxPlans { // Check's look, then three for each of two operations
		t.Errorf("%d fresh looks, want %d", p.plans, 1+2*maxPlans)
	}
}

func TestRunValidationCannotLook(t *testing.T) {
	// The first look fails: the run is refused.
	for name, tt := range map[string]struct {
		setup func(d *fakeDocker, p *fakePlanner)
		want  string
	}{
		"planner fails":          {func(_ *fakeDocker, p *fakePlanner) { p.err = errors.New("daemon gone") }, "validation: re-plan: daemon gone"},
		"inconsistent inventory": {func(_ *fakeDocker, p *fakePlanner) { p.err = errKeptChanging }, "validation: " + errKeptChanging.Error()},
		"events fail": {func(d *fakeDocker, p *fakePlanner) {
			p.before = func(int) { d.eventsErr = errors.New("stream closed") }
		}, "validation: watching Docker: stream closed"},
	} {
		d := newDocker("c1", "old", "img", "vol")
		e, p := newExecutorPlanner(d)
		tt.setup(d, p)
		ops, err := e.Run(context.Background(), mixedPlan())
		if err == nil || err.Error() != tt.want || ops != nil || len(d.removals()) != 0 {
			t.Errorf("%s: err %v, %d operations, removals %v; want a refusal %q", name, err, len(ops), d.removals(), tt.want)
		}
	}

	// A later look fails: that operation fails, and what waits for it is
	// skipped.
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	d.onCall = func(call string) {
		if call == "inspect c1" {
			d.emit("image", "tag", "img")
		}
	}
	p.before = func(n int) {
		if n > 1 {
			p.err = errors.New("daemon gone")
		}
	}
	ops, err := e.Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if op := ops[1]; op.Status != Failed || op.Error != "validation: re-plan: daemon gone" || ops[2].Status != Skipped {
		t.Errorf("statuses %s, container %+v", statuses(ops), op)
	}
	if want := []string{"cache-rm c1"}; !slices.Equal(d.removals(), want) {
		t.Errorf("removals %v, want %v", d.removals(), want)
	}
}

func TestCheckRefusesAnotherDaemon(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	p.checker = fakeChecker{"daemon": "the plan was made on another Docker daemon"}
	ops, err := e.Run(context.Background(), mixedPlan())
	if err == nil || err.Error() != "the plan was made on another Docker daemon" || ops != nil || len(d.removals()) != 0 {
		t.Errorf("err %v, %d operations, removals %v; want a refusal", err, len(ops), d.removals())
	}
}

func TestCheckKeepsItsLook(t *testing.T) {
	// Check before Run (a confirmation prompt between them): one look, and
	// a change while waiting is caught by the event watch.
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	if err := e.Check(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	if p.plans != 1 {
		t.Errorf("%d fresh looks, want 1", p.plans)
	}

	d = newDocker("c1", "old", "img", "vol")
	e, p = newExecutorPlanner(d)
	if err := e.Check(context.Background(), mixedPlan()); err != nil {
		t.Fatal(err)
	}
	d.emit("container", "start", "old") // while the user reads the prompt
	p.checker = fakeChecker{"container:old": "no longer a candidate: kept by running container old"}
	ops, err := e.Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if p.plans != 2 || ops[1].Status != Skipped || slices.Contains(d.calls, "rm old") {
		t.Errorf("%d fresh looks, statuses %s, calls %v", p.plans, statuses(ops), d.calls)
	}
}

func TestRunSkipsWhatThePlanNoLongerCovers(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	p.checker = fakeChecker{"volume:vol": "now PROTECTED: labelled orca.gc.protected"}
	ops, err := e.Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	vol := ops[3]
	if vol.Status != Skipped || !vol.Race || vol.Reason != "not SAFE (pre-delete validation succeeds): changed since the plan: now PROTECTED: labelled orca.gc.protected" ||
		vol.Snapshot == nil || slices.Contains(d.calls, "volume-rm vol") {
		t.Errorf("volume: %+v, calls %v", vol, d.calls)
	}
	if ops[0].Race || ops[2].Race {
		t.Error("race set on an operation that ran as planned")
	}
}

func TestRunMeasuresFreed(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.free = 1000
	ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	// Build cache: the builder's own count. Others: the change of free
	// space around their removal.
	cache, img := ops[0], ops[2]
	if cache.Freed == nil || *cache.Freed != 70 || cache.FreedFrom != FreedByBuilder {
		t.Errorf("build cache freed %v (%s), want 70 from the builder", cache.Freed, cache.FreedFrom)
	}
	if img.Freed == nil || *img.Freed != 100 || img.FreedFrom != FreedByFreeSpace || img.ExpectedSize != 100 {
		t.Errorf("image freed %v (%s)", img.Freed, img.FreedFrom)
	}

	// Without a disk (a remote daemon), or when it can't be read, nothing is
	// claimed, and the removal still completes.
	d = newDocker("c1", "old", "img", "vol")
	e, _ := newExecutorPlanner(d)
	e.disk = nil
	ops, _ = e.Run(context.Background(), mixedPlan())
	if ops[2].Status != Completed || ops[2].Freed != nil {
		t.Errorf("no disk: %+v", ops[2])
	}
	d = newDocker("c1", "old", "img", "vol")
	d.onCall = func(call string) {
		if call == "rmi img" {
			d.freeErr = errors.New("statfs failed")
		}
	}
	ops, _ = newExecutor(d).Run(context.Background(), mixedPlan())
	if ops[2].Status != Completed || ops[2].Freed != nil || ops[2].Error != "" {
		t.Errorf("unreadable disk: %+v", ops[2])
	}
}

func TestRunRemovesOnlyStoppedContainers(t *testing.T) {
	for state, removed := range map[string]bool{
		"exited": true, "created": true, "dead": true,
		"running": false, "paused": false, "restarting": false, "removing": false,
	} {
		d := newDocker("c1", "old", "img", "vol")
		d.live["old"] = Snapshot{Names: []string{"old-name"}, State: state}
		ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(d.calls, "rm old"); got != removed {
			t.Errorf("%s container: removed %t, want %t", state, got, removed)
		}
		if !removed {
			op := ops[1]
			if op.Status != Skipped || !op.Race || op.Reason != "not SAFE (not a GC root): now "+state+": orca removes only stopped containers" {
				t.Errorf("%s container: %+v", state, op)
			}
			if ops[2].Status != Skipped {
				t.Errorf("%s container: its image was not kept", state)
			}
		}
	}
}
