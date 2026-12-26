package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/report"
)

func inventoryCmd(_ *flag.FlagSet) func(context.Context, *env) error {
	return func(ctx context.Context, e *env) error {
		inv, err := e.svc.Inventory.Collect(ctx)
		if err != nil {
			return err
		}
		printWarnings(e, inv.Warnings)
		return writeJSON(e.stdout, inv)
	}
}

func reportCmd(fs *flag.FlagSet) func(context.Context, *env) error {
	summary := fs.Bool("summary", false, "print the short summary instead of the full explorer view")

	return func(ctx context.Context, e *env) error {
		inv, err := e.svc.Inventory.Collect(ctx)
		if err != nil {
			return err
		}
		r := report.Summarize(inv, measuredLogRates(e, inv))
		printWarnings(e, r.Warnings)
		if e.json {
			return writeJSON(e.stdout, r)
		}

		var b strings.Builder
		if *summary {
			writeSummary(&b, r)
		} else {
			p := e.svc.GC.Policy()
			heat, err := p.HeatTiers(inv)
			if err != nil {
				return err
			}
			writeExplorer(&b, r, e.svc.ConfigSource, explorerExtras{
				largeLayers: e.svc.Recommend.LargeLayers(inv),
				stages:      cacheTotals(inv.BuildCache, p.CacheStages(inv.BuildCache, inv.CollectedAt)),
				heat:        heat,
			})
		}
		_, err = io.WriteString(e.stdout, b.String())
		return err
	}
}

func printWarnings(e *env, ws []string) {
	for _, w := range ws {
		fmt.Fprintf(e.stderr, "orca: warning: %s\n", w)
	}
}

const rule = "──────────────────────────────────────────────"

// explorerExtras are the explorer rows computed outside the report module.
type explorerExtras struct {
	largeLayers int            // orca recommend
	stages      []cacheTotal   // orca cache
	heat        []gc.HeatTotal // the heat model
}

func writeExplorer(w io.Writer, r report.Report, configSource string, x explorerExtras) {
	fmt.Fprintf(w, "ORCA\nDocker Storage Explorer\n%s\n", rule)

	section(w, "HOST")
	row(w, "Docker", "%s (API %s)", r.Host.ServerVersion, r.Host.APIVersion)
	row(w, "Driver", "%s", r.Host.StorageDriver)
	row(w, "Data root", "%s", r.Host.DataRoot)
	row(w, "Disk usage", "%s", diskLine(r))
	row(w, "Config", "%s", orDefault(configSource, "built-in defaults"))

	section(w, "IMAGES")
	row(w, "Total", "%d (%d tagged, %d dangling, %d intermediate)",
		r.Images.Total, r.Images.Tagged, r.Images.Dangling, r.Images.Intermediate)
	row(w, "Used", "%d", r.Images.Used)
	row(w, "Size", "%s", size(r.Images.Size))
	row(w, "Reclaimable", "at least %s", size(r.Images.ReclaimableAtLeast))

	section(w, "LAYERS")
	row(w, "Total", "%d", r.Layers.Total)
	row(w, "Shared", "%d", r.Layers.Shared)
	row(w, "Unique", "%d", r.Layers.Unique)

	section(w, "CONTAINERS")
	row(w, "Running", "%d", r.Containers.Running)
	row(w, "Stopped", "%d", r.Containers.Stopped)
	row(w, "Writable", "%s", size(r.Containers.Writable))
	row(w, "Reclaimable", "%s", size(r.Containers.Reclaimable))
	if x.largeLayers > 0 {
		row(w, "Large writable", "%d (orca recommend)", x.largeLayers)
	}

	section(w, "VOLUMES")
	row(w, "Total", "%d", r.Volumes.Total)
	row(w, "Referenced", "%d", r.Volumes.Referenced)
	row(w, "Protected", "%d", r.Volumes.Protected)
	row(w, "Candidates", "%d", r.Volumes.Candidate)
	row(w, "Needs review", "%d (unused named volumes)", r.Volumes.Unreferenced)
	row(w, "Size", "%s", size(r.Volumes.Size))
	row(w, "Reclaimable", "%s (+%s needs review)", size(r.Volumes.CandidateSize), size(r.Volumes.ReviewSize))
	if len(r.Volumes.ByType) > 0 {
		parts := make([]string, len(r.Volumes.ByType))
		for i, t := range r.Volumes.ByType {
			parts[i] = fmt.Sprintf("%d %s", t.Count, t.Type)
		}
		row(w, "By type", "%s (orca volumes)", strings.Join(parts, ", "))
	}

	section(w, "BUILD CACHE")
	row(w, "Entries", "%d", r.BuildCache.Entries)
	row(w, "Size", "%s", size(r.BuildCache.Size))
	row(w, "Reclaimable", "%s", size(r.BuildCache.Reclaimable))
	if len(x.stages) > 0 {
		parts := make([]string, len(x.stages))
		for i, s := range x.stages {
			parts[i] = fmt.Sprintf("%d %s (%s)", s.Count, s.Name, size(s.Size))
		}
		row(w, "Lifecycle", "%s (orca cache)", strings.Join(parts, ", "))
	}

	section(w, "LOGS")
	row(w, "Total", "%s", logsLine(r.Logs))
	row(w, "Unlimited growth", "%d of %d containers", r.Logs.Unlimited, r.Logs.Count)
	row(w, "Large", "%d", r.Logs.Large)
	if r.Logs.Projected30 > 0 {
		row(w, "In 30 days", "%s for the unlimited logs, at their measured or average growth (orca logs)", size(r.Logs.Projected30))
	}

	if len(x.heat) > 0 {
		section(w, "USAGE")
		parts := make([]string, len(x.heat))
		for i, h := range x.heat {
			parts[i] = fmt.Sprintf("%d %s", h.Count, h.Tier)
		}
		row(w, "By heat", "%s (containers, images, volumes, build cache)", strings.Join(parts, ", "))
	}

	section(w, "POTENTIAL RECOVERY")
	writeRecovery(w, r.Recovery)
}

