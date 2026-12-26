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
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/report"
)

func cacheHost(records ...engine.CacheRecord) Connector {
	d := dockertest.New()
	for _, r := range records {
		d.AddCache(r)
	}
	col := inventory.NewCollector(d, nil, nil, inventory.Options{Disk: pressure.DefaultThresholds})
	return func(context.Context, Options) (*Services, error) {
		return &Services{Close: func() error { return nil }, Inventory: col, GC: gc.NewService(col, gc.DefaultPolicy())}, nil
	}
}

func TestCacheCommand(t *testing.T) {
	day := 24 * time.Hour
	host := cacheHost(
		engine.CacheRecord{ID: "aaaaaaaaaaaaaaaa", Type: "regular", Size: 3000, UsageCount: 1, CreatedAt: time.Now().Add(-90 * day), LastUsedAt: time.Now().Add(-40 * day)},
		engine.CacheRecord{ID: "bbbbbbbbbbbbbbbb", Type: "exec.cachemount", Size: 2000, UsageCount: 5, CreatedAt: time.Now().Add(-90 * day), LastUsedAt: time.Now().Add(-10 * day)},
		engine.CacheRecord{ID: "cccccccccccccccc", Type: "internal", Size: 9000, UsageCount: 2, CreatedAt: time.Now().Add(-2 * day), LastUsedAt: time.Now().Add(-1 * day),
			Parents: []string{"bbbbbbbbbbbbbbbb"}},
		engine.CacheRecord{ID: "dddddddddddddddd", Type: "source.local", Size: 500, UsageCount: 1, CreatedAt: time.Now().Add(-90 * day), LastUsedAt: time.Now().Add(-50 * day)},
	)
	var out, errOut bytes.Buffer
	if code := Run(context.Background(), []string{"cache"}, nil, &out, &errOut, host); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[0], "ID ") || !strings.Contains(lines[0], "LIFECYCLE") {
		t.Fatalf("table:\n%s", out.String())
	}
	// Dead first, the largest first; then stale, then used.
	for i, want := range []string{"aaaaaaaaaaaa   regular           dead", "dddddddddddd   source.local      dead",
		"bbbbbbbbbbbb   exec.cachemount   stale       2kB    5      10 days ago    0 ", "cccccccccccc   internal          used"} {
		if !strings.HasPrefix(lines[i+1], want) {
			t.Errorf("row %d: %q, want prefix %q", i+1, lines[i+1], want)
		}
	}
	if !strings.HasSuffix(lines[3], "last used 10 days ago, outside its 7d retention, used 5 times") || !strings.Contains(lines[4], " 1         last used") {
		t.Errorf("reason, and the child's parent count:\n%s\n%s", lines[3], lines[4])
	}
	for _, want := range []string{
		"LIFECYCLE   RECORDS   SIZE\ndead        2         3.5kB\nstale       1         2kB\nused        1         9kB\n",
		// By priority, not by name: source.local (1) before exec.cachemount (2).
		"CATEGORY          RECORDS   SIZE   PRIORITY   RETENTION\nsource.local      1         500B   1          7d\nexec.cachemount   1         2kB    2          7d\nregular           1         3kB    3          7d\ninternal          1         9kB    last       7d\n",
		"Dead: not used for 30d, or outside retention and never reused. Priority 1 is removed first.",
	} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("totals lack %q:\n%s", want, errOut.String())
		}
	}

	if strings.Contains(errOut.String(), "created") {
		t.Errorf("a stage without records is listed:\n%s", errOut.String())
	}

	out.Reset()
	Run(context.Background(), []string{"cache", "--json"}, nil, &out, &errOut, host)
	var recs []cacheRecord
	if err := json.Unmarshal(out.Bytes(), &recs); err != nil || len(recs) != 4 || recs[0].Lifecycle != gc.StageDead ||
		recs[2].Priority != 2 || recs[3].Priority != 0 || recs[0].LifecycleReason == "" {
		t.Errorf("--json: %s %v", out.String(), err)
	}

	out.Reset()
	errOut.Reset()
	Run(context.Background(), []string{"cache"}, nil, &out, &errOut, cacheHost())
	if !strings.Contains(errOut.String(), "No build cache records.") {
		t.Errorf("empty: %q", errOut.String())
	}
}

func TestReportCacheLifecycle(t *testing.T) {
	var b strings.Builder
	writeExplorer(&b, report.Report{}, "", explorerExtras{stages: []cacheTotal{{"dead", 2, 3500}, {"used", 1, 9000}}})
	if !strings.Contains(b.String(), "Lifecycle:        2 dead (3.5kB), 1 used (9kB) (orca cache)") {
		t.Errorf("explorer:\n%s", b.String())
	}
	b.Reset()
	writeExplorer(&b, report.Report{}, "", explorerExtras{})
	if strings.Contains(b.String(), "Lifecycle") {
		t.Errorf("no records, yet a lifecycle row:\n%s", b.String())
	}
}
