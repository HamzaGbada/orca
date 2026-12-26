package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/docker/dockertest"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/logs"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/report"
)

const mib = 1 << 20

func TestLogsCommand(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour)
	d := dockertest.New()
	d.AddImage(engine.Image{ID: "sha256:img", RepoTags: []string{"app:1"}, CreatedAt: old}, dockertest.Layer{DiffID: "sha256:l", Size: 10})
	d.AddContainer(engine.Container{ID: "c-api", Name: "api", ImageID: "sha256:img", State: "running", CreatedAt: old},
		engine.ContainerDetails{StartedAt: old, LogDriver: "json-file"})
	d.AddContainer(engine.Container{ID: "c-web", Name: "web", ImageID: "sha256:img", State: "running", CreatedAt: old},
		engine.ContainerDetails{StartedAt: old, LogDriver: "json-file", LogOptions: map[string]string{"max-size": "10m", "max-file": "3"}})
	col := inventory.NewCollector(d, nil, nil, inventory.Options{Disk: pressure.DefaultThresholds})
	host := func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, Inventory: col, LogRotation: logs.Rotation{MaxSize: "50m", MaxFile: 2}}, nil
	}

	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"logs"}, nil, &out, &errOut, host); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	for _, want := range []string{
		"CONTAINER   PROJECT   DRIVER      SIZE   ROTATION    GROWTH/DAY   IN 30 DAYS",
		"web         -         json-file   -      10MiB × 3   -            at most 31.46MB",
		"api         -         json-file   -      unlimited   -            -",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("lacks %q:\n%s", want, out.String())
		}
	}
	if want := "2 containers, 1 with unlimited logs. 2 log sizes not measured (run as root).\nFix: orca logs --rotation prints"; !strings.Contains(errOut.String(), want) {
		t.Errorf("stderr lacks %q:\n%s", want, errOut.String())
	}

	out.Reset()
	if code := Run(context.Background(), []string{"logs", "--rotation"}, nil, &out, &errOut, host); code != exitOK {
		t.Fatalf("--rotation: exit %d", code)
	}
	for _, want := range []string{
		"# json-file rotation from logs.rotation: 50m × 2 files, at most 104.9MB per container.",
		"  \"log-opts\": {\n    \"max-size\": \"50m\",\n    \"max-file\": \"2\"\n  }",
		"    logging:\n      driver: json-file\n      options:\n        max-size: \"50m\"\n        max-file: \"2\"\n",
		"docker run --log-driver json-file --log-opt max-size=50m --log-opt max-file=2 ...",
		"# Containers with unlimited logs now (recreate them to apply): api\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("--rotation lacks %q:\n%s", want, out.String())
		}
	}

	out.Reset()
	Run(context.Background(), []string{"logs", "--json"}, nil, &out, &errOut, host)
	var entries []logs.Entry
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil || len(entries) != 2 || entries[0].Container != "web" || entries[0].Cap != 30*mib {
		t.Errorf("--json: %s %v", out.String(), err)
	}
}

func TestLogWarnings(t *testing.T) {
	var b strings.Builder
	writeLogWarnings(&b, []logs.Entry{
		{Container: "api", Storage: logs.Unlimited, Size: 8200 * mib, PerDay: 450 * mib, Projected: 8200*mib + 30*450*mib, Large: true},
		{Container: "batch", Storage: logs.Rotated, Size: 300 * mib, Large: true},
		{Container: "new", Storage: logs.Unlimited, Size: 5, PerDay: -1, Projected: -1},
		{Container: "j", Storage: logs.External, Size: -1},
	})
	want := "WARNING: api: unlimited log, 8.598GB now, 471.9MB/day on average since created: 22.75GB in 30 days.\n" +
		"WARNING: batch: large log, 314.6MB.\n" +
		"4 containers, 2 with unlimited logs.\n" +
		"Fix: orca logs --rotation prints a rotation setup. Orca never truncates or deletes a log.\n"
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
	b.Reset()
	writeLogWarnings(&b, []logs.Entry{{Container: "w", Storage: logs.Rotated, Size: 1}})
	if b.String() != "1 containers, 0 with unlimited logs.\n" {
		t.Errorf("all rotated: %q", b.String())
	}
	b.Reset()
	writeRotation(&b, logs.DefaultRotation, []logs.Entry{{Container: "w", Storage: logs.Rotated}})
	if strings.Contains(b.String(), "Containers with unlimited logs") {
		t.Errorf("no unlimited log, yet a list:\n%s", b.String())
	}
	if rotationText(logs.Entry{Storage: logs.Rotated, Cap: -1}) != "rotated (options unreadable)" || rotationText(logs.Entry{Storage: logs.External}) != "not stored by Docker" ||
		rotationText(logs.Entry{Storage: logs.None}) != "none" || projectedText(logs.Entry{Storage: logs.Unlimited, Projected: 1000}) != "1kB" {
		t.Error("rotation and projection texts")
	}
}

func TestReportLogProjection(t *testing.T) {
	var b strings.Builder
	writeExplorer(&b, report.Report{Logs: report.Logs{Projected30: 13_500_000_000}}, "", explorerExtras{})
	if !strings.Contains(b.String(), "In 30 days:       13.5GB for the unlimited logs, at their measured or average growth (orca logs)") {
		t.Errorf("explorer:\n%s", b.String())
	}
	b.Reset()
	writeExplorer(&b, report.Report{}, "", explorerExtras{})
	if strings.Contains(b.String(), "In 30 days") {
		t.Errorf("no projection, yet a row:\n%s", b.String())
	}
}
