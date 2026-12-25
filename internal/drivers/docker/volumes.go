package docker

import (
	"context"
	"fmt"
	"time"

	"github.com/moby/moby/client"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

func (c *Client) Volumes(ctx context.Context) ([]engine.Volume, error) {
	res, err := c.api.VolumeList(ctx, client.VolumeListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}

	out := make([]engine.Volume, 0, len(res.Items))
	for _, v := range res.Items {
		// CreatedAt is RFC 3339; a missing or malformed value is left zero.
		created, _ := time.Parse(time.RFC3339, v.CreatedAt)
		out = append(out, engine.Volume{
			Name:       v.Name,
			Driver:     v.Driver,
			Mountpoint: v.Mountpoint,
			Scope:      v.Scope,
			CreatedAt:  created,
			Labels:     v.Labels,
			Options:    v.Options,
		})
	}
	return out, nil
}

func (c *Client) VolumeUsage(ctx context.Context) (map[string]engine.VolumeUsage, error) {
	res, err := c.api.DiskUsage(ctx, client.DiskUsageOptions{Volumes: true, Verbose: true})
	if err != nil {
		return nil, fmt.Errorf("volume disk usage: %w", err)
	}

	out := make(map[string]engine.VolumeUsage, len(res.Volumes.Items))
	for _, v := range res.Volumes.Items {
		u := engine.VolumeUsage{Size: -1, RefCount: -1}
		if v.UsageData != nil {
			u = engine.VolumeUsage{Size: v.UsageData.Size, RefCount: v.UsageData.RefCount}
		}
		out[v.Name] = u
	}
	return out, nil
}
