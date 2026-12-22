package gc

import (
	"fmt"
	"strings"
)

// deletionRank is the guide's typical order between independent
// candidates: build cache, stopped containers, images, volumes.
var deletionRank = map[Type]int{BuildCache: 0, Container: 1, Image: 2, Volume: 3}

// deletionOrder sorts a deletion set into a dependency-safe order: the
// deletion graph has an edge from each candidate to every candidate in the
// set that must be removed before it (RemoveFirst), and the result is a
// topological order of it (Kahn's algorithm). Ties follow deletionRank,
// then the order of ids (the selection's ranking). Candidates left in a
// cycle have no safe order: they are returned as cyclic, and ordered only
// holds what could be ordered.
func (a *Analysis) deletionOrder(ids []string) (ordered, cyclic []string) {
	rank := make(map[string]int, len(ids))
	for i, id := range ids {
		rank[id] = i
	}
	waiting := map[string]int{}      // candidate -> dependents not yet ordered
	unlocks := map[string][]string{} // dependent -> candidates waiting for it
	for _, id := range ids {
		for _, dep := range a.cands[id].RemoveFirst {
			if _, in := rank[dep]; in {
				waiting[id]++
				unlocks[dep] = append(unlocks[dep], id)
			}
		}
	}
	var ready []string
	for _, id := range ids {
		if waiting[id] == 0 {
			ready = append(ready, id)
		}
	}
	before := func(x, y string) bool {
		rx, ry := deletionRank[a.cands[x].Type], deletionRank[a.cands[y].Type]
		if rx != ry {
			return rx < ry
		}
		return rank[x] < rank[y]
	}
	for len(ready) > 0 {
		best := 0
		for i := range ready {
			if before(ready[i], ready[best]) {
				best = i
			}
		}
		id := ready[best]
		ready = append(ready[:best], ready[best+1:]...)
		ordered = append(ordered, id)
		for _, next := range unlocks[id] {
			if waiting[next]--; waiting[next] == 0 {
				ready = append(ready, next)
			}
		}
	}
	for _, id := range ids {
		if waiting[id] > 0 {
			cyclic = append(cyclic, id)
		}
	}
	return ordered, cyclic
}

// CheckOrder verifies the plan's deletion set before anything acts on it:
// a plan file can be edited by hand. Every selected candidate must exist
// once in the plan, be SAFE (or REVIEW when the selection includes review),
// be allowed by the deletion policy, and come after every candidate that
// must be removed before it, which must be selected too. A plan without a
// selection passes.
func (p Plan) CheckOrder() error {
	s := p.Selection
	if s == nil {
		return nil
	}
	byID := make(map[string]*Candidate, len(p.Candidates))
	for i := range p.Candidates {
		byID[p.Candidates[i].ID] = &p.Candidates[i]
	}
	pos := make(map[string]int, len(s.Candidates))
	for i, id := range s.Candidates {
		c := byID[id]
		switch {
		case c == nil:
			return fmt.Errorf("deletion set: %s is not a candidate of this plan", id)
		case pos[id] > 0:
			return fmt.Errorf("deletion set: %s %s is listed twice", c.Type, c.Name)
		case c.Class == Review && !s.IncludeReview:
			return fmt.Errorf("deletion set: %s %s needs review, but the selection does not include REVIEW candidates", c.Type, c.Name)
		case c.Class != Safe && c.Class != Review:
			return fmt.Errorf("deletion set: %s %s is %s", c.Type, c.Name, c.Class)
		case c.Deletion == nil || c.Deletion.Skip != "":
			return fmt.Errorf("deletion set: the deletion policy does not allow deleting %s %s", c.Type, c.Name)
		}
		pos[id] = i + 1 // 1-based: 0 means "not seen"
	}
	for _, id := range s.Candidates {
		c := byID[id]
		var missing []string
		for _, dep := range c.RemoveFirst {
			d := byID[dep]
			name := dep
			if d != nil {
				name = string(d.Type) + " " + d.Name
			}
			switch {
			case pos[dep] == 0:
				missing = append(missing, name)
			case pos[dep] > pos[id]:
				return fmt.Errorf("deletion set: %s %s comes before %s, which must be removed first", c.Type, c.Name, name)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("deletion set: %s %s can only be removed after %s, which is not in the set", c.Type, c.Name, strings.Join(missing, ", "))
		}
	}
	return nil
}
