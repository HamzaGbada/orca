package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/scheduler"
)

func withScheduler(c scheduler.Config) Connector {
	return func(context.Context, Options) (*Services, error) {
		// No GC service and no executor: a cycle would panic, so none may run.
		return &Services{Close: func() error { return nil }, Scheduler: c, Disk: pressure.DefaultThresholds, ConfigSource: "/etc/orca/config.yaml"}, nil
	}
}

func TestDaemonNeedsTheOptIn(t *testing.T) {
	// A deadline, so that a daemon started anyway stops (exit 0) instead of
	// waiting for 03:00.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var out, errOut bytes.Buffer
	code := Run(ctx, []string{"daemon"}, strings.NewReader(""), &out, &errOut, withScheduler(scheduler.Default))
	if code != exitError || out.Len() != 0 || !strings.Contains(errOut.String(), "the scheduler is disabled") || !strings.Contains(errOut.String(), "scheduler.enabled: true") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
}

func TestDaemonStartsAndStops(t *testing.T) {
	for _, tt := range []struct {
		c    scheduler.Config
		json bool
		want []string
	}{
		{scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.Daily, At: scheduler.Clock{Hour: 3}, Interval: time.Minute}, false,
			[]string{`level=INFO msg="orca daemon started" mode=daily safety_level=1 config=/etc/orca/config.yaml at=03:00`, `msg="next gc" at=`, `msg="orca daemon stopped"`}},
		{scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.Weekly, At: scheduler.Clock{Hour: 4, Minute: 30}, Day: time.Saturday, Interval: time.Minute}, false,
			[]string{`mode=weekly safety_level=1 config=/etc/orca/config.yaml day=Saturday at=04:30`}},
		{scheduler.Config{Enabled: true, Level: scheduler.PolicyApproved, Mode: scheduler.Weekly, At: scheduler.Clock{Hour: 4}, Interval: time.Minute}, true,
			[]string{`"msg":"orca daemon started","mode":"weekly","safety_level":2`, `"msg":"orca daemon stopped"`}},
	} {
		// Stopped (SIGTERM) right away: no cycle runs.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		args := []string{"daemon"}
		if tt.json {
			args = append(args, "--json")
		}
		var out, errOut bytes.Buffer
		code := Run(ctx, args, strings.NewReader(""), &out, &errOut, withScheduler(tt.c))
		if code != exitOK || out.Len() != 0 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tt.c.Mode, code, out.String(), errOut.String())
		}
		for _, w := range tt.want {
			if !strings.Contains(errOut.String(), w) {
				t.Errorf("%s: missing %q in\n%s", tt.c.Mode, w, errOut.String())
			}
		}
	}
}

func TestDaemonDiskPressureStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errOut bytes.Buffer
	c := scheduler.Config{Enabled: true, Level: scheduler.SafeOnly, Mode: scheduler.DiskPressure, Interval: 15 * time.Minute}
	if code := Run(ctx, []string{"daemon"}, strings.NewReader(""), &out, &errOut, withScheduler(c)); code != exitOK ||
		!strings.Contains(errOut.String(), `mode=disk-pressure safety_level=1 config=/etc/orca/config.yaml interval=15m0s warning=70`) {
		t.Errorf("exit %d\n%s", code, errOut.String())
	}
}
