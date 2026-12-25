package gc

import (
	"fmt"

	"github.com/HamzaGbada/orca/internal/modules/graph"
)

// Clause is one condition of the SAFE definition (01 §4.6, 06 §34). A
// resource is deleted only when every clause holds, checked right before
// each removal attempt:
//
//	SAFE = not a GC root AND not reachable from a GC root
//	       AND no active references AND policy permits deletion
//	       AND resource type supports safe deletion
//	       AND pre-delete validation succeeds
//
// It is the floor every deletion must clear. A REVIEW candidate can clear
// it too: its class says whether a person must choose it (the selection),
// not whether deleting it is safe.
type Clause string

const (
	NotRoot       Clause = "not a GC root"
	NotReachable  Clause = "not reachable from a GC root"
	NoActiveRefs  Clause = "no active references"
	PolicyPermits Clause = "policy permits deletion"
	TypeSupported Clause = "resource type supports safe deletion"
	Validated     Clause = "pre-delete validation succeeds"
)

// Unsafe is the first clause a resource fails, and why.
type Unsafe struct {
	Clause Clause
	Why    string
}

func (u *Unsafe) Error() string { return fmt.Sprintf("not SAFE (%s): %s", u.Clause, u.Why) }

// Deletable reports whether orca deletes resources of type t: containers,
// images, volumes and build cache. Never bind-mount targets (host data),
// layers (they go with images), logs (with containers) or projects.
func Deletable(t Type) bool {
	switch t {
	case Container, Image, Volume, BuildCache:
		return true
	}
	return false
}

// Safe checks, on this analysis (a fresh look at Docker), every SAFE clause
// but the last one, pre-delete validation, which only the executor can
// make. id is the resource's graph node ID; removed reports the resources
// the running deletion removed since the look was taken: they reference
// nothing any more. It returns nil when the clauses hold, else the first
// one failing, in this order: the type (it needs no look), then the
// definition's order.
func (a *Analysis) Safe(id string, removed func(id string) bool) *Unsafe {
	r := a.ix.res[id]
	if r == nil {
		return &Unsafe{Validated, "not in the latest look at Docker"}
	}
	c := a.cands[id]
	switch {
	case !Deletable(r.typ):
		return &Unsafe{TypeSupported, fmt.Sprintf("orca never deletes a %s", r.typ)}
	case c != nil && c.Class == External:
		return &Unsafe{TypeSupported, c.Reasons[0]}
	}
	if roots := a.mark.roots[id]; len(roots) > 0 {
		return &Unsafe{NotRoot, roots[0].Reason}
	}
	if a.mark.marked(id) {
		root := a.mark.reached[id].root
		by := root.Node
		if r := a.ix.res[root.Node]; r != nil {
			by = string(r.typ) + " " + r.name
		}
		return &Unsafe{NotReachable, fmt.Sprintf("kept by %s (%s)", by, root.Reason)}
	}
	for _, e := range a.ix.g.In(id) {
		if e.Kind == graph.Member || removed(e.From) {
			continue
		}
		who := e.From
		if from := a.ix.res[e.From]; from != nil {
			who = string(from.typ) + " " + from.name
		}
		return &Unsafe{NoActiveRefs, fmt.Sprintf("%s %s it", who, e.Kind)}
	}
	if c == nil || c.Deletion == nil || c.Deletion.Skip != "" {
		skip := "no deletion policy"
		if c != nil && c.Deletion != nil {
			skip = c.Deletion.Skip
		}
		return &Unsafe{PolicyPermits, skip}
	}
	return nil
}
