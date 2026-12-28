package gc

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/HamzaGbada/orca/internal/extensions/fsmeasure"
)

// Goal says how much a deletion set should free. The zero Goal reaches the
// policy's disk target.
type Goal struct {
	// Free, when positive, frees at least this many bytes instead.
	Free int64
	// All selects every allowed candidate.
	All bool
	// IncludeReview makes REVIEW candidates eligible, after SAFE ones.
	IncludeReview bool
	// MaxObjects, when positive, caps how many candidates are selected
	// (scheduler.max_objects: one orca daemon cycle).
	MaxObjects int
}

// Goal kinds.
const (
	GoalTarget = "target" // reach the disk target
	GoalFree   = "free"   // free at least a given amount
	GoalAll    = "all"    // every allowed candidate
)

// Selection is the deletion set: the candidates orca gc would delete,
// chosen highest score first (SAFE before REVIEW) until the goal is met.
// Choosing never changes a class.
type Selection struct {
	Goal          string  `json:"goal"`
	IncludeReview bool    `json:"include_review"`
	DiskTarget    float64 `json:"disk_target,omitempty"`
	// DiskUsed is the used percentage at snapshot time; nil when unknown
	// (a remote daemon).
	DiskUsed *float64 `json:"disk_used,omitempty"`
	// DiskFree is the free bytes at snapshot time; nil when unknown.
	DiskFree *int64 `json:"disk_free,omitempty"`
	// Required is what the goal asks to free; 0 with the goal "all".
	Required    int64 `json:"required"`
	MaxDeletion int64 `json:"max_deletion,omitempty"`
	MaxObjects  int   `json:"max_objects,omitempty"`
	// Candidates are the selected candidate IDs in deletion order: a
	// topological order of the deletion graph (each after every candidate
	// that must be removed before it), then build cache, containers,
	// images, volumes, then the ranking. Plan.CheckOrder verifies it.
	Candidates []string `json:"candidates"`
	// Recovered is what deleting them frees, shared layers included; a
	// lower bound unless RecoveredExact.
	Recovered      int64 `json:"recovered"`
	RecoveredExact bool  `json:"recovered_exact"`
	// DiskAfter is the projected used percentage, when the disk is known.
	DiskAfter *float64 `json:"disk_after,omitempty"`
	Reached   bool     `json:"reached"`
	// Note explains an empty or insufficient selection.
	Note string `json:"note,omitempty"`
	// Held are eligible candidates left out before the goal was met:
	// blocked by what must be removed first, over gc.max_deletion, or over
	// the goal's MaxObjects.
	Held []Held `json:"held,omitempty"`
}

