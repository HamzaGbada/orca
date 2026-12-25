package executor

import (
	"testing"
)

func TestReadHistory(t *testing.T) {
	s := newMemStore()
	freed := int64(100)
	s.add("gc-run-1.jsonl", map[string]any{"record": "run"},
		map[string]any{"record": "operation", "status": Completed, "recovered": freed},
		map[string]any{"record": "operation", "status": Failed},
		map[string]any{"record": "operation", "status": Skipped, "race": true},
		map[string]any{"record": "operation", "status": Aborted},
		map[string]any{"record": "end", "outcome": PartialSuccess, "recovered": freed, "failed": 1})
	s.add("gc-run-2.jsonl", map[string]any{"record": "run"},
		map[string]any{"record": "operation", "status": Completed, "recovered": 50},
		map[string]any{"record": "reconciled", "status": Completed},
		map[string]any{"record": "recovered", "outcome": Success})
	s.add("gc-run-3.jsonl", map[string]any{"record": "run"}, // still going
		map[string]any{"record": "operation", "status": Completed, "recovered": 7})
	s.add("gc.lock") // not a run log
	h, err := ReadHistory(s)
	if err != nil {
		t.Fatal(err)
	}
	if h.Runs[PartialSuccess] != 1 || h.Runs[Success] != 1 || h.Runs[Unfinished] != 1 || len(h.Runs) != 3 ||
		h.Recovered != 157 || h.Failed != 1 {
		t.Errorf("history %+v", h)
	}
	if h, err := ReadHistory(newMemStore()); err != nil || len(h.Runs) != 0 {
		t.Errorf("no logs: %+v %v", h, err)
	}
}
