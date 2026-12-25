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

## Part 3: project budgets and fair-share priority (step 93) (2026-12-25)

Released version at the time: v0.5.0; under `[Unreleased]` (steps 91–92
committed by the user as "sprint 4").

### Decisions (made with the user)

- **Report, ranking opt-in**: `orca projects --budgets` reports; plans
  change only with `gc.budget_priority: true` (default false). Automatic
  enforcement (GC on violation) stays deferred, as the guide says.
- **Strict tiers**: within a class, candidates of over-budget projects
  first, the most over budget first, then by score; never across classes.
- **No `priority:` key**: the guide gives it no meaning; only
  `projects.<name>.max_storage`.
- **Usage as `project_accounting` counts it**, the same numbers as
  `orca projects`.

### Implemented

- Config: `projects.<name>.max_storage` (positive size) → `Config.Budgets`;
  `gc.budget_priority` → `Config.BudgetPriority`.
- `accounting`: `Project.Candidates` (SAFE/REVIEW candidates attributed to
  the project alone, in plan order); `Budget{Project, Limit, Used,
  Unmeasured, Ratio, Reclaimable}` with `Over()` (Used > Limit);
  `Budgets(report, limits)`, most over first; `Pressure(report, limits)`:
  candidate ID → `gc.BudgetPressure{Project, Ratio}` for over-budget
  projects' own candidates.
- `gc`: `Candidate.Budget *BudgetPressure` (JSON `budget`); plan order is
  class, then budget ratio, then score (`sortCandidates`, shared by
  `assemble` and `Analysis.Prioritize`); `Prioritize` ignores ratios ≤ 1.
  `Service.Pressure` hook, called after each analysis. gc does not import
  accounting (accounting imports gc): bootstrap sets the hook when
  `gc.budget_priority` is on and budgets exist, so `orca plan`, `orca gc`
  and `orca daemon` (all through `Services.GC`) agree. The executor's
  re-planning only re-checks safety and is order-independent: unchanged.
- CLI: `orca projects --budgets` (table or `--json`; usage error with a
  project name), a Budget row in `orca projects <name>`, an explain line
  naming the project whose budget moved the candidate up (an unlabelled
  image's owner is not its own label, so the project is carried in the
  pressure, not taken from `Candidate.Project`).

### Tests

- Unit: `TestBudgetsAndPressure` (order, at-limit is within, a budget for
  an absent project, shared candidates get no pressure, PROTECTED and
  build cache are no project's), `TestPrioritize` (within class only,
  REVIEW stays after SAFE at ratio 9, ratio 1 ignored, selection takes the
  smaller over-budget image), `TestParseBudgets`, `TestProjectsBudgets`.
- Through bootstrap on the in-memory Docker (`tests/budgets_test.go`):
  report, one-project row, plan unchanged without the switch, shop's own
  SAFE image first with it, the explain line.
- Mutations: 15, all caught.
- Smoke test, read-only, on the host (temporary XDG directories, budgets
  through `--set`): medical-saas 153% and claim-denail-prediction 143%
  over; with the switch, `--free 2GB` takes one medical-saas image instead
  of three unrelated candidates.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (203.9 s), no
  `orca-it-*` resource left.

### Docs

- `configs/example.yaml` (`gc.budget_priority`, `max_storage`), README,
  CHANGELOG (Added), `docs/gc-planning.md` §8 (project budgets).

### Next

- Step 94 (07 §3): retention policies per resource and per project.

## Part 4: retention per type and per project (step 94) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`.

### What existed

`gc.stopped_container_retention` (7d), `gc.images.retention` (off),
`gc.build_cache_retention` (7d), and project-wide retention
(`projects.<name>.retention` / `com.orca.retention`, the longer wins).

### Decisions (made with the user)

- **Extend the existing keys**, no new `retention:` block:
  `gc.volumes.retention`, `projects.<name>.{containers,images,volumes}.retention`.
  `gc.containers.retention` stays invalid (`gc.stopped_container_retention`
  is the one key).
- **A project's value replaces the global one**, shorter or longer, within
  bounds.
- **Volume retention off by default** (no plan changes on upgrade).
- **Bounds are configuration errors**: `gc.retention_bounds.min` (1d) and
  `.max` (0, none) apply to per-type project retentions; only `max` to
  `projects.<name>.retention` (it only adds protection); a
  `com.orca.retention` label above `max` is capped, with the reason.

### Implemented

