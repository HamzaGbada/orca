// Package gc is Orca's garbage-collection planner: GC roots, mark phase
// (reachability), reclaimability, classification, scoring, the GC plan and
// its explanations.
//
// It only analyses an inventory snapshot. Nothing in this package can delete
// or modify anything; executing a plan is a separate, later step.
package gc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// Policy configures the planner.
type Policy struct {
	// StoppedContainerRetention keeps stopped containers used within this
	// window (a policy root). 0 disables the policy root.
	StoppedContainerRetention time.Duration
	// ProtectedTags keep images with a matching repository:tag (a policy
	// root). In patterns, * matches any characters including "/" and ?
	// matches one character. Empty disables the policy root.
	ProtectedTags []string
	// ProjectRetention keeps every resource of a project whose
	// com.orca.retention period has not elapsed since its last activity.
	ProjectRetention bool
	// BuildCacheRetention keeps build cache records used within this window,
	// and their parents (a policy root). 0 disables the policy root.
	BuildCacheRetention time.Duration
	// BuildCacheMaxAge replaces BuildCacheRetention for the records of a
	// category (gc.build_cache.max_age.<category>).
	BuildCacheMaxAge map[string]time.Duration
	// BuildCacheDeadAfter marks records not used for this long dead
	// (gc.build_cache.dead_after); see CacheStages.
	BuildCacheDeadAfter time.Duration
	// BuildCachePriority is the order in which categories are removed, 1
	// first (gc.build_cache.priority); unlisted categories go last. It
	// orders build cache candidates, never changes a class.
	BuildCachePriority map[string]int
	// ImageRetention keeps images created or last used by a container
	// within this window (a policy root). 0 disables the policy root.
	ImageRetention time.Duration
	// ImageKeepLatest keeps the N newest images (by creation time) of each
	// repository, those in use included (a policy root). 0 disables it.
	ImageKeepLatest int
	// VolumeRetention keeps volumes last used (else created) within this
	// window (a policy root). 0 disables the policy root.
	VolumeRetention time.Duration
	// RetentionMin and RetentionMax bound what a project may configure
	// (gc.retention_bounds): its per-type retentions must lie within
	// them, and its project retention (projects.<name>.retention or
	// com.orca.retention) may not exceed RetentionMax; a label above it
	// is capped. RetentionMax 0 sets no maximum.
	RetentionMin time.Duration
	RetentionMax time.Duration

	// ReviewRecent sends candidates created or used within this window to
	// REVIEW instead of SAFE. 0 disables the heuristic.
	ReviewRecent time.Duration
	// ReviewLarge sends candidates reclaiming at least this many bytes to
	// REVIEW. 0 disables the heuristic.
	ReviewLarge int64

	Weights Weights
	// HeatHot, HeatWarm and HeatCold bound the heat tiers by age since last
	// use (gc.heat.hot, .warm, .cold); see heat.go.
	HeatHot, HeatWarm, HeatCold time.Duration

	// Deletion policy. It never changes a class: it decides which SAFE and
	// REVIEW candidates orca gc may delete (see deletion.go for the
	// precedence).

	// MinScore is the global minimum score; nil sets none.
	MinScore *float64
	// Types are the per-type rules (gc.images, gc.containers, ...).
	// DefaultPolicy sets Enabled for every deletable type.
	Types map[Type]TypeRule
	// Projects are the per-project rules (projects.<name>), by project name.
	Projects map[string]ProjectPolicy

	// DiskTarget is the used percentage of the data-root filesystem that
	// the deletion set aims for (disk.target).
	DiskTarget float64
	// MinFree is the free space the deletion set also aims for
	// (disk.min_free); 0: none.
	MinFree int64
	// MaxDeletion caps the bytes one deletion set may free (gc.max_deletion);
	// 0 sets no cap.
	MaxDeletion int64
}

