# Sprint 4: Developer-Aware GC & Storage Intelligence

Plan: internal sprint document `07-sprint-4-developer-aware-gc.md` (not
published). Sprint 4 is built in parts; each part is recorded here.
Released version when it started: v0.5.0.

---

## Part 1: Project discovery and storage accounting (step 91) (2026-12-25)

Released version at the time: v0.5.0; under `[Unreleased]`.

### Decisions (made with the user)

- **Three accounting modes, default `shared-pool`** (guide 07 §1.1):
  `physical` (each project gets what it alone holds; shared storage is one
  total), `logical` (shared storage split equally) and `shared-pool`
  (exclusive per project, shared storage by the set of projects sharing
  it). Configuration key `project_accounting`.
- **Unlabelled images and volumes inherit** the projects of the containers
  using or mounting them (on the reference host, 4 images Compose
  containers run carry no project label). Accounting only: GC protection
  and project retention keep using labels.
- **Buckets**: storage no project holds goes to a "no project" bucket
  (`NoProject`, which takes its share in logical mode); build cache is
  reported apart, unattributed (BuildKit records carry no labels).
- **Scope**: the module and the configuration only; `orca projects` is
  step 92.

### Implemented

- `internal/modules/accounting` (not `project`, which the inventory
  imports): `Account(inventory, Mode) Report`.
  - Discovery: each project with its source (`label` outranks `compose`),
    container IDs, image IDs and volume names; an image or volume several
    projects hold is listed in each.
  - Attribution by layer (owners = the owners of every image including
    it), by volume, and by container (writable layer and log, always
    exclusive).
  - `Usage`: images, containers, logs, volumes, and `Unmeasured` (sizes
    Docker doesn't report are not counted, so the figures are lower
    bounds). Logical shares add up exactly: bytes that don't divide go one
    each to the first owners.
  - In every mode, projects + `Shared` + `BuildCache` = everything
    measured.
- `config`: `project_accounting` (validated: "is not physical, logical or
  shared-pool"), default `shared-pool`, also with `--set`;
  `configs/example.yaml` documents it.

### Tests

- Unit (`accounting_test.go`), on a hand-built inventory where every
  byte's owner is known: members and sources, the three modes' exact
  numbers, totals equal to everything measured, the logical remainder, an
  empty inventory. `TestParseProjectAccounting`.
- Integration, `TestProjectAccountingOnRealDocker`: the reference host
  (24 projects: Compose labels survive on images and volumes of projects
  whose containers are gone), every measured byte counted exactly once in
  each mode (102.9 GB, of which 64.3 GB build cache), every container in
  exactly one project, the projects the containers' labels name present;
  a test container labelled `com.orca.project` makes the test's unlabelled
  image shared between that project and no project, and in `shared-pool`
  a pool of exactly those two.
- Mutations: 10, all caught in the end. "Compose overrides label" survived
  first (no project had a label-sourced resource before a Compose-sourced
  one): a Compose-labelled volume was added to the label project. "An
  unknown build cache size subtracts" survived: Docker always reports a
  record's size, so the guard was removed (no handling of impossible
  cases). "Remainder dropped" first broke the build; redone.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (20 tests, 160.5 s), no
  `orca-it-*` resource left.

### Docs

- CHANGELOG (`[Unreleased]`, Added), `docs/labels.md` (how storage is
  attributed), README configuration example, `configs/example.yaml`.

### Not done

- An untagged intermediate image (classic builder) that no container uses
  is in no project even when its child image belongs to one, so the
  layers they share count as shared with no project. Accurate for pulled
  base images (they exist on their own); for build-step records it is a
  simplification, left until someone needs it.

### Next

- Step 92: `orca projects`, usage and reclaimable storage per project.
