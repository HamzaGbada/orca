// Package config loads Orca's YAML configuration file.
//
// Lookup order: the --config path, else $XDG_CONFIG_HOME/orca/config.yaml
// ($HOME/.config when XDG_CONFIG_HOME is unset), else built-in defaults;
// --set key=value overrides are applied last. Keys that are omitted keep their default; a list that is present replaces
// the default list, so `protected_paths: []` removes the defaults. Unknown
// keys are rejected so a typo cannot silently disable a protection rule.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/go-units"
	"go.yaml.in/yaml/v3"

	"github.com/HamzaGbada/orca/internal/modules/accounting"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/logs"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/scheduler"
	"github.com/HamzaGbada/orca/internal/modules/telemetry"
	"github.com/HamzaGbada/orca/internal/modules/volumes"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// DefaultLargeLogBytes is the log size above which a container log is
// reported as large.
const DefaultLargeLogBytes = 100 * 1000 * 1000

// DefaultLargeWritableLayer is the smallest writable layer orca recommend
// calls large.
const DefaultLargeWritableLayer = 1000 * 1000 * 1000

// DefaultCoWFileLarge is the smallest file copied up from an image that
// orca recommend reports (copy-on-write).
const DefaultCoWFileLarge = 100 * 1000 * 1000

// Config is Orca's effective configuration.
type Config struct {
	// Source is the file the configuration was read from, or "" for the
	// built-in defaults.
	Source        string
	Disk          pressure.Thresholds
	LargeLogBytes int64
	Volumes       volumes.Policy
	// Hosts are named Docker daemons, selected with --host <name>.
	Hosts map[string]Host
	// GC configures the garbage-collection planner (orca plan).
	GC gc.Policy
	// Failures is how a deleting run handles a failed removal: gc.on_error
	// and gc.retry.
	Failures executor.Policy
	// Scheduler is when orca daemon runs GC on its own.
	Scheduler scheduler.Config
	// HistoryDir holds the audit logs of deleting runs; "" for the default
	// (DefaultHistoryDir).
	HistoryDir string
	// ProjectAccounting is how storage several projects hold is counted
	// in project reports.
	ProjectAccounting accounting.Mode
	// Budgets are the projects' storage limits (projects.<name>.max_storage).
	Budgets map[string]int64
	// BudgetPriority ranks the candidates of over-budget projects first
	// (gc.budget_priority).
	BudgetPriority bool
	// LargeWritableLayer is the smallest writable layer orca recommend
	// calls large (recommend.writable_layer_large).
	LargeWritableLayer int64
	// CoWFileLarge is the smallest copied-up file orca recommend reports
	// (recommend.cow_file_large).
	CoWFileLarge int64
	// LogRotation is the rotation orca logs --config suggests
	// (logs.rotation).
	LogRotation logs.Rotation
	// Telemetry is orca daemon's history (telemetry).
	Telemetry telemetry.Settings
}

// Host is a named Docker daemon.
type Host struct {
	// URL is unix:///path, tcp://host:port or ssh://[user@]host[:port].
	URL string `yaml:"url"`
	// TLSCertPath is a directory holding ca.pem, cert.pem and key.pem for a
	// TLS-protected tcp:// daemon (like DOCKER_CERT_PATH). "~/" is expanded.
	TLSCertPath string `yaml:"tls_cert_path"`
}

// Default returns the built-in configuration.
func Default() Config {
	return Config{
		Disk:          pressure.DefaultThresholds,
		LargeLogBytes: DefaultLargeLogBytes,
		// orca recommend
		LargeWritableLayer: DefaultLargeWritableLayer,
		CoWFileLarge:       DefaultCoWFileLarge,
		LogRotation:        logs.DefaultRotation,
		Volumes: volumes.Policy{
			ProtectedPaths:    append([]string{}, volumes.DefaultPolicy.ProtectedPaths...),
			ProtectedPatterns: append([]string{}, volumes.DefaultPolicy.ProtectedPatterns...),
			ProtectedProjects: append([]string{}, volumes.DefaultPolicy.ProtectedProjects...),
			Types:             volumes.DefaultTypes(),
		},
		GC:        gc.DefaultPolicy(),
		Failures:  executor.DefaultPolicy,
		Scheduler: scheduler.Default,

		ProjectAccounting: accounting.DefaultMode,
		Telemetry:         telemetry.DefaultSettings,
	}
}

