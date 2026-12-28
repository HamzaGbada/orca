package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"
	_ "time/tzdata" // Europe/Paris on any machine
)

func inParis(t *testing.T) *time.Location {
	t.Helper()
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Local
	time.Local = paris
	t.Cleanup(func() { time.Local = old })
	return paris
}

func TestNext(t *testing.T) {
	paris := inParis(t)
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, paris)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	daily := Config{Mode: Daily, At: Clock{3, 0}}
	weekly := Config{Mode: Weekly, At: Clock{3, 0}, Day: time.Sunday}
	for _, tt := range []struct {
		name string
		c    Config
		from string
		want string
	}{
		{"before today's time", daily, "2026-12-24 02:59", "2026-12-24 03:00"},
		{"at the time: the next day", daily, "2026-12-24 03:00", "2026-12-25 03:00"},
		{"after", daily, "2026-12-24 15:00", "2026-12-25 03:00"},
		{"end of year", daily, "2026-12-31 23:00", "2027-01-01 03:00"},
		// 2027-03-28: clocks go forward at 02:00 in Paris; 03:00 still exists.
		{"daylight saving starts", daily, "2027-03-27 04:00", "2027-03-28 03:00"},
		{"daylight saving ends", daily, "2027-10-30 04:00", "2027-10-31 03:00"},
		{"weekly, later this week", weekly, "2026-12-24 10:00", "2026-12-27 03:00"}, // Thursday -> Sunday
		{"weekly, the day itself, before", weekly, "2026-12-27 01:00", "2026-12-27 03:00"},
		{"weekly, the day itself, after", weekly, "2026-12-27 03:00", "2027-01-03 03:00"},
	} {
		if got := tt.c.Next(at(tt.from)); !got.Equal(at(tt.want)) {
			t.Errorf("%s: Next(%s) = %s, want %s", tt.name, tt.from, got, tt.want)
		}
	}
	// Disk pressure: every interval.
	from := at("2026-12-24 10:00")
	if got := (Config{Mode: DiskPressure, Interval: 15 * time.Minute}).Next(from); !got.Equal(from.Add(15 * time.Minute)) {
		t.Errorf("disk-pressure next %s", got)
	}
	// A time of day across the daylight-saving change, in UTC: 03:00 Paris
	// is 02:00 UTC in winter and 01:00 UTC in summer.
	if got := daily.Next(at("2027-03-27 04:00")).UTC().Hour(); got != 1 {
		t.Errorf("summer 03:00 Paris is %d:00 UTC, want 1:00", got)
	}
}

