package executor

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/HamzaGbada/orca/internal/modules/gc"
)

func TestRunChecksSafeBeforeRemoving(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	p.checker = fakeChecker{"unsafe:volume:vol": "protected: label orca.gc.protected"}
	ops, err := e.Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	vol := ops[3]
	if vol.Status != Skipped || !vol.Race || vol.Reason != "not SAFE (not a GC root): protected: label orca.gc.protected" ||
		slices.Contains(d.calls, "volume-rm vol") || slices.Contains(d.calls, "audit start op-004") {
		t.Errorf("volume: %+v, calls %v", vol, d.calls)
	}
	if ops[0].Status != Completed || ops[1].Status != Completed || ops[2].Status != Completed {
		t.Errorf("statuses %s", statuses(ops))
	}
}

func TestRunSafeKnowsWhatTheRunRemoved(t *testing.T) {
	// The look still shows container old using img: the run removed it.
	d := newDocker("c1", "old", "img", "vol")
	e, p := newExecutorPlanner(d)
	p.checker = fakeChecker{"refs:image:img": "container:old"}
	ops, err := e.Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if ops[2].Status != Completed {
		t.Errorf("image: %+v", ops[2])
	}

	// A reference the run did not remove keeps it.
	d = newDocker("c1", "old", "img", "vol")
	e, p = newExecutorPlanner(d)
	p.checker = fakeChecker{"refs:image:img": "container:web"}
	ops, _ = e.Run(context.Background(), mixedPlan())
	if ops[2].Status != Skipped || ops[2].Reason != "not SAFE (no active references): container:web uses it" || slices.Contains(d.calls, "rmi img") {
		t.Errorf("image: %+v", ops[2])
	}

	// Nor does one the run failed to remove, even when the plan missed the
	// dependency (nothing makes the image wait for the container).
	d = newDocker("c1", "old", "img", "vol")
	d.refuse["old"] = errors.New("conflict")
	e, p = newExecutorPlanner(d)
	p.checker = fakeChecker{"refs:image:img": "container:old"}
	plan := gc.Plan{Candidates: []gc.Candidate{cand(gc.Container, "old"), cand(gc.Image, "img")},
		Selection: &gc.Selection{Candidates: []string{"container:old", "image:img"}}}
	ops, _ = e.Run(context.Background(), plan)
	if ops[0].Status != Failed || ops[1].Status != Skipped || ops[1].Reason != "not SAFE (no active references): container:old uses it" ||
		slices.Contains(d.calls, "rmi img") {
		t.Errorf("statuses %s, image %+v", statuses(ops), ops[1])
	}
}

func TestRunSkipsBuildCacheInUse(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	d.live["c1"] = Snapshot{Names: []string{"c1"}, Size: 70, State: "in use"}
	ops, err := newExecutor(d).Run(context.Background(), mixedPlan())
	if err != nil {
		t.Fatal(err)
	}
	if ops[0].Status != Skipped || !ops[0].Race || ops[0].Reason != "not SAFE (not a GC root): now in use by a running build" ||
		slices.Contains(d.calls, "cache-rm c1") {
		t.Errorf("build cache: %+v, calls %v", ops[0], d.calls)
	}
}

func TestRemoveNeedsTheProof(t *testing.T) {
	d := newDocker("c1", "old", "img", "vol")
	e := newExecutor(d)
	op := &Operation{ID: "op-001", ResourceType: "volume", Name: "vol-name", DockerID: "vol", Attempts: 2}
	for name, ok := range map[string]cleared{
		"no proof":            {},
		"another operation":   {&Operation{}, 2},
		"an earlier attempt":  {op, 1},
		"a later attempt too": {op, 3},
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(r.(string), "without a SAFE check") {
					t.Errorf("%s: recovered %v", name, r)
				}
			}()
			e.remove(context.Background(), op, ok)
		}()
	}
	if slices.Contains(d.calls, "volume-rm vol") {
		t.Errorf("removed without a proof: %v", d.calls)
	}
	if _, err := e.remove(context.Background(), op, cleared{op, 2}); err != nil || !slices.Contains(d.calls, "volume-rm vol") {
		t.Errorf("with the proof: %v, calls %v", err, d.calls)
	}
}
