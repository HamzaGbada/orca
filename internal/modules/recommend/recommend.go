// Package recommend is the volume recommendation engine (07 §4): it finds
// data that lives in containers' writable layers but would be better in a
// volume, and says so. It only reads, and never moves data: migrating
// application data is the application's job, not a storage GC's.
package recommend

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/HamzaGbada/orca/internal/extensions/engine"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
)

// Kind is what a recommendation is about.
type Kind string

const (
	// Persistent: a container writes under a data directory (a database's,
	// for example) that no volume covers, so the data lives and dies with
	// the container.
	Persistent Kind = "persistent-data"
	// LargeLayer: a container's writable layer is large, at least
	// Options.LargeLayer and its image's size: generated data that belongs
	// in a bind mount or a volume.
	LargeLayer Kind = "large-writable-layer"
	// CopyOnWrite: a container modified large files of its image. OverlayFS
	// copies a whole file into the writable layer on its first change, so
	// a one-byte change to a 6GB file costs 6GB (07 §6).
	CopyOnWrite Kind = "copy-on-write"
)

// MaxStats caps the files Recommend sizes per container for CopyOnWrite.
const MaxStats = 100

// Recommendation is one piece of advice about one container.
type Recommendation struct {
	Kind        Kind   `json:"kind"`
	ContainerID string `json:"container_id"`
	Container   string `json:"container"`
	Project     string `json:"project,omitempty"`
	// Path is the data directory written to (Persistent).
	Path string `json:"path,omitempty"`
	// WritableLayer is the container's writable layer size, -1 if unknown;
	// ImageSize, its image's.
	WritableLayer int64 `json:"writable_layer"`
	ImageSize     int64 `json:"image_size"`
	// Written are the directories with the most changed paths (added or
	// modified), most first: under Path for Persistent, anywhere for
	// LargeLayer.
	Written []Dir `json:"written,omitempty"`
	// Files are the large files copied up from the image, largest first
	// (CopyOnWrite).
	Files []File `json:"files,omitempty"`
	// Deleted counts the files of the image the container deleted (each a
	// whiteout in its writable layer): they still take space in the image.
	Deleted int `json:"deleted,omitempty"`
	// Recommended is what to use instead of the writable layer.
	Recommended string `json:"recommended"`
}