- `gc.Policy`: `VolumeRetention`, `RetentionMin` (default 1d),
  `RetentionMax`; `ProjectPolicy.Retentions map[Type]time.Duration`.
  `Validate` checks the bounds (`checkBound`) and min ≤ max.
- `roots.go`: `retention()` picks the project's value, else the global one,
  and names the setting in the reason ("… of project ci
  (projects.ci.containers.retention)"); the reasons of global retentions
  are unchanged. New `volume-retention` root (last used, else created).
  `projectRoot` caps at the maximum.
- Plans record `volume_retention`, `retention_min`, `retention_max`, and
  each project's `retentions`.
- Config: `keepRule` (type rule plus `retention`) for `gc.images`,
  `gc.volumes` and `projects.<name>.<type>`; a project type entry with only
  a retention creates no deletion rule.

### Tests

- `TestRetentionOverrides` (shorter and longer project overrides, the
  global value for others, image and volume overrides, volume retention,
  label cap both ways, plan record), `TestParseRetentions` (defaults, all
  keys, five refusals, no minimum on project retention, `--set`).
- `TestParseDeletionPolicyRejects`: the "retention on a type" case now uses
  `gc.containers` (`gc.volumes.retention` is valid).
- `TestExampleProjectsAreValid` now expects the example's 4 projects, a
  budget and a container retention. **It had been failing since step 93**
  (the example gained the `experiments` project after the full test run):
  caught here.
- Mutations: 12, all caught (one first broke the build and was redone).
- Smoke test, read-only, on the host: bound errors through `--set`;
  `gc.volumes.retention=365d` protects 159 volumes; a 1d override for
  medical-saas leaves its volumes candidates.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (301.7 s), no
  `orca-it-*` resource left.

### Docs

- `configs/example.yaml` (`gc.volumes.retention`, `gc.retention_bounds`, a
  `ci` project with its own container retention), README, CHANGELOG
  (Added), `docs/gc-planning.md` §2 (roots table, per-project retention,
  bounds) and the conflicts table.

### Next

- Step 95 (07 §3.1): image policies (keep latest N per repository, unused
  tagged images, production images, registry-aware penalty).

## Part 5: image policies (step 95) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`.

### What existed

Dangling, intermediate and unused tagged images detected;
`gc.protected_tags` (keep tagged), `gc.images.retention` (remove unused
after), and a recovery risk of 2 for pullable images, 5 for local builds.

### Decisions (made with the user)

- **`gc.images.keep_latest`**, global only, every image of the repository
  counting (those in use included), newest by creation time.
- **Default 0, off.**
- **Production images: document the existing tools** (`orca.gc.protected`,
  strict projects, `gc.protected_tags` such as `"*:prod*"`), no new key.
- **Registry: offline**; on the containerd store, a tagged image scores as
  a possible local build (risk 5, not 2), matching its "origin unknown"
  REVIEW class from v0.5.0.

### Implemented

- `gc.Policy.ImageKeepLatest`; `Validate` refuses a negative value.
- `roots.go`: `keepLatest()` groups images by repository (`repository()`:
  the part before the last ":" after the last "/", so a registry port stays
  in the repository), sorts each newest first (ID on ties) and keeps the
  first N, as `keep-latest` policy roots: "one of the 2 newest images of
  repository app (gc.images.keep_latest)". Short reason in the plan:
  "newest of its repository".
- `risk()` knows the store. Plans record `image_keep_latest`.
- Config: `imgRule` (gc.images: `keepRule` plus `keep_latest`), so the key
  is refused under `gc.volumes` and `projects.<name>.images`.

### Tests

- `TestKeepLatest`: in-use image counts toward N, registry port, equal
  creation times by ID, dangling untouched, plan record, off at 0.
- `TestImageOriginByStore`: risk 2 on the classic store, 10 (5 doubled for
  REVIEW) on containerd; no test covered the risk before.
- `TestParseImageKeepLatest`: parse, negative refused, the key refused
  outside `gc.images`.
- Mutations: 8, all caught.
- Smoke test, read-only, on the host: `--set gc.images.keep_latest=2`
  protects 74 images (PROTECTED images 38 → 75), with the reason in
  `orca explain`.

### Docs

- `docs/gc-planning.md`: roots table (newest of its repository), the risk
  on containerd, and a table mapping the guide's image keys onto Orca's.
- `configs/example.yaml` (`keep_latest`), CHANGELOG (Added, Changed).
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (190.9 s), no
  `orca-it-*` resource left.

### Next

- Step 96 (07 §4): the volume recommendation engine (writable-layer growth,
  persistent-path detection), recommendation only.
