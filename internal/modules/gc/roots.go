package gc

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/HamzaGbada/orca/internal/modules/graph"
	"github.com/HamzaGbada/orca/internal/modules/volumes"
	"github.com/HamzaGbada/orca/internal/shared/duration"
	"github.com/HamzaGbada/orca/internal/shared/labels"
)

// Root categories.
const (
	RootRunning            = "running"             // absolute: a live container
	RootBuildInUse         = "build-in-use"        // absolute: cache used by a running build
	RootBuildShared        = "build-shared"        // absolute: cache sharing storage with images
	RootLabel              = "label"               // absolute: orca.gc.protected
	RootVolumeProtection   = "volume-protection"   // absolute: the volume safety model protects it
	RootContainerRetention = "container-retention" // policy
	RootProtectedTag       = "protected-tag"       // policy
	RootProjectRetention   = "project-retention"   // policy
	RootCacheRetention     = "cache-retention"     // policy
	RootImageRetention     = "image-retention"     // policy
	RootVolumeRetention    = "volume-retention"    // policy
	RootKeepLatest         = "keep-latest"         // policy: gc.images.keep_latest
	RootProjectProtection  = "project-protection"  // policy: projects.<name>.protection: strict
)

// Root is one reason a resource is a GC root.
type Root struct {
	Node     string `json:"node"`
	Category string `json:"category"`
	// Absolute roots can never be overridden by policy.
	Absolute bool `json:"absolute"`
	// Protects is true when the root protects the resource (a label or a
	// policy) rather than merely using it (a running container).
	Protects bool   `json:"protects"`
	Reason   string `json:"reason"`
}

// seedRoots lists every GC root, absolute roots first. A resource may have
// several roots; each is listed.
func seedRoots(ix *index, p Policy) []Root {
	var abs, pol []Root
	latest := keepLatest(ix, p.ImageKeepLatest)
	for _, id := range ix.ids {
		r := ix.res[id]
		switch r.typ {
		case Container:
			c := r.container
			if c.Live {
				abs = append(abs, Root{id, RootRunning, true, false, "container is " + c.State})
			}
			if r.labelProtected() {
				abs = append(abs, Root{id, RootLabel, true, true, "label " + labels.Protected})
			}
			if ret, of := retention(p, r, Container, p.StoppedContainerRetention); !c.Live && ret > 0 {
				ref := r.ageRef()
				if !ref.IsZero() && ix.now.Sub(ref) <= ret {
					pol = append(pol, Root{id, RootContainerRetention, false, true, fmt.Sprintf(
						"last used %s, within the %s retention for stopped containers%s",
						duration.Ago(ix.now, ref), duration.Format(ret), of)})
				}
			}
		case Image:
			if r.labelProtected() {
				abs = append(abs, Root{id, RootLabel, true, true, "label " + labels.Protected})
			}
			if tag, pat := protectedTag(r.image.RepoTags, p.ProtectedTags); tag != "" {
				pol = append(pol, Root{id, RootProtectedTag, false, true, fmt.Sprintf("tag %s matches protected tag pattern %q", tag, pat)})
			}
			if repo, ok := latest[id]; ok {
				pol = append(pol, Root{id, RootKeepLatest, false, true, fmt.Sprintf(
					"one of the %d newest images of repository %s (gc.images.keep_latest)", p.ImageKeepLatest, repo)})
			}
			if ret, of := retention(p, r, Image, p.ImageRetention); ret > 0 {
				ref, what := r.lastUsed, "last used by a container"
				if ref.IsZero() {
					ref, what = r.created, "created"
				}
				if !ref.IsZero() && ix.now.Sub(ref) <= ret {
					pol = append(pol, Root{id, RootImageRetention, false, true, fmt.Sprintf(
						"%s %s, within the %s image retention%s", what, duration.Ago(ix.now, ref), duration.Format(ret), of)})
				}
			}
		case Volume:
			if r.volume.State == volumes.Protected {
				abs = append(abs, Root{id, RootVolumeProtection, true, true, "protected: " + strings.Join(r.volume.Reasons, "; ")})
			}
			if ret, of := retention(p, r, Volume, p.VolumeRetention); ret > 0 {
				ref, what := r.lastUsed, "last used"
				if ref.IsZero() {
					ref, what = r.created, "created"
				}
				if !ref.IsZero() && ix.now.Sub(ref) <= ret {
					pol = append(pol, Root{id, RootVolumeRetention, false, true, fmt.Sprintf(
						"%s %s, within the %s volume retention%s", what, duration.Ago(ix.now, ref), duration.Format(ret), of)})
				}
			}
		case BuildCache:
			c := r.cache
			if c.InUse {
				abs = append(abs, Root{id, RootBuildInUse, true, false, "in use by a running build"})
			}
			if c.Shared {
				abs = append(abs, Root{id, RootBuildShared, true, false, "shares its storage with images: removing it frees nothing while they exist"})
			}
			if p.BuildCacheRetention > 0 {
				ref := r.ageRef()
				if !ref.IsZero() && ix.now.Sub(ref) <= p.BuildCacheRetention {
					pol = append(pol, Root{id, RootCacheRetention, false, true, fmt.Sprintf(
						"last used %s, within the %s build cache retention", duration.Ago(ix.now, ref), duration.Format(p.BuildCacheRetention))})
				}
			}
		case Project:
			// Project policies target the project's resources themselves:
			// each member becomes a protecting root.
			pp := p.Projects[r.name]
			if pp.Protection == ProtectStrict {
				pol = append(pol, memberRoots(ix, id, Root{Category: RootProjectProtection, Protects: true, Reason: fmt.Sprintf(
					"project %s has protection: strict (projects.%s.protection)", r.name, r.name)})...)
			}
			if p.ProjectRetention {
				if root, ok := projectRoot(ix, r, pp.Retention, p.RetentionMax); ok {
					pol = append(pol, memberRoots(ix, id, root)...)
				}
			}
		}
	}
	return append(abs, pol...)
}

