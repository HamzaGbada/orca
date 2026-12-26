package gc

import (
	"context"

	"github.com/HamzaGbada/orca/internal/modules/inventory"
)

// Service plans garbage collection for the connected engine. It only reads.
type Service struct {
	collector *inventory.Collector
	policy    Policy
	// Pressure, when set, gives candidates their budget pressure after
	// each analysis (gc.budget_priority; see Analysis.Prioritize).
	Pressure func(inventory.Inventory, []Candidate) map[string]BudgetPressure
}

func NewService(c *inventory.Collector, p Policy) *Service {
	return &Service{collector: c, policy: p}
}

// Policy is the policy plans are made under.
func (s *Service) Policy() Policy { return s.policy }

// Analyze collects a fresh inventory and plans it under the policy.
func (s *Service) Analyze(ctx context.Context) (*Analysis, error) {
	inv, err := s.collector.Collect(ctx)
	if err != nil {
		return nil, err
	}
	a, err := Analyze(inv, s.policy)
	if err == nil && s.Pressure != nil {
		a.Prioritize(s.Pressure(inv, a.Plan.Candidates))
	}
	return a, err
}