// TypeRule is the deletion rule of one resource type. A nil field inherits
// from the next level.
type TypeRule struct {
	Enabled  *bool    `json:"enabled,omitempty"`
	MinScore *float64 `json:"min_score,omitempty"`
}

// ProtectStrict protects every container, image and volume of a project.
const ProtectStrict = "strict"

// ProjectPolicy is the policy of one project.
type ProjectPolicy struct {
	// Protection is ProtectStrict or "" (none).
	Protection string `json:"protection,omitempty"`
	// Retention keeps every resource of the project until this long after
	// its last activity, like the com.orca.retention label. 0 sets none.
	Retention time.Duration `json:"retention,omitempty"`
	// Types override the per-type rules for the project's resources.
	Types map[Type]TypeRule `json:"types,omitempty"`
	// Retentions replace the global retention of a type (stopped
	// containers, images, volumes) for the project's own resources,
	// within the retention bounds.
	Retentions map[Type]time.Duration `json:"retentions,omitempty"`
}

// DeletableTypes are the types a deletion rule applies to, in config order.
var DeletableTypes = []Type{Image, Container, Volume, BuildCache}

// ConfigKey is the configuration key of a type's rule.
func ConfigKey(t Type) string {
	switch t {
	case Image:
		return "images"
	case Container:
		return "containers"
	case Volume:
		return "volumes"
	case BuildCache:
		return "build_cache"
	}
	return string(t)
}

// Weights of the candidate score (see score.go).
type Weights struct {
	Reclaim   float64
	Age       float64
	Activity  float64
	Ambiguity float64
	// Heat weighs the heat tier (HOT 0 … ICE 1) on the reclaim side, next
	// to Reclaim and Age.
	Heat float64
}

// DefaultPolicy is used when the configuration sets nothing.
func DefaultPolicy() Policy {
	return Policy{
		StoppedContainerRetention: 7 * duration.Day,
		ProtectedTags:             []string{"*:latest"},
		ProjectRetention:          true,
		BuildCacheRetention:       7 * duration.Day,
		BuildCacheDeadAfter:       DefaultCacheDeadAfter,
		BuildCachePriority:        DefaultCachePriority(),
		RetentionMin:              duration.Day,
		ReviewRecent:              24 * time.Hour,
		ReviewLarge:               10 * 1000 * 1000 * 1000,
		Weights:                   Weights{Reclaim: 0.5, Age: 0.3, Activity: 0.2, Ambiguity: 0.3, Heat: 0.3},
		HeatHot:                   DefaultHeatHot,
		HeatWarm:                  DefaultHeatWarm,
		HeatCold:                  DefaultHeatCold,
		// Volumes may hold data that exists nowhere else: deleting them
		// needs an explicit opt-in.
		Types: map[Type]TypeRule{
			Image:      {Enabled: ptr(true)},
			Container:  {Enabled: ptr(true)},
			Volume:     {Enabled: ptr(false)},
			BuildCache: {Enabled: ptr(true)},
		},
		DiskTarget: DefaultDiskTarget,
	}
}

// DefaultDiskTarget is the default disk.target, in percent. It must stay
// below the disk warning level (see config).
const DefaultDiskTarget = 65.0

func ptr[T any](v T) *T { return &v }

