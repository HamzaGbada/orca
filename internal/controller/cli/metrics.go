package cli

import (
	"bytes"
	"context"
	"flag"
	"log/slog"

	"github.com/HamzaGbada/orca/internal/extensions/control"
	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/metrics"
)

// metricsCmd is orca metrics (ORCA-S3-028): the orca_* metrics of a fresh
// look at Docker and of the audit logs, as text ("name value" lines) or
// JSON. Nothing to install and no server: run it when the numbers are
// needed, or read the file orca daemon keeps.
func metricsCmd(*flag.FlagSet) func(context.Context, *env) error {
	return func(ctx context.Context, e *env) error {
		a, err := e.svc.GC.Analyze(ctx)
		if err != nil {
			return err
		}
		m, err := computeMetrics(e, a)
		if err != nil {
			return err
		}
		if e.json {
			return writeJSON(e.stdout, m)
		}
		return m.WriteText(e.stdout)
	}
}

func computeMetrics(e *env, a *gc.Analysis) (metrics.Metrics, error) {
	h, err := e.svc.History()
	if err != nil {
		return metrics.Metrics{}, err
	}
	return metrics.Compute(a, h, e.svc.Accounting), nil
}

// daemonMetrics are the metrics' text with orca daemon's own (from st).
func daemonMetrics(e *env, a *gc.Analysis, st control.Status) ([]byte, error) {
	m, err := computeMetrics(e, a)
	if err != nil {
		return nil, err
	}
	m.Daemon = daemonOf(st)
	var b bytes.Buffer
	_ = m.WriteText(&b) // a buffer never fails
	return b.Bytes(), nil
}

// daemonOf is st's metrics: a cycle succeeded when it ended without error
// and its run, if it had one, succeeded.
func daemonOf(st control.Status) *metrics.Daemon {
	d := &metrics.Daemon{Cycles: st.Cycles}
	if l := st.Last; l != nil {
		d.LastCycle = &l.EndedAt
		d.LastSuccess = l.Error == "" && (l.Outcome == "" || l.Outcome == executor.Success)
	}
	return d
}

// writeMetricsFile replaces orca daemon's metrics file. Failing to write
// it is logged and never stops the daemon.
func writeMetricsFile(e *env, log *slog.Logger, a *gc.Analysis, st control.Status) {
	text, err := daemonMetrics(e, a, st)
	if err != nil {
		log.Warn("metrics not updated", "error", err)
		return
	}
	if err := e.svc.WriteMetrics(text); err != nil {
		log.Warn("metrics not updated", "file", e.svc.MetricsFile, "error", err)
		return
	}
	log.Debug("metrics updated", "file", e.svc.MetricsFile)
}
