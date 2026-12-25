package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"syscall"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/extensions/remover"
)

// This file is the only one in Orca that calls mutating Moby methods
// (ADR 0002), each with its safe options: nothing forced, nothing pruned
// beyond the one resource named. TestDockerDriverIsReadOnly enforces both.

var _ remover.Remover = (*Client)(nil)

func (c *Client) RemoveImage(ctx context.Context, imageID string) error {
	img, err := c.api.ImageInspect(ctx, imageID)
	if err != nil {
		return fmt.Errorf("inspect image %s: %w", imageID, removal(err))
	}
	if img.ID != imageID {
		return fmt.Errorf("image %s: Docker resolves it to image %s; refusing anything but an exact ID", imageID, img.ID)
	}
	// Docker removes an ID tagged in one repository with all its tags; in
	// several, it wants force. Untag the other repositories first.
	repos := map[string][]string{}
	for _, ref := range slices.Concat(img.RepoTags, img.RepoDigests) {
		repos[repository(ref)] = append(repos[repository(ref)], ref)
	}
	layers := chainIDs(img.RootFS.Layers)
	names := sortedKeys(repos)
	if len(names) > 1 {
		// Untagging can't be undone: check first what would make Docker
		// refuse the final removal, as it does itself for a single call.
		if err := c.imageRemovable(ctx, imageID); err != nil {
			return err
		}
	}
	for _, repo := range names[min(1, len(names)):] {
		for _, ref := range repos[repo] {
			if err := c.untag(ctx, imageID, ref, layers); err != nil {
				return err
			}
		}
	}
	return c.removeImage(ctx, imageID, imageID, layers)
}

// imageRemovable reports why Docker would refuse to remove the image
// without force: a container (running or not) uses it, or a child image
// depends on it.
func (c *Client) imageRemovable(ctx context.Context, imageID string) error {
	cs, err := c.Containers(ctx, false)
	if err != nil {
		return err
	}
	for _, ct := range cs {
		if ct.ImageID == imageID {
			return fmt.Errorf("image %s: used by container %s; nothing untagged", imageID, ct.Name)
		}
	}
	imgs, err := c.Images(ctx)
	if err != nil {
		return err
	}
	for _, img := range imgs {
		if img.ParentID == imageID {
			return fmt.Errorf("image %s: image %s depends on it; nothing untagged", imageID, img.ID)
		}
	}
	return nil
}

// untag removes one reference, only if it still names the image. A digest
// reference can't move; a tag can, so the check comes right before the
// call.
func (c *Client) untag(ctx context.Context, imageID, ref string, layers map[string]bool) error {
	now, err := c.api.ImageInspect(ctx, ref)
	switch {
	case cerrdefs.IsNotFound(err):
		return nil // already gone
	case err != nil:
		return fmt.Errorf("inspect %s: %w", ref, removal(err))
	case now.ID != imageID:
		return fmt.Errorf("image %s: %s now names image %s; left alone", imageID, ref, now.ID)
	}
	return c.removeImage(ctx, imageID, ref, layers)
}

// removeImage makes one ImageRemove call, and checks that no image other
// than imageID was deleted. Docker also lists the image's layers it
// deleted, those no other image holds, by their layer store ID (layers).
func (c *Client) removeImage(ctx context.Context, imageID, ref string, layers map[string]bool) error {
	res, err := c.api.ImageRemove(ctx, ref, client.ImageRemoveOptions{Force: false, PruneChildren: false})
	if err != nil {
		return fmt.Errorf("remove image %s: %w", ref, removal(err))
	}
	for _, item := range res.Items {
		if item.Deleted != "" && item.Deleted != imageID && !layers[item.Deleted] {
			return fmt.Errorf("remove image %s: Docker also deleted image %s", ref, item.Deleted)
		}
	}
	return nil
}

