package telemetry

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/drivers/jsonl"
	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/fsmeasure"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/pressure"
	"github.com/HamzaGbada/orca/internal/modules/usage"
)

var t0 = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

func hours(h float64) time.Time { return t0.Add(time.Duration(h * float64(time.Hour))) }

func TestNewSnapshot(t *testing.T) {
	inv := inventory.Inventory{CollectedAt: t0.Add(time.Second), DaemonTime: t0, Host: inventory.Host{ID: "d1"}, ImagesSize: 500,
		Disk: &pressure.Status{Capacity: fsmeasure.Capacity{TotalBytes: 1000, UsedBytes: 700}},
		Containers: []inventory.Container{
			{Container: engine.Container{ID: "c1", Name: "web", SizeRw: 10}, Log: inventory.Log{Size: 40}},
			{Container: engine.Container{ID: "c2", Name: "db", SizeRw: -1}, Log: inventory.Log{Size: -1}},
		},
		Volumes:    []inventory.Volume{{Volume: engine.Volume{Name: "v1"}, Size: 30}, {Volume: engine.Volume{Name: "v2"}, Size: -1}},
		BuildCache: []inventory.CacheEntry{{CacheRecord: engine.CacheRecord{Size: 7}}, {CacheRecord: engine.CacheRecord{Size: 8}}},
	}
	s := NewSnapshot(inv)
	if s.Time != t0 || s.Daemon != "d1" || s.DiskUsed != 700 || s.DiskTotal != 1000 || s.Images != 500 || s.Containers != 10 ||
		s.Logs != 40 || s.Volumes != 30 || s.BuildCache != 15 || len(s.LogSizes) != 1 || s.LogSizes["c1"] != (Log{"web", 40}) ||
		len(s.VolumeSizes) != 1 || s.VolumeSizes["v1"] != 30 {
		t.Errorf("%+v", s)
	}
	inv.DaemonTime, inv.Disk = time.Time{}, nil
	if s := NewSnapshot(inv); s.Time != inv.CollectedAt || s.DiskUsed != -1 || s.DiskTotal != -1 {
		t.Errorf("no daemon time, no disk: %+v", s)
	}
}

func TestRecordReadTrim(t *testing.T) {
	d := jsonl.Dir(t.TempDir())
	r := NewRecorder(d)
	nov := time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC)
	for _, u := range []Use{
		{Time: hours(1), Daemon: "d1", Kind: "image", ID: "i"},
		{Time: nov.In(time.FixedZone("UTC+1", 3600)), Daemon: "d1", Kind: "volume", ID: "v"}, // written after, an older month (in UTC)
		{Time: hours(2), Daemon: "d2", Kind: "image", ID: "other"},
		{Time: hours(0), Daemon: "d1", Kind: "image", ID: "early"}, // out of order in its file
	} {
		if err := r.Use(u); err != nil {
			t.Fatal(err)
		}
	}
	for i, h := range []float64{0, 0.5, 1, 3} {
		ok, err := r.Snapshot(Snapshot{Time: hours(h), Daemon: "d1", Images: int64(i)})
		if err != nil || ok != (h != 0.5) {
			t.Errorf("snapshot at %vh: recorded %v %v", h, ok, err)
		}
	}
	names, _ := d.Names()
	if !slices.Equal(names, []string{"telemetry-snapshots-2026-12.jsonl", "telemetry-uses-2026-11.jsonl", "telemetry-uses-2026-12.jsonl"}) {
		t.Errorf("files %v", names)
	}

	uses, err := ReadUses(d, "d1", time.Time{})
	if err != nil || len(uses) != 3 || uses[0].ID != "v" || uses[1].ID != "early" || uses[2].ID != "i" {
		t.Errorf("uses %+v %v", uses, err)
	}
	if uses, _ := ReadUses(d, "d1", hours(0.5)); len(uses) != 1 || uses[0].ID != "i" {
		t.Errorf("since: %+v", uses)
	}
	snaps, err := ReadSnapshots(d, "d1", hours(1))
	if err != nil || len(snaps) != 2 || snaps[0].Images != 2 || snaps[1].Images != 3 {
		t.Errorf("snapshots %+v %v", snaps, err)
	}
	if err := d.Append("telemetry-uses-2026-12.jsonl", []byte(`{"time": 3}`)); err != nil { // does not decode
		t.Fatal(err)
	}
	if uses, err := ReadUses(d, "d1", time.Time{}); err != nil || len(uses) != 3 {
		t.Errorf("an undecodable record: %d %v", len(uses), err)
	}

	// November ended Dec 1: kept with 20 days, removed with 19 (on Dec 20, 10:00).
	if removed, err := Trim(d, t0, 20*24*time.Hour); err != nil || len(removed) != 0 {
		t.Errorf("trimmed %v %v", removed, err)
	}
	if err := d.Append("telemetry-uses-junk.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	removed, err := Trim(d, t0, 19*24*time.Hour)
	if err != nil || !slices.Equal(removed, []string{"telemetry-uses-2026-11.jsonl"}) {
		t.Errorf("trimmed %v %v", removed, err)
	}
	if names, _ := d.Names(); len(names) != 3 {
		t.Errorf("left %v", names)
	}
	if _, err := Trim(failing{}, t0, time.Hour); err == nil {
		t.Error("a failed removal is not reported")
	}
}

// failing lists one old file and cannot remove it.
type failing struct{ Store }

func (failing) Names() ([]string, error) { return []string{"telemetry-uses-2000-01.jsonl"}, nil }
func (failing) Remove(string) error      { return errors.New("read-only") }

