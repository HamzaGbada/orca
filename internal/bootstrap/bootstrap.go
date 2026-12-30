// Package bootstrap wires drivers into module services. It is the only
// place that chooses concrete technologies.
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/HamzaGbada/orca/internal/config"
	"github.com/HamzaGbada/orca/internal/controller/cli"
	"github.com/HamzaGbada/orca/internal/drivers/docker"
	"github.com/HamzaGbada/orca/internal/drivers/filesystem"
	"github.com/HamzaGbada/orca/internal/drivers/jsonl"
	"github.com/HamzaGbada/orca/internal/drivers/unixsock"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/remover"
	"github.com/HamzaGbada/orca/internal/modules/accounting"
	"github.com/HamzaGbada/orca/internal/modules/discovery"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/layers"
	"github.com/HamzaGbada/orca/internal/modules/recommend"
	"github.com/HamzaGbada/orca/internal/modules/storage"
	"github.com/HamzaGbada/orca/internal/modules/telemetry"
	"github.com/HamzaGbada/orca/internal/modules/usage"
)

// Connect loads the configuration, connects to the Docker daemon and builds
// the services. The configuration is loaded first so an invalid file is
// reported without touching the daemon.
func Connect(ctx context.Context, opts cli.Options) (*cli.Services, error) {
	cfg, err := config.Load(opts.ConfigPath, opts.Overrides...)
	if err != nil {
		return nil, err
	}
	if opts.NoDocker {
		sock := controlSocket(cfg)
		return &cli.Services{Close: func() error { return nil }, Control: sock, ControlSocket: string(sock)}, nil
	}

	target, err := resolveHost(opts.Host, cfg)
	if err != nil {
		return nil, err
	}
	dc, err := docker.Connect(ctx, target, opts.Timeout)
	if err != nil {
		return nil, err
	}
	return Wire(cfg, dc), nil
}

// Docker is what the services need from a daemon: reading it, and, for the
// executor only, removing from it. docker.Client is one; the in-memory
// Docker of the tests (dockertest) is another.
type Docker interface {
	engine.Engine
	remover.Remover
}

