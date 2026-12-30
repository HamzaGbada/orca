// Package control is orca daemon's local control surface (guide 01 §5.3):
// what a running daemon tells (Status) and does (Run) when asked, and the
// client that asks. The transport is a driver's (a Unix socket).
package control

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrBusy: a cycle is running; another one is not started.
	ErrBusy = errors.New("a cycle is already running")
	// ErrNotRunning: no daemon answers.
	ErrNotRunning = errors.New("no orca daemon is running")
	// ErrRunning: another daemon already answers on the socket.
	ErrRunning = errors.New("another orca daemon is running")
)

// Daemon is what a running orca daemon offers.
type Daemon interface {
	Status() Status
	// Run starts a cycle now, as a scheduled one would run; ErrBusy while
	// one runs.
	Run() error
	// Metrics are orca metrics' text from a new look at Docker, with the
	// daemon's own.
	Metrics(ctx context.Context) ([]byte, error)
}

// Client asks a running daemon.
type Client interface {
	Status(ctx context.Context) (Status, error)
	Run(ctx context.Context) error
}

// Status is a running daemon's state.
type Status struct {
	Version   string    `json:"version"`
	PID       int       `json:"pid"`
	StartedAt time.Time `json:"started_at"`
	// Schedule says when GC runs, e.g. "daily at 03:00".
	Schedule    string `json:"schedule"`
	Mode        string `json:"mode"`
	SafetyLevel int    `json:"safety_level"`
	MaxObjects  int    `json:"max_objects"`
	MaxRunTime  string `json:"max_run_time"`
	// Next is when GC (disk-pressure: the disk check) is due next.
	Next *time.Time `json:"next,omitempty"`
	// Running is when the cycle running now started; nil when idle.
	Running *time.Time `json:"running_since,omitempty"`
	// Cycles counts the cycles finished since start.
	Cycles int    `json:"cycles"`
	Last   *Cycle `json:"last_cycle,omitempty"`

	Socket      string `json:"socket"`
	MetricsFile string `json:"metrics_file"`
	UsageFile   string `json:"usage_file"`
	Telemetry   bool   `json:"telemetry"`
}

// Cycle is what a finished cycle did.
type Cycle struct {
	Trigger   string    `json:"trigger"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	// Result is what the cycle logged last, e.g. "nothing to delete".
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
	// The deletion run, when one ran.
	Outcome   string `json:"outcome,omitempty"`
	Completed int    `json:"completed"`
	Failed    int    `json:"failed"`
	Skipped   int    `json:"skipped"`
	Aborted   int    `json:"aborted"`
	Recovered int64  `json:"recovered"`
	AuditLog  string `json:"audit_log,omitempty"`
}
