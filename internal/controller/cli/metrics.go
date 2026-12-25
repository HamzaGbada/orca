package cli

import (
	"bytes"
	"context"
	"flag"
	"log/slog"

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
	return metrics.Compute(a, h), nil
}

// writeMetricsFile replaces orca daemon's metrics file. Failing to write
// it is logged and never stops the daemon.
func writeMetricsFile(e *env, log *slog.Logger, a *gc.Analysis) {
	m, err := computeMetrics(e, a)
	if err != nil {
		log.Warn("metrics not updated", "error", err)
		return
	}
	var b bytes.Buffer
	_ = m.WriteText(&b) // a buffer never fails
	if err := e.svc.WriteMetrics(b.Bytes()); err != nil {
		log.Warn("metrics not updated", "file", e.svc.MetricsFile, "error", err)
		return
	}
	log.Debug("metrics updated", "file", e.svc.MetricsFile)
}
