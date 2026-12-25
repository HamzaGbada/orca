package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/HamzaGbada/orca/internal/modules/accounting"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
)

// projectsCmd is orca projects (07 §1, step 92): storage and reclaimable
// space per project, counted as project_accounting says; with a name, one
// project's storage and resources; with --budgets, the projects against
// their budgets (07 §2, step 93).
func projectsCmd(fs *flag.FlagSet) func(context.Context, *env) error {
	order := projectSort.register(fs)
	budgets := fs.Bool("budgets", false, "compare projects with their budgets (projects.<name>.max_storage), the most over budget first")
	return func(ctx context.Context, e *env) error {
		if err := projectSort.check(order); err != nil {
			return err
		}
		if *budgets && len(e.args) == 1 {
			return usageError{"orca projects: --budgets lists every budget; leave out <project>"}
		}
		a, err := e.svc.GC.Analyze(ctx)
		if err != nil {
			return err
		}
		inv := a.Inventory()
		printWarnings(e, inv.Warnings)
		r := accounting.Account(inv, a.Plan.Candidates, e.svc.Accounting)
		bs := accounting.Budgets(r, e.svc.Budgets)

		if *budgets {
			if e.json {
				return writeJSON(e.stdout, bs)
			}
			writeBudgets(e.stdout, bs, r.Mode, e.svc.BudgetPriority)
			return nil
		}
		if len(e.args) == 1 {
			i := slices.IndexFunc(r.Projects, func(p accounting.Project) bool { return p.Name == e.args[0] && p.Name != accounting.NoProject })
			if i < 0 {
				return fmt.Errorf("no project %q (orca projects lists them)", e.args[0])
			}
			if e.json {
				return writeJSON(e.stdout, r.Projects[i])
			}
			var b *accounting.Budget
			if j := slices.IndexFunc(bs, func(b accounting.Budget) bool { return b.Project == e.args[0] }); j >= 0 {
				b = &bs[j]
			}
			writeProject(e.stdout, r, r.Projects[i], b, inv)
			return nil
		}

		// Named projects in the --sort order; no project stays last.
		named := slices.DeleteFunc(slices.Clone(r.Projects), func(p accounting.Project) bool { return p.Name == accounting.NoProject })
		projectSort.apply(named, order)
		if n := len(r.Projects); n > 0 && r.Projects[n-1].Name == accounting.NoProject {
			named = append(named, r.Projects[n-1])
		}
		r.Projects = named
		if e.json {
			return writeJSON(e.stdout, r)
		}
		writeProjects(e.stdout, r)
		return nil
	}
}

var projectSort = sortKeys[accounting.Project]{
	def: "size",
	keys: map[string]func(a, b accounting.Project) int{
		"size": func(a, b accounting.Project) int { return largestFirst(a.Usage.Total(), b.Usage.Total()) },
		"reclaimable": func(a, b accounting.Project) int {
			return largestFirst(a.Reclaimable.Safe+a.Reclaimable.Review, b.Reclaimable.Safe+b.Reclaimable.Review)
		},
		"name": func(a, b accounting.Project) int { return strings.Compare(a.Name, b.Name) },
	},
	tie: func(a, b accounting.Project) int { return strings.Compare(a.Name, b.Name) },
}

// projectName displays a project name, NoProject included.
func projectName(name string) string {
	if name == accounting.NoProject {
		return "(no project)"
	}
	return name
}

