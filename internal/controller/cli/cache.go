package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"
	"sort"

	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/shared/duration"
)

// cacheRecord is one build cache record as orca cache --json writes it.
type cacheRecord struct {
	inventory.CacheEntry
	Lifecycle       gc.Stage
	LifecycleReason string
	// Priority is the category's removal order, 1 first; 0 when unlisted.
	Priority int
}

// cacheTotal sums the records of one lifecycle stage or category.
type cacheTotal struct {
	Name  string
	Count int
	Size  int64
}

func cacheCmd(_ *flag.FlagSet) func(context.Context, *env) error {
	return func(ctx context.Context, e *env) error {
		inv, err := e.svc.Inventory.Collect(ctx)
		if err != nil {
			return err
		}
		printWarnings(e, inv.Warnings)
		p := e.svc.GC.Policy()
		stages := p.CacheStages(inv.BuildCache, inv.CollectedAt)
		records := make([]cacheRecord, len(inv.BuildCache))
		for i, r := range inv.BuildCache {
			records[i] = cacheRecord{CacheEntry: r, Lifecycle: stages[r.ID].Stage, LifecycleReason: stages[r.ID].Reason, Priority: p.CachePriority(r.Type)}
		}
		// Dead first, as GC removes them; then the largest.
		sort.SliceStable(records, func(i, j int) bool {
			ri, rj := slices.Index(gc.Stages, records[i].Lifecycle), slices.Index(gc.Stages, records[j].Lifecycle)
			if ri != rj {
				return ri < rj
			}
			if records[i].Size != records[j].Size {
				return records[i].Size > records[j].Size
			}
			return records[i].ID < records[j].ID
		})
		if e.json {
			return writeJSON(e.stdout, records)
		}

		w := newTable(e.stdout)
		fmt.Fprintln(w, "ID\tTYPE\tLIFECYCLE\tSIZE\tUSES\tLAST USED\tPARENTS\tREASON")
		for _, r := range records {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\t%d\t%s\n", shortID(r.ID), r.Type, r.Lifecycle, size(r.Size),
				r.UsageCount, ago(r.LastUsedAt), len(r.Parents), r.LifecycleReason)
		}
		if err := w.Flush(); err != nil {
			return err
		}
		writeCacheTotals(e.stderr, p, inv.BuildCache, stages)
		return nil
	}
}

// cacheTotals sums records by lifecycle stage, in gc.Stages order; stages
// without records are left out.
func cacheTotals(records []inventory.CacheEntry, stages map[string]gc.Lifecycle) []cacheTotal {
	var out []cacheTotal
	for _, s := range gc.Stages {
		t := cacheTotal{Name: string(s)}
		for _, r := range records {
			if stages[r.ID].Stage == s {
				t.Count++
				t.Size += r.Size
			}
		}
		if t.Count > 0 {
			out = append(out, t)
		}
	}
	return out
}

// writeCacheTotals is the summary of orca cache: totals per lifecycle
// stage, then per category with its priority and retention.
func writeCacheTotals(w io.Writer, p gc.Policy, records []inventory.CacheEntry, stages map[string]gc.Lifecycle) {
	if len(records) == 0 {
		fmt.Fprintln(w, "No build cache records.")
		return
	}
	t := newTable(w)
	fmt.Fprintln(t, "LIFECYCLE\tRECORDS\tSIZE")
	for _, s := range cacheTotals(records, stages) {
		fmt.Fprintf(t, "%s\t%d\t%s\n", s.Name, s.Count, size(s.Size))
	}
	byCat := map[string]*cacheTotal{}
	var cats []string
	for _, r := range records {
		if byCat[r.Type] == nil {
			byCat[r.Type] = &cacheTotal{Name: r.Type}
			cats = append(cats, r.Type)
		}
		byCat[r.Type].Count++
		byCat[r.Type].Size += r.Size
	}
	// Removal order: by priority, unlisted (0) last.
	sort.Slice(cats, func(i, j int) bool {
		pi, pj := p.CachePriority(cats[i]), p.CachePriority(cats[j])
		if (pi == 0) != (pj == 0) {
			return pj == 0
		}
		if pi != pj {
			return pi < pj
		}
		return cats[i] < cats[j]
	})
	fmt.Fprintln(t, "\nCATEGORY\tRECORDS\tSIZE\tPRIORITY\tRETENTION")
	for _, c := range cats {
		prio := "last"
		if n := p.CachePriority(c); n > 0 {
			prio = fmt.Sprint(n)
		}
		fmt.Fprintf(t, "%s\t%d\t%s\t%s\t%s\n", c, byCat[c].Count, size(byCat[c].Size), prio, duration.Format(p.CacheRetention(c)))
	}
	t.Flush()
	fmt.Fprintf(w, "Dead: not used for %s, or outside retention and never reused. Priority 1 is removed first.\n", duration.Format(p.BuildCacheDeadAfter))
}
