package docker

import (
	"reflect"
	"testing"

	"github.com/moby/moby/api/types/storage"
)

func TestOverlay2LayerDirs(t *testing.T) {
	const root = "/var/lib/docker/overlay2/"
	tests := []struct {
		name   string
		gd     storage.DriverData
		layers int
		want   []string
	}{
		{
			name: "three layers, bottom first",
			gd: storage.DriverData{Name: "overlay2", Data: map[string]string{
				"UpperDir": root + "top/diff",
				"LowerDir": root + "mid/diff:" + root + "bottom/diff",
			}},
			layers: 3,
			want:   []string{root + "bottom", root + "mid", root + "top"},
		},
		{
			name:   "single layer has no LowerDir",
			gd:     storage.DriverData{Name: "overlay2", Data: map[string]string{"UpperDir": root + "only/diff"}},
			layers: 1,
			want:   []string{root + "only"},
		},
		{
			name: "count mismatch yields no mapping",
			gd: storage.DriverData{Name: "overlay2", Data: map[string]string{
				"UpperDir": root + "top/diff",
				"LowerDir": root + "bottom/diff",
			}},
			layers: 3,
		},
		{
			name:   "other driver yields no mapping",
			gd:     storage.DriverData{Name: "btrfs", Data: map[string]string{"UpperDir": root + "x/diff"}},
			layers: 1,
		},
		{
			name:   "unexpected path layout yields no mapping",
			gd:     storage.DriverData{Name: "overlay2", Data: map[string]string{"UpperDir": root + "top/merged"}},
			layers: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := overlay2LayerDirs(&tt.gd, tt.layers); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}
