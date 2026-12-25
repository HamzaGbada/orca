package docker

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/moby/moby/api/types/storage"
	"github.com/moby/moby/client"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
)

// Images lists all image records. All=true is required: with All=false the
// daemon hides untagged images that are the parent of another image, and
// those still hold layers on disk.
func (c *Client) Images(ctx context.Context) ([]engine.Image, error) {
	res, err := c.api.ImageList(ctx, client.ImageListOptions{All: true, SharedSize: true})
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}

	out := make([]engine.Image, 0, len(res.Items))
	for _, s := range res.Items {
		out = append(out, engine.Image{
			ID:          s.ID,
			ParentID:    s.ParentID,
			RepoTags:    realTags(s.RepoTags),
			RepoDigests: realDigests(s.RepoDigests),
			CreatedAt:   time.Unix(s.Created, 0),
			Size:        s.Size,
			SharedSize:  s.SharedSize,
			Labels:      s.Labels,
		})
	}
	return out, nil
}

// Older daemons report untagged images as "<none>:<none>" / "<none>@<none>".
func realTags(tags []string) []string {
	var out []string
	for _, t := range tags {
		if t != "<none>:<none>" {
			out = append(out, t)
		}
	}
	return out
}

func realDigests(digests []string) []string {
	var out []string
	for _, d := range digests {
		if d != "<none>@<none>" {
			out = append(out, d)
		}
	}
	return out
}

func (c *Client) ImageLayers(ctx context.Context, imageID string) (engine.ImageLayers, error) {
	res, err := c.api.ImageInspect(ctx, imageID)
	if err != nil {
		return engine.ImageLayers{}, fmt.Errorf("inspect image %s: %w", imageID, notFound(err))
	}

	layers := engine.ImageLayers{
		ImageID:    res.ID,
		RootFSType: res.RootFS.Type,
		DiffIDs:    res.RootFS.Layers,
	}
	if res.GraphDriver != nil {
		layers.StorageDriver = res.GraphDriver.Name
		layers.StorageDirs = overlay2LayerDirs(res.GraphDriver, len(res.RootFS.Layers))
	}
	return layers, nil
}

// overlay2LayerDirs maps each layer (bottom first) to its overlay2/<cache-id>
// directory using the image's GraphDriver data:
//
//	UpperDir = <root>/overlay2/<cache-id of top layer>/diff
//	LowerDir = <dir of layer n-1>/diff:<dir of layer n-2>/diff:...:<dir of layer 1>/diff
//
// It returns nil when the driver is not overlay2 or the directory count does
// not match the layer count, so callers never get a wrong mapping.
func overlay2LayerDirs(gd *storage.DriverData, layerCount int) []string {
	if gd.Name != "overlay2" || layerCount == 0 {
		return nil
	}

	topDown := []string{gd.Data["UpperDir"]}
	if lower := gd.Data["LowerDir"]; lower != "" {
		topDown = append(topDown, strings.Split(lower, ":")...)
	}
	if len(topDown) != layerCount {
		return nil
	}

	dirs := make([]string, layerCount)
	for i, d := range topDown {
		if path.Base(d) != "diff" {
			return nil
		}
		dirs[layerCount-1-i] = path.Dir(d)
	}
	return dirs
}

func (c *Client) ImageHistory(ctx context.Context, imageID string) ([]int64, error) {
	res, err := c.api.ImageHistory(ctx, imageID)
	if err != nil {
		return nil, fmt.Errorf("image history %s: %w", imageID, notFound(err))
	}
	// The API lists the newest step first.
	sizes := make([]int64, len(res.Items))
	for i, h := range res.Items {
		sizes[len(res.Items)-1-i] = h.Size
	}
	return sizes, nil
}
