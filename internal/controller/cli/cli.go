// Package cli is Orca's command-line boundary. It parses POSIX-style
// arguments, calls module services and renders their results. It contains no
// business rules and never talks to Docker directly.
//
// Data goes to stdout; diagnostics and summaries go to stderr, so output can
// be piped into other tools. Exit codes: 0 success, 1 error, 2 usage error,
// 130 interrupted.
package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/control"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/accounting"
	"github.com/HamzaGbada/orca/internal/modules/discovery"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/layers"
	"github.com/HamzaGbada/orca/internal/modules/logs"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/recommend"
	"github.com/HamzaGbada/orca/internal/modules/scheduler"
	"github.com/HamzaGbada/orca/internal/modules/storage"
	"github.com/HamzaGbada/orca/internal/modules/telemetry"
	usagerec "github.com/HamzaGbada/orca/internal/modules/usage"
)

const (
	exitOK          = 0
	exitError       = 1
	exitUsage       = 2
	exitInterrupted = 130
)

// Version and Commit identify the build. Release builds set them with
// -ldflags "-X github.com/HamzaGbada/orca/internal/controller/cli.Version=<version>
// -X github.com/HamzaGbada/orca/internal/controller/cli.Commit=<commit>".
var (
	Version = "dev"
	Commit  = "unknown"
)

// Services are the module services commands use.
type Services struct {
	Discovery *discovery.Service
	Layers    *layers.Service
	Storage   *storage.Service
	Inventory *inventory.Collector
	GC        *gc.Service
	// NewExecutor returns an executor for one deleting run of orca gc,
	// started as o says (for the audit log).
	NewExecutor func(ctx context.Context, o executor.Origin) (Executor, error)
	// Recover reconciles the audit logs of runs that did not finish
	// (executor.Recover), as orca version.
	Recover func(ctx context.Context, version string) ([]executor.Recovery, error)
	// History totals the audit logs of the deleting runs, for the metrics.
	History func() (executor.History, error)
	// WriteMetrics replaces the metrics file orca daemon keeps, at
	// MetricsFile.
	WriteMetrics func(text []byte) error
	MetricsFile  string
	// NewWatcher returns orca daemon's usage watcher, continuing the
	// usage file at UsageFile; wake, when not nil, gets early disk checks.
	NewWatcher func(log *slog.Logger, wake chan<- struct{}) *usagerec.Watcher
	UsageFile  string
	// Telemetry is orca daemon's history settings; TelemetryStore, where
	// it is kept (nil: none).
	Telemetry      telemetry.Settings
	TelemetryStore telemetry.Store
	// ServeControl answers on orca daemon's control socket, ControlSocket,
	// until stopped; Control asks the daemon answering there.
	ServeControl  func(d control.Daemon) (stop func() error, err error)
	Control       control.Client
	ControlSocket string
	// Scheduler is when orca daemon runs GC; Disk, the pressure thresholds.
	Scheduler scheduler.Config
	Disk      pressure.Thresholds
	// Accounting is how orca projects counts storage several projects
	// hold (project_accounting).
	Accounting accounting.Mode
	// Budgets are the projects' storage limits; BudgetPriority, whether
	// GC ranks the candidates of over-budget projects first (orca
	// projects --budgets).
	Budgets        map[string]int64
	BudgetPriority bool
	// Recommend is the volume recommendation engine (orca recommend).
	Recommend *recommend.Service
	// LogRotation is the rotation orca logs --config suggests.
	LogRotation logs.Rotation
	// ConfigSource is the configuration file in use, "" for defaults.
	ConfigSource string
	Close        func() error
}

// Executor runs a deletion set (executor.Executor): Check refuses a plan
// before anything is touched, Run deletes, Log locates the run's audit log,
// Report is the run's GC report.
type Executor interface {
	Check(ctx context.Context, p gc.Plan) error
	Run(ctx context.Context, p gc.Plan) ([]executor.Operation, error)
	Log() string
	Report() executor.Report
}