// Wire builds the services on a connected daemon, with the configuration
// cfg. Connect uses it on the Docker daemon; tests on the in-memory one.
func Wire(cfg config.Config, dc Docker) *cli.Services {
	fs := filesystem.Measurer{}
	usageFile := filepath.Join(string(history(cfg)), usage.FileName)
	opts := inventory.Options{
		Disk:          cfg.Disk,
		LargeLogBytes: cfg.LargeLogBytes,
		Volumes:       cfg.Volumes,
		Usage:         func() (usage.Memory, error) { return readUsage(usageFile) },
	}
	if cfg.Telemetry.Enabled { // files left from an earlier run stay unread
		opts.Intervals = func(daemon string) (map[string]usage.Interval, map[string]usage.Interval, error) {
			uses, err := telemetry.ReadUses(history(cfg), daemon, time.Now().Add(-cfg.Telemetry.Retention))
			if err != nil {
				return nil, nil, err
			}
			images, volumes := telemetry.Intervals(uses)
			return images, volumes, nil
		}
	}
	collector := inventory.NewCollector(dc, fs, filesystem.LayerDB{}, opts)
	// Planning (orca plan, gc, explain, daemon, and the executor's fresh
	// plan) never uses volume inode counts: it skips the walk through every
	// volume, the one per-resource cost of a scan that grows with data.
	opts.SkipInodes = true
	planning := inventory.NewCollector(dc, fs, filesystem.LayerDB{}, opts)
	planner := gc.NewService(planning, cfg.GC)
	if cfg.BudgetPriority && len(cfg.Budgets) > 0 {
		planner.Pressure = func(inv inventory.Inventory, cands []gc.Candidate) map[string]gc.BudgetPressure {
			return accounting.Pressure(accounting.Account(inv, cands, cfg.ProjectAccounting), cfg.Budgets)
		}
	}
	return &cli.Services{
		Discovery:    discovery.NewService(dc),
		Layers:       layers.NewService(dc),
		Storage:      storage.NewService(dc, fs),
		Inventory:    collector,
		GC:           planner,
		Scheduler:    cfg.Scheduler,
		Disk:         cfg.Disk,
		ConfigSource: cfg.Source,
		Accounting:   cfg.ProjectAccounting,
		Close:        dc.Close,

		Budgets:        cfg.Budgets,
		BudgetPriority: cfg.BudgetPriority,
		Recommend:      recommend.NewService(dc, recommend.Options{LargeLayer: cfg.LargeWritableLayer, CoWFile: cfg.CoWFileLarge, DataPaths: cfg.Volumes.ProtectedPaths}),
		LogRotation:    cfg.LogRotation,

		// The Remover reaches the executor only when a deleting run asks
		// for one (ADR 0002, rule 4).
		NewExecutor: func(ctx context.Context, o executor.Origin) (cli.Executor, error) {
			info, err := dc.Info(ctx)
			if err != nil {
				return nil, err
			}
			var disk executor.Disk // freed space measured on a local daemon only
			if info.Local() {
				disk = executor.NewDisk(fs, info.DataRoot)
			}
			pol := cfg.Failures
			if o.Mode == executor.ModeDaemon {
				pol.MaxRunTime = cfg.Scheduler.MaxRunTime
			}
			return executor.New(dc, executor.NewInspector(dc), dc, executor.NewPlanner(planning, cfg.GC), disk,
				history(cfg), o, pol), nil
		},
		History:        func() (executor.History, error) { return executor.ReadHistory(history(cfg)) },
		WriteMetrics:   func(text []byte) error { return history(cfg).Replace(metricsFile, text) },
		MetricsFile:    filepath.Join(string(history(cfg)), metricsFile),
		UsageFile:      usageFile,
		Telemetry:      cfg.Telemetry,
		TelemetryStore: history(cfg),
		ServeControl:   controlSocket(cfg).Serve,
		Control:        controlSocket(cfg),
		ControlSocket:  string(controlSocket(cfg)),
		// An unreadable usage file is started over: it only ever adds uses.
		NewWatcher: func(log *slog.Logger, wake chan<- struct{}) *usage.Watcher {
			mem, err := readUsage(usageFile)
			if err != nil {
				log.Warn("usage file unreadable; starting over", "error", err)
			}
			return usage.NewWatcher(dc, mem, func(b []byte) error { return history(cfg).Replace(usage.FileName, b) }, log, wake)
		},
		// No Remover: recovery never deletes.
		Recover: func(ctx context.Context, version string) ([]executor.Recovery, error) {
			return executor.Recover(ctx, history(cfg), executor.NewInspector(dc), version, time.Now)
		},
	}
}

// readUsage reads what orca daemon recorded; no file is nothing recorded.
func readUsage(path string) (usage.Memory, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return usage.Memory{}, err
	}
	return usage.Parse(data)
}

// metricsFile is the metrics file orca daemon keeps next to the audit logs.
const metricsFile = "metrics.txt"

// controlSocket is orca daemon's control socket, next to the audit logs.
func controlSocket(cfg config.Config) unixsock.Socket {
	return unixsock.Socket(filepath.Join(string(history(cfg)), "daemon.sock"))
}

// history is where the audit logs are kept.
func history(cfg config.Config) jsonl.Dir {
	if cfg.HistoryDir != "" {
		return jsonl.Dir(cfg.HistoryDir)
	}
	return jsonl.Dir(config.DefaultHistoryDir(os.Geteuid() == 0))
}

// resolveHost turns --host into a daemon target: empty keeps the default
// (DOCKER_HOST or the local socket), a URL is used as is, and anything else
// must be a name from the configuration's hosts section.
func resolveHost(host string, cfg config.Config) (docker.Target, error) {
	if host == "" || strings.Contains(host, "://") {
		return docker.Target{URL: host}, nil
	}
	h, ok := cfg.Hosts[host]
	if !ok {
		names := make([]string, 0, len(cfg.Hosts))
		for n := range cfg.Hosts {
			names = append(names, n)
		}
		sort.Strings(names)
		known := "none are configured"
		if len(names) > 0 {
			known = "configured: " + strings.Join(names, ", ")
		}
		return docker.Target{}, fmt.Errorf("unknown host %q: not a URL (unix://, tcp://, ssh://) and not a name under hosts: in the configuration (%s)", host, known)
	}
	return docker.Target{URL: h.URL, TLSCertPath: h.TLSCertPath}, nil
}