func writeProjects(w io.Writer, r accounting.Report) {
	t := newTable(w)
	fmt.Fprintln(t, "PROJECT\tSOURCE\tIMAGES\tCONTAINERS\tLOGS\tVOLUMES\tTOTAL\tSAFE\t+REVIEW")
	var total accounting.Usage
	var reclaim accounting.Reclaimable
	line := func(name, source string, u accounting.Usage, rc accounting.Reclaimable) {
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", name, orDash(source),
			size(u.Images), size(u.Containers), size(u.Logs), size(u.Volumes), size(u.Total()), size(rc.Safe), size(rc.Review))
		total.Images += u.Images
		total.Containers += u.Containers
		total.Logs += u.Logs
		total.Volumes += u.Volumes
		total.Unmeasured += u.Unmeasured
		reclaim.Safe += rc.Safe
		reclaim.Review += rc.Review
	}
	for _, p := range r.Projects {
		line(projectName(p.Name), string(p.Source), p.Usage, p.Reclaimable)
	}
	if r.Mode != accounting.Logical {
		line("shared", "", r.Shared, r.SharedReclaimable)
	}
	if r.UnattributedImages > 0 {
		fmt.Fprintf(t, "unattributed images\t-\t%s\t-\t-\t-\t%s\t-\t-\n", size(r.UnattributedImages), size(r.UnattributedImages))
		total.Images += r.UnattributedImages
	}
	fmt.Fprintf(t, "build cache\t-\t-\t-\t-\t-\t%s\t%s\t%s\n", size(r.BuildCache), size(r.BuildCacheReclaimable.Safe), size(r.BuildCacheReclaimable.Review))
	reclaim.Safe += r.BuildCacheReclaimable.Safe
	reclaim.Review += r.BuildCacheReclaimable.Review
	fmt.Fprintf(t, "TOTAL\t\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", size(total.Images), size(total.Containers), size(total.Logs), size(total.Volumes),
		size(total.Total()+r.BuildCache), size(reclaim.Safe), size(reclaim.Review))
	t.Flush()

	if r.Mode == accounting.SharedPool {
		writePools(w, r.Pools)
	}

	fmt.Fprintf(w, "\n%s\n", modeLine(r.Mode))
	fmt.Fprintln(w, "Images and volumes without a project label count for the projects of the containers using them;")
	fmt.Fprintln(w, "build cache belongs to no project. SAFE and +REVIEW: what the GC plan could free (at least; orca plan).")
	if total.Unmeasured > 0 {
		fmt.Fprintf(w, "%d sizes unknown: the projects' figures are lower bounds", total.Unmeasured)
		if r.UnattributedImages > 0 {
			fmt.Fprint(w, " (\"unattributed images\": image layers of unknown size, in no project)")
		}
		fmt.Fprintln(w, ".")
	}
}

// writePools lists shared storage by the projects holding it, largest
// first; pools where nothing is measured are left out (orca projects --json
// has them).
func writePools(w io.Writer, pools []accounting.Pool) {
	pools = slices.DeleteFunc(slices.Clone(pools), func(p accounting.Pool) bool {
		return p.Usage.Total() == 0 && p.Reclaimable == (accounting.Reclaimable{})
	})
	if len(pools) == 0 {
		return
	}
	slices.SortStableFunc(pools, func(a, b accounting.Pool) int { return largestFirst(a.Usage.Total(), b.Usage.Total()) })
	fmt.Fprintln(w, "\nShared by")
	t := newTable(w)
	fmt.Fprintln(t, "  SIZE\tSAFE\t+REVIEW\tPROJECTS")
	for _, p := range pools {
		names := make([]string, len(p.Projects))
		for i, n := range p.Projects {
			names[i] = projectName(n)
		}
		fmt.Fprintf(t, "  %s\t%s\t%s\t%s\n", size(p.Usage.Total()), size(p.Reclaimable.Safe), size(p.Reclaimable.Review), strings.Join(names, ", "))
	}
	t.Flush()
}

func modeLine(m accounting.Mode) string {
	switch m {
	case accounting.Physical:
		return "Accounting: physical (project_accounting): each project counts what it alone holds; \"shared\" is what several hold."
	case accounting.Logical:
		return "Accounting: logical (project_accounting): what several projects hold is split equally between them."
	default:
		return "Accounting: shared-pool (project_accounting): each project counts what it alone holds; \"shared\" is what several hold (Shared by)."
	}
}

