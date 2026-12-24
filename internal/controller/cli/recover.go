package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/HamzaGbada/orca/internal/modules/executor"
)

// recoverCmd is orca recover (S3-021): it reconciles the audit logs of GC
// runs that did not finish with Docker, and closes them. It never deletes
// nor resumes anything.
func recoverCmd(*flag.FlagSet) func(context.Context, *env) error {
	return func(ctx context.Context, e *env) error {
		rs, err := e.svc.Recover(ctx, Version)
		if err != nil {
			return err
		}
		failed := 0
		for _, r := range rs {
			if r.State == executor.Unreadable {
				failed++
			}
		}
		if e.json {
			if rs == nil {
				rs = []executor.Recovery{}
			}
			err = writeJSON(e.stdout, rs)
		} else {
			writeRecoveries(e.stdout, rs)
		}
		if err == nil && failed > 0 {
			err = fmt.Errorf("%d audit log(s) could not be recovered", failed)
		}
		return err
	}
}

func writeRecoveries(w io.Writer, rs []executor.Recovery) {
	if len(rs) == 0 {
		fmt.Fprintln(w, "No unfinished GC run: nothing to recover.")
		return
	}
	left := 0
	for _, r := range rs {
		switch r.State {
		case executor.Running:
			fmt.Fprintf(w, "%s: still running in another orca: left alone.\n\n", r.Log)
			continue
		case executor.Unreadable:
			fmt.Fprintf(w, "%s: not recovered: %s\n\n", r.Log, r.Error)
			continue
		}
		fmt.Fprintf(w, "%s\n  Run %s, started %s, did not finish.\n", r.Log, r.RunID, r.StartedAt.Local().Format("2006-01-02 15:04:05"))
		fmt.Fprintf(w, "  Finished before it stopped: %d operation(s).", r.Finished)
		if r.Unlisted {
			fmt.Fprint(w, " Operations that never started are not known (a log of an older orca).")
		}
		fmt.Fprintln(w)
		if len(r.Operations) > 0 {
			fmt.Fprintln(w, "  Reconciled with Docker now:")
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "    STATUS\tTYPE\tNAME\tWHY")
			for _, op := range r.Operations {
				fmt.Fprintf(tw, "    %s\t%s\t%s\t%s\n", op.Status, op.Type, op.Name, op.Why)
				if op.Status != executor.Completed {
					left++
				}
			}
			tw.Flush()
		}
		fmt.Fprintf(w, "  Result: %s (completed %d, failed %d, skipped %d, aborted %d). Recorded in the log.\n\n",
			r.Outcome, r.Completed, r.Failed, r.Skipped, r.Aborted)
	}
	fmt.Fprintln(w, "Nothing was deleted or resumed.")
	if left > 0 {
		fmt.Fprintf(w, "%d resource(s) of these runs were not removed: make a new plan to decide again (orca gc --plan).\n", left)
	}
}
