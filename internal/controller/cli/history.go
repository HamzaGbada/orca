package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/telemetry"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// historyCmd is orca history (07 §10, step 104): storage growth and usage
// over a window, from the telemetry orca daemon records.
func historyCmd(fs *flag.FlagSet) func(context.Context, *env) error {
	days := fs.Int("days", 30, "the window: the last N days")

	return func(ctx context.Context, e *env) error {
		if *days < 1 {
			return errors.New("--days must be at least 1")
		}
		info, err := e.svc.Discovery.Daemon(ctx)
		if err != nil {
			return err
		}
		now := info.SystemTime
		if now.IsZero() {
			now = time.Now()
		}
		since := now.Add(-time.Duration(*days) * duration.Day)
		snaps, err := telemetry.ReadSnapshots(e.svc.TelemetryStore, info.ID, since)
		if err != nil {
			return err
		}
		uses, err := telemetry.ReadUses(e.svc.TelemetryStore, info.ID, since)
		if err != nil {
			return err
		}
		s := telemetry.Summarize(snaps, uses)
		if e.json {
			return writeJSON(e.stdout, s)
		}
		return writeHistory(e.stdout, s, *days, e.svc.Telemetry.Enabled)
	}
}

// historyRows is how many growing volumes and logs, and used resources,
// the text shows (--json has them all).
const historyRows = 10

func writeHistory(w io.Writer, s telemetry.Summary, days int, enabled bool) error {
	fmt.Fprintf(w, "ORCA HISTORY: last %d days\n", days)
	if s.Snapshots == 0 && len(s.Uses) == 0 {
		fmt.Fprintln(w, "\nNo telemetry recorded on this Docker daemon in that time.")
		if enabled {
			fmt.Fprintln(w, "orca daemon records it while it runs (telemetry.enabled is true).")
		} else {
			fmt.Fprintln(w, "Telemetry is off: set telemetry.enabled: true and run orca daemon (see configs/example.yaml).")
		}
		return nil
	}
	if s.Snapshots > 0 {
		fmt.Fprintf(w, "%d snapshots, %s to %s\n", s.Snapshots, s.From.Local().Format("2006-01-02 15:04"), s.To.Local().Format("2006-01-02 15:04"))
		span := s.To.Sub(s.From)
		fmt.Fprintln(w)
		t := newTable(w)
		fmt.Fprintln(t, "STORAGE\tTHEN\tNOW\tCHANGE\tPER DAY")
		for _, r := range []struct {
			name      string
			then, now int64
		}{
			{"Disk used", s.First.DiskUsed, s.Last.DiskUsed},
			{"Images", s.First.Images, s.Last.Images},
			{"Containers", s.First.Containers, s.Last.Containers},
			{"Volumes", s.First.Volumes, s.Last.Volumes},
			{"Build cache", s.First.BuildCache, s.Last.BuildCache},
			{"Logs", s.First.Logs, s.Last.Logs},
		} {
			if r.then < 0 || r.now < 0 {
				fmt.Fprintf(t, "%s\t%s\t%s\t-\t-\n", r.name, sizeOrDash(r.then), sizeOrDash(r.now))
				continue
			}
			fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\n", r.name, size(r.then), size(r.now), signed(r.now-r.then), perDay(r.now-r.then, span))
		}
		if err := t.Flush(); err != nil {
			return err
		}
		for _, g := range []struct {
			title, column string
			rows          []telemetry.Growth
		}{{"GROWING VOLUMES", "VOLUME", s.Volumes}, {"GROWING LOGS", "CONTAINER", s.Logs}} {
			if len(g.rows) == 0 {
				continue
			}
			fmt.Fprintf(w, "\n%s\n", g.title)
			t := newTable(w)
			fmt.Fprintf(t, "%s\tTHEN\tNOW\tPER DAY\n", g.column)
			for _, r := range g.rows[:min(len(g.rows), historyRows)] {
				fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", r.Name, size(r.Then), size(r.Now), signed(r.PerDay))
			}
			if err := t.Flush(); err != nil {
				return err
			}
			if n := len(g.rows) - historyRows; n > 0 {
				fmt.Fprintf(w, "and %d more (--json)\n", n)
			}
		}
	}
	if len(s.Uses) > 0 {
		fmt.Fprintln(w, "\nMOST USED (recorded runs and mounts)")
		t := newTable(w)
		fmt.Fprintln(t, "KIND\tNAME\tUSES\tEVERY\tLAST USED")
		for _, u := range s.Uses[:min(len(s.Uses), historyRows)] {
			name, every := u.Name, "-"
			switch {
			case u.Kind == "volume":
				name = u.ID
			case name == "" || name == u.ID: // run by ID
				name = shortID(u.ID)
			}
			if u.Every > 0 {
				every = "~" + duration.Approx(u.Every)
			}
			fmt.Fprintf(t, "%s\t%s\t%d\t%s\t%s\n", u.Kind, name, u.Uses, every, ago(u.Last))
		}
		if err := t.Flush(); err != nil {
			return err
		}
		if n := len(s.Uses) - historyRows; n > 0 {
			fmt.Fprintf(w, "and %d more (--json)\n", n)
		}
	}
	return nil
}

// signed is a size change: +1.2GB, -300MB, 0B.
func signed(n int64) string {
	switch {
	case n > 0:
		return "+" + size(n)
	case n < 0:
		return "-" + size(-n)
	}
	return size(0)
}

// perDay is a change over span, per day; "-" under an hour.
func perDay(change int64, span time.Duration) string {
	if span < time.Hour {
		return "-"
	}
	return signed(int64(float64(change) / span.Hours() * 24))
}

// measuredLogRates is the log growth telemetry measured on inv's daemon
// within the retention (telemetry.LogRates); nil without telemetry. A read
// error is a warning.
func measuredLogRates(e *env, inv inventory.Inventory) map[string]int64 {
	if !e.svc.Telemetry.Enabled {
		return nil
	}
	now := inv.DaemonTime
	if now.IsZero() {
		now = inv.CollectedAt
	}
	snaps, err := telemetry.ReadSnapshots(e.svc.TelemetryStore, inv.Host.ID, now.Add(-e.svc.Telemetry.Retention))
	if err != nil {
		printWarnings(e, []string{"telemetry not read: " + err.Error()})
		return nil
	}
	current := map[string]int64{}
	for _, c := range inv.Containers {
		current[c.ID] = c.Log.Size
	}
	return telemetry.LogRates(snaps, now, current)
}