type file struct {
	Disk *struct {
		Warning   *percent `yaml:"warning"`
		Critical  *percent `yaml:"critical"`
		Emergency *percent `yaml:"emergency"`
		Target    *percent `yaml:"target"`
		MinFree   *size    `yaml:"min_free"`
	} `yaml:"disk"`
	Logs *struct {
		LargeThreshold *size `yaml:"large_threshold"`
		Rotation       *struct {
			MaxSize *string `yaml:"max_size"`
			MaxFile *int    `yaml:"max_file"`
		} `yaml:"rotation"`
	} `yaml:"logs"`
	Volumes *struct {
		ProtectedPaths    *[]string `yaml:"protected_paths"`
		ProtectedPatterns *[]string `yaml:"protected_patterns"`
		ProtectedProjects *[]string `yaml:"protected_projects"`

		Types map[volumes.Type]volumes.Rule `yaml:"types"`
	} `yaml:"volumes"`
	Hosts map[string]Host `yaml:"hosts"`
	GC    *struct {
		StoppedContainerRetention *dur      `yaml:"stopped_container_retention"`
		ProtectedTags             *[]string `yaml:"protected_tags"`
		ProjectRetention          *bool     `yaml:"project_retention"`
		BuildCacheRetention       *dur      `yaml:"build_cache_retention"`
		Review                    *struct {
			Recent *dur  `yaml:"recent"`
			Large  *size `yaml:"large"`
		} `yaml:"review"`
		Weights *struct {
			Reclaim   *float64 `yaml:"reclaim"`
			Age       *float64 `yaml:"age"`
			Activity  *float64 `yaml:"activity"`
			Ambiguity *float64 `yaml:"ambiguity"`
			Heat      *float64 `yaml:"heat"`
		} `yaml:"weights"`
		Heat *struct {
			Hot  *dur `yaml:"hot"`
			Warm *dur `yaml:"warm"`
			Cold *dur `yaml:"cold"`
		} `yaml:"heat"`
		MinScore    *float64 `yaml:"min_score"`
		MaxDeletion *size    `yaml:"max_deletion"`
		OnError     *string  `yaml:"on_error"`
		Retry       *struct {
			Attempts *int `yaml:"attempts"`
			Backoff  *dur `yaml:"backoff"`
		} `yaml:"retry"`

		BudgetPriority *bool `yaml:"budget_priority"`

		RetentionBounds *struct {
			Min *dur `yaml:"min"`
			Max *dur `yaml:"max"`
		} `yaml:"retention_bounds"`

		Images     *imgRule   `yaml:"images"`
		Containers *typeRule  `yaml:"containers"`
		Volumes    *keepRule  `yaml:"volumes"`
		BuildCache *cacheRule `yaml:"build_cache"`
	} `yaml:"gc"`
	Projects map[string]*struct {
		// "strict" or "none".
		Protection *string   `yaml:"protection"`
		Retention  *dur      `yaml:"retention"`
		Images     *keepRule `yaml:"images"`
		Containers *keepRule `yaml:"containers"`
		Volumes    *keepRule `yaml:"volumes"`
		MaxStorage *size     `yaml:"max_storage"`
	} `yaml:"projects"`
	History *struct {
		Dir *string `yaml:"dir"`
	} `yaml:"history"`

	ProjectAccounting *string `yaml:"project_accounting"`

	Scheduler *struct {
		Enabled    *bool   `yaml:"enabled"`
		Level      *int    `yaml:"level"`
		Mode       *string `yaml:"mode"`
		At         *string `yaml:"at"`
		Day        *string `yaml:"day"`
		Interval   *dur    `yaml:"interval"`
		MaxObjects *int    `yaml:"max_objects"`
		MaxRunTime *dur    `yaml:"max_run_time"`
	} `yaml:"scheduler"`

	Recommend *struct {
		WritableLayerLarge *size `yaml:"writable_layer_large"`
		CoWFileLarge       *size `yaml:"cow_file_large"`
	} `yaml:"recommend"`
	Telemetry *struct {
		Enabled   *bool `yaml:"enabled"`
		Retention *dur  `yaml:"retention"`
	} `yaml:"telemetry"`
}