// Validate checks the policy for impossible values and for rules that
// contradict each other.
func (p Policy) Validate() error {
	if p.ReviewLarge < 0 {
		return fmt.Errorf("gc.review.large must not be negative")
	}
	for _, w := range []float64{p.Weights.Reclaim, p.Weights.Age, p.Weights.Activity, p.Weights.Ambiguity, p.Weights.Heat} {
		if w < 0 {
			return fmt.Errorf("gc.weights must not be negative")
		}
	}
	for _, pat := range p.ProtectedTags {
		if pat == "" {
			return fmt.Errorf("gc.protected_tags: empty pattern")
		}
	}
	if err := checkScore("gc.min_score", p.MinScore); err != nil {
		return err
	}
	if !(p.DiskTarget > 0 && p.DiskTarget < 100) {
		return fmt.Errorf("disk.target must be between 0%% and 100%%, got %g%%", p.DiskTarget)
	}
	if p.MaxDeletion < 0 {
		return fmt.Errorf("gc.max_deletion must not be negative")
	}
	if p.ImageKeepLatest < 0 {
		return fmt.Errorf("gc.images.keep_latest must not be negative")
	}
	if p.RetentionMax > 0 && p.RetentionMin > p.RetentionMax {
		return fmt.Errorf("gc.retention_bounds: min %s is above max %s", duration.Format(p.RetentionMin), duration.Format(p.RetentionMax))
	}
	for _, t := range DeletableTypes {
		if err := checkScore("gc."+ConfigKey(t)+".min_score", p.Types[t].MinScore); err != nil {
			return err
		}
	}
	if err := p.validateCache(); err != nil {
		return err
	}
	if err := p.validateHeat(); err != nil {
		return err
	}
	for _, name := range sortedKeys(p.Projects) {
		pp := p.Projects[name]
		key := "projects." + name
		if name == "" {
			return fmt.Errorf("projects: empty project name")
		}
		if pp.Protection != "" && pp.Protection != ProtectStrict {
			return fmt.Errorf("%s.protection: must be %q or \"none\", got %q", key, ProtectStrict, pp.Protection)
		}
		if pp.Retention > 0 && !p.ProjectRetention {
			return fmt.Errorf("%s.retention is set but gc.project_retention is false, which turns project retention off", key)
		}
		if err := p.checkBound(key+".retention", pp.Retention, false); err != nil {
			return err
		}
		for _, t := range []Type{Container, Image, Volume} {
			if d, ok := pp.Retentions[t]; ok {
				if err := p.checkBound(key+"."+ConfigKey(t)+".retention", d, true); err != nil {
					return err
				}
			}
		}
		for _, t := range DeletableTypes {
			r, ok := pp.Types[t]
			if !ok {
				continue
			}
			tkey := key + "." + ConfigKey(t)
			if pp.Protection == ProtectStrict && r.Enabled != nil && *r.Enabled {
				return fmt.Errorf("%s.enabled: true contradicts %s.protection: strict", tkey, key)
			}
			if err := checkScore(tkey+".min_score", r.MinScore); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkScore(key string, s *float64) error {
	if s != nil && (math.IsNaN(*s) || math.IsInf(*s, 0)) {
		return fmt.Errorf("%s must be a number", key)
	}
	return nil
}

// Version identifies a policy: the same settings always give the same
// version, so a saved plan records exactly which policy produced it.
func (p Policy) Version() string {
	raw, _ := json.Marshal(p) // a struct of plain values cannot fail
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:12]
}

// matchTag reports whether ref (repository:tag) matches a protected-tag
// pattern, where * matches any run of characters (including "/") and ?
// matches exactly one.
func matchTag(pattern, ref string) bool {
	// Iterative wildcard matching with backtracking on the last *.
	p, s := 0, 0
	star, mark := -1, 0
	for s < len(ref) {
		switch {
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == ref[s]):
			p++
			s++
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, s
			p++
		case star >= 0:
			p = star + 1
			mark++
			s = mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// checkBound checks a project's retention against gc.retention_bounds:
// never above the maximum, and, when it replaces a global retention
// (withMin), never below the minimum, which would make the project's
// resources removable sooner than basic safety allows.
func (p Policy) checkBound(key string, d time.Duration, withMin bool) error {
	if withMin && d < p.RetentionMin {
		return fmt.Errorf("%s: %s is below gc.retention_bounds.min (%s)", key, duration.Format(d), duration.Format(p.RetentionMin))
	}
	if p.RetentionMax > 0 && d > p.RetentionMax {
		return fmt.Errorf("%s: %s is above gc.retention_bounds.max (%s)", key, duration.Format(d), duration.Format(p.RetentionMax))
	}
	return nil
}
