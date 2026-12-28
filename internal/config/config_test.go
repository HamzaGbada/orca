package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/accounting"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/logs"
	"github.com/HamzaGbada/orca/internal/modules/scheduler"
	"github.com/HamzaGbada/orca/internal/modules/volumes"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

func TestParseEmptyIsDefault(t *testing.T) {
	for _, data := range []string{"", "# only a comment\n"} {
		cfg, err := Parse([]byte(data))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(cfg, Default()) {
			t.Errorf("Parse(%q) = %+v, want defaults", data, cfg)
		}
	}
}

func TestParse(t *testing.T) {
	cfg, err := Parse([]byte(`
disk:
  warning: 60%
  critical: 80
logs:
  large_threshold: 1.5GB
volumes:
  protected_patterns: ["*_keep"]
  protected_paths: []
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Disk.Warning != 60 || cfg.Disk.Critical != 80 || cfg.Disk.Emergency != 95 {
		t.Errorf("disk = %+v, want 60/80/95 (emergency default kept)", cfg.Disk)
	}
	if cfg.LargeLogBytes != 1_500_000_000 {
		t.Errorf("large log = %d, want 1.5e9 (decimal units)", cfg.LargeLogBytes)
	}
	if !reflect.DeepEqual(cfg.Volumes.ProtectedPatterns, []string{"*_keep"}) {
		t.Errorf("patterns = %v, want the list to replace the defaults", cfg.Volumes.ProtectedPatterns)
	}
	if len(cfg.Volumes.ProtectedPaths) != 0 {
		t.Errorf("paths = %v, an explicit empty list must remove the defaults", cfg.Volumes.ProtectedPaths)
	}
	if !reflect.DeepEqual(cfg.Volumes.ProtectedProjects, Default().Volumes.ProtectedProjects) {
		t.Errorf("projects = %v, an omitted list must keep the default", cfg.Volumes.ProtectedProjects)
	}
}

func TestParseRejects(t *testing.T) {
	tests := map[string]string{
		"unknown key":     "volumes:\n  protected_path: [/data]\n",
		"unknown section": "disks:\n  warning: 50%\n",
		"threshold order": "disk:\n  warning: 90%\n",
		"bad percent":     "disk:\n  warning: lots\n",
		"bad size":        "logs:\n  large_threshold: big\n",
		"zero size":       "logs:\n  large_threshold: 0\n",
		"relative path":   "volumes:\n  protected_paths: [data]\n",
		"bad pattern":     "volumes:\n  protected_patterns: ['[x']\n",
		"not yaml":        "disk: [\n",
	}
	for name, data := range tests {
		if _, err := Parse([]byte(data)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestUnknownKeyMessage(t *testing.T) {
	_, err := Parse([]byte("volumes:\n  protected_path: [/data]\n"))
	if err == nil || err.Error() != `line 2: unknown key "protected_path"` {
		t.Errorf("err = %v, want a readable unknown-key message", err)
	}
}

func TestExampleFileIsValid(t *testing.T) {
	data, err := os.ReadFile("../../configs/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Source = ""
	if !reflect.DeepEqual(cfg, Default()) {
		t.Errorf("configs/example.yaml should document exactly the defaults, got %+v", cfg)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	cfg, err := Load("")
	if err != nil || cfg.Source != "" {
		t.Fatalf("no file: got %+v, %v; want defaults", cfg, err)
	}

	if _, err := Load(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Error("an explicit missing file must be an error")
	}

	path := filepath.Join(dir, "orca", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("disk:\n  warning: 50%\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load("")
	if err != nil || cfg.Source != path || cfg.Disk.Warning != 50 {
		t.Errorf("XDG file: got %+v, %v", cfg, err)
	}

	if err := os.WriteFile(path, []byte("bogus: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("invalid file error should name the file, got %v", err)
	}
}

func TestParseHosts(t *testing.T) {
	home, _ := os.UserHomeDir()
	cfg, err := Parse([]byte(`
hosts:
  prod:
    url: ssh://admin@prod.example.com:2222
  build:
    url: tcp://build.example.com:2376
    tls_cert_path: ~/.docker/build
  local:
    url: unix:///var/run/docker.sock
`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Host{
		"prod":  {URL: "ssh://admin@prod.example.com:2222"},
		"build": {URL: "tcp://build.example.com:2376", TLSCertPath: filepath.Join(home, ".docker/build")},
		"local": {URL: "unix:///var/run/docker.sock"},
	}
	if !reflect.DeepEqual(cfg.Hosts, want) {
		t.Errorf("hosts = %+v, want %+v", cfg.Hosts, want)
	}
}

func TestParseHostsRejects(t *testing.T) {
	tests := map[string]string{
		"missing url":        "hosts:\n  a: {}\n",
		"bad scheme":         "hosts:\n  a: {url: http://x}\n",
		"no scheme":          "hosts:\n  a: {url: prod.example.com}\n",
		"ssh option as host": "hosts:\n  a: {url: 'ssh://-oProxyCommand=evil'}\n",
		"ssh with path":      "hosts:\n  a: {url: ssh://h/var/run/docker.sock}\n",
		"tls on ssh":         "hosts:\n  a: {url: ssh://h, tls_cert_path: /c}\n",
		"tcp without host":   "hosts:\n  a: {url: 'tcp://'}\n",
		"unix without path":  "hosts:\n  a: {url: 'unix://'}\n",
		"name that is a URL": "hosts:\n  'ssh://h': {url: ssh://h}\n",
		"unknown host field": "hosts:\n  a: {url: ssh://h, user: x}\n",
	}
	for name, data := range tests {
		if _, err := Parse([]byte(data)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestParseGC(t *testing.T) {
	cfg, err := Parse([]byte(`
gc:
  stopped_container_retention: 0
  protected_tags: ["*:prod", "registry.local/*"]
  project_retention: false
  build_cache_retention: 2w
  review: {recent: 36h, large: 5GB}
  weights: {age: 0.9}
`))
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.GC
	if g.StoppedContainerRetention != 0 || g.ProjectRetention || g.BuildCacheRetention != 14*24*time.Hour {
		t.Errorf("roots = %+v", g)
	}
	if !reflect.DeepEqual(g.ProtectedTags, []string{"*:prod", "registry.local/*"}) {
		t.Errorf("protected tags = %v", g.ProtectedTags)
	}
	if g.ReviewRecent != 36*time.Hour || g.ReviewLarge != 5e9 {
		t.Errorf("review = %v / %d", g.ReviewRecent, g.ReviewLarge)
	}
	if g.Weights.Age != 0.9 || g.Weights.Reclaim != 0.5 {
		t.Errorf("weights = %+v, want age overridden and the rest default", g.Weights)
	}
	if cfg.GC.Version() == Default().GC.Version() {
		t.Error("a different policy must have a different version")
	}
}

func TestParseGCRejects(t *testing.T) {
	for name, data := range map[string]string{
		"bad duration":    "gc:\n  build_cache_retention: soon\n",
		"negative weight": "gc:\n  weights: {age: -1}\n",
		"unknown key":     "gc:\n  retention: 7d\n",
		"empty tag":       "gc:\n  protected_tags: ['']\n",
	} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestParseDeletionPolicy(t *testing.T) {
	cfg, err := Parse([]byte(`
gc:
  min_score: 20
  images: {retention: 30d, min_score: 60}
  volumes: {enabled: true}
projects:
  medical-rag: {protection: strict}
  test-project:
    retention: 90d
    volumes: {enabled: false}
    images: {min_score: 10}
  plain:
`))
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.GC
	if g.MinScore == nil || *g.MinScore != 20 || g.ImageRetention != 30*24*time.Hour {
		t.Errorf("global: min score %v, image retention %v", g.MinScore, g.ImageRetention)
	}
	if r := g.Types[gc.Image]; r.Enabled == nil || !*r.Enabled || r.MinScore == nil || *r.MinScore != 60 {
		t.Errorf("gc.images = %+v: min_score set, enabled default (true) kept", r)
	}
	if r := g.Types[gc.Volume]; r.Enabled == nil || !*r.Enabled {
		t.Errorf("gc.volumes = %+v, want enabled", r)
	}
	if r := g.Types[gc.Container]; r.Enabled == nil || !*r.Enabled || r.MinScore != nil {
		t.Errorf("gc.containers = %+v, want the default", r)
	}
	if g.Projects["medical-rag"].Protection != gc.ProtectStrict {
		t.Errorf("medical-rag = %+v", g.Projects["medical-rag"])
	}
	tp := g.Projects["test-project"]
	if tp.Retention != 90*24*time.Hour || *tp.Types[gc.Volume].Enabled || *tp.Types[gc.Image].MinScore != 10 {
		t.Errorf("test-project = %+v", tp)
	}
	if _, ok := tp.Types[gc.Container]; ok {
		t.Error("a type the project does not mention must inherit, not be set")
	}
	if p, ok := g.Projects["plain"]; !ok || p.Protection != "" || p.Types != nil {
		t.Errorf("an empty project entry = %+v, %v", p, ok)
	}

	cfg, err = Parse([]byte("projects:\n  web: {protection: none}\n"))
	if err != nil || cfg.GC.Projects["web"].Protection != "" {
		t.Errorf("protection: none = %+v, %v", cfg.GC.Projects["web"], err)
	}
}

func TestParseDeletionPolicyRejects(t *testing.T) {
	for name, data := range map[string]string{
		"build cache per project":   "projects:\n  web: {build_cache: {enabled: true}}\n",
		"unknown type":              "gc:\n  networks: {enabled: true}\n",
		"retention on a type":       "gc:\n  containers: {retention: 7d}\n", // gc.stopped_container_retention is the key
		"bad protection":            "projects:\n  web: {protection: high}\n",
		"strict and enabled":        "projects:\n  web:\n    protection: strict\n    images: {enabled: true}\n",
		"retention while disabled":  "gc:\n  project_retention: false\nprojects:\n  web: {retention: 7d}\n",
		"protected project enabled": "volumes:\n  protected_projects: [db]\nprojects:\n  db:\n    volumes: {enabled: true}\n",
		"score not a number":        "gc:\n  min_score: high\n",
		"NaN score":                 "gc:\n  min_score: .nan\n",
	} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	_, err := Parse([]byte("volumes:\n  protected_projects: [db]\nprojects:\n  db:\n    volumes: {enabled: true}\n"))
	if err == nil || !strings.Contains(err.Error(), "contradicts volumes.protected_projects") {
		t.Errorf("conflict message = %v", err)
	}
}

func TestLoadOverrides(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("gc:\n  min_score: 5\n  images: {min_score: 60}\nprojects:\n  web:\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path,
		"gc.images.min_score=70",             // replaces a value in a flow mapping
		"gc.volumes.enabled=true",            // creates a missing section
		"projects.web.protection=strict",     // fills an empty section
		"gc.protected_tags=[\"*:prod\"]",     // a YAML list
		"disk.warning=60%",                   // a section absent from the file
		"projects.shop.images.enabled=false", // several missing levels
	)
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.GC
	if *g.Types[gc.Image].MinScore != 70 || *g.MinScore != 5 || !*g.Types[gc.Volume].Enabled {
		t.Errorf("gc = min %v, images %+v, volumes %+v", *g.MinScore, g.Types[gc.Image], g.Types[gc.Volume])
	}
	if g.Projects["web"].Protection != gc.ProtectStrict || *g.Projects["shop"].Types[gc.Image].Enabled {
		t.Errorf("projects = %+v", g.Projects)
	}
	if !reflect.DeepEqual(g.ProtectedTags, []string{"*:prod"}) || cfg.Disk.Warning != 60 || cfg.Source != path {
		t.Errorf("tags %v, warning %v, source %q", g.ProtectedTags, cfg.Disk.Warning, cfg.Source)
	}

	// Without a file, overrides apply to the defaults.
	cfg, err = Load("", "gc.min_score=40")
	if err != nil || *cfg.GC.MinScore != 40 || cfg.Source != "" {
		t.Errorf("no file: %+v, %v", cfg.GC.MinScore, err)
	}
	// An empty value keeps the default.
	if cfg, err = Load("", "gc.min_score="); err != nil || cfg.GC.MinScore != nil {
		t.Errorf("empty value: %v, %v", cfg.GC.MinScore, err)
	}
}

func TestLoadOverridesRejects(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // no config file
	for name, tt := range map[string]struct {
		sets []string
		want string
	}{
		"no equals":       {[]string{"gc.min_score"}, "want key=value"},
		"empty key part":  {[]string{"gc..min_score=1"}, "want key=value"},
		"unknown key":     {[]string{"gc.min_scor=1"}, `--set: unknown key "min_scor"`},
		"invalid value":   {[]string{"gc.images.retention=soon"}, "--set:"},
		"value not table": {[]string{"gc.min_score=1", "gc.min_score.x=1"}, "min_score is a value, not a section"},
		"conflict":        {[]string{"projects.db.protection=strict", "projects.db.images.enabled=true"}, "contradicts projects.db.protection: strict"},
	} {
		_, err := Load("", tt.sets...)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want it to contain %q", name, err, tt.want)
		}
		if err != nil && strings.Contains(err.Error(), "line ") {
			t.Errorf("%s: %q refers to a line of a document the user never saw", name, err)
		}
	}
}

func TestParseDiskTargetAndMaxDeletion(t *testing.T) {
	for _, tt := range []struct {
		yaml string
		want float64
	}{
		{"", gc.DefaultDiskTarget},
		{"disk: {target: 50%}\n", 50},
		{"disk: {warning: 60%}\n", 55}, // unset: follows a lowered warning level
		{"disk: {warning: 90%, critical: 92%}\n", gc.DefaultDiskTarget},
	} {
		cfg, err := Parse([]byte(tt.yaml))
		if err != nil || cfg.GC.DiskTarget != tt.want {
			t.Errorf("%q: target %v, %v; want %v", tt.yaml, cfg.GC.DiskTarget, err, tt.want)
		}
	}
	cfg, err := Parse([]byte("gc: {max_deletion: 50GB}\n"))
	if err != nil || cfg.GC.MaxDeletion != 50e9 {
		t.Errorf("max_deletion = %d, %v", cfg.GC.MaxDeletion, err)
	}
	for name, data := range map[string]string{
		"target at warning":    "disk: {target: 70%}\n",
		"target above warning": "disk: {warning: 60%, target: 65%}\n",
		"target zero":          "disk: {target: 0}\n",
		"bad max_deletion":     "gc: {max_deletion: lots}\n",
	} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestParseHistoryDir(t *testing.T) {
	home, _ := os.UserHomeDir()
	for in, want := range map[string]string{
		"/srv/orca/history/": "/srv/orca/history",
		"~/orca-history":     filepath.Join(home, "orca-history"),
	} {
		cfg, err := Parse([]byte("history:\n  dir: " + in + "\n"))
		if err != nil || cfg.HistoryDir != want {
			t.Errorf("%s: %q %v, want %q", in, cfg.HistoryDir, err, want)
		}
	}
	if _, err := Parse([]byte("history:\n  dir: logs/orca\n")); err == nil || !strings.Contains(err.Error(), `history.dir: "logs/orca" is not an absolute path`) {
		t.Errorf("relative dir: %v", err)
	}
	if cfg, _ := Parse(nil); cfg.HistoryDir != "" {
		t.Errorf("default %q, want empty (DefaultHistoryDir)", cfg.HistoryDir)
	}
}

func TestDefaultHistoryDir(t *testing.T) {
	if got := DefaultHistoryDir(true); got != "/var/lib/orca/history" {
		t.Errorf("root: %q", got)
	}
	t.Setenv("XDG_STATE_HOME", "/tmp/state")
	if got := DefaultHistoryDir(false); got != "/tmp/state/orca/history" {
		t.Errorf("XDG_STATE_HOME: %q", got)
	}
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", "/home/someone")
	if got := DefaultHistoryDir(false); got != "/home/someone/.local/state/orca/history" {
		t.Errorf("no XDG_STATE_HOME: %q", got)
	}
}

func TestParseOnError(t *testing.T) {
	if cfg, _ := Parse(nil); cfg.Failures.OnError != executor.Continue {
		t.Errorf("default %q, want continue", cfg.Failures.OnError)
	}
	cfg, err := Parse([]byte("gc:\n  on_error: abort\n"))
	if err != nil || cfg.Failures.OnError != executor.Abort {
		t.Errorf("abort: %q %v", cfg.Failures.OnError, err)
	}
	if _, err := Parse([]byte("gc:\n  on_error: retry\n")); err == nil || !strings.Contains(err.Error(), `gc.on_error: "retry" is not continue or abort`) {
		t.Errorf("invalid value: %v", err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if cfg, err = Load("", "gc.on_error=abort"); err != nil || cfg.Failures.OnError != executor.Abort {
		t.Errorf("--set gc.on_error=abort: %q %v", cfg.Failures.OnError, err)
	}
}

func TestParseRetry(t *testing.T) {
	if cfg, _ := Parse(nil); cfg.Failures.Retry != (executor.Retry{Attempts: 3, Backoff: 2 * time.Second}) {
		t.Errorf("default %+v", cfg.Failures.Retry)
	}
	cfg, err := Parse([]byte("gc:\n  retry:\n    attempts: 5\n    backoff: 500ms\n"))
	if err != nil || cfg.Failures.Retry != (executor.Retry{Attempts: 5, Backoff: 500 * time.Millisecond}) {
		t.Errorf("set: %+v %v", cfg.Failures.Retry, err)
	}
	if cfg, err = Parse([]byte("gc:\n  retry:\n    attempts: 1\n")); err != nil || cfg.Failures.Retry.Attempts != 1 || cfg.Failures.Retry.Backoff != 2*time.Second {
		t.Errorf("attempts only: %+v %v", cfg.Failures.Retry, err)
	}
	for in, want := range map[string]string{
		"attempts: 0":   "gc.retry.attempts: 0 is not between 1 and 10",
		"attempts: 11":  "gc.retry.attempts: 11 is not between 1 and 10",
		"backoff: 0":    "gc.retry.backoff: 0s is not between 0 and 1m",
		"backoff: 61s":  "gc.retry.backoff: 1m1s is not between 0 and 1m",
		"backoff: soon": "invalid duration",
	} {
		if _, err := Parse([]byte("gc:\n  retry:\n    " + in + "\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
	for in, ok := range map[string]bool{"attempts: 10": true, "backoff: 1m": true} {
		if _, err := Parse([]byte("gc:\n  retry:\n    " + in + "\n")); (err == nil) != ok {
			t.Errorf("%s: %v", in, err)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if cfg, err = Load("", "gc.retry.attempts=1"); err != nil || cfg.Failures.Retry.Attempts != 1 {
		t.Errorf("--set gc.retry.attempts=1: %+v %v", cfg.Failures.Retry, err)
	}
}

func TestParseScheduler(t *testing.T) {
	if cfg, _ := Parse(nil); cfg.Scheduler != scheduler.Default || cfg.Scheduler.Enabled || cfg.Scheduler.Level != scheduler.SafeOnly {
		t.Errorf("default %+v", cfg.Scheduler)
	}
	cfg, err := Parse([]byte("scheduler:\n  enabled: true\n  mode: weekly\n  at: \"22:30\"\n  day: Friday\n  interval: 1h\n"))
	want := scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.Weekly, At: scheduler.Clock{Hour: 22, Minute: 30}, Day: time.Friday, Interval: time.Hour,
		MaxObjects: 100, MaxRunTime: 30 * time.Minute}
	if err != nil || cfg.Scheduler != want {
		t.Errorf("set: %+v %v", cfg.Scheduler, err)
	}
	if cfg, err := Parse([]byte("scheduler:\n  mode: disk-pressure\n")); err != nil || cfg.Scheduler.Mode != scheduler.DiskPressure || cfg.Scheduler.Interval != 15*time.Minute {
		t.Errorf("mode only: %+v %v", cfg.Scheduler, err)
	}
	for level, want := range map[string]scheduler.Level{"0": scheduler.AnalysisOnly, "1": scheduler.SafeOnly, "2": scheduler.PolicyApproved} {
		if cfg, err := Parse([]byte("scheduler:\n  level: " + level + "\n")); err != nil || cfg.Scheduler.Level != want {
			t.Errorf("level %s: %+v %v", level, cfg.Scheduler, err)
		}
	}
	for in, msg := range map[string]string{
		"level: 3":          "scheduler.level: 3 (aggressive cleanup) is not available yet: use 0, 1 or 2",
		"level: 4":          "scheduler.level: 4 (experimental) is not available yet: use 0, 1 or 2",
		"level: 5":          "scheduler.level: 5 is not a safety level (0, 1 or 2)",
		"level: -1":         "scheduler.level: -1 is not a safety level (0, 1 or 2)",
		"mode: hourly":      `scheduler.mode: "hourly" is not daily, weekly, interval or disk-pressure`,
		"max_objects: 0":    "scheduler.max_objects: 0 must be at least 1",
		"max_run_time: 59s": "scheduler.max_run_time: 59s must be at least 1m",
		"max_run_time: x":   "invalid duration",
		`at: "25:00"`:       `scheduler.at: "25:00" is not a time of day (HH:MM, e.g. 03:00)`,
		"at: 3am":           `scheduler.at: "3am" is not a time of day`,
		"day: someday":      `scheduler.day: "someday" is not a day of the week (e.g. sunday)`,
		"interval: 30s":     "scheduler.interval: 30s is not between 1m and 24h",
		"interval: 2d":      "scheduler.interval: 48h0m0s is not between 1m and 24h",
		"enabled: perhaps":  "cannot unmarshal",
	} {
		if _, err := Parse([]byte("scheduler:\n  " + in + "\n")); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s: %v, want %q", in, err, msg)
		}
	}
	if cfg, err := Parse([]byte("scheduler:\n  mode: interval\n  interval: 6h\n  max_objects: 1\n  max_run_time: 1m\n")); err != nil ||
		cfg.Scheduler.Mode != scheduler.Interval || cfg.Scheduler.Interval != 6*time.Hour || cfg.Scheduler.MaxObjects != 1 || cfg.Scheduler.MaxRunTime != time.Minute {
		t.Errorf("interval, caps: %+v %v", cfg.Scheduler, err)
	}
	for _, in := range []string{"interval: 1m", "interval: 24h", "day: saturday", `at: "00:00"`, `at: "23:59"`} {
		if _, err := Parse([]byte("scheduler:\n  " + in + "\n")); err != nil {
			t.Errorf("%s: %v", in, err)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if cfg, err := Load("", "scheduler.enabled=true", "scheduler.mode=disk-pressure"); err != nil || !cfg.Scheduler.Enabled || cfg.Scheduler.Mode != scheduler.DiskPressure {
		t.Errorf("--set: %+v %v", cfg.Scheduler, err)
	}
}

func TestParseProjectAccounting(t *testing.T) {
	if cfg, _ := Parse(nil); cfg.ProjectAccounting != accounting.SharedPool {
		t.Errorf("default %q, want shared-pool", cfg.ProjectAccounting)
	}
	for _, m := range []accounting.Mode{accounting.Physical, accounting.Logical, accounting.SharedPool} {
		if cfg, err := Parse([]byte("project_accounting: " + string(m) + "\n")); err != nil || cfg.ProjectAccounting != m {
			t.Errorf("%s: %q %v", m, cfg.ProjectAccounting, err)
		}
	}
	if _, err := Parse([]byte("project_accounting: split\n")); err == nil || err.Error() != `project_accounting: "split" is not physical, logical or shared-pool` {
		t.Errorf("unknown mode: %v", err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if cfg, err := Load("", "project_accounting=logical"); err != nil || cfg.ProjectAccounting != accounting.Logical {
		t.Errorf("--set: %q %v", cfg.ProjectAccounting, err)
	}
}

func TestParseBudgets(t *testing.T) {
	if cfg, _ := Parse(nil); cfg.Budgets != nil || cfg.BudgetPriority {
		t.Errorf("default: budgets %v, priority %v, want none and off", cfg.Budgets, cfg.BudgetPriority)
	}
	cfg, err := Parse([]byte("gc:\n  budget_priority: true\nprojects:\n  web:\n    max_storage: 5GB\n  db:\n    max_storage: 1MB\n    protection: strict\n  api:\n    retention: 30d\n"))
	if err != nil || !cfg.BudgetPriority || len(cfg.Budgets) != 2 || cfg.Budgets["web"] != 5_000_000_000 || cfg.Budgets["db"] != 1_000_000 {
		t.Errorf("budgets %v, priority %v, %v", cfg.Budgets, cfg.BudgetPriority, err)
	}
	if cfg.GC.Projects["db"].Protection != "strict" {
		t.Errorf("a budget dropped the project's other keys: %+v", cfg.GC.Projects["db"])
	}
	if _, err := Parse([]byte("projects:\n  web:\n    max_storage: 0\n")); err == nil || err.Error() != "projects.web.max_storage must be positive" {
		t.Errorf("max_storage 0: %v", err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if cfg, err := Load("", "projects.web.max_storage=2GB", "gc.budget_priority=true"); err != nil || cfg.Budgets["web"] != 2_000_000_000 || !cfg.BudgetPriority {
		t.Errorf("--set: %v %v %v", cfg.Budgets, cfg.BudgetPriority, err)
	}
}

func TestParseRetentions(t *testing.T) {
	cfg, err := Parse(nil)
	if err != nil || cfg.GC.VolumeRetention != 0 || cfg.GC.RetentionMin != duration.Day || cfg.GC.RetentionMax != 0 {
		t.Fatalf("defaults: volumes %v, bounds %v-%v, %v; want off, 1d, none", cfg.GC.VolumeRetention, cfg.GC.RetentionMin, cfg.GC.RetentionMax, err)
	}
	cfg, err = Parse([]byte(`gc:
  volumes: {retention: 30d}
  retention_bounds: {min: 12h, max: 60d}
projects:
  ci:
    containers: {retention: 12h}
    images: {retention: 14d, min_score: 10}
    volumes: {retention: 60d}
`))
	ci := cfg.GC.Projects["ci"]
	if err != nil || cfg.GC.VolumeRetention != 30*duration.Day || cfg.GC.RetentionMin != 12*time.Hour || cfg.GC.RetentionMax != 60*duration.Day ||
		ci.Retentions[gc.Container] != 12*time.Hour || ci.Retentions[gc.Image] != 14*duration.Day || ci.Retentions[gc.Volume] != 60*duration.Day {
		t.Fatalf("%+v %+v %v", cfg.GC, ci, err)
	}
	if _, only := ci.Types[gc.Container]; only || *ci.Types[gc.Image].MinScore != 10 {
		t.Errorf("types %+v: a retention alone is no deletion rule; min_score is kept", ci.Types)
	}
	for name, tt := range map[string]struct{ data, want string }{
		"below min": {"projects:\n  ci:\n    containers: {retention: 1h}\n", "projects.ci.containers.retention: 1h is below gc.retention_bounds.min (1d)"},
		"zero":      {"projects:\n  ci:\n    volumes: {retention: 0}\n", "projects.ci.volumes.retention: 0 is below gc.retention_bounds.min (1d)"},
		"above max": {"gc:\n  retention_bounds: {max: 30d}\nprojects:\n  ci:\n    images: {retention: 31d}\n", "projects.ci.images.retention: 31d is above gc.retention_bounds.max (30d)"},
		"project above max": {"gc:\n  retention_bounds: {max: 30d}\nprojects:\n  ci: {retention: 90d}\n",
			"projects.ci.retention: 90d is above gc.retention_bounds.max (30d)"},
		"min above max": {"gc:\n  retention_bounds: {min: 7d, max: 1d}\n", "gc.retention_bounds: min 7d is above max 1d"},
	} {
		if _, err := Parse([]byte(tt.data)); err == nil || err.Error() != tt.want {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
	}
	// A short project retention only adds protection: no minimum applies.
	if _, err := Parse([]byte("projects:\n  ci: {retention: 1h}\n")); err != nil {
		t.Errorf("projects.ci.retention: 1h: %v", err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if cfg, err := Load("", "projects.ci.containers.retention=2d", "gc.volumes.retention=7d"); err != nil ||
		cfg.GC.Projects["ci"].Retentions[gc.Container] != 2*duration.Day || cfg.GC.VolumeRetention != 7*duration.Day {
		t.Errorf("--set: %+v %v", cfg.GC, err)
	}
}

func TestParseImageKeepLatest(t *testing.T) {
	if cfg, err := Parse([]byte("gc:\n  images: {keep_latest: 3, retention: 30d}\n")); err != nil || cfg.GC.ImageKeepLatest != 3 || cfg.GC.ImageRetention != 30*duration.Day {
		t.Errorf("%d %v %v", cfg.GC.ImageKeepLatest, cfg.GC.ImageRetention, err)
	}
	if _, err := Parse([]byte("gc:\n  images: {keep_latest: -1}\n")); err == nil || err.Error() != "gc.images.keep_latest must not be negative" {
		t.Errorf("negative: %v", err)
	}
	for _, data := range []string{"gc:\n  volumes: {keep_latest: 3}\n", "projects:\n  web:\n    images: {keep_latest: 3}\n"} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Errorf("%q: keep_latest is a gc.images key only, want an error", data)
		}
	}
}

func TestParseRecommend(t *testing.T) {
	if cfg, _ := Parse(nil); cfg.LargeWritableLayer != 1_000_000_000 {
		t.Errorf("default %d, want 1GB", cfg.LargeWritableLayer)
	}
	if cfg, err := Parse([]byte("recommend:\n  writable_layer_large: 500MB\n")); err != nil || cfg.LargeWritableLayer != 500_000_000 {
		t.Errorf("%d %v", cfg.LargeWritableLayer, err)
	}
	if _, err := Parse([]byte("recommend:\n  writable_layer_large: 0\n")); err == nil || err.Error() != "recommend.writable_layer_large must be positive" {
		t.Errorf("zero: %v", err)
	}
	if cfg, err := Parse([]byte("recommend:\n  cow_file_large: 1GB\n")); err != nil || cfg.CoWFileLarge != 1_000_000_000 {
		t.Errorf("cow: %d %v", cfg.CoWFileLarge, err)
	}
	if cfg, _ := Parse(nil); cfg.CoWFileLarge != 100_000_000 {
		t.Errorf("cow default %d, want 100MB", cfg.CoWFileLarge)
	}
	if _, err := Parse([]byte("recommend:\n  cow_file_large: 0\n")); err == nil || err.Error() != "recommend.cow_file_large must be positive" {
		t.Errorf("cow zero: %v", err)
	}
}

func TestParseVolumeTypes(t *testing.T) {
	cfg, err := Parse([]byte("volumes:\n  types: {anonymous: review, named: protect}\n"))
	if err != nil || cfg.Volumes.Rule(volumes.TypeAnonymous) != volumes.RuleReview || cfg.Volumes.Rule(volumes.TypeNamed) != volumes.RuleProtect ||
		cfg.Volumes.Rule(volumes.TypeTemporary) != volumes.RuleCandidate {
		t.Fatalf("%+v %v", cfg.Volumes.Types, err)
	}
	for data, want := range map[string]string{
		"volumes:\n  types: {named: candidate}\n":     "volumes.types.named: named volumes may hold data found nowhere else and are never candidates on their own (review or protect)",
		"volumes:\n  types: {external: candidate}\n":  "volumes.types.external: external volumes may hold data found nowhere else and are never candidates on their own (review or protect)",
		"volumes:\n  types: {persistent: review}\n":   "volumes.types.persistent: persistent volumes are always protected",
		"volumes:\n  types: {bind: protect}\n":        "volumes.types.bind: bind mounts are never collected and take no rule",
		"volumes:\n  types: {scratch: candidate}\n":   "volumes.types.scratch: unknown volume type (persistent, external, temporary, anonymous, named)",
		"volumes:\n  types: {anonymous: sometimes}\n": `volumes.types.anonymous: "sometimes" is not candidate, review or protect`,
	} {
		if _, err := Parse([]byte(data)); err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: %v, want %q", data, err, want)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if cfg, err := Load("", "volumes.types.temporary=protect"); err != nil || cfg.Volumes.Rule(volumes.TypeTemporary) != volumes.RuleProtect {
		t.Errorf("--set: %v %v", cfg.Volumes.Types, err)
	}
}

func TestParseBuildCache(t *testing.T) {
	cfg, err := Parse([]byte("gc:\n  build_cache:\n    enabled: false\n    dead_after: 60d\n    max_age: {exec.cachemount: 30d}\n    priority: {regular: 1, internal: 9}\n"))
	if err != nil {
		t.Fatal(err)
	}
	g := cfg.GC
	if g.BuildCacheDeadAfter != 60*duration.Day || g.BuildCacheMaxAge["exec.cachemount"] != 30*duration.Day || *g.Types[gc.BuildCache].Enabled {
		t.Errorf("%v %v %v", g.BuildCacheDeadAfter, g.BuildCacheMaxAge, *g.Types[gc.BuildCache].Enabled)
	}
	if want := map[string]int{"source.local": 1, "exec.cachemount": 2, "regular": 1, "frontend": 4, "internal": 9}; !reflect.DeepEqual(g.BuildCachePriority, want) {
		t.Errorf("priorities merge over the defaults: %v", g.BuildCachePriority)
	}
	if _, err := Parse([]byte("gc:\n  build_cache:\n    max_age: {layers: 1d}\n")); err == nil || !strings.Contains(err.Error(), "gc.build_cache.max_age.layers: unknown build cache category") {
		t.Errorf("unknown category: %v", err)
	}
	if _, err := Parse([]byte("gc:\n  build_cache_retention: 40d\n")); err == nil || !strings.Contains(err.Error(), "must be longer than gc.build_cache_retention") {
		t.Errorf("retention past dead_after: %v", err)
	}
	if cfg, _ := Parse(nil); cfg.GC.BuildCacheDeadAfter != gc.DefaultCacheDeadAfter || cfg.GC.BuildCacheMaxAge != nil {
		t.Errorf("defaults: %v %v", cfg.GC.BuildCacheDeadAfter, cfg.GC.BuildCacheMaxAge)
	}
}

func TestParseLogRotation(t *testing.T) {
	if cfg, _ := Parse(nil); cfg.LogRotation != logs.DefaultRotation {
		t.Errorf("default %+v", cfg.LogRotation)
	}
	cfg, err := Parse([]byte("logs:\n  rotation:\n    max_size: 50m\n    max_file: 2\n"))
	if err != nil || cfg.LogRotation != (logs.Rotation{MaxSize: "50m", MaxFile: 2}) {
		t.Errorf("%+v %v", cfg.LogRotation, err)
	}
	if cfg, err := Parse([]byte("logs:\n  rotation:\n    max_file: 7\n")); err != nil || cfg.LogRotation != (logs.Rotation{MaxSize: "10m", MaxFile: 7}) {
		t.Errorf("one key: %+v %v", cfg.LogRotation, err)
	}
	if _, err := Parse([]byte("logs:\n  rotation:\n    max_file: 0\n")); err == nil || err.Error() != "logs.rotation.max_file must be 1 or more" {
		t.Errorf("invalid: %v", err)
	}
}

func TestParseHeat(t *testing.T) {
	cfg, err := Parse([]byte("gc:\n  heat: {hot: 2d, warm: 14d, cold: 180d}\n  weights: {heat: 0.5}\n"))
	if err != nil || cfg.GC.HeatHot != 2*duration.Day || cfg.GC.HeatWarm != 14*duration.Day || cfg.GC.HeatCold != 180*duration.Day || cfg.GC.Weights.Heat != 0.5 {
		t.Errorf("%v %v %v %v %v", cfg.GC.HeatHot, cfg.GC.HeatWarm, cfg.GC.HeatCold, cfg.GC.Weights.Heat, err)
	}
	if cfg, _ := Parse(nil); cfg.GC.HeatHot != gc.DefaultHeatHot || cfg.GC.Weights.Heat != 0.3 {
		t.Errorf("defaults %v %v", cfg.GC.HeatHot, cfg.GC.Weights.Heat)
	}
	if _, err := Parse([]byte("gc:\n  heat: {warm: 100d}\n")); err == nil || !strings.HasPrefix(err.Error(), "gc.heat: hot (1d) < warm (100d) < cold (90d)") {
		t.Errorf("warm past cold: %v", err)
	}
}

func TestParseTelemetry(t *testing.T) {
	if cfg, err := Parse(nil); err != nil || cfg.Telemetry.Enabled || cfg.Telemetry.Retention != 90*duration.Day {
		t.Errorf("default %+v %v", cfg.Telemetry, err)
	}
	cfg, err := Parse([]byte("telemetry: {enabled: true, retention: 30d}\n"))
	if err != nil || !cfg.Telemetry.Enabled || cfg.Telemetry.Retention != 30*duration.Day {
		t.Errorf("%+v %v", cfg.Telemetry, err)
	}
	if _, err := Parse([]byte("telemetry: {retention: 1d}\n")); err != nil {
		t.Errorf("1d: %v", err)
	}
	if _, err := Parse([]byte("telemetry: {retention: 23h}\n")); err == nil || err.Error() != "telemetry.retention (23h) must be at least 1d" {
		t.Errorf("23h: %v", err)
	}
}

func TestParseMinFree(t *testing.T) {
	if cfg, _ := Parse(nil); cfg.Disk.MinFree != 0 || cfg.GC.MinFree != 0 {
		t.Errorf("default min_free %d %d", cfg.Disk.MinFree, cfg.GC.MinFree)
	}
	cfg, err := Parse([]byte("disk:\n  min_free: 10GB\n"))
	if err != nil || cfg.Disk.MinFree != 10e9 || cfg.GC.MinFree != 10e9 {
		t.Errorf("min_free: %d %d %v", cfg.Disk.MinFree, cfg.GC.MinFree, err)
	}
	if _, err := Parse([]byte("disk:\n  min_free: lots\n")); err == nil || !strings.Contains(err.Error(), `invalid size "lots"`) {
		t.Errorf("bad min_free: %v", err)
	}
}