// typeRule is the deletion rule of one resource type (gc.<type>,
// projects.<name>.<type>).
type typeRule struct {
	Enabled  *bool    `yaml:"enabled"`
	MinScore *float64 `yaml:"min_score"`
}

// keepRule is a type rule with the type's retention (gc.images,
// gc.volumes, projects.<name>.<type>).
type keepRule struct {
	typeRule  `yaml:",inline"`
	Retention *dur `yaml:"retention"`
}

// imgRule is gc.images: the image rule and retention, and keep_latest.
type imgRule struct {
	keepRule   `yaml:",inline"`
	KeepLatest *int `yaml:"keep_latest"`
}

// cacheRule is gc.build_cache: the rule, and the lifecycle and category
// policy (keys are BuildKit record types: regular, source.local, ...).
type cacheRule struct {
	typeRule  `yaml:",inline"`
	DeadAfter *dur           `yaml:"dead_after"`
	MaxAge    map[string]dur `yaml:"max_age"`
	Priority  map[string]int `yaml:"priority"`
}

// apply sets the rule's present keys over dst.
func (r *typeRule) apply(dst *gc.TypeRule) {
	if r == nil {
		return
	}
	if r.Enabled != nil {
		dst.Enabled = r.Enabled
	}
	if r.MinScore != nil {
		dst.MinScore = r.MinScore
	}
}

// Load reads the configuration. An explicit path must exist; without one,
// the default location is used when it exists. Overrides (from --set) are
// "dotted.key=value" settings applied over the file, with the same
// validation.
func Load(explicitPath string, overrides ...string) (Config, error) {
	path := explicitPath
	if path == "" {
		path = DefaultPath()
	}

	data, err := os.ReadFile(path)
	switch {
	case explicitPath == "" && errors.Is(err, fs.ErrNotExist):
		data, path = nil, ""
	case err != nil:
		return Config{}, fmt.Errorf("read config: %w", err)
	}

	cfg, err := Parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}
	if len(overrides) > 0 {
		merged, err := override(data, overrides)
		if err != nil {
			return Config{}, err
		}
		// Line numbers refer to the merged document, not to the file:
		// the file alone was valid, so an override caused the error.
		if cfg, err = Parse(merged); err != nil {
			return Config{}, fmt.Errorf("--set: %s", lineRef.ReplaceAllString(err.Error(), ""))
		}
	}
	cfg.Source = path
	return cfg, nil
}

var lineRef = regexp.MustCompile(`line \d+: `)

// override sets dotted keys in a YAML document: "gc.images.min_score=60"
// sets min_score in images in gc, creating missing sections. Values are
// YAML ("[a, b]" is a list). Keys cannot address names that contain a dot.
func override(data []byte, sets []string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, readable(err)
	}
	if doc.Kind == 0 { // empty file
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("config: the top level must be a mapping")
	}
	for _, s := range sets {
		key, raw, ok := strings.Cut(s, "=")
		path := strings.Split(key, ".")
		if !ok || slices.Contains(path, "") {
			return nil, fmt.Errorf("--set %q: want key=value, e.g. gc.images.min_score=60", s)
		}
		var val yaml.Node
		if err := yaml.Unmarshal([]byte(raw), &val); err != nil {
			return nil, fmt.Errorf("--set %s: invalid value %q", key, raw)
		}
		v := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"} // "key=": keep the default
		if val.Kind == yaml.DocumentNode {
			v = val.Content[0]
		}
		if err := setPath(root, path, v); err != nil {
			return nil, fmt.Errorf("--set %s: %w", key, err)
		}
	}
	return yaml.Marshal(&doc)
}

// setPath sets path in mapping m to v, creating missing mappings.
func setPath(m *yaml.Node, path []string, v *yaml.Node) error {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value != path[0] {
			continue
		}
		if len(path) == 1 {
			m.Content[i+1] = v
			return nil
		}
		next := m.Content[i+1]
		if next.Kind == yaml.ScalarNode && next.Tag == "!!null" { // "section:" with nothing under it
			*next = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		}
		if next.Kind != yaml.MappingNode {
			return fmt.Errorf("%s is a value, not a section", path[0])
		}
		return setPath(next, path[1:], v)
	}
	for i := len(path) - 1; i > 0; i-- {
		v = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: path[i]}, v}}
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: path[0]}, v)
	return nil
}