// File is a file of the image a container modified: its size, all of it
// in the writable layer, and when it was last modified.
type File struct {
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// Dir counts the changed paths under a directory.
type Dir struct {
	Path    string `json:"path"`
	Changes int    `json:"changes"`
}

// Report is what Recommend found.
type Report struct {
	Recommendations []Recommendation `json:"recommendations"`
	// Checked is the number of containers whose changes were read.
	Checked  int      `json:"checked"`
	Warnings []string `json:"warnings,omitempty"`
}

// Options configure the engine.
type Options struct {
	// LargeLayer is the smallest writable layer called large
	// (recommend.writable_layer_large); a layer smaller than its image is
	// never large.
	LargeLayer int64
	// CoWFile is the smallest copied-up file reported
	// (recommend.cow_file_large); containers whose writable layer is
	// smaller are not examined.
	CoWFile int64
	// DataPaths are data directories besides the built-in ones
	// (volumes.protected_paths).
	DataPaths []string
}

// BuiltinDataPaths are directories where well-known databases and brokers
// keep their data.
var BuiltinDataPaths = []string{
	"/var/lib/postgresql", "/var/lib/mysql", "/var/lib/mongodb", "/data/db", "/var/lib/redis",
	"/var/lib/rabbitmq", "/usr/share/elasticsearch/data", "/var/lib/clickhouse",
}

// Changes lists what a container changed in its writable layer, and
// describes its files.
type Changes interface {
	ContainerChanges(ctx context.Context, containerID string) ([]engine.Change, error)
	ContainerStat(ctx context.Context, containerID, path string) (engine.PathStat, error)
}

// Service recommends volumes for the connected engine. It only reads.
type Service struct {
	changes Changes
	opts    Options
}

func NewService(c Changes, o Options) *Service { return &Service{changes: c, opts: o} }

// Large reports whether a container's writable layer is large: at least
// Options.LargeLayer (positive, so an unknown size, -1, never is) and at
// least its image's size.
func (s *Service) Large(c inventory.Container, imageSize int64) bool {
	return c.SizeRw >= max(s.opts.LargeLayer, imageSize)
}

// LargeLayers counts the containers of inv with a large writable layer,
// without reading any change list (for orca report).
func (s *Service) LargeLayers(inv inventory.Inventory) int {
	sizes := imageSizes(inv)
	n := 0
	for _, c := range inv.Containers {
		if s.Large(c, sizes[c.ImageID]) {
			n++
		}
	}
	return n
}

// Recommend reads the change list of every container whose writable layer
// is not known to be empty, and recommends a named volume for data
// written under a data directory no mount covers, a volume or bind mount
// for large files copied up from the image, and a bind mount or volume
// for a large writable layer. Persistent data comes first, then
// copy-on-write, then large layers; the largest layers first within each.
func (s *Service) Recommend(ctx context.Context, inv inventory.Inventory) (Report, error) {
	sizes := imageSizes(inv)
	dataPaths := slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(BuiltinDataPaths), s.opts.DataPaths...))))
	r := Report{Recommendations: []Recommendation{}}
	for _, c := range inv.Containers {
		if c.SizeRw == 0 {
			continue
		}
		changes, err := s.changes.ContainerChanges(ctx, c.ID)
		if err != nil {
			if ctx.Err() != nil {
				return Report{}, ctx.Err()
			}
			r.Warnings = append(r.Warnings, fmt.Sprintf("container %s: changes not read: %v", c.Name, err))
		} else {
			r.Checked++
		}
		base := Recommendation{ContainerID: c.ID, Container: c.Name, Project: c.Project.Name, WritableLayer: c.SizeRw, ImageSize: sizes[c.ImageID],
			Deleted: deletions(changes, c.Mounts)}
		written := writes(changes, c.Mounts)
		for _, dp := range dataPaths {
			if under := countDirs(written, dp); len(under) > 0 {
				rec := base
				rec.Kind, rec.Path, rec.Written, rec.Recommended = Persistent, dp, under, "named volume at "+dp
				r.Recommendations = append(r.Recommendations, rec)
			}
		}
		if err == nil && c.SizeRw >= s.opts.CoWFile {
			files, warnings, err := s.copiedUp(ctx, c, changes)
			if err != nil {
				return Report{}, err
			}
			r.Warnings = append(r.Warnings, warnings...)
			if len(files) > 0 {
				rec := base
				rec.Kind, rec.Files, rec.Recommended = CopyOnWrite, files, "volume or bind mount for mutable large data"
				r.Recommendations = append(r.Recommendations, rec)
			}
		}
		if s.Large(c, base.ImageSize) {
			rec := base
			rec.Kind, rec.Written, rec.Recommended = LargeLayer, countDirs(written, "/"), "bind mount or dedicated volume for the directories it writes"
			r.Recommendations = append(r.Recommendations, rec)
		}
	}
	slices.SortStableFunc(r.Recommendations, func(a, b Recommendation) int {
		if a.Kind != b.Kind {
			return cmp.Compare(rank(a.Kind), rank(b.Kind))
		}
		if c := cmp.Compare(b.WritableLayer, a.WritableLayer); c != 0 {
			return c
		}
		return cmp.Or(strings.Compare(a.Container, b.Container), strings.Compare(a.Path, b.Path))
	})
	return r, nil
}

func rank(k Kind) int {
	switch k {
	case Persistent:
		return 0
	case CopyOnWrite:
		return 1
	}
	return 2
}