// Held is an eligible candidate the selection had to leave out.
type Held struct {
	ID string `json:"id"`
	// Kind is HeldBlocked, HeldCapped or HeldObjects.
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

// Why a candidate was held.
const (
	HeldBlocked = "blocked"      // something that must go first can't be selected
	HeldCapped  = "max_deletion" // it would push the selection over gc.max_deletion
	HeldObjects = "max_objects"  // it would push the selection over the goal's MaxObjects
)

// Select computes the deletion set for a goal and records it in the plan.
// It is deterministic: candidates are taken in plan order (class, then
// score, then ID).
func (a *Analysis) Select(g Goal) Selection {
	s := a.selection(g)
	a.Plan.Selection = &s
	return s
}

func (a *Analysis) selection(g Goal) Selection {
	p := a.policy
	s := Selection{IncludeReview: g.IncludeReview, MaxDeletion: p.MaxDeletion, MaxObjects: g.MaxObjects, RecoveredExact: true, Candidates: []string{}}
	disk := a.ix.inv.Disk
	if disk != nil {
		used, free := disk.UsedPercent, disk.AvailBytes
		s.DiskUsed, s.DiskFree = &used, &free
	}
	switch {
	case g.All:
		s.Goal = GoalAll
	case g.Free > 0:
		s.Goal, s.Required = GoalFree, g.Free
	default:
		s.Goal, s.DiskTarget = GoalTarget, p.DiskTarget
		if disk == nil {
			s.Note = "the disk usage of this daemon is unknown (remote host): use --free <size> or --all"
			return s
		}
		s.Required = max(required(disk.Capacity, p.DiskTarget), p.MinFree-disk.AvailBytes)
		if s.Required == 0 {
			s.Reached = true
			s.Note = fmt.Sprintf("the disk is %.1f%% used, already below the %g%% target: nothing needs to go (use --free <size> or --all)", disk.UsedPercent, p.DiskTarget)
			return s
		}
	}

	selected := map[string]bool{}
	images := map[string]bool{}
	var exclusive int64
	for i := range a.Plan.Candidates {
		if s.Goal != GoalAll && s.Recovered >= s.Required {
			break
		}
		c := &a.Plan.Candidates[i]
		if selected[c.ID] || ineligible(c, g.IncludeReview) != "" {
			continue
		}
		unit, why := a.unit(c.ID, selected, g.IncludeReview)
		if why != "" {
			s.Held = append(s.Held, Held{c.ID, HeldBlocked, why})
			continue
		}
		if g.MaxObjects > 0 && len(s.Candidates)+len(unit) > g.MaxObjects {
			s.Held = append(s.Held, Held{c.ID, HeldObjects, fmt.Sprintf("selecting it would exceed scheduler.max_objects (%d per orca daemon cycle)", g.MaxObjects)})
			continue
		}
		// What the selection would free with the unit: its own sizes, plus
		// layers shared only between the selected images and the unit's.
		withImages := maps.Clone(images)
		unitBytes := int64(0)
		for _, id := range unit {
			unitBytes += a.cands[id].ReclaimableSize
			if a.cands[id].Type == Image {
				withImages[id] = true
			}
		}
		shared, _ := a.sizer.sum(sharedLayers(a.ix, a.mark, withImages))
		recovered := exclusive + unitBytes + shared
		if p.MaxDeletion > 0 && recovered > p.MaxDeletion {
			s.Held = append(s.Held, Held{c.ID, HeldCapped, "selecting it would exceed gc.max_deletion (" + sizeText(p.MaxDeletion) + ")"})
			continue
		}
		for _, id := range unit {
			selected[id] = true
			s.Candidates = append(s.Candidates, id)
			s.RecoveredExact = s.RecoveredExact && a.cands[id].ReclaimExact
		}
		images, exclusive, s.Recovered = withImages, exclusive+unitBytes, recovered
	}
	shared, exact := a.sizer.sum(sharedLayers(a.ix, a.mark, images))
	s.RecoveredExact = s.RecoveredExact && exact
	s.Recovered = exclusive + shared

	ordered, cyclic := a.deletionOrder(s.Candidates)
	if len(cyclic) > 0 {
		names := make([]string, len(cyclic))
		for i, id := range cyclic {
			names[i] = string(a.cands[id].Type) + " " + a.cands[id].Name
		}
		// No safe order exists: select nothing, and warn.
		s.Candidates, s.Recovered, s.RecoveredExact = []string{}, 0, true
		s.Note = "BUG: dependency cycle between " + strings.Join(names, ", ") + ": no safe deletion order; nothing is selected"
		a.Plan.Warnings = append(a.Plan.Warnings, s.Note)
		return s
	}
	s.Candidates = ordered

	s.Reached = s.Goal == GoalAll || s.Recovered >= s.Required
	if disk != nil {
		after := float64(disk.UsedBytes-s.Recovered) * 100 / float64(disk.UsedBytes+disk.AvailBytes)
		s.DiskAfter = &after
	}
	if !s.Reached {
		s.Note = fmt.Sprintf("the allowed candidates free %s, short of the %s needed", atLeastText(s.Recovered, s.RecoveredExact), sizeText(s.Required))
		if capped := s.HeldCount(HeldCapped); capped > 0 {
			s.Note += fmt.Sprintf("; gc.max_deletion (%s) held back %d candidate(s)", sizeText(p.MaxDeletion), capped)
		} else if n := s.HeldCount(HeldObjects); n > 0 {
			s.Note += fmt.Sprintf("; scheduler.max_objects (%d) held back %d candidate(s)", g.MaxObjects, n)
		} else if n := a.countClass(Review); !g.IncludeReview && n > 0 {
			s.Note += fmt.Sprintf("; --include-review would add %d REVIEW candidate(s)", n)
		}
	}
	return s
}

// required is how much must be freed to bring a filesystem down to target
// percent used (df's formula: used / (used + available)); 0 if it already
// is. Freeing space moves bytes from used to available, so their sum stays.
func required(c fsmeasure.Capacity, target float64) int64 {
	allowed := int64(math.Floor(target / 100 * float64(c.UsedBytes+c.AvailBytes)))
	return max(c.UsedBytes-allowed, 0)
}

// ineligible says why a candidate cannot be selected on its own, or "".
func ineligible(c *Candidate, includeReview bool) string {
	switch {
	case c.Class == Review && !includeReview:
		return "needs review (orca gc selects REVIEW candidates only with --include-review)"
	case c.Class != Safe && c.Class != Review:
		return "is " + string(c.Class)
	case c.Deletion == nil:
		return "has no deletion policy"
	case c.Deletion.Skip != "":
		return "is skipped by the deletion policy: " + c.Deletion.Skip
	}
	return ""
}

// unit returns a candidate together with every candidate that must be
// removed before it (transitively), dependents first, leaving out those
// already selected. If one of them cannot be selected, neither can the
// candidate: why says which and why.
func (a *Analysis) unit(id string, selected map[string]bool, includeReview bool) (order []string, why string) {
	seen := map[string]bool{}
	var visit func(id string) string
	visit = func(id string) string {
		if seen[id] || selected[id] {
			return ""
		}
		seen[id] = true
		c := a.cands[id]
		for _, dep := range c.RemoveFirst {
			if why := visit(dep); why != "" {
				return why
			}
		}
		if reason := ineligible(c, includeReview); reason != "" {
			return fmt.Sprintf("must be removed after %s %s, which %s", c.Type, c.Name, reason)
		}
		order = append(order, id)
		return ""
	}
	return order, visit(id)
}

// HeldCount counts the held candidates of one kind.
func (s Selection) HeldCount(kind string) int {
	n := 0
	for _, h := range s.Held {
		if h.Kind == kind {
			n++
		}
	}
	return n
}

func (a *Analysis) countClass(cl Class) int {
	n := 0
	for _, c := range a.cands {
		if c.Class == cl {
			n++
		}
	}
	return n
}

// SelectionStatus explains where a candidate stands in the plan's deletion
// set, or "" when the plan has no selection or the resource is no
// candidate.
func (a *Analysis) SelectionStatus(id string) string {
	s, c := a.Plan.Selection, a.cands[id]
	if s == nil || c == nil {
		return ""
	}
	if i := slices.Index(s.Candidates, id); i >= 0 {
		return fmt.Sprintf("selected: number %d of %d in the deletion order", i+1, len(s.Candidates))
	}
	for _, h := range s.Held {
		if h.ID == id {
			return "not selected: " + h.Reason
		}
	}
	if why := ineligible(c, s.IncludeReview); why != "" {
		return "not selected: it " + why
	}
	if len(s.Candidates) == 0 && s.Note != "" {
		return "not selected: " + s.Note
	}
	return "not selected: the goal is met by higher-ranked candidates"
}

func atLeastText(b int64, exact bool) string {
	if exact {
		return sizeText(b)
	}
	return "at least " + sizeText(b)
}

// Subset returns the plan with its deletion set narrowed to ids, which keep
// their deletion order (orca gc --interactive: the candidates approved one
// by one). What it frees is recounted as a lower bound: the sum of what each
// frees alone, without the layers they share. Plan.CheckOrder still applies:
// a candidate needs everything in its remove_first.
func (p Plan) Subset(ids []string) Plan {
	s := *p.Selection
	keep := make(map[string]bool, len(ids))
	for _, id := range ids {
		keep[id] = true
	}
	s.Candidates, s.Recovered, s.RecoveredExact, s.DiskAfter = nil, 0, false, nil
	for _, c := range p.Candidates {
		if keep[c.ID] {
			s.Recovered += c.ReclaimableSize
		}
	}
	for _, id := range p.Selection.Candidates {
		if keep[id] {
			s.Candidates = append(s.Candidates, id)
		}
	}
	p.Selection = &s
	return p
}