// DefaultPath is $XDG_CONFIG_HOME/orca/config.yaml, or
// $HOME/.config/orca/config.yaml when XDG_CONFIG_HOME is unset.
func DefaultPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "orca", "config.yaml")
}

// DefaultHistoryDir is where audit logs go when history.dir is not set:
// /var/lib/orca/history for root, else $XDG_STATE_HOME/orca/history
// ($HOME/.local/state when XDG_STATE_HOME is unset).
func DefaultHistoryDir(root bool) string {
	if root {
		return "/var/lib/orca/history"
	}
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "orca", "history")
}

// historyDir validates history.dir: an absolute path, "~/" expanded.
func historyDir(dir string) (string, error) {
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("history.dir: %w", err)
		}
		dir = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("history.dir: %q is not an absolute path", dir)
	}
	return filepath.Clean(dir), nil
}

// Parse decodes and validates a YAML configuration over the defaults.
func Parse(data []byte) (Config, error) {
	var f file
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, readable(err)
	}

	cfg := Default()
	if d := f.Disk; d != nil {
		setIf(&cfg.Disk.Warning, (*float64)(d.Warning))
		setIf(&cfg.Disk.Critical, (*float64)(d.Critical))
		setIf(&cfg.Disk.Emergency, (*float64)(d.Emergency))
		setIf(&cfg.Disk.MinFree, (*int64)(d.MinFree))
		cfg.GC.MinFree = cfg.Disk.MinFree
	}
	if l := f.Logs; l != nil {
		setIf(&cfg.LargeLogBytes, (*int64)(l.LargeThreshold))
		if r := l.Rotation; r != nil {
			setIf(&cfg.LogRotation.MaxSize, r.MaxSize)
			setIf(&cfg.LogRotation.MaxFile, r.MaxFile)
		}
	}
	if r := f.Recommend; r != nil {
		setIf(&cfg.LargeWritableLayer, (*int64)(r.WritableLayerLarge))
		setIf(&cfg.CoWFileLarge, (*int64)(r.CoWFileLarge))
	}
	if t := f.Telemetry; t != nil {
		setIf(&cfg.Telemetry.Enabled, t.Enabled)
		setIf(&cfg.Telemetry.Retention, (*time.Duration)(t.Retention))
	}
	if v := f.Volumes; v != nil {
		setIf(&cfg.Volumes.ProtectedPaths, v.ProtectedPaths)
		setIf(&cfg.Volumes.ProtectedPatterns, v.ProtectedPatterns)
		setIf(&cfg.Volumes.ProtectedProjects, v.ProtectedProjects)
		for t, r := range v.Types {
			cfg.Volumes.Types[t] = r
		}
	}

	if err := cfg.Disk.Validate(); err != nil {
		return Config{}, err
	}
	// The target must leave the warning level behind. Unset, it follows a
	// lowered warning level, so existing files keep working.
	if d := f.Disk; d != nil && d.Target != nil {
		cfg.GC.DiskTarget = float64(*d.Target)
		if cfg.GC.DiskTarget >= cfg.Disk.Warning {
			return Config{}, fmt.Errorf("disk.target (%g%%) must be below disk.warning (%g%%)", cfg.GC.DiskTarget, cfg.Disk.Warning)
		}
	} else {
		cfg.GC.DiskTarget = min(gc.DefaultDiskTarget, cfg.Disk.Warning-5)
	}
	if cfg.LargeLogBytes <= 0 {
		return Config{}, fmt.Errorf("logs.large_threshold must be positive")
	}
	if cfg.LargeWritableLayer <= 0 {
		return Config{}, fmt.Errorf("recommend.writable_layer_large must be positive")
	}
	if cfg.CoWFileLarge <= 0 {
		return Config{}, fmt.Errorf("recommend.cow_file_large must be positive")
	}
	if err := cfg.LogRotation.Validate(); err != nil {
		return Config{}, err
	}
	if err := cfg.Telemetry.Validate(); err != nil {
		return Config{}, err
	}
	if err := cfg.Volumes.Validate(); err != nil {
		return Config{}, err
	}
	if g := f.GC; g != nil {
		setIf(&cfg.GC.StoppedContainerRetention, (*time.Duration)(g.StoppedContainerRetention))
		setIf(&cfg.GC.ProtectedTags, g.ProtectedTags)
		setIf(&cfg.GC.ProjectRetention, g.ProjectRetention)
		setIf(&cfg.GC.BuildCacheRetention, (*time.Duration)(g.BuildCacheRetention))
		if r := g.Review; r != nil {
			setIf(&cfg.GC.ReviewRecent, (*time.Duration)(r.Recent))
			setIf(&cfg.GC.ReviewLarge, (*int64)(r.Large))
		}
		if w := g.Weights; w != nil {
			setIf(&cfg.GC.Weights.Reclaim, w.Reclaim)
			setIf(&cfg.GC.Weights.Age, w.Age)
			setIf(&cfg.GC.Weights.Activity, w.Activity)
			setIf(&cfg.GC.Weights.Ambiguity, w.Ambiguity)
			setIf(&cfg.GC.Weights.Heat, w.Heat)
		}
		if h := g.Heat; h != nil {
			setIf(&cfg.GC.HeatHot, (*time.Duration)(h.Hot))
			setIf(&cfg.GC.HeatWarm, (*time.Duration)(h.Warm))
			setIf(&cfg.GC.HeatCold, (*time.Duration)(h.Cold))
		}
		if g.MinScore != nil {
			cfg.GC.MinScore = g.MinScore
		}
		setIf(&cfg.GC.MaxDeletion, (*int64)(g.MaxDeletion))
		setIf(&cfg.BudgetPriority, g.BudgetPriority)
		if g.OnError != nil {
			switch p := executor.ErrorPolicy(*g.OnError); p {
			case executor.Continue, executor.Abort:
				cfg.Failures.OnError = p
			default:
				return Config{}, fmt.Errorf("gc.on_error: %q is not continue or abort", *g.OnError)
			}
		}
		if r := g.Retry; r != nil {
			setIf(&cfg.Failures.Retry.Attempts, r.Attempts)
			setIf(&cfg.Failures.Retry.Backoff, (*time.Duration)(r.Backoff))
		}
		if a := cfg.Failures.Retry.Attempts; a < 1 || a > 10 {
			return Config{}, fmt.Errorf("gc.retry.attempts: %d is not between 1 and 10", a)
		}
		if b := cfg.Failures.Retry.Backoff; b <= 0 || b > time.Minute {
			return Config{}, fmt.Errorf("gc.retry.backoff: %s is not between 0 and 1m", b)
		}
		var images, vols, cache *typeRule
		if b := g.BuildCache; b != nil {
			cache = &b.typeRule
			setIf(&cfg.GC.BuildCacheDeadAfter, (*time.Duration)(b.DeadAfter))
			for cat, d := range b.MaxAge {
				if cfg.GC.BuildCacheMaxAge == nil {
					cfg.GC.BuildCacheMaxAge = map[string]time.Duration{}
				}
				cfg.GC.BuildCacheMaxAge[cat] = time.Duration(d)
			}
			for cat, n := range b.Priority {
				cfg.GC.BuildCachePriority[cat] = n
			}
		}
		if i := g.Images; i != nil {
			images = &i.typeRule
			setIf(&cfg.GC.ImageRetention, (*time.Duration)(i.Retention))
			setIf(&cfg.GC.ImageKeepLatest, i.KeepLatest)
		}
		if v := g.Volumes; v != nil {
			vols = &v.typeRule
			setIf(&cfg.GC.VolumeRetention, (*time.Duration)(v.Retention))
		}
		if b := g.RetentionBounds; b != nil {
			setIf(&cfg.GC.RetentionMin, (*time.Duration)(b.Min))
			setIf(&cfg.GC.RetentionMax, (*time.Duration)(b.Max))
		}
		for t, r := range map[gc.Type]*typeRule{gc.Image: images, gc.Container: g.Containers, gc.Volume: vols, gc.BuildCache: cache} {
			rule := cfg.GC.Types[t]
			r.apply(&rule)
			cfg.GC.Types[t] = rule
		}
	}
	if len(f.Projects) > 0 {
		cfg.GC.Projects = make(map[string]gc.ProjectPolicy, len(f.Projects))
		for name, p := range f.Projects {
			var pp gc.ProjectPolicy
			if p != nil {
				if p.Protection != nil && *p.Protection != "none" {
					pp.Protection = *p.Protection
				}
				setIf(&pp.Retention, (*time.Duration)(p.Retention))
				if p.MaxStorage != nil {
					if *p.MaxStorage <= 0 {
						return Config{}, fmt.Errorf("projects.%s.max_storage must be positive", name)
					}
					if cfg.Budgets == nil {
						cfg.Budgets = map[string]int64{}
					}
					cfg.Budgets[name] = int64(*p.MaxStorage)
				}
				for t, r := range map[gc.Type]*keepRule{gc.Image: p.Images, gc.Container: p.Containers, gc.Volume: p.Volumes} {
					if r == nil {
						continue
					}
					if r.Retention != nil {
						if pp.Retentions == nil {
							pp.Retentions = map[gc.Type]time.Duration{}
						}
						pp.Retentions[t] = time.Duration(*r.Retention)
					}
					if r.Enabled == nil && r.MinScore == nil {
						continue // only a retention
					}
					if pp.Types == nil {
						pp.Types = map[gc.Type]gc.TypeRule{}
					}
					var rule gc.TypeRule
					r.apply(&rule)
					pp.Types[t] = rule
				}
			}
			cfg.GC.Projects[name] = pp
		}
	}
	if err := cfg.GC.Validate(); err != nil {
		return Config{}, err
	}
	// A conflict across sections: protection always wins, but a file that
	// asks for both is a mistake, so it is reported rather than resolved.
	for _, name := range cfg.Volumes.ProtectedProjects {
		if r := cfg.GC.Projects[name].Types[gc.Volume]; r.Enabled != nil && *r.Enabled {
			return Config{}, fmt.Errorf("projects.%s.volumes.enabled: true contradicts volumes.protected_projects, which protects every volume of %s", name, name)
		}
	}
	if f.History != nil && f.History.Dir != nil {
		dir, err := historyDir(*f.History.Dir)
		if err != nil {
			return Config{}, err
		}
		cfg.HistoryDir = dir
	}
	if m := f.ProjectAccounting; m != nil {
		if cfg.ProjectAccounting = accounting.Mode(*m); !cfg.ProjectAccounting.Valid() {
			return Config{}, fmt.Errorf("project_accounting: %q is not physical, logical or shared-pool", *m)
		}
	}
	if s := f.Scheduler; s != nil {
		if err := parseScheduler(&cfg.Scheduler, s.Enabled, s.Level, s.Mode, s.At, s.Day, (*time.Duration)(s.Interval)); err != nil {
			return Config{}, err
		}
		setIf(&cfg.Scheduler.MaxObjects, s.MaxObjects)
		setIf(&cfg.Scheduler.MaxRunTime, (*time.Duration)(s.MaxRunTime))
		if cfg.Scheduler.MaxObjects < 1 {
			return Config{}, fmt.Errorf("scheduler.max_objects: %d must be at least 1", cfg.Scheduler.MaxObjects)
		}
		if cfg.Scheduler.MaxRunTime < time.Minute {
			return Config{}, fmt.Errorf("scheduler.max_run_time: %s must be at least 1m", cfg.Scheduler.MaxRunTime)
		}
	}
	if len(f.Hosts) > 0 {
		cfg.Hosts = make(map[string]Host, len(f.Hosts))
		for name, h := range f.Hosts {
			h, err := validateHost(name, h)
			if err != nil {
				return Config{}, err
			}
			cfg.Hosts[name] = h
		}
	}
	return cfg, nil
}