func TestParseClock(t *testing.T) {
	if c, err := ParseClock("03:05"); err != nil || c != (Clock{3, 5}) || c.String() != "03:05" {
		t.Errorf("03:05: %v %v", c, err)
	}
	if c, err := ParseClock("3:05"); err != nil || c != (Clock{3, 5}) {
		t.Errorf("3:05: %v %v", c, err)
	}
	for _, s := range []string{"24:00", "12:60", "noon", ""} {
		if _, err := ParseClock(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

// guard fails a test whose scheduler loops without end (a due time that
// never moves on) instead of letting it eat memory.
func guard(t *testing.T, n int) {
	t.Helper()
	if n > 20 {
		t.Fatalf("%d cycles: the scheduler loops", n)
	}
}

// fakeClock is a wall clock that sleeping advances.
type fakeClock struct {
	now    time.Time
	naps   []time.Duration
	jump   map[int]time.Duration // after nap n (1-based), the clock also jumps (a suspended machine)
	cancel func()
	stopAt int                   // cancel during this nap
	wakeAt map[int]time.Duration // nap n is woken after this long
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration, _ <-chan struct{}) Nap {
	if len(c.naps) > 10000 {
		panic("the scheduler never reaches its due time")
	}
	c.naps = append(c.naps, d)
	if len(c.naps) == c.stopAt {
		c.cancel()
		return Cancelled
	}
	if w, ok := c.wakeAt[len(c.naps)]; ok && w < d {
		c.now = c.now.Add(w)
		return Woken
	}
	c.now = c.now.Add(d + c.jump[len(c.naps)])
	if ctx.Err() != nil {
		return Cancelled
	}
	return Slept
}

func TestRun(t *testing.T) {
	paris := inParis(t)
	start := time.Date(2026, 12, 24, 2, 58, 0, 0, paris)
	ctx, cancel := context.WithCancel(context.Background())
	clock := &fakeClock{now: start, cancel: cancel}
	var cycles, nexts []time.Time
	cycle := func(context.Context) error {
		cycles = append(cycles, clock.now)
		guard(t, len(cycles))
		if len(cycles) == 2 {
			clock.stopAt = len(clock.naps) + 1 // stop while waiting for the third
		}
		return nil
	}
	err := Run(ctx, Config{Mode: Daily, At: Clock{3, 0}}, clock.Now, clock.Sleep, nil, cycle, func(at time.Time) { nexts = append(nexts, at) })
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Time{time.Date(2026, 12, 24, 3, 0, 0, 0, paris), time.Date(2026, 12, 25, 3, 0, 0, 0, paris)}
	if len(cycles) != 2 || !cycles[0].Equal(want[0]) || !cycles[1].Equal(want[1]) {
		t.Errorf("cycles at %v, want %v", cycles, want)
	}
	if len(nexts) != 3 || !nexts[2].Equal(time.Date(2026, 12, 26, 3, 0, 0, 0, paris)) {
		t.Errorf("next times %v", nexts)
	}
	// Never a nap longer than a minute.
	for _, n := range clock.naps {
		if n > time.Minute || n <= 0 {
			t.Fatalf("nap %s", n)
		}
	}
	if clock.naps[0] != time.Minute || clock.naps[1] != time.Minute {
		t.Errorf("first naps %v", clock.naps[:2])
	}
}

func TestRunAfterASuspend(t *testing.T) {
	// Asleep from 02:59 until 09:00: GC runs at wake-up, once, then the
	// next day at 03:00.
	paris := inParis(t)
	ctx, cancel := context.WithCancel(context.Background())
	clock := &fakeClock{now: time.Date(2026, 12, 24, 2, 59, 0, 0, paris), cancel: cancel, jump: map[int]time.Duration{1: 6 * time.Hour}}
	var cycles []time.Time
	var nexts []time.Time
	cycle := func(context.Context) error {
		cycles = append(cycles, clock.now)
		guard(t, len(cycles))
		clock.stopAt = len(clock.naps) + 1
		return nil
	}
	if err := Run(ctx, Config{Mode: Daily, At: Clock{3, 0}}, clock.Now, clock.Sleep, nil, cycle, func(at time.Time) { nexts = append(nexts, at) }); err != nil {
		t.Fatal(err)
	}
	if len(cycles) != 1 || !cycles[0].Equal(time.Date(2026, 12, 24, 9, 0, 0, 0, paris)) {
		t.Errorf("cycles %v", cycles)
	}
	if len(nexts) != 2 || !nexts[1].Equal(time.Date(2026, 12, 25, 3, 0, 0, 0, paris)) {
		t.Errorf("next %v", nexts)
	}
}

func TestRunDiskPressure(t *testing.T) {
	// Checked at once, then every interval; a cycle error that ends the
	// daemon is returned.
	ctx := context.Background()
	start := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: start}
	var cycles []time.Time
	cycle := func(context.Context) error {
		cycles = append(cycles, clock.now)
		guard(t, len(cycles))
		if len(cycles) == 3 {
			return ErrNoDisk
		}
		return nil
	}
	err := Run(ctx, Config{Mode: DiskPressure, Interval: 5 * time.Minute}, clock.Now, clock.Sleep, nil, cycle, func(time.Time) {})
	if !errors.Is(err, ErrNoDisk) {
		t.Fatalf("err %v", err)
	}
	for i, c := range cycles {
		if want := start.Add(time.Duration(i) * 5 * time.Minute); !c.Equal(want) {
			t.Errorf("cycle %d at %s, want %s", i, c, want)
		}
	}
}

func TestRunStopsDuringACycle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	clock := &fakeClock{now: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}
	n := 0
	cycle := func(context.Context) error { n++; cancel(); return nil }
	if err := Run(ctx, Config{Mode: DiskPressure, Interval: time.Minute}, clock.Now, clock.Sleep, nil, cycle, func(time.Time) {}); err != nil || n != 1 || len(clock.naps) != 0 {
		t.Errorf("err %v, cycles %d, naps %v", err, n, clock.naps)
	}
}

// In disk-pressure mode an early check comes when woken, EarlyGap after
// the last cycle at the earliest; in the other modes a wake changes
// nothing.
func TestRunWakes(t *testing.T) {
	start := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	// Interval 15m; naps last a minute at most (maxNap). Cycle 1 at 10:00.
	// Nap 1 woken at 10:00:20: due moves to 10:01 (EarlyGap), cycle 2
	// then. Naps 3-6 reach 10:05, nap 7 is woken 30s in: cycle 3 at once.
	clock := &fakeClock{now: start, cancel: cancel, wakeAt: map[int]time.Duration{1: 20 * time.Second, 7: 30 * time.Second}}
	var cycles, nexts []time.Time
	cycle := func(context.Context) error {
		cycles = append(cycles, clock.now)
		if len(cycles) == 3 {
			clock.stopAt = len(clock.naps) + 1
		}
		return nil
	}
	if err := Run(ctx, Config{Mode: DiskPressure, Interval: 15 * time.Minute}, clock.Now, clock.Sleep, make(chan struct{}), cycle,
		func(at time.Time) { nexts = append(nexts, at) }); err != nil {
		t.Fatal(err)
	}
	want := []time.Time{start, start.Add(time.Minute), start.Add(5*time.Minute + 30*time.Second)}
	if len(cycles) != 3 || !cycles[0].Equal(want[0]) || !cycles[1].Equal(want[1]) || !cycles[2].Equal(want[2]) {
		t.Errorf("cycles %v, want %v", cycles, want)
	}
	if len(nexts) != 6 || !nexts[2].Equal(start.Add(time.Minute)) { // 10:00, 10:15, early 10:01, 10:16, early 10:05:30, 10:20:30
		t.Errorf("nexts %v", nexts)
	}

	// Daily: woken, it runs as it would have, at 03:00 only.
	daily := func(wakeAt map[int]time.Duration) []time.Time {
		ctx, cancel := context.WithCancel(context.Background())
		clock = &fakeClock{now: start, cancel: cancel, wakeAt: wakeAt}
		cycles = nil
		if err := Run(ctx, Config{Mode: Daily, At: Clock{3, 0}}, clock.Now, clock.Sleep, make(chan struct{}), cycle, func(time.Time) {}); err != nil {
			t.Fatal(err)
		}
		return cycles
	}
	plain, woken := daily(nil), daily(map[int]time.Duration{1: time.Second, 2: time.Second})
	if len(woken) != 3 || !woken[0].Equal(plain[0]) || !woken[0].After(start.Add(12*time.Hour)) {
		t.Errorf("daily cycles woken %v, plain %v", woken, plain)
	}
}

func TestSleep(t *testing.T) {
	wake := make(chan struct{}, 1)
	if n := Sleep(context.Background(), time.Millisecond, wake); n != Slept {
		t.Errorf("elapsed: %v", n)
	}
	wake <- struct{}{}
	if n := Sleep(context.Background(), time.Hour, wake); n != Woken {
		t.Errorf("woken: %v", n)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if n := Sleep(ctx, time.Hour, nil); n != Cancelled {
		t.Errorf("cancelled: %v", n)
	}
}

func TestRunInterval(t *testing.T) {
	// At once, then every interval from the end of the last cycle; a wake
	// changes nothing.
	start := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	clock := &fakeClock{now: start, cancel: cancel, wakeAt: map[int]time.Duration{1: 20 * time.Second}}
	var cycles []time.Time
	cycle := func(context.Context) error {
		cycles = append(cycles, clock.now)
		clock.now = clock.now.Add(time.Minute) // a cycle takes a minute
		if len(cycles) == 3 {
			clock.stopAt = len(clock.naps) + 1
		}
		return nil
	}
	if err := Run(ctx, Config{Mode: Interval, Interval: 6 * time.Hour}, clock.Now, clock.Sleep, make(chan struct{}), cycle, func(time.Time) {}); err != nil {
		t.Fatal(err)
	}
	want := []time.Time{start, start.Add(6*time.Hour + time.Minute), start.Add(12*time.Hour + 2*time.Minute)}
	if len(cycles) != 3 || !cycles[0].Equal(want[0]) || !cycles[1].Equal(want[1]) || !cycles[2].Equal(want[2]) {
		t.Errorf("cycles %v, want %v", cycles, want)
	}
	if next := (Config{Mode: Interval, Interval: time.Hour}).Next(start); !next.Equal(start.Add(time.Hour)) {
		t.Errorf("next %s", next)
	}
}
