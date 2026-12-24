// Package scheduler runs garbage collection on its own (S3-022): at a time
// of day, of the week, or when the disk is under pressure. It is the only
// path that deletes without a person confirming, so it deletes only what
// its safety level allows (Level 1 by default: SAFE candidates), never
// PROTECTED or EXTERNAL ones, within gc.max_deletion, stopping at the
// first failure, never on top of a run that did not finish.
package scheduler

import (
	"context"
	"fmt"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// Mode is when the scheduler runs GC.
type Mode string

const (
	Daily        Mode = "daily"         // every day at At
	Weekly       Mode = "weekly"        // every Day at At
	DiskPressure Mode = "disk-pressure" // every Interval, if the disk is at WARNING or above
)

// Level is the safety level of automatic runs: how much they may delete.
// Levels 3 (aggressive cleanup) and 4 (experimental) are not defined yet.
type Level int

const (
	AnalysisOnly   Level = 0 // plan and log, delete nothing
	SafeOnly       Level = 1 // SAFE candidates: the default
	PolicyApproved Level = 2 // also REVIEW candidates the deletion policy allows
)

// Allows reports whether an automatic run at level l may delete a
// candidate of class c.
func (l Level) Allows(c gc.Class) bool {
	switch l {
	case SafeOnly:
		return c == gc.Safe
	case PolicyApproved:
		return c == gc.Safe || c == gc.Review
	}
	return false
}

// Clock is a time of day.
type Clock struct{ Hour, Minute int }

// ParseClock reads "HH:MM" (24-hour).
func ParseClock(s string) (Clock, error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return Clock{}, fmt.Errorf("%q is not a time of day (HH:MM, e.g. 03:00)", s)
	}
	return Clock{t.Hour(), t.Minute()}, nil
}

func (c Clock) String() string { return fmt.Sprintf("%02d:%02d", c.Hour, c.Minute) }

// Config is the scheduler section of the configuration.
type Config struct {
	// Enabled must be set for orca daemon to start: it replaces the typed
	// confirmation of orca gc --execute.
	Enabled  bool
	Level    Level
	Mode     Mode
	At       Clock         // daily, weekly: local time
	Day      time.Weekday  // weekly
	Interval time.Duration // disk-pressure: how often the disk is checked
}

// Default is disabled; once enabled, Level 1, daily at 03:00.
var Default = Config{Level: SafeOnly, Mode: Daily, At: Clock{3, 0}, Day: time.Sunday, Interval: 15 * time.Minute}

// Next is when GC is due after t (local time for daily and weekly). Days
// are added on the calendar, so a daylight-saving change keeps the time of
// day.
func (c Config) Next(t time.Time) time.Time {
	if c.Mode == DiskPressure {
		return t.Add(c.Interval)
	}
	t = t.Local()
	next := time.Date(t.Year(), t.Month(), t.Day(), c.At.Hour, c.At.Minute, 0, 0, time.Local)
	for !next.After(t) || c.Mode == Weekly && next.Weekday() != c.Day {
		next = time.Date(next.Year(), next.Month(), next.Day()+1, c.At.Hour, c.At.Minute, 0, 0, time.Local)
	}
	return next
}

// maxNap bounds one wait, so the wall clock is read again at least every
// minute: a machine that slept past a due time runs GC when it wakes.
const maxNap = time.Minute

// Run calls cycle whenever GC is due, until ctx is done: at once in
// disk-pressure mode, else at the first due time. now and sleep are the
// clock (sleep returns false if ctx ended first). A cycle that ends the
// daemon (ErrNoDisk) is returned; other cycle errors were logged by it.
func Run(ctx context.Context, c Config, now func() time.Time, sleep func(context.Context, time.Duration) bool,
	cycle func(ctx context.Context) error, next func(at time.Time)) error {
	due := now()
	if c.Mode != DiskPressure {
		due = c.Next(due)
	}
	for {
		next(due)
		for t := now(); t.Before(due); t = now() {
			if !sleep(ctx, min(due.Sub(t), maxNap)) {
				return nil
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		if err := cycle(ctx); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		due = c.Next(now())
	}
}

// Sleep waits d, or until ctx is done: false then.
func Sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