// Options are the connection settings common to every command.
type Options struct {
	Host       string // empty for $DOCKER_HOST or the local socket
	Timeout    time.Duration
	ConfigPath string // empty for the default location
	// Overrides are --set key=value configuration settings, in order.
	Overrides []string
	// NoDocker connects to no Docker daemon: only what needs none is set
	// (Control, ControlSocket, Close).
	NoDocker bool
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// Connector loads the configuration, connects to the engine and returns
// ready-to-use services.
type Connector func(ctx context.Context, opts Options) (*Services, error)

type command struct {
	name    string
	summary string
	// flags registers command-specific flags and returns the action to run.
	flags func(fs *flag.FlagSet) func(ctx context.Context, env *env) error
	// args names the positional arguments, e.g. "<resource>"; the command
	// requires exactly that many, or none when optional is set.
	args     []string
	optional bool
	// offline commands do not connect to Docker (e.g. comparing plan files).
	offline bool
	// noDocker commands read the configuration, but connect to no Docker
	// daemon (orca daemon status).
	noDocker bool
}

type env struct {
	svc *Services
	// in reads answers to confirmation prompts; terminal is whether it is
	// a terminal: deleting commands ask only there.
	in       *bufio.Reader
	terminal bool
	stdout   io.Writer
	stderr   io.Writer
	json     bool
	args     []string
}

var commands = []command{
	{name: "info", summary: "Show Docker daemon connection and server information", flags: infoCmd},
	{name: "containers", summary: "List containers", flags: containersCmd},
	{name: "images", summary: "List images and their classification", flags: imagesCmd},
	{name: "volumes", summary: "List volumes with their safety classification", flags: volumesCmd},
	{name: "networks", summary: "List networks", flags: networksCmd},
	{name: "layers", summary: "Show image layers, ChainIDs and shared layers", flags: layersCmd},
	{name: "cache", summary: "List build cache records with their lifecycle (created, used, stale, dead) and category", flags: cacheCmd},
	{name: "storage", summary: "Show storage driver, data root and overlay2 usage", flags: storageCmd},
	{name: "report", summary: "Show the storage report and potential reclaim", flags: reportCmd},
	{name: "inventory", summary: "Write the full resource inventory as JSON", flags: inventoryCmd},
	{name: "graph", summary: "Write the dependency graph as an interactive HTML page, JSON or DOT", flags: graphCmd},
	{name: "projects", summary: "Show storage and reclaimable space per project; one project's details with a name", flags: projectsCmd,
		args: []string{"<project>"}, optional: true},
	{name: "logs", summary: "Analyse container logs: size, rotation, growth; --rotation prints a rotation setup (never truncates)", flags: logsCmd},
	{name: "history", summary: "Show storage growth and usage over time, from telemetry (telemetry.enabled, recorded by orca daemon)", flags: historyCmd},
	{name: "recommend", summary: "Recommend volumes for data in containers' writable layers (never moves data)", flags: recommendCmd},
	{name: "plan", summary: "Show the GC plan: what could be reclaimed and why (dry-run)", flags: planCmd},
	{name: "plan diff", summary: "Compare two saved plans (orca plan --json > file, or orca gc --plan)", flags: planDiffCmd,
		args: []string{"<old-plan>", "<new-plan>"}, offline: true},
	{name: "gc", summary: "Garbage collection: --dry-run, --plan, --execute <plan> or --interactive", flags: gcCmd},
	{name: "explain", summary: "Explain why a resource is or is not a GC candidate", flags: explainCmd, args: []string{"<resource>"}},
	{name: "daemon", summary: "Run GC on a schedule (scheduler: in the config): what scheduler.level allows, no confirmation", flags: daemonCmd},
	{name: "daemon status", summary: "Show the running orca daemon's state: schedule, next GC, last cycle", flags: daemonStatusCmd, noDocker: true},
	{name: "daemon run", summary: "Ask the running orca daemon for a cycle now, as a scheduled one (its safety level and limits)", flags: daemonRunCmd, noDocker: true},
	{name: "metrics", summary: "Print the orca_* metrics: storage, reclaimable, candidates, protected, GC runs (text, or --json)", flags: metricsCmd},
	{name: "recover", summary: "Reconcile a GC run that did not finish (a crash) with Docker; deletes nothing", flags: recoverCmd},
}

// Run executes the command line args (without the program name) and returns
// the process exit code. stdin is read only for confirmations.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, connect Connector) int {
	if len(args) == 0 {
		usage(stderr)
		return exitUsage
	}

	switch args[0] {
	case "help", "-h", "--help":
		usage(stdout)
		return exitOK
	case "version", "--version":
		fmt.Fprintf(stdout, "orca %s (commit %s)\n", Version, Commit)
		return exitOK
	}

	var cmd *command
	rest := args[1:]
	for i := range commands {
		// Two-word commands ("plan diff") take precedence.
		if len(args) > 1 && commands[i].name == args[0]+" "+args[1] {
			cmd, rest = &commands[i], args[2:]
			break
		}
		if commands[i].name == args[0] {
			cmd = &commands[i]
		}
	}
	if cmd == nil {
		fmt.Fprintf(stderr, "orca: unknown command %q\n", args[0])
		usage(stderr)
		return exitUsage
	}

	fs := flag.NewFlagSet("orca "+cmd.name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("host", "", "Docker daemon URL (unix://, tcp://, ssh://) or a `name` from the config's hosts (default $DOCKER_HOST or unix:///var/run/docker.sock)")
	timeout := fs.Duration("timeout", 5*time.Second, "daemon connection `timeout`")
	configPath := fs.String("config", "", "configuration `file` (default $XDG_CONFIG_HOME/orca/config.yaml)")
	var overrides stringList
	fs.Var(&overrides, "set", "override a configuration `key=value`, e.g. gc.images.min_score=60 (repeatable)")
	asJSON := fs.Bool("json", false, "write JSON to stdout")
	action := cmd.flags(fs)

	// Flags may come before or after positional arguments
	// (orca explain web --why-not).
	var positional []string
	for {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return exitOK
			}
			return exitUsage
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(positional) != len(cmd.args) && !(cmd.optional && len(positional) == 0) {
		if len(cmd.args) == 0 {
			fmt.Fprintf(stderr, "orca %s: unexpected argument %q\n", cmd.name, positional[0])
		} else {
			want := strings.Join(cmd.args, " ")
			if cmd.optional {
				want = "nothing or " + want
			}
			fmt.Fprintf(stderr, "orca %s: expected %s\n", cmd.name, want)
		}
		return exitUsage
	}

	e := &env{in: bufio.NewReader(stdin), terminal: isTerminal(stdin), stdout: stdout, stderr: stderr, json: *asJSON, args: positional}
	if !cmd.offline {
		svc, err := connect(ctx, Options{Host: *host, Timeout: *timeout, ConfigPath: *configPath, Overrides: overrides, NoDocker: cmd.noDocker})
		if err != nil {
			return fail(ctx, stderr, err)
		}
		defer svc.Close()
		e.svc = svc
	}
	if err := action(ctx, e); err != nil {
		return fail(ctx, stderr, err)
	}
	return exitOK
}

func fail(ctx context.Context, stderr io.Writer, err error) int {
	var usageErr usageError
	switch {
	case ctx.Err() != nil:
		fmt.Fprintln(stderr, "orca: interrupted")
		return exitInterrupted
	case errors.As(err, &usageErr):
		fmt.Fprintf(stderr, "orca: %v\n", err)
		return exitUsage
	case errors.Is(err, engine.ErrUnavailable):
		fmt.Fprintf(stderr, "orca: %v\n", err)
		fmt.Fprintln(stderr, "orca: is the Docker daemon running and reachable? Local: can this user access its socket (docker group)? Remote: check the address and your ssh/TLS credentials.")
		return exitError
	default:
		fmt.Fprintf(stderr, "orca: %v\n", err)
		return exitError
	}
}

// usageError is an invalid combination of arguments detected after parsing.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usage(w io.Writer) {
	fmt.Fprintln(w, "Usage: orca <command> [flags]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Orca inspects Docker storage. Every command is read-only, except orca gc")
	fmt.Fprintln(w, "--interactive and --execute, which delete only after you confirm, and orca")
	fmt.Fprintln(w, "daemon, which deletes on its own, within scheduler.level, only once")
	fmt.Fprintln(w, "scheduler.enabled is set in the configuration. orca recover writes only to")
	fmt.Fprintln(w, "orca's own audit logs.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-13s %s\n", c.name, c.summary)
	}
	fmt.Fprintf(w, "  %-13s %s\n", "version", "Print the Orca version")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Common flags: --host <address>, --timeout <duration>, --config <file>, --set <key=value>, --json")
	fmt.Fprintln(w, "Run 'orca <command> -h' for command flags.")
}
