package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/fsmeasure"
	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
)

// NewInspector reads resources through the read-only engine: one list call
// per inspection, so it always sees the engine's current state.
func NewInspector(e engine.Engine) Inspector { return engineInspector{e} }

type engineInspector struct{ e engine.Engine }

func (i engineInspector) Inspect(ctx context.Context, t gc.Type, id string) (Snapshot, error) {
	switch t {
	case gc.Image:
		imgs, err := i.e.Images(ctx)
		if err != nil {
			return Snapshot{}, err
		}
		for _, img := range imgs {
			if img.ID == id {
				return Snapshot{Names: img.RepoTags, Size: img.Size, Labels: img.Labels}, nil
			}
		}
	case gc.Container:
		cs, err := i.e.Containers(ctx, false)
		if err != nil {
			return Snapshot{}, err
		}
		for _, c := range cs {
			if c.ID == id {
				return Snapshot{Names: []string{c.Name}, Size: -1, State: c.State, Labels: c.Labels}, nil
			}
		}
	case gc.Volume:
		vs, err := i.e.Volumes(ctx)
		if err != nil {
			return Snapshot{}, err
		}
		for _, v := range vs {
			if v.Name == id {
				return Snapshot{Names: []string{v.Name}, Size: -1, Labels: v.Labels}, nil
			}
		}
	case gc.BuildCache:
		rs, err := i.e.BuildCache(ctx)
		if err != nil {
			return Snapshot{}, err
		}
		for _, r := range rs {
			if r.ID == id {
				s := Snapshot{Names: []string{r.Description}, Size: r.Size}
				if r.InUse {
					s.State = "in use"
				}
				return s, nil
			}
		}
	default:
		return Snapshot{}, fmt.Errorf("cannot inspect a %s", t)
	}
	return Snapshot{}, fmt.Errorf("%s %s: %w", t, id, engine.ErrNotFound)
}

// errKeptChanging means Docker changed during every attempt to take a
// fresh look at it.
var errKeptChanging = errors.New("Docker kept changing; the deletion set could not be re-validated")

// NewPlanner analyzes Docker afresh with the collector and the current
// policy.
func NewPlanner(c *inventory.Collector, p gc.Policy) Planner { return collectorPlanner{c.Collect, p} }

type collectorPlanner struct {
	collect func(context.Context) (inventory.Inventory, error)
	p       gc.Policy
}

func (cp collectorPlanner) Plan(ctx context.Context) (Checker, time.Time, error) {
	inv, err := cp.collect(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	switch {
	case !inv.Consistent:
		return nil, time.Time{}, errKeptChanging
	case inv.DaemonTime.IsZero():
		return nil, time.Time{}, errors.New("the daemon reports no clock, so changes cannot be watched")
	}
	a, err := gc.Analyze(inv, cp.p)
	if err != nil {
		return nil, time.Time{}, err
	}
	return a, inv.DaemonTime, nil
}

// NewDisk reads the free space of the filesystem holding dataRoot, the
// daemon's data root (a local daemon only).
func NewDisk(m fsmeasure.Measurer, dataRoot string) Disk { return fsDisk{m, dataRoot} }

type fsDisk struct {
	m    fsmeasure.Measurer
	root string
}

func (d fsDisk) Usage(ctx context.Context) (DiskUsage, error) {
	c, err := d.m.Capacity(ctx, d.root)
	return DiskUsage{Used: c.UsedBytes, Free: c.AvailBytes}, err
}