func TestIntervals(t *testing.T) {
	var uses []Use
	for _, h := range []float64{0, 2, 3, 7} { // gaps 2, 1, 4: median 2h
		uses = append(uses, Use{Time: hours(h), Kind: "image", ID: "i"})
	}
	for _, h := range []float64{1, 25, 49} { // 24h, 24h
		uses = append(uses, Use{Time: hours(h), Kind: "volume", ID: "v"})
	}
	uses = append(uses, Use{Time: hours(5), Kind: "volume", ID: "twice"}, Use{Time: hours(6), Kind: "volume", ID: "twice"})
	slices.SortStableFunc(uses, func(a, b Use) int { return a.Time.Compare(b.Time) })
	images, volumes := Intervals(uses)
	if len(images) != 1 || images["i"] != (usage.Interval{Every: 2 * time.Hour, Uses: 4}) ||
		len(volumes) != 1 || volumes["v"] != (usage.Interval{Every: 24 * time.Hour, Uses: 3}) {
		t.Errorf("images %v volumes %v", images, volumes)
	}
}

func TestLogRates(t *testing.T) {
	snap := func(h float64, sizes map[string]int64) Snapshot {
		s := Snapshot{Time: hours(h), LogSizes: map[string]Log{}}
		for id, n := range sizes {
			s.LogSizes[id] = Log{Container: id, Size: n}
		}
		return s
	}
	snaps := []Snapshot{
		snap(0, map[string]int64{"steady": 1000, "rotated": 5000, "young": 0, "cut": 800}),
		snap(24, map[string]int64{"steady": 2000, "rotated": 100}),
		snap(36, map[string]int64{"steady": 2500, "rotated": 600, "young": 10, "cut": 900}),
	}
	now := hours(48)
	rates := LogRates(snaps, now, map[string]int64{"steady": 3000, "rotated": 1100, "young": 20, "cut": 10, "new": 5})
	// steady: 2000 over 48h; rotated: from 100 at 24h, 1000 over 24h;
	// young: from 0 at 0h, 20 over 48h; cut shrank since; new never seen.
	want := map[string]int64{"steady": 1000, "rotated": 1000, "young": 10}
	if len(rates) != len(want) || rates["steady"] != 1000 || rates["rotated"] != 1000 || rates["young"] != 10 {
		t.Errorf("rates %v, want %v", rates, want)
	}
	if r := LogRates(snaps[1:], hours(47.9), map[string]int64{"rotated": 1100}); len(r) != 0 {
		t.Errorf("under MinSpan: %v", r)
	}
	if r := LogRates(snaps[1:], hours(48), map[string]int64{"rotated": 1100}); r["rotated"] != 1000 {
		t.Errorf("at MinSpan: %v", r)
	}
}

func TestSummarize(t *testing.T) {
	snaps := []Snapshot{
		{Time: hours(0), DiskUsed: 100, Images: 10, VolumeSizes: map[string]int64{"db": 100, "tmp": 50}, LogSizes: map[string]Log{"c1": {"web", 10}}},
		{Time: hours(24), DiskUsed: 150, Images: 12, VolumeSizes: map[string]int64{"db": 300, "tmp": 40, "new": 5},
			LogSizes: map[string]Log{"c1": {"web", 30}, "c2": {"api", 7}}},
	}
	uses := []Use{
		{Time: hours(1), Kind: "image", ID: "sha256:a", Name: "app:1"},
		{Time: hours(2), Kind: "volume", ID: "db", Name: "db"},
		{Time: hours(3), Kind: "image", ID: "sha256:a", Name: "app:2"},
		{Time: hours(7), Kind: "image", ID: "sha256:a"},
		{Time: hours(9), Kind: "volume", ID: "db", Name: "db"},
	}
	s := Summarize(snaps, uses)
	if s.Snapshots != 2 || s.From != hours(0) || s.To != hours(24) || s.First.DiskUsed != 100 || s.Last.Images != 12 ||
		s.First.VolumeSizes != nil || s.Last.LogSizes != nil {
		t.Errorf("summary %+v", s)
	}
	// db grew 200 in a day; new appeared in the last one (no span: no rate);
	// tmp shrank.
	if len(s.Volumes) != 1 || s.Volumes[0] != (Growth{Name: "db", Then: 100, Now: 300, PerDay: 200}) {
		t.Errorf("volumes %+v", s.Volumes)
	}
	if len(s.Logs) != 1 || s.Logs[0] != (Growth{Name: "web", Then: 10, Now: 30, PerDay: 20}) {
		t.Errorf("logs %+v", s.Logs)
	}
	if len(s.Uses) != 2 || s.Uses[0] != (UseTotal{Kind: "image", ID: "sha256:a", Name: "app:2", Uses: 3, Last: hours(7), Every: 2 * time.Hour}) ||
		s.Uses[1] != (UseTotal{Kind: "volume", ID: "db", Name: "db", Uses: 2, Last: hours(9)}) { // two uses: no interval
		t.Errorf("uses %+v", s.Uses)
	}
	if e := Summarize(nil, nil); e.Snapshots != 0 || e.Volumes == nil || e.Uses == nil {
		t.Errorf("empty %+v", e)
	}
}

func TestGrownOrder(t *testing.T) {
	snaps := []Snapshot{
		{Time: hours(0), VolumeSizes: map[string]int64{"a": 0, "b": 0, "c": 0}},
		{Time: hours(48), VolumeSizes: map[string]int64{"a": 10, "b": 30, "c": 30}},
	}
	s := Summarize(snaps, nil)
	if len(s.Volumes) != 3 || s.Volumes[0].Name != "b" || s.Volumes[1].Name != "c" || s.Volumes[2].Name != "a" || s.Volumes[0].PerDay != 15 {
		t.Errorf("%+v", s.Volumes)
	}
}
