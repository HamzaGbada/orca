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
// Image layers are counted once, by layer: a layer belongs to every project
// holding an image that includes it. Storage held by more than one project
// is handled as Mode says. Build cache records carry no labels: their
// storage is reported apart, unattributed.
package accounting

import (
	"slices"
	"sort"
	"strings"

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
	// Usage is its storage, counted as the report's Mode says.
	Usage Usage `json:"usage"`
}

// Pool is storage held by exactly these projects (SharedPool mode).
type Pool struct {
	Projects []string `json:"projects"`
	Usage    Usage    `json:"usage"`
}

// Report attributes all of Docker's storage. In every mode the projects'
// usage, Shared and BuildCache add up to everything measured.
type Report struct {
	Mode Mode `json:"mode"`
	// Projects are sorted by name, NoProject last.
	Projects []Project `json:"projects"`
	// Shared is storage held by more than one project (Physical,
	// SharedPool); zero in Logical mode, where it is split.
	Shared Usage `json:"shared"`
	// Pools break Shared down by the projects holding it (SharedPool only).
	Pools []Pool `json:"pools,omitempty"`
	// BuildCache is the build cache's storage, attributed to no project.
	BuildCache int64 `json:"build_cache"`
}

// Account attributes inv's storage to projects, counting shared storage as
// mode says.
func Account(inv inventory.Inventory, mode Mode) Report {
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
	for _, img := range inv.Images {
		owners := ownersOf(img.Project, users[img.ID])
		imgOwners[img.ID] = owners
		for _, o := range owners {
			p := a.project(o, sourceIf(img.Project, o))
			p.Images = append(p.Images, img.ID)
		}
	}
	for _, l := range inv.Layers {
		var owners []string
		for _, id := range l.Images {
			owners = append(owners, imgOwners[id]...)
		}
		a.charge(unique(owners), imageBytes, l.Size)
	}

	for _, v := range inv.Volumes {
		var mounting []string
		for _, id := range v.Containers {
			mounting = append(mounting, ctrProject[id])
		}
		owners := ownersOf(v.Project, mounting)
		for _, o := range owners {
			p := a.project(o, sourceIf(v.Project, o))
			p.Volumes = append(p.Volumes, v.Name)
		}
		a.charge(owners, volumeBytes, v.Size)
	}

	r := Report{Mode: mode, Shared: a.shared}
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

// field selects one size of a Usage.
type field func(*Usage) *int64

func imageBytes(u *Usage) *int64    { return &u.Images }
func writableBytes(u *Usage) *int64 { return &u.Containers }
func logBytes(u *Usage) *int64      { return &u.Logs }
func volumeBytes(u *Usage) *int64   { return &u.Volumes }

type accountant struct {
	mode     Mode
	projects map[string]*Project
	pools    map[string]*Pool
	shared   Usage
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
		u := &a.project(owners[0], "").Usage
		add(u, f, size)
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
			add(&a.project(o, "").Usage, f, share)
		}
		return
	}
	add(&a.shared, f, size)
	if a.mode == SharedPool {
		key := poolKey(owners)
		p := a.pools[key]
		if p == nil {
			p = &Pool{Projects: owners}
			a.pools[key] = p
		}
		add(&p.Usage, f, size)
	}
}

func add(u *Usage, f field, size int64) {
	if size < 0 {
		u.Unmeasured++
		return
	}
	*f(u) += size
}
