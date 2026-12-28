// Package scheduler runs garbage collection on its own (S3-022): at a time
// of day, of the week, at an interval, or when the disk is under pressure.
// It is the only path that deletes without a person confirming, so it
// deletes only what its safety level allows (Level 1 by default: SAFE
// candidates), never PROTECTED or EXTERNAL ones, within gc.max_deletion,
// MaxObjects and MaxRunTime, stopping at the first failure, never on top
// of a run that did not finish.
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
	Interval     Mode = "interval"      // every Interval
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
	Interval time.Duration // disk-pressure: how often the disk is checked; interval: how often GC runs
	// MaxObjects caps the candidates one cycle deletes; the rest wait for
	// the next cycle.
	MaxObjects int
	// MaxRunTime caps how long one cycle's run goes on: what has not
	// started by then waits for the next cycle.
	MaxRunTime time.Duration
}

// Default is disabled; once enabled, Level 1, daily at 03:00, at most 100
// objects and 30 minutes a cycle.
var Default = Config{Level: SafeOnly, Mode: Daily, At: Clock{3, 0}, Day: time.Sunday, Interval: 15 * time.Minute,
	MaxObjects: 100, MaxRunTime: 30 * time.Minute}

// everyInterval reports whether GC is due every Interval (from the end of
// the last cycle, the first at start) rather than at a time of day.
func (c Config) everyInterval() bool { return c.Mode == DiskPressure || c.Mode == Interval }

// Next is when GC is due after t (local time for daily and weekly). Days
// are added on the calendar, so a daylight-saving change keeps the time of
// day.
func (c Config) Next(t time.Time) time.Time {
	if c.everyInterval() {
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

// EarlyGap is the least time between the end of a cycle and an early
// disk check.
const EarlyGap = time.Minute

// Nap is how a wait ended.
type Nap int

const (
	Slept     Nap = iota // the time passed
	Woken                // wake fired
	Cancelled            // ctx ended
)

// Run calls cycle whenever GC is due, until ctx is done: at once in
// disk-pressure and interval modes, else at the first due time. now and sleep are the
// clock. In disk-pressure mode, wake (nil: never) asks for an early disk
// check, EarlyGap after the last cycle at the earliest; in the other
// modes it is ignored: GC runs at its times only. A cycle that ends the
// daemon (ErrNoDisk) is returned; other cycle errors were logged by it.
func Run(ctx context.Context, c Config, now func() time.Time, sleep func(context.Context, time.Duration, <-chan struct{}) Nap,
	wake <-chan struct{}, cycle func(ctx context.Context) error, next func(at time.Time)) error {
	due := now()
	if !c.everyInterval() {
		due = c.Next(due)
	}
	var last time.Time // the end of the last cycle
	for {
		next(due)
		for t := now(); t.Before(due); t = now() {
			switch sleep(ctx, min(due.Sub(t), maxNap), wake) {
			case Cancelled:
				return nil
			case Woken:
				early := last.Add(EarlyGap)
				if t := now(); t.After(early) {
					early = t
				}
				if c.Mode == DiskPressure && early.Before(due) {
					due = early
					next(due)
				}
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
		last = now()
		due = c.Next(last)
	}
}

// Sleep waits d, until wake fires, or until ctx is done.
func Sleep(ctx context.Context, d time.Duration, wake <-chan struct{}) Nap {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return Slept
	case <-wake:
		return Woken
	case <-ctx.Done():
		return Cancelled
	}
}
