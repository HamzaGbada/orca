// Package accounting attributes Docker's storage to projects (07 §1, step
// 91): which project holds each container, image layer and volume, and how
// many bytes that makes per project.
//
// A resource's project comes from its labels (project.Resolve: an explicit
// com.orca.project label, else the Docker Compose project). An image or a
// volume without one belongs to the projects of the containers using or
// mounting it; one that no container uses is in no project (NoProject). This
// is for accounting only: GC protection and project retention use labels
// alone.
//
// Image storage is counted once: the part of an image no other image
// shares (its unique size, which Docker reports even when layer sizes are
// unknown) belongs to the image's projects; a layer several images share
// belongs to every project holding one of them. What Docker counts for
// images but no known size explains (layers of unknown size) is reported
// apart, unattributed. Storage held by more than one project
// is handled as Mode says. Build cache records carry no labels: their
// storage is reported apart, unattributed. What the GC plan could reclaim
// is attributed the same way, by candidate (step 92).
package accounting

import (
	"cmp"
	"slices"
	"sort"
	"strings"

	"github.com/HamzaGbada/orca/internal/modules/gc"
	"github.com/HamzaGbada/orca/internal/modules/inventory"
	"github.com/HamzaGbada/orca/internal/modules/project"
)

// Mode is how storage held by several projects is counted.
type Mode string

const (
	// Physical gives each project only what it alone holds; what several
	// hold is one Shared total.
	Physical Mode = "physical"
	// Logical splits what several projects hold equally between them.
	Logical Mode = "logical"
	// SharedPool gives each project what it alone holds, and reports what
	// several hold by the set of projects holding it (Pools).
	SharedPool Mode = "shared-pool"
)

// DefaultMode counts nothing twice and splits nothing by assumption.
const DefaultMode = SharedPool

// Valid reports whether m is a known mode.
func (m Mode) Valid() bool { return m == Physical || m == Logical || m == SharedPool }

// NoProject names the storage no project holds.
const NoProject = ""

// Usage is storage in bytes. Sizes Docker doesn't report are not counted:
// Unmeasured says how many there were, so the figures are lower bounds
// when it isn't 0.
type Usage struct {
	// Images are image layers, each counted once.
	Images int64 `json:"images"`
	// Containers are containers' writable layers.
	Containers int64 `json:"containers"`
	// Logs are containers' log files.
	Logs    int64 `json:"logs"`
	Volumes int64 `json:"volumes"`
	// Unmeasured counts the layers, writable layers, logs and volumes of
	// unknown size.
	Unmeasured int `json:"unmeasured,omitempty"`
}

// Total is the sum of the sizes.
func (u Usage) Total() int64 { return u.Images + u.Containers + u.Logs + u.Volumes }

// Reclaimable is what the GC plan could free: its SAFE candidates, and what
// its REVIEW candidates add. A lower bound: each candidate counts what
// removing it alone frees, as in the plan.
type Reclaimable struct {
	Safe   int64 `json:"safe"`
	Review int64 `json:"review"`
}

// Project is one project's resources and storage.
type Project struct {
	// Name is the project; NoProject for the storage no project holds.
	Name string `json:"name"`
	// Source is how the project is known: label when one of its resources
	// carries com.orca.project, else compose. Empty for NoProject.
	Source project.Source `json:"source,omitempty"`
	// Containers (IDs), Images (IDs) and Volumes (names) it holds. An image
	// or volume several projects hold is listed in each.
	Containers []string `json:"containers"`
	Images     []string `json:"images"`
	Volumes    []string `json:"volumes"`
	// Usage is its storage, and Reclaimable what the plan could free of
	// it, counted as the report's Mode says.
	Usage       Usage       `json:"usage"`
	Reclaimable Reclaimable `json:"reclaimable"`
	// Candidates are the SAFE and REVIEW candidates (IDs, in plan order)
	// attributed to the project alone: removing one lowers its usage and
	// no other project's.
	Candidates []string `json:"candidates,omitempty"`
}

// Pool is storage held by exactly these projects (SharedPool mode).
type Pool struct {
	Projects    []string    `json:"projects"`
	Usage       Usage       `json:"usage"`
	Reclaimable Reclaimable `json:"reclaimable"`
}

// Report attributes all of Docker's storage. In every mode the projects'
// usage, Shared, UnattributedImages and BuildCache add up to everything
// measured.
type Report struct {
	Mode Mode `json:"mode"`
	// Projects are sorted by name, NoProject last.
	Projects []Project `json:"projects"`
	// Shared is storage held by more than one project (Physical,
	// SharedPool); zero in Logical mode, where it is split.
	Shared            Usage       `json:"shared"`
	SharedReclaimable Reclaimable `json:"shared_reclaimable"`
	// Pools break Shared down by the projects holding it (SharedPool only).
	Pools []Pool `json:"pools,omitempty"`
	// UnattributedImages is image storage in layers of unknown size: in
	// Docker's image total, but no project can be given it.
	UnattributedImages int64 `json:"unattributed_images"`
	// BuildCache is the build cache's storage, attributed to no project.
	BuildCache            int64       `json:"build_cache"`
	BuildCacheReclaimable Reclaimable `json:"build_cache_reclaimable"`
}

