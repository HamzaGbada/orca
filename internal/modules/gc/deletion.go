package gc

import (
	"fmt"

	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// Deletion is the deletion policy resolved for one SAFE or REVIEW
// candidate. It never changes the class: it says whether orca gc may delete
// the candidate, and which configuration key decided each value.
//
// Precedence, most specific first (explicit protection is decided earlier,
// by classification: a PROTECTED resource never gets here):
//
//	projects.<name>.<type>  →  gc.<type>  →  gc (global)  →  none
type Deletion struct {
	Enabled bool `json:"enabled"`
	// EnabledBy is the key that decided Enabled, e.g. "gc.volumes.enabled".
	EnabledBy string `json:"enabled_by"`
	// MinScore is the minimum score, nil when no level sets one.
	MinScore   *float64 `json:"min_score,omitempty"`
	MinScoreBy string   `json:"min_score_by,omitempty"`
	// Skip is why orca gc would not delete the candidate; empty when the
	// policy allows it.
	Skip string `json:"skip,omitempty"`
}

// deletionRule resolves the deletion policy of a resource type in a project
// ("" for none).
func (p Policy) deletionRule(t Type, project string) Deletion {
	var d Deletion
	tkey := "gc." + ConfigKey(t)
	var pr *TypeRule
	var pkey string
	if r, ok := p.Projects[project].Types[t]; ok && project != "" {
		pr, pkey = &r, "projects."+project+"."+ConfigKey(t)
	}
	tr := p.Types[t]

	switch {
	case pr != nil && pr.Enabled != nil:
		d.Enabled, d.EnabledBy = *pr.Enabled, pkey+".enabled"
	case tr.Enabled != nil:
		d.Enabled, d.EnabledBy = *tr.Enabled, tkey+".enabled"
	default:
		// No rule at all: fail safe.
		d.EnabledBy = "default (no rule)"
	}

	switch {
	case pr != nil && pr.MinScore != nil:
		d.MinScore, d.MinScoreBy = pr.MinScore, pkey+".min_score"
	case tr.MinScore != nil:
		d.MinScore, d.MinScoreBy = tr.MinScore, tkey+".min_score"
	case p.MinScore != nil:
		d.MinScore, d.MinScoreBy = p.MinScore, "gc.min_score"
	}
	return d
}

func projectRefs(ps map[string]ProjectPolicy) map[string]ProjectRef {
	if len(ps) == 0 {
		return nil
	}
	refs := make(map[string]ProjectRef, len(ps))
	for name, p := range ps {
		ref := ProjectRef{Protection: p.Protection, Types: p.Types}
		if p.Retention > 0 {
			ref.Retention = duration.Format(p.Retention)
		}
		for t, d := range p.Retentions {
			if ref.Retentions == nil {
				ref.Retentions = map[Type]string{}
			}
			ref.Retentions[t] = duration.Format(d)
		}
		refs[name] = ref
	}
	return refs
}

// resolveDeletion attaches the deletion policy to every SAFE and REVIEW
// candidate. It runs after scoring, since the minimum score needs it.
func (a *Analysis) resolveDeletion() {
	for _, c := range a.cands {
		if c.Class != Safe && c.Class != Review {
			continue
		}
		d := a.policy.deletionRule(c.Type, c.Project)
		switch {
		case !d.Enabled:
			d.Skip = "disabled by " + d.EnabledBy
		case d.MinScore != nil && c.Score < *d.MinScore:
			d.Skip = fmt.Sprintf("score below %g (%s)", *d.MinScore, d.MinScoreBy)
		}
		c.Deletion = &d
	}
}
