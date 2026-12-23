package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// gcCmd runs garbage collection in one of four modes. Only --interactive and
// --execute delete, and only after a confirmation typed on a terminal.
func gcCmd(fs *flag.FlagSet) func(context.Context, *env) error {
	dryRun := fs.Bool("dry-run", false, "show the GC plan without changing anything (same as orca plan)")
	interactive := fs.Bool("interactive", false, "ask about each candidate of the deletion set, then delete the ones you approve")
	plan := fs.Bool("plan", false, "write the deletion set to a plan file (gc-plan-<time>.json) to review, then run with --execute")
	execute := fs.String("execute", "", "delete the deletion set of a plan `file` written by --plan, after you confirm")
	details := fs.Bool("details", false, "list every candidate with its score and main reason (--dry-run, --plan)")
	goal := goalFlags(fs)
	return func(ctx context.Context, e *env) error {
		modes := 0
		for _, on := range []bool{*dryRun, *interactive, *plan, *execute != ""} {
			if on {
				modes++
			}
		}
		if modes != 1 {
			return usageError{"choose one of --dry-run, --interactive, --plan or --execute <file>"}
		}
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		switch {
		case *dryRun:
			return runPlan(ctx, e, *details, goal)
		case *plan:
			return runGCPlan(ctx, e, *details, goal)
		case set["details"]:
			return usageError{"--details applies to --dry-run and --plan"}
		case *interactive:
			return runInteractive(ctx, e, goal)
		case set["all"] || set["free"] || set["include-review"]:
			return usageError{"the plan file fixes the deletion set: --all, --free and --include-review apply when it is made (orca gc --plan)"}
		}
		return runExecute(ctx, e, *execute)
	}
}

// runGCPlan writes the deletion set to a new plan file in the current
// directory, and shows the plan.
func runGCPlan(ctx context.Context, e *env, details bool, goalOf func() (gc.Goal, error)) error {
	p, err := selectPlan(ctx, e, goalOf)
	if err != nil {
		return err
	}
	if err := showPlan(e, p, details); err != nil {
		return err
	}
	if len(p.Selection.Candidates) == 0 {
		fmt.Fprintln(e.stderr, "The deletion set is empty: no plan file written.")
		return nil
	}
	name, err := savePlan(p)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.stderr, "Plan written to %s. Review it, then delete with: orca gc --execute %s\n", name, name)
	return nil
}

// savePlan writes the plan to a new gc-plan-<time>.json in the current
// directory, never overwriting a file, and returns its name.
func savePlan(p gc.Plan) (string, error) {
	name := "gc-plan-" + p.GeneratedAt.Local().Format("2006-01-02-150405") + ".json"
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if err := p.WriteJSON(f); err != nil {
		f.Close()
		return "", err
	}
	return name, f.Close()
}

