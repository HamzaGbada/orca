package logs

import (
	"reflect"
	"testing"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/project"
)

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

const mib = 1 << 20

func ctr(name string, created time.Duration, l inventory.Log) inventory.Container {
	return inventory.Container{Container: engine.Container{ID: name + "-id", Name: name, CreatedAt: now.Add(-created)}, Log: l}
}

func TestAnalyze(t *testing.T) {
	day := 24 * time.Hour
	api := ctr("api", 10*day, inventory.Log{Driver: "json-file", Size: 4500 * mib, Unlimited: true, Large: true})
	api.Project = project.Ref{Name: "shop"}
	inv := inventory.Inventory{Containers: []inventory.Container{
		api, // 450MiB/day
		ctr("young", 30*time.Minute, inventory.Log{Driver: "json-file", Size: 100 * mib, Unlimited: true}), // too young to average
		ctr("unmeasured", 5*day, inventory.Log{Driver: "json-file", Size: -1, Unlimited: true}),
		ctr("hour", time.Hour, inventory.Log{Driver: "json-file", Size: 24, Unlimited: true}), // exactly the youngest averaged
		ctr("web", day, inventory.Log{Driver: "json-file", Options: map[string]string{"max-size": "10m", "max-file": "3"}, Size: 2 * mib}),
		ctr("one", day, inventory.Log{Driver: "json-file", Options: map[string]string{"max-size": "1g"}, Size: 0}),
		ctr("loc", day, inventory.Log{Driver: "local", Size: mib}),
		ctr("odd", day, inventory.Log{Driver: "json-file", Options: map[string]string{"max-size": "10m", "max-file": "many"}, Size: 1}),
		ctr("odd2", day, inventory.Log{Driver: "local", Options: map[string]string{"max-size": "huge"}, Size: 1}),
		ctr("journal", day, inventory.Log{Driver: "journald", Size: -1}),
		ctr("quiet", day, inventory.Log{Driver: "none", Size: -1}),
	}}
	got := Analyze(inv, now)
	var order []string
	byName := map[string]Entry{}
	for _, e := range got {
		order = append(order, e.Container)
		byName[e.Container] = e
	}
	if want := []string{"api", "one", "loc", "web", "hour", "young", "odd", "odd2", "journal", "quiet", "unmeasured"}; !reflect.DeepEqual(order, want) {
		t.Errorf("order %v, want %v (largest projection, then size, then name)", order, want)
	}
	want := map[string]Entry{
		"api":        {ContainerID: "api-id", Container: "api", Project: "shop", Driver: "json-file", Storage: Unlimited, Size: 4500 * mib, PerDay: 450 * mib, Projected: 4500*mib + 30*450*mib, Large: true},
		"young":      {ContainerID: "young-id", Container: "young", Driver: "json-file", Storage: Unlimited, Size: 100 * mib, PerDay: -1, Projected: -1},
		"unmeasured": {ContainerID: "unmeasured-id", Container: "unmeasured", Driver: "json-file", Storage: Unlimited, Size: -1, PerDay: -1, Projected: -1},
		"hour":       {ContainerID: "hour-id", Container: "hour", Driver: "json-file", Storage: Unlimited, Size: 24, PerDay: 576, Projected: 24 + 30*576},
		"web":        {ContainerID: "web-id", Container: "web", Driver: "json-file", Storage: Rotated, Size: 2 * mib, MaxSize: 10 * mib, MaxFile: 3, Cap: 30 * mib, PerDay: -1, Projected: 30 * mib},
		"one":        {ContainerID: "one-id", Container: "one", Driver: "json-file", Storage: Rotated, Size: 0, MaxSize: 1 << 30, MaxFile: 1, Cap: 1 << 30, PerDay: -1, Projected: 1 << 30},
		"loc":        {ContainerID: "loc-id", Container: "loc", Driver: "local", Storage: Rotated, Size: mib, MaxSize: 20 * mib, MaxFile: 5, Cap: 100 * mib, PerDay: -1, Projected: 100 * mib},
		"odd":        {ContainerID: "odd-id", Container: "odd", Driver: "json-file", Storage: Rotated, Size: 1, Cap: -1, PerDay: -1, Projected: -1},
		"odd2":       {ContainerID: "odd2-id", Container: "odd2", Driver: "local", Storage: Rotated, Size: 1, Cap: -1, PerDay: -1, Projected: -1},
		"journal":    {ContainerID: "journal-id", Container: "journal", Driver: "journald", Storage: External, Size: -1, PerDay: -1, Projected: -1},
		"quiet":      {ContainerID: "quiet-id", Container: "quiet", Driver: "none", Storage: None, Size: -1, PerDay: -1, Projected: -1},
	}
	for name, w := range want {
		if byName[name] != w {
			t.Errorf("%s\n got  %+v\n want %+v", name, byName[name], w)
		}
	}
	for _, opts := range []map[string]string{{"max-size": "0"}, {"max-file": "0"}} {
		if e := Analyze(inventory.Inventory{Containers: []inventory.Container{ctr("z", day, inventory.Log{Driver: "json-file", Options: opts})}}, now)[0]; e.Cap != -1 {
			t.Errorf("%v: cap %d, want -1 (unreadable)", opts, e.Cap)
		}
	}
	if p := Projected30(got); p != 4500*mib+30*450*mib+24+30*576 {
		t.Errorf("Projected30 %d: only unlimited logs count", p)
	}
	if Projected30(nil) != 0 {
		t.Error("no logs: 0")
	}
}

func TestRotationValidate(t *testing.T) {
	if err := DefaultRotation.Validate(); err != nil || DefaultRotation.Cap() != 30*mib {
		t.Errorf("default: %v %d", err, DefaultRotation.Cap())
	}
	for _, tt := range []struct {
		r    Rotation
		want string
	}{
		{Rotation{"lots", 3}, `logs.rotation.max_size: "lots" is not a size Docker accepts (e.g. 10m, 1g)`},
		{Rotation{"0", 3}, `logs.rotation.max_size: "0" is not a size Docker accepts (e.g. 10m, 1g)`},
		{Rotation{"10m", 0}, "logs.rotation.max_file must be 1 or more"},
	} {
		if err := tt.r.Validate(); err == nil || err.Error() != tt.want {
			t.Errorf("%+v: %v, want %q", tt.r, err, tt.want)
		}
	}
	if err := (Rotation{"1k", 1}).Validate(); err != nil {
		t.Errorf("smallest: %v", err)
	}
}