// validateHost checks a named host and expands "~/" in its TLS path.
func parseScheduler(c *scheduler.Config, enabled *bool, level *int, mode, at, day *string, interval *time.Duration) error {
	setIf(&c.Enabled, enabled)
	if level != nil {
		switch l := scheduler.Level(*level); l {
		case scheduler.AnalysisOnly, scheduler.SafeOnly, scheduler.PolicyApproved:
			c.Level = l
		case 3:
			return errors.New("scheduler.level: 3 (aggressive cleanup) is not available yet: use 0, 1 or 2")
		case 4:
			return errors.New("scheduler.level: 4 (experimental) is not available yet: use 0, 1 or 2")
		default:
			return fmt.Errorf("scheduler.level: %d is not a safety level (0, 1 or 2)", *level)
		}
	}
	if mode != nil {
		switch m := scheduler.Mode(*mode); m {
		case scheduler.Daily, scheduler.Weekly, scheduler.DiskPressure, scheduler.Interval:
			c.Mode = m
		default:
			return fmt.Errorf("scheduler.mode: %q is not daily, weekly, interval or disk-pressure", *mode)
		}
	}
	if at != nil {
		clock, err := scheduler.ParseClock(*at)
		if err != nil {
			return fmt.Errorf("scheduler.at: %w", err)
		}
		c.At = clock
	}
	if day != nil {
		d := time.Sunday
		for d <= time.Saturday && !strings.EqualFold(d.String(), *day) {
			d++
		}
		if d > time.Saturday {
			return fmt.Errorf("scheduler.day: %q is not a day of the week (e.g. sunday)", *day)
		}
		c.Day = d
	}
	setIf(&c.Interval, interval)
	if c.Interval < time.Minute || c.Interval > 24*time.Hour {
		return fmt.Errorf("scheduler.interval: %s is not between 1m and 24h", c.Interval)
	}
	return nil
}