// Account attributes inv's storage to projects, and what candidates (the
// GC plan made from inv; nil for none) could reclaim, counting shared
// storage as mode says.
func Account(inv inventory.Inventory, candidates []gc.Candidate, mode Mode) Report {
	a := accountant{mode: mode, projects: map[string]*Project{}, pools: map[string]*Pool{}}

	ctrProject := make(map[string]string, len(inv.Containers))
	users := map[string][]string{} // image ID -> projects of its containers
	for _, c := range inv.Containers {
		name := c.Project.Name
		ctrProject[c.ID] = name
		users[c.ImageID] = append(users[c.ImageID], name)
		p := a.project(name, c.Project.Source)
		p.Containers = append(p.Containers, c.ID)
		a.charge([]string{name}, writableBytes, c.SizeRw)
		a.charge([]string{name}, logBytes, c.Log.Size)
	}

	imgOwners := make(map[string][]string, len(inv.Images))
	uniqueKnown := map[string]bool{}
	var attributed int64 // image bytes given to projects or Shared
	for _, img := range inv.Images {
		owners := ownersOf(img.Project, users[img.ID])
		imgOwners[img.ID] = owners
		for _, o := range owners {
			p := a.project(o, sourceIf(img.Project, o))
			p.Images = append(p.Images, img.ID)
		}
		if img.UniqueSize >= 0 {
			uniqueKnown[img.ID] = true
			a.charge(owners, imageBytes, img.UniqueSize)
			attributed += img.UniqueSize
		}
	}
	for _, l := range inv.Layers {
		if len(l.Images) == 1 && uniqueKnown[l.Images[0]] {
			continue // in its image's unique size
		}
		attributed += max(l.Size, 0)
		var owners []string
		for _, id := range l.Images {
			owners = append(owners, imgOwners[id]...)
		}
		a.charge(unique(owners), imageBytes, l.Size)
	}

	volOwners := make(map[string][]string, len(inv.Volumes))
	for _, v := range inv.Volumes {
		var mounting []string
		for _, id := range v.Containers {
			mounting = append(mounting, ctrProject[id])
		}
		owners := ownersOf(v.Project, mounting)
		volOwners[v.Name] = owners
		for _, o := range owners {
			p := a.project(o, sourceIf(v.Project, o))
			p.Volumes = append(p.Volumes, v.Name)
		}
		a.charge(owners, volumeBytes, v.Size)
	}

	for _, c := range candidates {
		f := safeBytes
		switch c.Class {
		case gc.Safe:
		case gc.Review:
			f = reviewBytes
		default:
			continue // PROTECTED and EXTERNAL reclaim nothing
		}
		var owners []string
		switch c.Type {
		case gc.Container:
			owners = []string{ctrProject[c.ResourceID]}
		case gc.Image:
			owners = imgOwners[c.ResourceID]
		case gc.Volume:
			owners = volOwners[c.ResourceID]
		case gc.BuildCache:
			*f(nil, &a.cacheReclaim) += c.ReclaimableSize
			continue
		}
		a.charge(owners, f, c.ReclaimableSize)
		if len(owners) == 1 {
			p := a.projects[owners[0]]
			p.Candidates = append(p.Candidates, c.ID)
		}
	}

	r := Report{Mode: mode, Shared: a.shared, SharedReclaimable: a.sharedReclaim, BuildCacheReclaimable: a.cacheReclaim,
		UnattributedImages: max(inv.ImagesSize-attributed, 0)}
	for _, c := range inv.BuildCache {
		r.BuildCache += c.Size
	}
	for _, p := range a.projects {
		sort.Strings(p.Containers)
		sort.Strings(p.Images)
		sort.Strings(p.Volumes)
		r.Projects = append(r.Projects, *p)
	}
	sort.Slice(r.Projects, func(i, j int) bool { return less(r.Projects[i].Name, r.Projects[j].Name) })
	for _, p := range a.pools {
		r.Pools = append(r.Pools, *p)
	}
	sort.Slice(r.Pools, func(i, j int) bool { return poolKey(r.Pools[i].Projects) < poolKey(r.Pools[j].Projects) })
	return r
}

// ownersOf is the projects of an image or volume: its own project, else
// the projects of the containers using it, else NoProject.
func ownersOf(own project.Ref, users []string) []string {
	if own.Name != "" {
		return []string{own.Name}
	}
	if len(users) == 0 {
		return []string{NoProject}
	}
	return unique(users)
}

// sourceIf is own's source when the resource is labelled for project o.
func sourceIf(own project.Ref, o string) project.Source {
	if own.Name == o {
		return own.Source
	}
	return ""
}

func unique(ss []string) []string {
	out := slices.Clone(ss)
	sort.Slice(out, func(i, j int) bool { return less(out[i], out[j]) })
	return slices.Compact(out)
}

// less orders project names, NoProject last.
func less(a, b string) bool {
	if a == NoProject || b == NoProject {
		return b == NoProject && a != NoProject
	}
	return a < b
}