func writeProject(w io.Writer, r accounting.Report, p accounting.Project, b *accounting.Budget, inv inventory.Inventory) {
	title := "Project: " + p.Name
	if p.Source != "" {
		title += " (" + string(p.Source) + ")"
	}
	fmt.Fprintf(w, "%s\n%s\n", title, rule[:len([]rune(title))*len("─")])
	u := p.Usage
	row(w, "Images", "%s", size(u.Images))
	row(w, "Containers", "%s", size(u.Containers))
	row(w, "Logs", "%s", size(u.Logs))
	row(w, "Volumes", "%s", size(u.Volumes))
	row(w, "Total", "%s", size(u.Total()))
	row(w, "Reclaimable", "%s SAFE, %s more in REVIEW (at least)", size(p.Reclaimable.Safe), size(p.Reclaimable.Review))
	if u.Unmeasured > 0 {
		row(w, "Unknown sizes", "%d, not counted", u.Unmeasured)
	}
	if b != nil {
		row(w, "Budget", "%s, %s used (%s)", size(b.Limit), percentOf(b), budgetStatus(b))
	}
	switch r.Mode {
	case accounting.Logical:
		fmt.Fprintln(w, "\nIncludes equal shares of what it holds with other projects (logical accounting).")
	case accounting.Physical:
		fmt.Fprintln(w, "\nWhat it holds with other projects is not included (physical accounting).")
	case accounting.SharedPool:
		header := false
		for _, pool := range r.Pools {
			if !slices.Contains(pool.Projects, p.Name) || pool.Usage.Total() == 0 {
				continue
			}
			if !header {
				fmt.Fprintln(w, "\nShared with other projects (not included above)")
				header = true
			}
			var others []string
			for _, n := range pool.Projects {
				if n != p.Name {
					others = append(others, projectName(n))
				}
			}
			fmt.Fprintf(w, "  %-10s with %s\n", size(pool.Usage.Total()), strings.Join(others, ", "))
		}
	}

	ctrNames := map[string]string{}
	for _, c := range inv.Containers {
		ctrNames[c.ID] = c.Name
	}
	imgNames := map[string]string{}
	for _, img := range inv.Images {
		imgNames[img.ID] = imageName(img.Image.Image)
	}
	list := func(title string, ids []string, name func(string) string) {
		fmt.Fprintf(w, "\n%s (%d)\n", title, len(ids))
		for _, id := range ids {
			fmt.Fprintf(w, "  %s\n", name(id))
		}
	}
	list("Containers", p.Containers, func(id string) string { return ctrNames[id] + "  " + shortID(id) })
	list("Images", p.Images, func(id string) string { return imgNames[id] + "  " + shortID(id) })
	list("Volumes", p.Volumes, func(name string) string { return name })
}

// writeBudgets is orca projects --budgets: each budgeted project's usage
// against its limit. It changes nothing; whether plans rank over-budget
// projects first is gc.budget_priority.
func writeBudgets(w io.Writer, bs []accounting.Budget, mode accounting.Mode, priority bool) {
	if len(bs) == 0 {
		fmt.Fprintln(w, "No project budgets (set projects.<name>.max_storage in the configuration).")
		return
	}
	t := newTable(w)
	fmt.Fprintln(t, "PROJECT\tBUDGET\tUSED\tUSE\tSTATUS\tSAFE\t+REVIEW")
	unmeasured := 0
	for i := range bs {
		b := &bs[i]
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", b.Project, size(b.Limit), size(b.Used), percentOf(b), budgetStatus(b),
			size(b.Reclaimable.Safe), size(b.Reclaimable.Review))
		unmeasured += b.Unmeasured
	}
	t.Flush()
	fmt.Fprintf(w, "\nUsage as orca projects counts it (project_accounting: %s). SAFE and +REVIEW: what the GC plan could free of the project.\n", mode)
	if priority {
		fmt.Fprintln(w, "gc.budget_priority is on: orca plan, orca gc and orca daemon take the candidates of over-budget projects first,")
		fmt.Fprintln(w, "the most over budget first, within SAFE and within REVIEW; no class changes.")
	} else {
		fmt.Fprintln(w, "gc.budget_priority is off: budgets change no plan (with it on, the candidates of over-budget projects are taken first).")
	}
	if unmeasured > 0 {
		fmt.Fprintf(w, "%d sizes unknown: usage is a lower bound, so a project may be over budget without showing it.\n", unmeasured)
	}
}

func percentOf(b *accounting.Budget) string { return fmt.Sprintf("%.0f%%", b.Ratio*100) }

func budgetStatus(b *accounting.Budget) string {
	if b.Over() {
		return "over budget"
	}
	return "within budget"
}
