package docker

import (
	"context"
	"fmt"

	"github.com/moby/moby/client"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

func (c *Client) Networks(ctx context.Context) ([]engine.Network, error) {
	res, err := c.api.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}

	out := make([]engine.Network, 0, len(res.Items))
	for _, n := range res.Items {
		out = append(out, engine.Network{
			ID:       n.ID,
			Name:     n.Name,
			Driver:   n.Driver,
			Scope:    n.Scope,
			Internal: n.Internal,
			Labels:   n.Labels,
		})
	}
	return out, nil
}
