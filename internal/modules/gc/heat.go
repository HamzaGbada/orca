package gc

import (
	"fmt"

	"github.com/HamzaGbada/orca/internal/modules/graph"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/usage"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// Heat is how much a resource is used (07 §8). It refines the candidate
// score; it never changes a class.
type Heat string

const (
	HeatHot  Heat = "HOT"  // recent, or reused: strongly retained
	HeatWarm Heat = "WARM" // used within gc.heat.warm
	HeatCold Heat = "COLD" // used within gc.heat.cold: a candidate
	HeatIce  Heat = "ICE"  // older still: removed first
)

// Heats are the tiers, hottest first; a tier's index over 3 is its score
// term (HOT 0 … ICE 1).
var Heats = []Heat{HeatHot, HeatWarm, HeatCold, HeatIce}

// HeatInfo is a resource's tier and why.
type HeatInfo struct {
	Tier   Heat   `json:"tier"`
	Reason string `json:"reason"`
}

// Default tier boundaries (gc.heat.hot, .warm, .cold).
const (
	DefaultHeatHot  = duration.Day
	DefaultHeatWarm = 7 * duration.Day
	DefaultHeatCold = 90 * duration.Day
)

// heated reports whether a resource type has a heat tier: containers,
// images, volumes and build cache records.
func heated(t Type) bool {
	return t == Container || t == Image || t == Volume || t == BuildCache
}

// heat places a resource by recency, reuse and project activity, never by
// size or sharing:
//
//  1. its age since last use, else creation, against gc.heat.hot, .warm
//     and .cold (an unknown age is COLD);
//  2. reused (a build cache record used twice or more, an image or volume
//     used by two containers or more): one tier warmer;
//  3. a resource of a project active within gc.heat.hot: at least WARM;
//  4. an image or volume used regularly (telemetry: every ~E, E within
//     gc.heat.cold), last used within 2E (its next use is due): at least
//     WARM (never used: far older).
func (ix *index) heat(r *resource, p Policy) HeatInfo {
	tier, why := 2, "age unknown"
	ref, what := r.lastUsed, "last used"
	if ref.IsZero() {
		ref, what = r.created, "created"
	}
	if !ref.IsZero() {
		age := ix.now.Sub(ref)
		switch {
		case age <= p.HeatHot:
			tier = 0
		case age <= p.HeatWarm:
			tier = 1
		case age <= p.HeatCold:
			tier = 2
		default:
			tier = 3
		}
		why = what + " " + duration.Ago(ix.now, ref)
	}
	if uses, unit := reuse(r); uses >= 2 && tier > 0 {
		tier--
		why += fmt.Sprintf("; reused (%d %s): one tier warmer", uses, unit)
	}
	if name := r.project.Name; name != "" && tier > 1 {
		if last := ix.projects[name]; ix.now.Sub(last) <= p.HeatHot { // never active: zero, far older
			tier = 1
			why += fmt.Sprintf("; project %s active %s: at least WARM", name, duration.Ago(ix.now, last))
		}
	}
	if iv := interval(r); iv.Every > 0 && iv.Every <= p.HeatCold && ix.now.Sub(r.lastUsed) <= 2*iv.Every && tier > 1 {
		tier = 1
		why += fmt.Sprintf("; used every ~%s (%d uses recorded), next use due: at least WARM", duration.Approx(iv.Every), iv.Uses)
	}
	return HeatInfo{Heats[tier], why}
}

// interval is how regularly an image or volume is used (telemetry).
func interval(r *resource) usage.Interval {
	switch r.typ {
	case Image:
		return r.image.Interval
	case Volume:
		return r.volume.Interval
	}
	return usage.Interval{}
}

// reuse is how many times a resource was used, for the types that say.
func reuse(r *resource) (int, string) {
	switch r.typ {
	case BuildCache:
		return r.cache.UsageCount, "uses"
	case Image:
		if n := r.image.Usage.Uses; n > len(r.image.Containers) {
			return n, "runs recorded"
		}
		return len(r.image.Containers), "containers"
	case Volume:
		if n := r.volume.Usage.Uses; n > len(r.volume.Containers) {
			return n, "mounts recorded"
		}
		return len(r.volume.Containers), "containers"
	}
	return 0, ""
}

// heatTerm is the tier's score term: HOT 0, WARM 1/3, COLD 2/3, ICE 1.
func heatTerm(h Heat) float64 {
	for i, t := range Heats {
		if t == h {
			return float64(i) / 3
		}
	}
	return 0
}

// HeatTotal counts the resources of one tier.
type HeatTotal struct {
	Tier  Heat `json:"tier"`
	Count int  `json:"count"`
}

// HeatTiers counts the containers, images, volumes and build cache
// records of inv per tier, hottest first; tiers without any are left out.
func (p Policy) HeatTiers(inv inventory.Inventory) ([]HeatTotal, error) {
	g, err := graph.FromInventory(inv)
	if err != nil {
		return nil, err
	}
	ix := buildIndex(inv, g)
	counts := map[Heat]int{}
	for _, id := range ix.ids {
		if r := ix.res[id]; heated(r.typ) {
			counts[ix.heat(r, p).Tier]++
		}
	}
	var out []HeatTotal
	for _, h := range Heats {
		if counts[h] > 0 {
			out = append(out, HeatTotal{h, counts[h]})
		}
	}
	return out, nil
}

func (p Policy) validateHeat() error {
	if !(0 < p.HeatHot && p.HeatHot < p.HeatWarm && p.HeatWarm < p.HeatCold) {
		return fmt.Errorf("gc.heat: hot (%s) < warm (%s) < cold (%s) must all be positive and increasing",
			duration.Format(p.HeatHot), duration.Format(p.HeatWarm), duration.Format(p.HeatCold))
	}
	return nil
}