func validateHost(name string, h Host) (Host, error) {
	if name == "" || strings.Contains(name, "://") || strings.ContainsAny(name, " \t") {
		return h, fmt.Errorf("hosts: invalid name %q (a name, not a URL)", name)
	}
	u, err := url.Parse(h.URL)
	if err != nil || h.URL == "" {
		return h, fmt.Errorf("hosts.%s.url: invalid URL %q", name, h.URL)
	}
	switch u.Scheme {
	case "unix":
		if u.Path == "" {
			return h, fmt.Errorf("hosts.%s.url: unix:// needs a socket path", name)
		}
	case "tcp":
		if u.Host == "" {
			return h, fmt.Errorf("hosts.%s.url: tcp:// needs host:port", name)
		}
	case "ssh":
		if u.Hostname() == "" || strings.HasPrefix(u.Hostname(), "-") {
			return h, fmt.Errorf("hosts.%s.url: invalid ssh host in %q", name, h.URL)
		}
		if strings.Trim(u.Path, "/") != "" {
			return h, fmt.Errorf("hosts.%s.url: ssh:// URLs take no path; the remote docker CLI's default socket is used", name)
		}
	default:
		return h, fmt.Errorf("hosts.%s.url: scheme must be unix, tcp or ssh, got %q", name, u.Scheme)
	}
	if h.TLSCertPath != "" {
		if u.Scheme != "tcp" {
			return h, fmt.Errorf("hosts.%s.tls_cert_path: only valid for tcp:// hosts", name)
		}
		if rest, ok := strings.CutPrefix(h.TLSCertPath, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return h, fmt.Errorf("hosts.%s.tls_cert_path: %w", name, err)
			}
			h.TLSCertPath = filepath.Join(home, rest)
		}
	}
	return h, nil
}

