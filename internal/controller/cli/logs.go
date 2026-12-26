package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/docker/go-units"

	"github.com/HamzaGbada/orca/internal/modules/logs"
)

// logsCmd is orca logs (07 §7, step 100): each container's log, its
// rotation and its growth; --rotation prints a rotation setup. Orca never
// truncates or deletes a log.
func logsCmd(fs *flag.FlagSet) func(context.Context, *env) error {
	rotation := fs.Bool("rotation", false, "print a json-file rotation setup (daemon.json, Compose, docker run) from logs.rotation")

	return func(ctx context.Context, e *env) error {
		inv, err := e.svc.Inventory.Collect(ctx)
		if err != nil {
			return err
		}
		printWarnings(e, inv.Warnings)
		entries := logs.Analyze(inv, inv.CollectedAt, measuredLogRates(e, inv))
		if *rotation {
			writeRotation(e.stdout, e.svc.LogRotation, entries)
			return nil
		}
		if e.json {
			return writeJSON(e.stdout, entries)
		}
		w := newTable(e.stdout)
		fmt.Fprintln(w, "CONTAINER\tPROJECT\tDRIVER\tSIZE\tROTATION\tGROWTH/DAY\tIN 30 DAYS")
		for _, l := range entries {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", l.Container, orDash(l.Project), l.Driver, sizeOrDash(l.Size),
				rotationText(l), growthText(l), projectedText(l))
		}
		if err := w.Flush(); err != nil {
			return err
		}
		writeLogWarnings(e.stderr, entries)
		return nil
	}
}

func rotationText(l logs.Entry) string {
	switch l.Storage {
	case logs.Rotated:
		if l.Cap < 0 {
			return "rotated (options unreadable)"
		}
		return fmt.Sprintf("%s × %d", units.BytesSize(float64(l.MaxSize)), l.MaxFile) // Docker's units: 10m = 10MiB
	case logs.External:
		return "not stored by Docker"
	}
	return string(l.Storage)
}

// growthText is the growth per day, marked when telemetry measured it.
func growthText(l logs.Entry) string {
	if l.Measured {
		return sizeOrDash(l.PerDay) + " (measured)"
	}
	return sizeOrDash(l.PerDay)
}

func projectedText(l logs.Entry) string {
	switch {
	case l.Projected < 0:
		return "-"
	case l.Storage == logs.Rotated:
		return "at most " + size(l.Projected)
	}
	return size(l.Projected)
}

// writeLogWarnings is the summary of orca logs: unlimited logs with their
// projection, large logs, and what to do.
func writeLogWarnings(w io.Writer, entries []logs.Entry) {
	var unlimited, unmeasured int
	for _, l := range entries {
		if l.Storage == logs.Unlimited {
			unlimited++
		}
		if l.Size < 0 && (l.Storage == logs.Unlimited || l.Storage == logs.Rotated) {
			unmeasured++
		}
		switch {
		case l.Storage == logs.Unlimited && l.PerDay >= 0:
			how := "on average since created"
			if l.Measured {
				how = "measured by telemetry"
			}
			fmt.Fprintf(w, "WARNING: %s: unlimited log, %s now, %s/day %s: %s in 30 days.\n",
				l.Container, size(l.Size), size(l.PerDay), how, size(l.Projected))
		case l.Large:
			fmt.Fprintf(w, "WARNING: %s: large log, %s.\n", l.Container, size(l.Size))
		}
	}
	fmt.Fprintf(w, "%d containers, %d with unlimited logs.", len(entries), unlimited)
	if unmeasured > 0 {
		fmt.Fprintf(w, " %d log sizes not measured (run as root).", unmeasured)
	}
	fmt.Fprintln(w)
	if unlimited > 0 {
		fmt.Fprintln(w, "Fix: orca logs --rotation prints a rotation setup. Orca never truncates or deletes a log.")
	}
}

// writeRotation is orca logs --rotation: the configured rotation in the
// three places Docker reads it, and the containers that need it.
func writeRotation(w io.Writer, r logs.Rotation, entries []logs.Entry) {
	fmt.Fprintf(w, "# json-file rotation from logs.rotation: %s × %d files, at most %s per container.\n\n", r.MaxSize, r.MaxFile, size(r.Cap()))
	fmt.Fprintf(w, `# 1. Default for new containers: /etc/docker/daemon.json, then restart dockerd.
#    Existing containers keep their settings until they are recreated.
{
  "log-driver": "json-file",
  "log-opts": {
    "max-size": "%[1]s",
    "max-file": "%[2]d"
  }
}

# 2. One Compose service (docker compose up -d recreates it):
    logging:
      driver: json-file
      options:
        max-size: "%[1]s"
        max-file: "%[2]d"

# 3. docker run:
docker run --log-driver json-file --log-opt max-size=%[1]s --log-opt max-file=%[2]d ...

# Alternative: the local driver rotates by default (20m × 5, compressed): "log-driver": "local".
#    docker logs reads it; tools that read the json-file directly don't.
`, r.MaxSize, r.MaxFile)
	var names []string
	for _, l := range entries {
		if l.Storage == logs.Unlimited {
			names = append(names, l.Container)
		}
	}
	if len(names) > 0 {
		fmt.Fprintf(w, "\n# Containers with unlimited logs now (recreate them to apply): %s\n", strings.Join(names, ", "))
	}
}
