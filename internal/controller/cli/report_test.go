package cli

import (
	"strings"
	"testing"

	"github.com/HamzaGbada/orca/internal/extensions/fsmeasure"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/report"
	"github.com/HamzaGbada/orca/internal/modules/volumes"
)

func TestReportRendering(t *testing.T) {
	r := report.Report{
		Disk: &pressure.Status{
			Capacity:    fsmeasure.Capacity{TotalBytes: 300e9, UsedBytes: 213e9, AvailBytes: 87e9},
			UsedPercent: 71.0, Level: pressure.Warning,
		},
		Images:   report.Images{Total: 3, ReclaimableAtLeast: 2e9},
		Logs:     report.Logs{Count: 2},
		Recovery: report.Recovery{Images: 2e9, Total: 2e9},
	}

	var full, summary strings.Builder
	writeExplorer(&full, r, "", explorerExtras{})
	writeSummary(&summary, r)

	for _, want := range []string{
		"Docker Storage Explorer", "Disk usage:       71.0% of 300GB (87GB free), pressure WARNING",
		"Config:           built-in defaults", "Reclaimable:      at least 2GB",
		"Total:            not measured (run as root)", "TOTAL:            at least 2GB",
	} {
		if !strings.Contains(full.String(), want) {
			t.Errorf("explorer view missing %q:\n%s", want, full.String())
		}
	}
	for _, want := range []string{"ORCA STORAGE REPORT", "Pressure:         WARNING", "Potential reclaim"} {
		if !strings.Contains(summary.String(), want) {
			t.Errorf("summary view missing %q:\n%s", want, summary.String())
		}
	}
	for _, out := range []string{full.String(), summary.String()} {
		for _, line := range strings.Split(out, "\n") {
			if strings.TrimSpace(line) == "" && line != "" {
				t.Errorf("whitespace-only line in output: %q", line)
			}
		}
	}

	r.Disk = nil
	full.Reset()
	writeExplorer(&full, r, "/etc/orca.yaml", explorerExtras{largeLayers: 2})
	if !strings.Contains(full.String(), "Disk usage:       not measured") || !strings.Contains(full.String(), "/etc/orca.yaml") {
		t.Errorf("unmeasured disk / config source not rendered:\n%s", full.String())
	}
	if !strings.Contains(full.String(), "Large writable:   2 (orca recommend)") || strings.Contains(summary.String()+fullWithout(r), "Large writable") {
		t.Errorf("large writable layers: shown only when there are some:\n%s", full.String())
	}
}

func fullWithout(r report.Report) string {
	var b strings.Builder
	writeExplorer(&b, r, "", explorerExtras{})
	return b.String()
}

func TestVolumeTypesRendering(t *testing.T) {
	types := []report.TypeTotal{
		{Type: volumes.TypeAnonymous, Count: 3, Size: 2000, Candidate: 2, Referenced: 1},
		{Type: volumes.TypeNamed, Count: 1, Size: 5000, Unreferenced: 1},
		{Type: volumes.TypeBind, Count: 4},
	}
	var b strings.Builder
	writeVolumeTypes(&b, types)
	for _, want := range []string{"TYPE        COUNT   SIZE   REFERENCED   PROTECTED   CANDIDATES   NEED REVIEW",
		"anonymous   3       2kB    1            0           2            0", "named       1       5kB    0            0           0            1",
		"bind        4       -      -            -           -            -"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("per-type table lacks %q:\n%s", want, b.String())
		}
	}
	b.Reset()
	writeVolumeTypes(&b, nil)
	if b.Len() != 0 {
		t.Errorf("no volumes: %q, want nothing", b.String())
	}

	b.Reset()
	writeExplorer(&b, report.Report{Volumes: report.Volumes{ByType: types}}, "", explorerExtras{})
	if !strings.Contains(b.String(), "By type:          3 anonymous, 1 named, 4 bind (orca volumes)") {
		t.Errorf("explorer:\n%s", b.String())
	}
	b.Reset()
	writeExplorer(&b, report.Report{}, "", explorerExtras{})
	if strings.Contains(b.String(), "By type") {
		t.Errorf("no volumes, yet a by-type row:\n%s", b.String())
	}
}

func TestReportHeat(t *testing.T) {
	var b strings.Builder
	writeExplorer(&b, report.Report{}, "", explorerExtras{heat: []gc.HeatTotal{{Tier: gc.HeatHot, Count: 3}, {Tier: gc.HeatIce, Count: 9}}})
	if !strings.Contains(b.String(), "USAGE\n  By heat:          3 HOT, 9 ICE (containers, images, volumes, build cache)\n") {
		t.Errorf("explorer:\n%s", b.String())
	}
	b.Reset()
	writeExplorer(&b, report.Report{}, "", explorerExtras{})
	if strings.Contains(b.String(), "USAGE") {
		t.Errorf("no heat, yet a USAGE section:\n%s", b.String())
	}
}