// copiedUp sizes the files of the image c modified (at most MaxStats) and
// returns those of at least Options.CoWFile, largest first. A file gone
// since the change list was read is skipped; another failure stops the
// container with a warning. Only a cancelled context is an error.
func (s *Service) copiedUp(ctx context.Context, c inventory.Container, changes []engine.Change) ([]File, []string, error) {
	paths := modifiedFiles(changes, c.Mounts)
	var warnings []string
	if len(paths) > MaxStats {
		warnings = append(warnings, fmt.Sprintf("container %s: %d modified files; the first %d checked for copy-on-write", c.Name, len(paths), MaxStats))
		paths = paths[:MaxStats]
	}
	var files []File
stat:
	for _, p := range paths {
		st, err := s.changes.ContainerStat(ctx, c.ID, p)
		switch {
		case ctx.Err() != nil:
			return nil, nil, ctx.Err()
		case errors.Is(err, engine.ErrNotFound):
			continue
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("container %s: copy-on-write check stopped: %v", c.Name, err))
			break stat
		case st.Regular && st.Size >= s.opts.CoWFile:
			files = append(files, File{Path: p, Size: st.Size, Modified: st.ModTime})
		}
	}
	slices.SortFunc(files, func(a, b File) int { return cmp.Or(cmp.Compare(b.Size, a.Size), strings.Compare(a.Path, b.Path)) })
	return files, warnings, nil
}

// modifiedFiles are the modified paths no mount covers that contain no
// other changed path: files of the image, not the directories Docker
// lists as modified because something inside them changed.
func modifiedFiles(changes []engine.Change, mounts []engine.Mount) []string {
	parents := map[string]bool{}
	for _, ch := range changes {
		for d := path.Dir(ch.Path); d != "/" && !parents[d]; d = path.Dir(d) {
			parents[d] = true
		}
	}
	var out []string
	for _, ch := range changes {
		if ch.Kind == engine.ChangeModified && !parents[ch.Path] && !covered(ch.Path, mounts) {
			out = append(out, ch.Path)
		}
	}
	return out
}

// deletions counts the deleted paths no mount covers.
func deletions(changes []engine.Change, mounts []engine.Mount) int {
	n := 0
	for _, ch := range changes {
		if ch.Kind == engine.ChangeDeleted && !slices.ContainsFunc(mounts, func(m engine.Mount) bool { return within(ch.Path, m.Destination) }) {
			n++
		}
	}
	return n
}

func imageSizes(inv inventory.Inventory) map[string]int64 {
	sizes := make(map[string]int64, len(inv.Images))
	for _, img := range inv.Images {
		sizes[img.ID] = img.Size
	}
	return sizes
}

// writes are the added or modified paths no mount covers, without the
// directories leading to a mount point (Docker lists them as changed when
// it creates the mount point).
func writes(changes []engine.Change, mounts []engine.Mount) []string {
	var out []string
	for _, ch := range changes {
		if ch.Kind == engine.ChangeDeleted || covered(ch.Path, mounts) {
			continue
		}
		out = append(out, ch.Path)
	}
	return out
}

// covered reports whether p is in a mount or leads to a mount point.
func covered(p string, mounts []engine.Mount) bool {
	return slices.ContainsFunc(mounts, func(m engine.Mount) bool {
		return within(p, m.Destination) || within(m.Destination, p)
	})
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// countDirs groups the paths strictly inside root by the directory one
// level below root (two below "/"), and returns the three with the most
// paths, most first.
func countDirs(paths []string, root string) []Dir {
	depth := strings.Count(strings.TrimSuffix(root, "/"), "/") + 1
	if root == "/" {
		depth = 2
	}
	counts := map[string]int{}
	for _, p := range paths {
		if p == root || !within(p, root) {
			continue
		}
		parts := strings.Split(p, "/") // "" first: paths are absolute
		counts[strings.Join(parts[:min(depth+1, len(parts))], "/")]++
	}
	dirs := make([]Dir, 0, len(counts))
	for p, n := range counts {
		dirs = append(dirs, Dir{p, n})
	}
	slices.SortFunc(dirs, func(a, b Dir) int { return cmp.Or(cmp.Compare(b.Changes, a.Changes), strings.Compare(a.Path, b.Path)) })
	return dirs[:min(3, len(dirs))]
}