// readable rewrites yaml's unknown-field errors, which name Go struct types,
// into "line N: unknown key "x"".
func readable(err error) error {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return err
	}
	msgs := make([]string, 0, len(te.Errors))
	for _, m := range te.Errors {
		if before, _, found := strings.Cut(m, " not found in type"); found {
			if line, field, ok := strings.Cut(before, ": field "); ok {
				m = fmt.Sprintf("%s: unknown key %q", line, field)
			}
		}
		msgs = append(msgs, m)
	}
	return errors.New(strings.Join(msgs, "; "))
}

func setIf[T any](dst *T, src *T) {
	if src != nil {
		*dst = *src
	}
}

// percent accepts "70%", "70" or 70.
type percent float64

func (p *percent) UnmarshalYAML(n *yaml.Node) error {
	v, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(n.Value), "%"), 64)
	if err != nil {
		return fmt.Errorf("line %d: invalid percentage %q", n.Line, n.Value)
	}
	*p = percent(v)
	return nil
}

// dur accepts "7d", "2w", "24h", "0" (see duration.Parse).
type dur time.Duration

func (d *dur) UnmarshalYAML(n *yaml.Node) error {
	v, err := duration.Parse(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: %v", n.Line, err)
	}
	*d = dur(v)
	return nil
}

// size accepts "100MB", "1.5GB" (decimal units, as docker reports sizes)
// or a number of bytes.
type size int64

func (s *size) UnmarshalYAML(n *yaml.Node) error {
	v, err := units.FromHumanSize(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: invalid size %q", n.Line, n.Value)
	}
	*s = size(v)
	return nil
}
