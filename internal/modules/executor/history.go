package executor

import (
	"encoding/json"
	"fmt"

	"github.com/HamzaGbada/orca/internal/extensions/journal"
)

// Unfinished is the outcome of a run whose log has no end: still going, or
// stopped by a crash and not recovered yet (orca recover).
const Unfinished = "UNFINISHED"

// History totals the audit logs of every deleting run.
type History struct {
	// Runs counts the runs by outcome: Success, PartialSuccess, Failure
	// (as recovered by orca recover too) or Unfinished.
	Runs map[string]int `json:"runs"`
	// Recovered is what the runs' operations freed, as measured.
	Recovered int64 `json:"recovered"`
	// Failed counts the failed operations.
	Failed int `json:"failed"`
}

// ReadHistory reads every run's audit log in s, without holding any: a
// run going on is counted as Unfinished, with what it has done so far.
func ReadHistory(s journal.Store) (History, error) {
	names, err := runLogs(s)
	if err != nil {
		return History{}, err
	}
	h := History{Runs: map[string]int{}}
	for _, n := range names {
		records, err := s.Read(n)
		if err != nil {
			return History{}, fmt.Errorf("audit log %s: %w", n, err)
		}
		outcome := Unfinished
		for _, b := range records {
			var r struct {
				Record    string `json:"record"`
				Status    Status `json:"status"`
				Recovered *int64 `json:"recovered"`
				Outcome   string `json:"outcome"`
			}
			if err := json.Unmarshal(b, &r); err != nil {
				return History{}, fmt.Errorf("audit log %s: %w", n, err)
			}
			switch r.Record {
			case "operation":
				if r.Status == Failed {
					h.Failed++
				}
				if r.Recovered != nil {
					h.Recovered += *r.Recovered
				}
			case "end", "recovered":
				outcome = r.Outcome
			}
		}
		h.Runs[outcome]++
	}
	return h, nil
}
