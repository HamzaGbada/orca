package pressure

import (
	"testing"

	"github.com/HamzaGbada/orca/internal/extensions/fsmeasure"
)

func TestLevel(t *testing.T) {
	th := DefaultThresholds
	tests := map[float64]Level{
		0: Normal, 69.99: Normal, 70: Warning, 84.9: Warning,
		85: Critical, 94.99: Critical, 95: Emergency, 100: Emergency,
	}
	for used, want := range tests {
		if got := th.Level(used); got != want {
			t.Errorf("Level(%v) = %s, want %s", used, got, want)
		}
	}
}

func TestValidate(t *testing.T) {
	if err := DefaultThresholds.Validate(); err != nil {
		t.Errorf("defaults invalid: %v", err)
	}
	for _, bad := range []Thresholds{
		{Warning: 80, Critical: 70, Emergency: 95},
		{Warning: 70, Critical: 85, Emergency: 101},
		{Warning: 0, Critical: 85, Emergency: 95},
		{Warning: 70, Critical: 70, Emergency: 95},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v should be invalid", bad)
		}
	}
}

func TestEvaluateUsesDfFormula(t *testing.T) {
	// 100 total, 10 reserved for root, 72 used, 18 available to users:
	// df reports 72 / (72 + 18) = 80%, not 72 / 100.
	st := Evaluate(fsmeasure.Capacity{TotalBytes: 100, UsedBytes: 72, AvailBytes: 18}, DefaultThresholds)
	if st.UsedPercent != 80 || st.Level != Warning {
		t.Errorf("got %v%% %s, want 80%% WARNING", st.UsedPercent, st.Level)
	}
}

func TestMinFree(t *testing.T) {
	th := DefaultThresholds
	if th.Classify(50, 0) != Normal || th.LowFree(0) {
		t.Errorf("no min_free: a full-looking disk by bytes stays NORMAL")
	}
	th.MinFree = 10
	for _, c := range []struct {
		used float64
		free int64
		want Level
	}{{50, 9, Warning}, {50, 10, Normal}, {90, 9, Critical}, {96, 0, Emergency}} {
		if got := th.Classify(c.used, c.free); got != c.want {
			t.Errorf("Classify(%v, %d) = %s, want %s", c.used, c.free, got, c.want)
		}
	}
	if !th.LowFree(9) || th.LowFree(10) {
		t.Error("LowFree boundary")
	}
	if st := Evaluate(fsmeasure.Capacity{TotalBytes: 100, UsedBytes: 10, AvailBytes: 5}, th); st.Level != Warning {
		t.Errorf("Evaluate: %s, want WARNING (5 free < 10)", st.Level)
	}
}