// runExecute deletes the deletion set of a plan file, after the user types
// the confirmation phrase.
func runExecute(ctx context.Context, e *env, path string) error {
	if !e.terminal {
		return errors.New("--execute asks for a typed confirmation, so it needs a terminal: nothing was deleted")
	}
	p, err := readPlanFile(path)
	if err != nil {
		return err
	}
	if p.Selection == nil {
		return fmt.Errorf("%s has no deletion set: write one with orca gc --plan", path)
	}
	if len(p.Selection.Candidates) == 0 {
		fmt.Fprintln(e.stderr, "The plan's deletion set is empty: nothing to delete.")
		return nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	ex, err := e.svc.NewExecutor(ctx, executor.Origin{Version: Version, Mode: "execute", PlanFile: abs})
	if err != nil {
		return err
	}
	if err := ex.Check(ctx, p); err != nil {
		return fmt.Errorf("refusing to execute %s: %w", path, err)
	}

	w := e.stderr
	fmt.Fprintf(w, "Plan %s, made %s on %s:\n", path, p.GeneratedAt.Local().Format("2006-01-02 15:04"), p.Daemon.Address)
	writeDeletionList(w, p)
	fmt.Fprintln(w, "Each resource is checked again right before its removal; what changed since the plan is skipped.")
	phrase := "DELETE " + size(p.Selection.Recovered)
	answer, err := ask(ctx, e, fmt.Sprintf("Type %q to delete them, anything else to cancel: ", phrase))
	if err != nil {
		return err
	}
	if answer != phrase {
		fmt.Fprintln(w, "Cancelled: nothing was deleted.")
		return nil
	}
	return runDeletion(ctx, e, ex, p)
}

// runInteractive asks about each candidate of the deletion set, then
// deletes the approved ones in one run.
func runInteractive(ctx context.Context, e *env, goalOf func() (gc.Goal, error)) error {
	if !e.terminal {
		return errors.New("--interactive asks before deleting, so it needs a terminal: nothing was deleted")
	}
	p, err := selectPlan(ctx, e, goalOf)
	if err != nil {
		return err
	}
	return interactive(ctx, e, p)
}

func interactive(ctx context.Context, e *env, p gc.Plan) error {
	w, s := e.stderr, p.Selection
	if len(s.Candidates) == 0 {
		fmt.Fprintln(w, "The deletion set is empty: nothing to delete.")
		if s.Note != "" {
			fmt.Fprintln(w, s.Note)
		}
		return nil
	}
	byID := make(map[string]gc.Candidate, len(p.Candidates))
	for _, c := range p.Candidates {
		byID[c.ID] = c
	}
	fmt.Fprintf(w, "%d candidates to delete, freeing %s. Nothing is deleted until you have answered for all of them.\n",
		len(s.Candidates), atLeast(s.Recovered, s.RecoveredExact))
	kept := map[string]bool{}
	var approved []string
	for i, id := range s.Candidates {
		c := byID[id]
		fmt.Fprintf(w, "\nCandidate %d of %d\n%s\n", i+1, len(s.Candidates), rule)
		fmt.Fprintf(w, "Type:   %s\nName:   %s\nSize:   %s\nScore:  %.1f\nReason: %s\n",
			typeNames[c.Type][0], c.Name, size(c.ReclaimableSize), c.Score, c.Summary)
		if dep := keptFirst(c, kept); dep != "" {
			d := byID[dep]
			fmt.Fprintf(w, "Kept: %s %s must be removed first, and you keep it.\n", typeNames[d.Type][0], d.Name)
			kept[id] = true
			continue
		}
		answer, err := ask(ctx, e, "Delete? [y/N] ")
		if err != nil {
			return err
		}
		if yes(answer) {
			approved = append(approved, id)
		} else {
			kept[id] = true
		}
	}
	if len(approved) == 0 {
		fmt.Fprintln(w, "\nNothing approved: nothing was deleted.")
		return nil
	}
	sub := p.Subset(approved)
	fmt.Fprintln(w)
	answer, err := ask(ctx, e, fmt.Sprintf("Delete the %d approved resources, freeing %s? [y/N] ", len(approved), atLeast(sub.Selection.Recovered, false)))
	if err != nil {
		return err
	}
	if !yes(answer) {
		fmt.Fprintln(w, "Cancelled: nothing was deleted.")
		return nil
	}
	ex, err := e.svc.NewExecutor(ctx, executor.Origin{Version: Version, Mode: "interactive"})
	if err != nil {
		return err
	}
	return runDeletion(ctx, e, ex, sub)
}

// keptFirst returns a candidate that must be removed before c and is kept.
func keptFirst(c gc.Candidate, kept map[string]bool) string {
	for _, dep := range c.RemoveFirst {
		if kept[dep] {
			return dep
		}
	}
	return ""
}

// isTerminal reports whether r is a terminal. A variable for tests.
var isTerminal = func(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func yes(answer string) bool {
	return strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes")
}

// ask writes the prompt to stderr and reads one line. It returns as soon
// as ctx is cancelled (Ctrl-C), even while waiting for the line.
func ask(ctx context.Context, e *env, prompt string) (string, error) {
	fmt.Fprint(e.stderr, prompt)
	line := make(chan string, 1)
	go func() {
		s, _ := e.in.ReadString('\n') // at end of input: what was read, maybe ""
		line <- s
	}()
	select {
	case s := <-line:
		return strings.TrimSpace(s), nil
	case <-ctx.Done():
		fmt.Fprintln(e.stderr)
		return "", ctx.Err()
	}
}

// writeDeletionList lists the deletion set in deletion order.
func writeDeletionList(w io.Writer, p gc.Plan) {
	byID := make(map[string]gc.Candidate, len(p.Candidates))
	for _, c := range p.Candidates {
		byID[c.ID] = c
	}
	t := newTable(w)
	for i, id := range p.Selection.Candidates {
		c := byID[id]
		fmt.Fprintf(t, "  %d\t%s\t%s\t%s\t%s\n", i+1, typeNames[c.Type][0], c.Name, size(c.ReclaimableSize), c.Summary)
	}
	t.Flush()
	fmt.Fprintf(w, "  %d to delete, freeing %s.\n", len(p.Selection.Candidates), atLeast(p.Selection.Recovered, p.Selection.RecoveredExact))
}

// runDeletion runs the executor and reports every operation and where the
// audit log is. A failed removal or audit log makes the command fail; an
// interrupted run exits as interrupted.
func runDeletion(ctx context.Context, e *env, ex Executor, p gc.Plan) error {
	ops, runErr := ex.Run(ctx, p)
	if ops == nil {
		return runErr
	}
	if e.json {
		if err := writeJSON(e.stdout, ops); err != nil {
			return err
		}
	} else {
		writeOperations(e.stdout, ops)
	}
	fmt.Fprintf(e.stderr, "Audit log: %s\n", ex.Log())
	if runErr != nil {
		return runErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	failed := 0
	for _, op := range ops {
		if op.Status == executor.Failed {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d removals failed", failed, len(ops))
	}
	return nil
}

func writeOperations(w io.Writer, ops []executor.Operation) {
	t := newTable(w)
	fmt.Fprintln(t, "STATUS\tTYPE\tNAME\tRESULT")
	count := map[executor.Status]int{}
	var freed int64
	unmeasured := 0
	for _, op := range ops {
		count[op.Status]++
		result := op.Reason
		switch {
		case op.Error != "":
			result = op.Error
		case op.Status == executor.Completed && op.Freed != nil:
			freed += *op.Freed
			result = fmt.Sprintf("freed %s (%s)", size(*op.Freed), op.FreedFrom)
		case op.Status == executor.Completed:
			unmeasured++
			result = "removed; freed space not measured"
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", op.Status, typeNames[op.ResourceType][0], op.Name, result)
	}
	t.Flush()
	line := fmt.Sprintf("\nRemoved %d of %d, freed %s", count[executor.Completed], len(ops), size(freed))
	if unmeasured > 0 {
		line += fmt.Sprintf(" (not measured for %d)", unmeasured)
	}
	for _, st := range []executor.Status{executor.Skipped, executor.Failed, executor.Aborted} {
		if count[st] > 0 {
			line += fmt.Sprintf("; %d %s", count[st], strings.ToLower(string(st)))
		}
	}
	fmt.Fprintln(w, line+".")
}
