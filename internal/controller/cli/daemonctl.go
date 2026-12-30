package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/control"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// daemonStatusCmd is orca daemon status: the running daemon's state, asked
// on its control socket. Docker is not connected to.
func daemonStatusCmd(*flag.FlagSet) func(context.Context, *env) error {
	return func(ctx context.Context, e *env) error {
		st, err := e.svc.Control.Status(ctx)
		if err != nil {
			return err
		}
		if e.json {
			return writeJSON(e.stdout, st)
		}
		writeDaemonStatus(e.stdout, st, time.Now())
		return nil
	}
}

// daemonRunCmd is orca daemon run: a cycle now, as a scheduled one; it
// returns once the cycle has started.
func daemonRunCmd(*flag.FlagSet) func(context.Context, *env) error {
	return func(ctx context.Context, e *env) error {
		if err := e.svc.Control.Run(ctx); err != nil {
			return err
		}
		if e.json {
			return writeJSON(e.stdout, map[string]bool{"started": true})
		}
		fmt.Fprintln(e.stdout, "orca daemon: a cycle started, as a scheduled one would (its safety level and limits). orca daemon status shows its result.")
		return nil
	}
}

func writeDaemonStatus(w io.Writer, st control.Status, now time.Time) {
	at := func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }
	fmt.Fprintf(w, "ORCA DAEMON: running since %s (%s), pid %d, version %s\n", at(st.StartedAt), duration.Approx(now.Sub(st.StartedAt)), st.PID, st.Version)
	fmt.Fprintf(w, "Schedule:    %s, safety level %d\n", st.Schedule, st.SafetyLevel)
	fmt.Fprintf(w, "Limits:      %d objects, %s per cycle\n", st.MaxObjects, st.MaxRunTime)
	if st.Next != nil {
		label := "Next GC:   "
		if st.Mode == "disk-pressure" {
			label = "Next check:"
		}
		when := "due now" // a cycle at that time is running, or about to
		if st.Next.After(now) {
			when = "in " + duration.Approx(st.Next.Sub(now))
		}
		fmt.Fprintf(w, "%s  %s (%s)\n", label, at(*st.Next), when)
	}
	if st.Running != nil {
		fmt.Fprintf(w, "Now:         a cycle is running, since %s (%s)\n", at(*st.Running), duration.Approx(now.Sub(*st.Running)))
	} else {
		fmt.Fprintln(w, "Now:         idle")
	}
	fmt.Fprintf(w, "Cycles:      %d since start\n", st.Cycles)
	if l := st.Last; l != nil {
		fmt.Fprintf(w, "Last cycle:  %s, %s (took %s)\n", at(l.StartedAt), l.Trigger, duration.Approx(l.EndedAt.Sub(l.StartedAt)))
		result := l.Result
		if l.Outcome != "" {
			result += fmt.Sprintf(": %s, %d deleted, %d failed, %d skipped, %d aborted, %s recovered",
				l.Outcome, l.Completed, l.Failed, l.Skipped, l.Aborted, size(l.Recovered))
		}
		fmt.Fprintf(w, "             %s\n", result)
		if l.Error != "" {
			fmt.Fprintf(w, "             error: %s\n", l.Error)
		}
		if l.AuditLog != "" {
			fmt.Fprintf(w, "             audit log: %s\n", l.AuditLog)
		}
	}
	fmt.Fprintf(w, "Socket:      %s\n", st.Socket)
}