// keepLatest maps the images among the n newest (by creation time, then
// ID) of a repository to that repository; an image tagged in several
// repositories is counted in each, and named after the first that keeps
// it. Images in use count toward n.
func keepLatest(ix *index, n int) map[string]string {
	if n == 0 {
		return nil
	}
	byRepo := map[string][]*resource{}
	for _, id := range ix.ids {
		r := ix.res[id]
		if r.typ != Image {
			continue
		}
		for _, tag := range r.image.RepoTags {
			repo := repository(tag)
			if !slices.Contains(byRepo[repo], r) {
				byRepo[repo] = append(byRepo[repo], r)
			}
		}
	}
	kept := map[string]string{}
	for _, repo := range sortedKeys(byRepo) {
		imgs := byRepo[repo]
		slices.SortFunc(imgs, func(a, b *resource) int {
			if c := b.created.Compare(a.created); c != 0 {
				return c
			}
			return strings.Compare(a.id, b.id)
		})
		for _, r := range imgs[:min(n, len(imgs))] {
			if _, ok := kept[r.id]; !ok {
				kept[r.id] = repo
			}
		}
	}
	return kept
}

// repository is the repository of a repository:tag reference; a registry
// port ("host:5000/app:1") is not a tag.
func repository(ref string) string {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i]
	}
	return ref
}

// retention is how long a resource of type t is kept: its project's
// projects.<name>.<type>.retention, which replaces the global retention,
// else the global one. of names the project setting for reasons, "" for
// the global one.
func retention(p Policy, r *resource, t Type, global time.Duration) (time.Duration, string) {
	if d, ok := p.Projects[r.project.Name].Retentions[t]; ok {
		return d, fmt.Sprintf(" of project %s (projects.%s.%s.retention)", r.project.Name, r.project.Name, ConfigKey(t))
	}
	return global, ""
}

// memberRoots applies a root to every member of a project.
func memberRoots(ix *index, project string, root Root) []Root {
	var out []Root
	for _, e := range ix.g.Out(project) {
		if e.Kind == graph.Member {
			member := root
			member.Node = e.To
			out = append(out, member)
		}
	}
	return out
}

// protectedTag returns the first tag matching a protected pattern.
func protectedTag(tags, patterns []string) (string, string) {
	for _, t := range tags {
		for _, pat := range patterns {
			if matchTag(pat, t) {
				return t, pat
			}
		}
	}
	return "", ""
}

// projectRoot makes a project a root while its retention period has not
// elapsed since its last activity. The retention comes from the
// com.orca.retention label of the project's resources and from
// projects.<name>.retention (configured, 0 if unset); when they disagree
// the longest wins, up to max (gc.retention_bounds.max, 0 for none: only a
// label can exceed it, the configuration can't). An unreadable label
// value keeps the project: it fails safe.
func projectRoot(ix *index, p *resource, configured, max time.Duration) (Root, bool) {
	var labelled time.Duration
	var raw, bad string
	for _, e := range ix.g.Out(p.id) {
		m := ix.res[e.To]
		if m == nil || e.Kind != graph.Member {
			continue
		}
		v := m.labels[labels.Retention]
		if v == "" {
			continue
		}
		d, err := duration.Parse(v)
		if err != nil {
			bad = v
			continue
		}
		if d > labelled {
			labelled, raw = d, v
		}
	}
	if bad != "" {
		return Root{p.id, RootProjectRetention, false, true, fmt.Sprintf(
			"project %s has %s=%q, which is not a duration: kept to be safe", p.name, labels.Retention, bad)}, true
	}

	retention, source := labelled, labels.Retention+"="+raw
	configKey := "projects." + p.name + ".retention"
	switch {
	case configured == 0 && raw == "":
		return Root{}, false
	case raw == "":
		retention, source = configured, configKey+": "+duration.Format(configured)
	case configured > labelled:
		retention = configured
		source = fmt.Sprintf("%s: %s (longer than its %s, which is ignored)", configKey, duration.Format(configured), source)
	case configured > 0 && configured < labelled:
		source = fmt.Sprintf("%s (longer than %s: %s, which is ignored)", source, configKey, duration.Format(configured))
	}

	if max > 0 && retention > max {
		retention = max
		source += fmt.Sprintf(", capped at gc.retention_bounds.max: %s", duration.Format(max))
	}

	last := ix.projects[p.name]
	if last.IsZero() {
		return Root{p.id, RootProjectRetention, false, true, fmt.Sprintf(
			"project %s has %s and no recorded activity: kept to be safe", p.name, source)}, true
	}
	if ix.now.Sub(last) > retention {
		return Root{}, false
	}
	return Root{p.id, RootProjectRetention, false, true, fmt.Sprintf(
		"project %s has %s, last activity %s", p.name, source, duration.Ago(ix.now, last))}, true
}