func writeSummary(w io.Writer, r report.Report) {
	fmt.Fprintf(w, "ORCA STORAGE REPORT\n%s\n", rule[:25*len("─")])

	section(w, "Filesystem")
	if d := r.Disk; d != nil {
		row(w, "Used", "%s / %s", size(d.UsedBytes), size(d.TotalBytes))
		row(w, "Usage", "%.1f%%", d.UsedPercent)
		row(w, "Pressure", "%s", d.Level)
	} else {
		row(w, "Usage", "not measured")
	}

	section(w, "Docker")
	row(w, "Images", "%s", size(r.Images.Size))
	row(w, "Containers", "%s", size(r.Containers.Writable))
	row(w, "Volumes", "%s", size(r.Volumes.Size))
	row(w, "Cache", "%s", size(r.BuildCache.Size))
	row(w, "Logs", "%s", logsLine(r.Logs))

	section(w, "Potential reclaim")
	writeRecovery(w, r.Recovery)
}

func writeRecovery(w io.Writer, rec report.Recovery) {
	row(w, "Images", "at least %s", size(rec.Images))
	row(w, "Containers", "%s", size(rec.Containers))
	row(w, "Volumes", "%s", size(rec.Volumes))
	row(w, "Build cache", "%s", size(rec.BuildCache))
	fmt.Fprintln(w)
	row(w, "TOTAL", "at least %s", size(rec.Total))
}

func section(w io.Writer, title string) {
	fmt.Fprintf(w, "\n%s\n", title)
}

func row(w io.Writer, label, format string, args ...any) {
	fmt.Fprintf(w, "  %-18s"+format+"\n", append([]any{label + ":"}, args...)...)
}

func diskLine(r report.Report) string {
	d := r.Disk
	if d == nil {
		return "not measured"
	}
	return fmt.Sprintf("%.1f%% of %s (%s free), pressure %s",
		d.UsedPercent, size(d.TotalBytes), size(d.AvailBytes), d.Level)
}

func logsLine(l report.Logs) string {
	switch {
	case l.Count == 0:
		return size(0)
	case l.Measured == 0:
		return "not measured (run as root)"
	case l.Measured < l.Count:
		return fmt.Sprintf("%s (%d of %d measured)", size(l.Total), l.Measured, l.Count)
	default:
		return size(l.Total)
	}
}

func orDefault(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}
