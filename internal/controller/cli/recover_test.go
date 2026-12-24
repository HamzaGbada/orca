package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/executor"
	"github.com/HamzaGbada/orca/internal/modules/gc"
)

func withRecover(rs []executor.Recovery, err error, version *string) Connector {
	return func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, Recover: func(_ context.Context, v string) ([]executor.Recovery, error) {
			*version = v
			return rs, err
		}}, nil
	}
}

func recovered() executor.Recovery {
	return executor.Recovery{
		Log: "/history/gc-run-1.jsonl", State: executor.Recovered, RunID: "gc-run-1",
		StartedAt: time.Date(2026, 12, 22, 10, 0, 0, 0, time.Local), Finished: 1,
		Totals: executor.Totals{Completed: 2, Aborted: 2, Outcome: executor.PartialSuccess},
		Operations: []executor.Reconciled{
			{ID: "op-002", Type: gc.Container, Name: "old-name", Status: executor.Completed, Why: "stopped during its removal; now gone"},
			{ID: "op-003", Type: gc.Image, Name: "img-name", Status: executor.Aborted, Why: "never started"},
			{ID: "op-004", Type: gc.Volume, Name: "vol-name", Status: executor.Aborted, Why: "never started"},
		},
	}
}

func TestRecoverCommand(t *testing.T) {
	var version string
	code, stdout, stderr := run(withRecover([]executor.Recovery{
		recovered(),
		{Log: "gc-run-2.jsonl", State: executor.Running},
	}, nil, &version), "recover")
	if code != exitOK || stderr != "" || version != Version {
		t.Fatalf("exit %d, stderr %q, version %q", code, stderr, version)
	}
	for _, want := range []string{
		"/history/gc-run-1.jsonl\n  Run gc-run-1, started 2026-12-22 10:00:00, did not finish.",
		"Finished before it stopped: 1 operation(s).\n",
		"Reconciled with Docker now:", "COMPLETED  container  old-name  stopped during its removal; now gone",
		"ABORTED    image      img-name  never started",
		"Result: PARTIAL SUCCESS (completed 2, failed 0, skipped 0, aborted 2). Recorded in the log.",
		"gc-run-2.jsonl: still running in another orca: left alone.",
		"Nothing was deleted or resumed.\n2 resource(s) of these runs were not removed: make a new plan to decide again (orca gc --plan).",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("missing %q in:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "older orca") {
		t.Error("listed log reported as unlisted")
	}
}

func TestRecoverCommandOutcomes(t *testing.T) {
	var version string
	// Nothing to do.
	if code, stdout, _ := run(withRecover(nil, nil, &version), "recover"); code != exitOK || stdout != "No unfinished GC run: nothing to recover.\n" {
		t.Errorf("none: exit %d, %q", code, stdout)
	}
	if code, stdout, _ := run(withRecover(nil, nil, &version), "recover", "--json"); code != exitOK || strings.TrimSpace(stdout) != "[]" {
		t.Errorf("none, json: exit %d, %q", code, stdout)
	}
	// An older log, everything removed: no new plan needed.
	r := recovered()
	r.Unlisted, r.Operations = true, r.Operations[:1]
	code, stdout, _ := run(withRecover([]executor.Recovery{r}, nil, &version), "recover")
	if code != exitOK || !strings.Contains(stdout, "Operations that never started are not known (a log of an older orca).") ||
		strings.Contains(stdout, "make a new plan") {
		t.Errorf("unlisted: exit %d\n%s", code, stdout)
	}
	// A log that could not be recovered: reported, and orca fails.
	failed := executor.Recovery{Log: "/history/gc-run-3.jsonl", State: executor.Unreadable, Error: "inspect image x: daemon gone: nothing written, run orca recover again"}
	code, stdout, stderr := run(withRecover([]executor.Recovery{recovered(), failed}, nil, &version), "recover")
	if code != exitError || !strings.Contains(stdout, "/history/gc-run-3.jsonl: not recovered: inspect image x: daemon gone") ||
		!strings.Contains(stderr, "1 audit log(s) could not be recovered") {
		t.Errorf("failed: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, _ = run(withRecover([]executor.Recovery{failed}, nil, &version), "recover", "--json")
	var got []executor.Recovery
	if code != exitError || json.Unmarshal([]byte(stdout), &got) != nil || len(got) != 1 || got[0].State != "failed" {
		t.Errorf("failed, json: exit %d, %q", code, stdout)
	}
	// The logs can't be listed.
	if code, _, stderr := run(withRecover(nil, errors.New("audit logs: permission denied"), &version), "recover"); code != exitError ||
		!strings.Contains(stderr, "audit logs: permission denied") {
		t.Errorf("list error: exit %d, %q", code, stderr)
	}
}
