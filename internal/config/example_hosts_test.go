package config

import (
	"os"
	"strings"
	"testing"

	"github.com/HamzaGbada/orca/internal/modules/gc"
)

// The commented-out hosts example in configs/example.yaml must be valid
// once uncommented.
func TestExampleHostsAreValid(t *testing.T) {
	data, err := os.ReadFile("../../configs/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(data), "# hosts:")
	if !ok {
		t.Fatal("configs/example.yaml has no hosts example")
	}
	lines := []string{"hosts:"}
	for _, l := range strings.Split(block, "\n")[1:] {
		lines = append(lines, strings.TrimPrefix(l, "# "))
	}
	cfg, err := Parse([]byte(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatalf("uncommented hosts example is invalid: %v", err)
	}
	if len(cfg.Hosts) != 3 {
		t.Errorf("got %d hosts, want 3", len(cfg.Hosts))
	}
}

// The commented-out projects example must be valid once uncommented. It
// ends at the first bare "#" line.
func TestExampleProjectsAreValid(t *testing.T) {
	data, err := os.ReadFile("../../configs/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := strings.Cut(string(data), "# projects:")
	if !ok {
		t.Fatal("configs/example.yaml has no projects example")
	}
	lines := []string{"projects:"}
	for _, l := range strings.Split(block, "\n")[1:] {
		if l == "#" {
			break
		}
		lines = append(lines, strings.TrimPrefix(l, "# "))
	}
	cfg, err := Parse([]byte(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatalf("uncommented projects example is invalid: %v", err)
	}
	if len(cfg.GC.Projects) != 4 || cfg.Budgets["experiments"] == 0 || cfg.GC.Projects["ci"].Retentions[gc.Container] == 0 {
		t.Errorf("got %d projects, budgets %v, ci %+v: want 4, a budget and a container retention", len(cfg.GC.Projects), cfg.Budgets, cfg.GC.Projects["ci"])
	}
}