// repository is a reference without its tag or digest: "nginx" for
// "nginx:1.27" and "nginx@sha256:...", "localhost:5000/app" for
// "localhost:5000/app:1".
func repository(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		return ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i]
	}
	return ref
}

// chainIDs are the layer store IDs of an image's layers (the OCI ChainID):
// the first layer's DiffID, then the SHA-256 of the previous ChainID, a
// space and the layer's DiffID. The same computation as layers.ChainIDs,
// which a driver can't import; TestChainIDsMatchTheLayersModule keeps them
// equal.
func chainIDs(diffIDs []string) map[string]bool {
	ids := make(map[string]bool, len(diffIDs))
	chain := ""
	for i, d := range diffIDs {
		if i == 0 {
			chain = d
		} else {
			sum := sha256.Sum256([]byte(chain + " " + d))
			chain = "sha256:" + hex.EncodeToString(sum[:])
		}
		ids[chain] = true
	}
	return ids
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (c *Client) RemoveContainer(ctx context.Context, containerID string) error {
	_, err := c.api.ContainerRemove(ctx, containerID, client.ContainerRemoveOptions{Force: false, RemoveVolumes: false, RemoveLinks: false})
	if err != nil {
		return fmt.Errorf("remove container %s: %w", containerID, removal(err))
	}
	return nil
}

func (c *Client) RemoveVolume(ctx context.Context, name string) error {
	_, err := c.api.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: false})
	if err != nil {
		return fmt.Errorf("remove volume %s: %w", name, removal(err))
	}
	return nil
}

// RemoveBuildCache prunes the one record: All, since without it the
// builder prunes only dangling records, but always with the ID filter, and
// the report must list no other record.
func (c *Client) RemoveBuildCache(ctx context.Context, id string) (int64, error) {
	res, err := c.api.BuildCachePrune(ctx, client.BuildCachePruneOptions{All: true, Filters: make(client.Filters).Add("id", id)})
	if err != nil {
		return 0, fmt.Errorf("remove build cache %s: %w", id, removal(err))
	}
	r := res.Report
	for _, d := range r.CachesDeleted {
		if d != id {
			return int64(r.SpaceReclaimed), fmt.Errorf("remove build cache %s: the builder also removed record %s", id, d)
		}
	}
	if len(r.CachesDeleted) == 0 {
		records, err := c.BuildCache(ctx)
		if err != nil {
			return 0, err
		}
		if !slices.ContainsFunc(records, func(r engine.CacheRecord) bool { return r.ID == id }) {
			return 0, fmt.Errorf("build cache %s: %w", id, engine.ErrNotFound)
		}
		return 0, fmt.Errorf("remove build cache %s: the builder kept it (in use?)", id)
	}
	return int64(r.SpaceReclaimed), nil
}

// removal classifies an error of the removal path: engine.ErrNotFound for a
// resource that no longer exists, engine.ErrTransient for a failure worth
// retrying; anything else (in use, conflict, permission, invalid request,
// other daemon errors) is returned as is.
func removal(err error) error {
	switch {
	case cerrdefs.IsNotFound(err):
		return fmt.Errorf("%w: %v", engine.ErrNotFound, err)
	case transient(err):
		return fmt.Errorf("%w: %v", engine.ErrTransient, err)
	}
	return err
}

// transient reports a failure that can pass by itself: the daemon not
// answering (503, refused or timed-out connection: the client reports
// both as "Cannot connect to the Docker daemon"), a connection dropped
// or timed out mid-request, or a mount still being released ("device or
// resource busy"). The client's other connection failures (permission
// denied, socket missing, TLS) are permanent.
func transient(err error) bool {
	var netErr net.Error
	return cerrdefs.IsUnavailable(err) || errors.Is(err, context.DeadlineExceeded) ||
		client.IsErrConnectionFailed(err) && strings.Contains(err.Error(), "Cannot connect to the Docker daemon") ||
		errors.As(err, &netErr) && netErr.Timeout() ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		strings.Contains(err.Error(), "device or resource busy")
}
