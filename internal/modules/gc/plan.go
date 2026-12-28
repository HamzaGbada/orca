package gc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// FormatVersion identifies the plan file format. A breaking change to the
// format gets a new version; readers refuse versions they don't know.
const FormatVersion = "orca.plan/v1"

// Class is a candidate's classification.
type Class string

const (
	// Safe candidates are unreachable, unprotected and outside every
	// retention window.
	Safe Class = "SAFE"
	// Review candidates are unreachable but need a human decision.
	Review Class = "REVIEW"
	// Protected resources are kept by a label or a policy; never touched.
	Protected Class = "PROTECTED"
	// External resources are not Docker-managed (bind-mount targets, volumes
	// whose data lives outside Docker); never touched.
	External Class = "EXTERNAL"
)

// Plan is the output of the planner: what could be reclaimed, what is
// protected, and why. It is never executed directly.
type Plan struct {
	Format      string        `json:"format"`
	GeneratedAt time.Time     `json:"generated_at"`
	Inventory   InventoryRef  `json:"inventory"`
	Daemon      DaemonRef     `json:"daemon"`
	Policy      PolicyRef     `json:"policy"`
	Totals      Totals        `json:"totals"`
	Kept        []KeptSummary `json:"kept"`
	Candidates  []Candidate   `json:"candidates"`
	// Selection is the deletion set, when one was computed (Select).
	Selection *Selection `json:"selection,omitempty"`
	// LayerSizes is "layerdb" (exact), "inferred" or "unavailable".
	LayerSizes string   `json:"layer_sizes"`
	Warnings   []string `json:"warnings,omitempty"`
}

// InventoryRef identifies the inventory snapshot a plan was computed from.
type InventoryRef struct {
	CollectedAt time.Time `json:"collected_at"`
	// Snapshot is a hash of every resource's identity and state: two plans
	// with the same snapshot were computed from the same Docker state.
	Snapshot   string `json:"snapshot"`
	Consistent bool   `json:"consistent"`
}

type DaemonRef struct {
	// ID identifies the daemon, stable across restarts: a plan is executed
	// only on the daemon it was made on.
	ID            string `json:"id"`
	Address       string `json:"address"`
	Version       string `json:"version"`
	DataRoot      string `json:"data_root"`
	StorageDriver string `json:"storage_driver"`
}

type PolicyRef struct {
	Version                   string   `json:"version"`
	StoppedContainerRetention string   `json:"stopped_container_retention"`
	ProtectedTags             []string `json:"protected_tags"`
	ProjectRetention          bool     `json:"project_retention"`
	BuildCacheRetention       string   `json:"build_cache_retention"`
	ImageRetention            string   `json:"image_retention"`
	ImageKeepLatest           int      `json:"image_keep_latest,omitempty"`
	VolumeRetention           string   `json:"volume_retention"`
	RetentionMin              string   `json:"retention_min"`
	RetentionMax              string   `json:"retention_max"`
	ReviewRecent              string   `json:"review_recent"`
	ReviewLarge               int64    `json:"review_large"`
	Weights                   Weights  `json:"weights"`
	MinScore                  *float64 `json:"min_score,omitempty"`
	// Types are the per-type deletion rules, by type.
	Types map[Type]TypeRule `json:"types,omitempty"`
	// Projects are the per-project policies, by project name.
	Projects    map[string]ProjectRef `json:"projects,omitempty"`
	DiskTarget  float64               `json:"disk_target"`
	MinFree     int64                 `json:"min_free,omitempty"`
	MaxDeletion int64                 `json:"max_deletion,omitempty"`

	// The build cache lifecycle and category policy (gc.build_cache).
	BuildCacheDeadAfter string            `json:"build_cache_dead_after"`
	BuildCacheMaxAge    map[string]string `json:"build_cache_max_age,omitempty"`
	BuildCachePriority  map[string]int    `json:"build_cache_priority,omitempty"`

	// The heat tier boundaries (gc.heat).
	HeatHot  string `json:"heat_hot"`
	HeatWarm string `json:"heat_warm"`
	HeatCold string `json:"heat_cold"`
}

// ProjectRef is a project policy as recorded in a plan.
type ProjectRef struct {
	Protection string            `json:"protection,omitempty"`
	Retention  string            `json:"retention,omitempty"`
	Types      map[Type]TypeRule `json:"types,omitempty"`
	// Retentions are the per-type retentions, by type.
	Retentions map[Type]string `json:"retentions,omitempty"`
}

// Totals are the projected reclaims. Layers shared only between candidate
// images are included once, in the class set that frees them.
type Totals struct {
	Safe               int64 `json:"safe"`
	SafeExact          bool  `json:"safe_exact"`
	SafeAndReview      int64 `json:"safe_and_review"`
	SafeAndReviewExact bool  `json:"safe_and_review_exact"`
	// SharedLayersSafe is the part of Safe in layers shared between SAFE
	// images; SharedLayersSafeAndReview likewise for SAFE + REVIEW.
	SharedLayersSafe          int64 `json:"shared_layers_safe"`
	SharedLayersSafeAndReview int64 `json:"shared_layers_safe_and_review"`
}

// KeptSummary counts resources that are reachable from a root without
// being protected themselves (in use).
type KeptSummary struct {
	Type  Type `json:"type"`
	Count int  `json:"count"`
}

