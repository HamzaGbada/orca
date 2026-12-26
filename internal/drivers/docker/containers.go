package docker

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

func (c *Client) Containers(ctx context.Context, withSize bool) ([]engine.Container, error) {
	res, err := c.api.ContainerList(ctx, client.ContainerListOptions{All: true, Size: withSize})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}

	out := make([]engine.Container, 0, len(res.Items))
	for _, s := range res.Items {
		ct := engine.Container{
			ID:         s.ID,
			ImageID:    s.ImageID,
			ImageRef:   s.Image,
			CreatedAt:  time.Unix(s.Created, 0),
			State:      string(s.State),
			Labels:     s.Labels,
			SizeRw:     -1,
			SizeRootFs: -1,
		}
		if len(s.Names) > 0 {
			ct.Name = strings.TrimPrefix(s.Names[0], "/")
		}
		if withSize {
			ct.SizeRw = s.SizeRw
			ct.SizeRootFs = s.SizeRootFs
		}
		for _, m := range s.Mounts {
			ct.Mounts = append(ct.Mounts, engine.Mount{
				Type:        string(m.Type),
				Name:        m.Name,
				Source:      m.Source,
				Destination: m.Destination,
				ReadOnly:    !m.RW,
			})
		}
		if s.NetworkSettings != nil {
			for name := range s.NetworkSettings.Networks {
				ct.Networks = append(ct.Networks, name)
			}
			sort.Strings(ct.Networks)
		}
		out = append(out, ct)
	}
	return out, nil
}

func (c *Client) ContainerChanges(ctx context.Context, containerID string) ([]engine.Change, error) {
	res, err := c.api.ContainerDiff(ctx, containerID, client.ContainerDiffOptions{})
	if err != nil {
		return nil, fmt.Errorf("container changes %s: %w", containerID, notFound(err))
	}
	changes := make([]engine.Change, len(res.Changes))
	for i, ch := range res.Changes {
		kind := engine.ChangeModified
		switch ch.Kind {
		case container.ChangeAdd:
			kind = engine.ChangeAdded
		case container.ChangeDelete:
			kind = engine.ChangeDeleted
		}
		changes[i] = engine.Change{Path: ch.Path, Kind: kind}
	}
	return changes, nil
}

func (c *Client) ContainerStat(ctx context.Context, containerID, path string) (engine.PathStat, error) {
	res, err := c.api.ContainerStatPath(ctx, containerID, client.ContainerStatPathOptions{Path: path})
	if err != nil {
		return engine.PathStat{}, fmt.Errorf("stat %s in container %s: %w", path, containerID, notFound(err))
	}
	return engine.PathStat{Size: res.Stat.Size, Regular: res.Stat.Mode.IsRegular(), ModTime: res.Stat.Mtime}, nil
}

func (c *Client) ContainerDetails(ctx context.Context, containerID string) (engine.ContainerDetails, error) {
	res, err := c.api.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		return engine.ContainerDetails{}, fmt.Errorf("inspect container %s: %w", containerID, notFound(err))
	}

	ct := res.Container
	d := engine.ContainerDetails{ImageID: ct.Image, LogPath: ct.LogPath}
	if ct.State != nil {
		d.StartedAt = parseTime(ct.State.StartedAt)
		d.FinishedAt = parseTime(ct.State.FinishedAt)
	}
	if ct.HostConfig != nil {
		d.RestartPolicy = string(ct.HostConfig.RestartPolicy.Name)
		d.LogDriver = ct.HostConfig.LogConfig.Type
		d.LogOptions = ct.HostConfig.LogConfig.Config
	}
	return d, nil
}
