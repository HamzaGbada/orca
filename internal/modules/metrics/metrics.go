// Package metrics computes Orca's metrics (06 §45, ORCA-S3-028): what
// Docker uses, what the GC plan could reclaim, and what the deleting runs
// did. They are plain text, one "name value" per line, that people read as
// is and that tools knowing the Prometheus text format parse, with no
// server, port or other tool to install: orca metrics prints them, and
// orca daemon rewrites a file of them after each cycle.
package metrics

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/report"
)

// Classes counts something by plan class.
type Classes struct {
	Safe   int64 `json:"safe"`
	Review int64 `json:"review"`
}

// Metrics are the metrics at one time.
type Metrics struct {
	// StorageBytes is what Docker uses: image layers (each counted once),
	// container writable layers, volumes, build cache.
	StorageBytes int64 `json:"storage_bytes"`
	// StorageUsageRatio is the used fraction of the filesystem holding the
	// data root; nil when not measured (a remote daemon).
	StorageUsageRatio *float64 `json:"storage_usage_ratio,omitempty"`
	ReclaimableBytes  Classes  `json:"reclaimable_bytes"`
	Candidates        Classes  `json:"candidates"`
	ProtectedObjects  int      `json:"protected_objects"`
	// GCRuns counts the deleting runs in the audit logs, by outcome.
	GCRuns             map[string]int `json:"gc_runs"`
	GCReclaimedBytes   int64          `json:"gc_reclaimed_bytes"`
	GCFailedOperations int            `json:"gc_failed_operations"`
}

// Compute takes the metrics of an analysis and the runs' history.
func Compute(a *gc.Analysis, h executor.History) Metrics {
	r := report.Summarize(a.Inventory(), nil)
	t := a.Plan.Totals
	m := Metrics{
		StorageBytes:     r.Images.Size + r.Containers.Writable + r.Volumes.Size + r.BuildCache.Size,
		ReclaimableBytes: Classes{Safe: t.Safe, Review: t.SafeAndReview - t.Safe},
		GCRuns:           map[string]int{},
		GCReclaimedBytes: h.Recovered, GCFailedOperations: h.Failed,
	}
	if r.Disk != nil {
		ratio := r.Disk.UsedPercent / 100
		m.StorageUsageRatio = &ratio
	}
	for _, c := range a.Plan.Candidates {
		switch c.Class {
		case gc.Safe:
			m.Candidates.Safe++
		case gc.Review:
			m.Candidates.Review++
		case gc.Protected:
			m.ProtectedObjects++
		}
	}
	for _, o := range outcomes {
		m.GCRuns[o] = h.Runs[o]
	}
	return m
}

// outcomes are the runs' outcomes, each always written.
var outcomes = []string{executor.Success, executor.PartialSuccess, executor.Failure, executor.Unfinished}

// WriteText writes the metrics, each after a # HELP line saying what it is
// and a # TYPE line (gauge: a value now; counter: a total that only grows).
func (m Metrics) WriteText(w io.Writer) error {
	var b strings.Builder
	metric := func(name, typ, help string, samples ...string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
		for _, s := range samples {
			fmt.Fprintf(&b, "%s%s\n", name, s)
		}
	}
	n := func(v int64) string { return " " + strconv.FormatInt(v, 10) }
	metric("orca_storage_bytes", "gauge", "Bytes Docker uses: image layers (each counted once), container writable layers, volumes, build cache.",
		n(m.StorageBytes))
	if m.StorageUsageRatio != nil {
		metric("orca_storage_usage_ratio", "gauge", "Used fraction of the filesystem holding Docker's data root.",
			" "+strconv.FormatFloat(*m.StorageUsageRatio, 'f', 4, 64))
	}
	metric("orca_reclaimable_bytes", "gauge", "Bytes the GC plan could reclaim, by class.",
		`{class="safe"}`+n(m.ReclaimableBytes.Safe), `{class="review"}`+n(m.ReclaimableBytes.Review))
	metric("orca_candidates_total", "gauge", "GC candidates in the plan, by class.",
		`{class="safe"}`+n(m.Candidates.Safe), `{class="review"}`+n(m.Candidates.Review))
	metric("orca_protected_objects", "gauge", "Resources the plan protects: never touched.", n(int64(m.ProtectedObjects)))
	var runs []string
	for _, o := range outcomes {
		runs = append(runs, fmt.Sprintf(`{outcome=%q}`, strings.ReplaceAll(strings.ToLower(o), " ", "_"))+n(int64(m.GCRuns[o])))
	}
	metric("orca_gc_runs_total", "counter", "Deleting runs in the audit logs, by outcome.", runs...)
	metric("orca_gc_reclaimed_bytes", "counter", "Bytes the deleting runs freed, as measured.", n(m.GCReclaimedBytes))
	metric("orca_gc_failed_operations", "counter", "Failed removals in the deleting runs.", n(int64(m.GCFailedOperations)))
	_, err := io.WriteString(w, b.String())
	return err
}
