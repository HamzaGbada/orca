package docker

import (
	"context"
	"fmt"

	"github.com/moby/moby/client"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

// BuildCache reads build cache records through the read-only disk usage
// endpoint. `docker builder prune` has no dry-run mode, so it is never used
// for inspection.
func (c *Client) BuildCache(ctx context.Context) ([]engine.CacheRecord, error) {
	res, err := c.api.DiskUsage(ctx, client.DiskUsageOptions{BuildCache: true, Verbose: true})
	if err != nil {
		return nil, fmt.Errorf("build cache disk usage: %w", err)
	}

	out := make([]engine.CacheRecord, 0, len(res.BuildCache.Items))
	for _, r := range res.BuildCache.Items {
		rec := engine.CacheRecord{
			ID:          r.ID,
			Parents:     r.Parents,
			Type:        r.Type,
			Description: r.Description,
			InUse:       r.InUse,
			Shared:      r.Shared,
			Size:        r.Size,
			CreatedAt:   r.CreatedAt,
			UsageCount:  r.UsageCount,
		}
		if r.LastUsedAt != nil {
			rec.LastUsedAt = *r.LastUsedAt
		}
		out = append(out, rec)
	}
	return out, nil
}