// Candidate is one resource in the plan.
type Candidate struct {
	// ID is the resource's graph node ID ("image:sha256:...").
	ID   string `json:"id"`
	Type Type   `json:"type"`
	Name string `json:"name"`
	// ResourceID is the Docker identity: container/image ID, volume name,
	// build cache ID or host path. An executor must re-check it.
	ResourceID string `json:"resource_id"`
	Class      Class  `json:"class"`
	// Summary is a short reason, used to group the report.
	Summary string `json:"summary"`
	// Reasons explain the classification, one plain-English line each.
	Reasons   []string `json:"reasons"`
	TotalSize int64    `json:"total_size"`
	// ReclaimableSize is what removing this resource alone frees; a lower
	// bound when ReclaimExact is false.
	ReclaimableSize int64 `json:"reclaimable_size"`
	ReclaimExact    bool  `json:"reclaim_exact"`
	// Score ranks SAFE and REVIEW candidates (higher first); it never
	// changes a class. It is the priority ReclaimScore * SafetyScore / 100.
	Score float64 `json:"score,omitempty"`
	// ReclaimScore (0-100) is the value of removing it: size and age.
	ReclaimScore float64 `json:"reclaim_score,omitempty"`
	// SafetyScore (0-100) is how safe removing it is: 100 / Risk, lowered
	// for an active project or uncertain ownership or size.
	SafetyScore    float64         `json:"safety_score,omitempty"`
	ScoreBreakdown *ScoreBreakdown `json:"score_breakdown,omitempty"`
	// Risk is the relative cost of being wrong; Efficiency is
	// ReclaimableSize / Risk, to order work.
	Risk       int     `json:"risk,omitempty"`
	Efficiency float64 `json:"efficiency,omitempty"`
	// Budget is set when the candidate belongs to an over-budget project
	// alone and gc.budget_priority ranks it first. It orders candidates
	// within a class, never changes one.
	Budget *BudgetPressure `json:"budget,omitempty"`
	// Lifecycle is a build cache record's stage, and CachePriority its
	// category's removal order (1 first, 0 unlisted: last). Within a
	// class, dead records come before stale ones, then by priority.
	Lifecycle     Stage `json:"lifecycle,omitempty"`
	CachePriority int   `json:"cache_priority,omitempty"`
	// Heat is the usage tier of a container, image, volume or build cache
	// record; it weighs in the score (gc.weights.heat), never the class.
	Heat Heat `json:"heat,omitempty"`
	// RemoveFirst lists candidates that depend on this one and must be
	// removed before it (e.g. the stopped container using an image).
	RemoveFirst []string `json:"remove_first,omitempty"`
	// Deletion is the deletion policy of SAFE and REVIEW candidates.
	Deletion *Deletion  `json:"deletion,omitempty"`
	Project  string     `json:"project,omitempty"`
	Created  *time.Time `json:"created,omitempty"`
	LastUsed *time.Time `json:"last_used,omitempty"`
}

// BudgetPressure is the over-budget project a candidate belongs to alone,
// and the project's usage / budget (above 1).
type BudgetPressure struct {
	Project string  `json:"project"`
	Ratio   float64 `json:"ratio"`
}

// ScoreBreakdown shows each term of the score.
type ScoreBreakdown struct {
	Reclaim   float64 `json:"reclaim"`
	Age       float64 `json:"age"`
	Activity  float64 `json:"activity"`
	Ambiguity float64 `json:"ambiguity"`
	Heat      float64 `json:"heat"`
}

// WriteJSON writes the plan as indented JSON.
func (p Plan) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(p)
}

// WriteYAML writes the plan as YAML, for people to review: the fields,
// names and order of WriteJSON.
func (p Plan) WriteYAML(w io.Writer) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil { // JSON is YAML
		return err
	}
	blockStyle(&doc)
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return err
	}
	return enc.Close()
}

// blockStyle drops the flow style and quotes of parsed JSON; the encoder
// still quotes a string that would read as something else ("true", a
// date).
func blockStyle(n *yaml.Node) {
	n.Style = 0
	for _, c := range n.Content {
		blockStyle(c)
	}
}

// ReadPlan reads a plan written by WriteYAML or WriteJSON, refusing unknown
// formats.
func ReadPlan(r io.Reader) (Plan, error) {
	var head struct {
		Format string `json:"format"`
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return Plan{}, err
	}
	if t := bytes.TrimSpace(raw); len(t) > 0 && t[0] != '{' {
		if raw, err = yamlToJSON(raw); err != nil {
			return Plan{}, fmt.Errorf("not an Orca plan: %w", err)
		}
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return Plan{}, fmt.Errorf("not an Orca plan: %w", err)
	}
	if head.Format != FormatVersion {
		if !strings.HasPrefix(head.Format, "orca.plan/") {
			return Plan{}, fmt.Errorf("not an Orca plan (format %q)", head.Format)
		}
		return Plan{}, fmt.Errorf("unsupported plan format %q (this orca reads %s)", head.Format, FormatVersion)
	}
	var p Plan
	if err := json.Unmarshal(raw, &p); err != nil {
		return Plan{}, fmt.Errorf("invalid plan: %w", err)
	}
	return p, nil
}

// yamlToJSON converts a YAML document to JSON, so that a YAML plan is read
// exactly like a JSON one.
func yamlToJSON(raw []byte) ([]byte, error) {
	var v any
	if err := yaml.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// Counts returns the number of candidates and their reclaimable bytes per
// class and type.
func (p Plan) Counts(c Class, t Type) (n int, bytes int64) {
	for _, cand := range p.Candidates {
		if cand.Class == c && cand.Type == t {
			n++
			bytes += cand.ReclaimableSize
		}
	}
	return n, bytes
}
