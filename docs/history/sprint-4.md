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

## Part 2: `orca projects` (step 92) (2026-12-25)

Released version at the time: v0.5.0; under `[Unreleased]`.

### Decisions (made with the user)

- **Reclaimable: SAFE and what REVIEW adds**, from the GC plan; a
  candidate image or volume several projects hold is counted as
  `project_accounting` says, like usage.
- **A table, and a one-project view** (`orca projects <name>`); `--json`
  gives the full report (or the one project).
- **`--sort size|reclaimable|name`** (default size) and `--reverse`; no
  project, shared, unattributed images and build cache rows stay at the end.

### Found on the reference host, fixed before finishing

- **Image usage far below Docker's**: without root, 650 of 988 layer sizes
  are unknown, so attributing by layer gave 29 GB of images out of Docker's
  115.3 GB, and projects showed more reclaimable than usage (the plan uses
  Docker's per-image unique size). Now an image's unique size (Docker
  reports it without root) is charged to the image's projects, layers only
  one image holds are not counted again, and per-layer sizes are used for
  shared layers. What remains of Docker's image total is reported as
  `UnattributedImages` ("unattributed images": layers of unknown size,
  26.6 GB here). Images now add up to 115.3 GB and the total to 189.1 GB,
  as `orca metrics` reports.
- **Unreadable table**: a row per pool made it 150+ columns wide, mostly
  with empty pools. Now one "shared" row, and in `shared-pool` mode a
  "Shared by" list below the table, largest first, without pools where
  nothing is measured (they stay in `--json`).

### Implemented

- `accounting.Account(inventory, candidates, mode)`: `Reclaimable{Safe,
  Review}` per project, pool, shared, and build cache; PROTECTED and
  EXTERNAL candidates count nothing. `UnattributedImages`, never negative.
- `orca projects [<project>]` (`cli/projects.go`): the table (PROJECT,
  SOURCE, IMAGES, CONTAINERS, LOGS, VOLUMES, TOTAL, SAFE, +REVIEW, then
  shared, unattributed images, build cache, TOTAL), the mode and attribution
  notes, the number of unknown sizes; the one-project view (storage,
  reclaimable, what it shares with whom, its containers, images and
  volumes). `Services.Accounting` from `project_accounting`.
- Commands can take an optional positional argument (`command.optional`);
  the usage error says "expected nothing or <project>".

### Tests

- Unit: `TestAccountReclaimable` (the three modes, build cache apart,
  PROTECTED/EXTERNAL ignored, usage unchanged), `TestUniqueSizeWithoutLayerSizes`,
  the unattributed clamp; the fixture now has realistic unique sizes (one
  unknown, for the per-layer fallback) and an image total.
- CLI, on the in-memory Docker: `TestProjectsJSON`, `TestProjectsTable`,
  `TestProjectsOneProject`, `TestProjectsErrors`.
- Integration: `TestProjectAccountingOnRealDocker` now checks that the
  image part equals Docker's image total and that per-project reclaim adds
  up to the plan's candidates, in every mode.
- Mutations: 11, all caught in the end. "Zero pools listed" survived
  first (the test host had no empty pool; an empty layer at different
  positions is two layers, so an empty volume both projects mount was
  used); two first broke the build and were redone.
- Smoke test, read-only, on the host: the table, `orca projects flare`,
  `--sort reclaimable`, `--set project_accounting=logical`, the errors.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (20 tests, 164.0 s), no
  `orca-it-*` resource left.

### Docs

- README (command and examples), CHANGELOG (Added, replacing step 91's
  entry), `docs/labels.md` (unique sizes, unattributed images, reclaim).

### Next

- Step 93: project budgets, violation detection, fair-share prioritization
  (report-only).