func poolKey(projects []string) string { return strings.Join(projects, "\x00") }

// field selects one size of a Usage or a Reclaimable.
type field func(*Usage, *Reclaimable) *int64

func imageBytes(u *Usage, _ *Reclaimable) *int64    { return &u.Images }
func writableBytes(u *Usage, _ *Reclaimable) *int64 { return &u.Containers }
func logBytes(u *Usage, _ *Reclaimable) *int64      { return &u.Logs }
func volumeBytes(u *Usage, _ *Reclaimable) *int64   { return &u.Volumes }
func safeBytes(_ *Usage, r *Reclaimable) *int64     { return &r.Safe }
func reviewBytes(_ *Usage, r *Reclaimable) *int64   { return &r.Review }

type accountant struct {
	mode          Mode
	projects      map[string]*Project
	pools         map[string]*Pool
	shared        Usage
	sharedReclaim Reclaimable
	cacheReclaim  Reclaimable
}

// project returns the named project, noting a source; label outranks
// compose.
func (a *accountant) project(name string, src project.Source) *Project {
	p := a.projects[name]
	if p == nil {
		p = &Project{Name: name, Containers: []string{}, Images: []string{}, Volumes: []string{}}
		a.projects[name] = p
	}
	if src == project.Label || (src == project.Compose && p.Source == "") {
		p.Source = src
	}
	return p
}

// charge counts size bytes held by owners (sorted, distinct); a negative
// size is unknown and only counted as unmeasured.
func (a *accountant) charge(owners []string, f field, size int64) {
	if len(owners) == 1 {
		p := a.project(owners[0], "")
		add(&p.Usage, &p.Reclaimable, f, size)
		return
	}
	if a.mode == Logical {
		// Equal shares; the bytes that don't divide go one each to the
		// first owners, so the shares add up exactly.
		n := int64(len(owners))
		for i, o := range owners {
			share := size
			if size >= 0 {
				share = size / n
				if int64(i) < size%n {
					share++
				}
			}
			p := a.project(o, "")
			add(&p.Usage, &p.Reclaimable, f, share)
		}
		return
	}
	add(&a.shared, &a.sharedReclaim, f, size)
	if a.mode == SharedPool {
		key := poolKey(owners)
		p := a.pools[key]
		if p == nil {
			p = &Pool{Projects: owners}
			a.pools[key] = p
		}
		add(&p.Usage, &p.Reclaimable, f, size)
	}
}

func add(u *Usage, r *Reclaimable, f field, size int64) {
	if size < 0 {
		u.Unmeasured++
		return
	}
	*f(u, r) += size
}

// Budget is a project's storage against its limit
// (projects.<name>.max_storage).
type Budget struct {
	Project string `json:"project"`
	Limit   int64  `json:"limit"`
	// Used is the project's usage, counted as the report's mode says; a
	// lower bound when Unmeasured sizes are not counted.
	Used       int64 `json:"used"`
	Unmeasured int   `json:"unmeasured"`
	// Ratio is Used / Limit: above 1, the project is over its budget.
	Ratio float64 `json:"ratio"`
	// Reclaimable is what the plan could free of the project.
	Reclaimable Reclaimable `json:"reclaimable"`
}

// Over reports whether the project uses more than its budget.
func (b Budget) Over() bool { return b.Used > b.Limit }

// Budgets compares each budgeted project's usage with its limit, the most
// over budget first. A budgeted project Docker holds nothing of uses 0.
func Budgets(r Report, limits map[string]int64) []Budget {
	bs := make([]Budget, 0, len(limits))
	for name, limit := range limits {
		b := Budget{Project: name, Limit: limit}
		if i := slices.IndexFunc(r.Projects, func(p Project) bool { return p.Name == name }); i >= 0 {
			p := r.Projects[i]
			b.Used, b.Unmeasured, b.Reclaimable = p.Usage.Total(), p.Usage.Unmeasured, p.Reclaimable
		}
		b.Ratio = float64(b.Used) / float64(limit)
		bs = append(bs, b)
	}
	slices.SortFunc(bs, func(a, b Budget) int {
		if c := cmp.Compare(b.Ratio, a.Ratio); c != 0 {
			return c
		}
		return strings.Compare(a.Project, b.Project)
	})
	return bs
}

// Pressure gives each candidate attributed to an over-budget project alone
// the project and its usage / budget; gc ranks those candidates first
// within their class (gc.budget_priority). Another project's candidates,
// and those several projects hold, get none.
func Pressure(r Report, limits map[string]int64) map[string]gc.BudgetPressure {
	pressure := map[string]gc.BudgetPressure{}
	for _, b := range Budgets(r, limits) {
		if !b.Over() {
			continue
		}
		i := slices.IndexFunc(r.Projects, func(p Project) bool { return p.Name == b.Project })
		for _, id := range r.Projects[i].Candidates {
			pressure[id] = gc.BudgetPressure{Project: b.Project, Ratio: b.Ratio}
		}
	}
	return pressure
}
