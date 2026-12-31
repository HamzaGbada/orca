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

## Part 6: volume recommendation engine (step 96) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`.

### Decisions (made with the user)

- **A new `orca recommend`** (text, `--json`); `orca report` adds one
  line, `Large writable: N (orca recommend)`, from sizes alone, so the
  report reads no change list and stays fast.
- **Large = at least max(`recommend.writable_layer_large`, image size)**,
  default 1GB. A snapshot: Orca keeps no history, so "growth" is the size
  now.
- **Persistent data from Docker's change list** (`docker diff`, read-only,
  no root) under data directories: a built-in list plus
  `volumes.protected_paths`.
- **Repeatedly modified files deferred** to the Copy-on-Write analysis
  (07 §6): it needs comparisons over time or overlay internals.
- Advice only, always: Orca never migrates data.

### Implemented

- Engine contract: `ContainerChanges(ctx, id) ([]Change, error)`, `Change{Path,
  Kind}` (modified, added, deleted). Driver: `ContainerDiff` (GET
  `/containers/{id}/changes`), added to both read-only allowlists
  (`TestEngineContractIsReadOnly`, `TestDockerDriverIsReadOnly`), which
  failed until it was reviewed, as designed. Fake: `SetChanges`.
- `internal/modules/recommend`: `Service.Recommend(ctx, inventory)` reads
  the change list of every container whose writable layer isn't known to
  be empty. `writes()` drops deletions, paths inside a mount and the
  directories leading to a mount point (Docker lists them when it creates
  the mount point). A data directory with writes strictly inside it gives a
  `persistent-data` recommendation; a large layer gives a
  `large-writable-layer` one. Each carries the three directories with the
  most changes (one level below the data directory, two below `/`).
  Persistent first, then by writable layer, largest first. An unreadable
  change list is a warning (the size can still say large); an interrupted
  run stops. `LargeLayers(inv)` counts for `orca report`.
- Config `recommend.writable_layer_large` (positive); bootstrap passes
  `volumes.protected_paths` as data paths.

### Tests

- Unit: `TestRecommend` (data directory without a volume; a deeper mount
  with its parent directories, its mount point and a path inside; deleted
  paths; configured and built-in path counted once; large vs smaller than
  its image vs under the threshold; unknown size read but never large; an
  empty layer not read; order; directory counts), `TestRecommendUnreadableChanges`,
  `TestCountDirsKeepsThree`, `TestRecommendCommand` (text, JSON, none),
  the report line, `TestParseRecommend`.
- Integration: `TestRecommendOnRealDocker`. A throwaway `orca-it-*`
  container gets files through `docker cp` (the image has no shell): under
  `/var/lib/redis` (recommended), under `/var/lib/mysql`, which an
  anonymous volume covers (not recommended), and 3MB elsewhere (large over
  the 1MB image). Removed with `rm -v`, no leftovers.
- Mutations: 17. Three survived at first: "unknown size is large" was
  equivalent (the threshold is positive), so the guard was removed as an
  impossible case; the two mount checks were hidden by a mount at the data
  directory itself, so the test mounts one level deeper. All caught after.
- Smoke test, read-only, on the host: no recommendations (14 stopped
  containers, 5.7MB of writable layers; 4 change lists read in 7 s).
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (176.8 s), no
  `orca-it-*` resource left and no new dangling volume (the newest predates
  the run).

### Docs

- `docs/volumes.md` (recommendations), README, `configs/example.yaml`,
  CHANGELOG (Added).

### Next

- Step 97 (07 §4.1): volume types (anonymous, named, bind, external,
  temporary, persistent), a default policy and protection per type, and
  per-type reporting.

## Part 7: volume types (step 97) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`.

### What existed

`Kind` (anonymous, named, compose, external), the `orca.gc.temporary` and
`orca.gc.persistent` labels acting on the state, bind mounts listed apart
(always EXTERNAL in plans), and a hard-coded behaviour per kind.

### Decisions (made with the user)

- **A `Type` field next to `Kind`** (JSON keeps `Kind`): persistent >
  external > temporary > anonymous > named; Compose volumes are named; bind
  mounts are type `bind` in reports only. **One change from the order
  proposed**: external comes before temporary (the proposal had it after),
  keeping today's rule that a label can't make data outside Docker
  disposable.
- **Persistent = the `orca.gc.persistent` label only.**
- **`volumes.types.<type>: candidate | review | protect`**, bounded:
  persistent is always protect, named and external never candidate, bind
  takes no rule. The defaults are the behaviour so far.
- **Reporting**: TYPE column and per-type totals in `orca volumes`, counts
  per type in `orca report`.

### Implemented

- `volumes`: `Type`, `Types` (precedence order), `Rule`, `DefaultTypes()`,
  `Policy.Types` (overrides; `Policy.Rule(t)` falls back to the default),
  `Classification.Type` and `.Disposable`. A `protect` rule adds a
  protection reason ("named volume, protected by volumes.types.named:
  protect"; for persistent the label stays the only reason); a `review`
  rule sends an unused anonymous or temporary volume to `unreferenced`.
  `Validate` enforces the bounds.
- `gc`: `describeVolume` follows the type rule (`Disposable`) instead of
  the label and kind: under `review`, an anonymous volume is REVIEW,
  "anonymous volume, review required by volumes.types.anonymous".
- `report`: `Volumes.ByType` from `VolumeTypes(inv)` (types in order, empty
  ones left out, bind mounts by distinct host path). CLI: TYPE column, the
  per-type table on stderr (a summary, like the existing count line), the
  `By type` row.
- Config: `volumes.types`, merged over `volumes.DefaultTypes()` in
  `Default()`.

### Tests

- `TestTypesAndRules` (precedence, an external volume labelled temporary
  stays review, review and protect rules, the persistent reason once, bind
  has no rule), `TestValidateTypes`, `TestVolumeTypeRules` (gc: defaults,
  REVIEW under review, PROTECTED under protect; the gc fixture's volume
  policy is now settable), `TestParseVolumeTypes` (merge, six refusals,
  `--set`), `TestSummarize` (per-type totals; the fixture's volumes now
  have types, as `Classify` always sets one), `TestVolumeTypesRendering`.
- Mutations: 14, all caught (one first broke the build and was redone).
- Smoke test, read-only, on the host: 125 anonymous, 45 named, 5 bind;
  `volumes.types.anonymous=review` turns all 167 unused volumes REVIEW; a
  named-as-candidate setting is refused.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (179.4 s), no
  `orca-it-*` resource and no new dangling volume left.

### Docs

- `docs/volumes.md` (Types section, states and protection tables),
  `configs/example.yaml` (`volumes.types`), CHANGELOG (Added).

## Part 8: build cache lifecycle and category priority (step 98) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`.

### What existed

Build cache records with `Type`, `UsageCount`, `LastUsedAt`, `Parents`
(already read through `docker system df -v`), one retention
(`gc.build_cache_retention`, a policy root), removal one record at a time
through BuildKit's prune filtered by ID, and the mark phase keeping the
parents of kept records. Outside retention, every record was SAFE.

### Decisions (made with the user)

- **Lifecycle by age and reuse**: created, used, stale, dead; dead =
  beyond `dead_after` (30d) or outside retention and never reused; not dead
  while a child that isn't dead depends on it.
- **Order only**: classes unchanged; dead before stale, then priority.
- **Priority + per-category max_age**; no `max_size`, and no per-project
  policy (BuildKit records carry no project).
- **New `orca cache`** command, plus a `Lifecycle` line in `orca report`.

### Implemented

- `gc/cache.go`: `Stage`, `Stages`, `CacheCategories`,
  `DefaultCacheDeadAfter`, `DefaultCachePriority()`, `Lifecycle`,
  `Policy.CacheRetention/CachePriority/CacheStages`, `validateCache`,
  `orderCache` (reorders build cache candidates of each class among their
  own slots, so cross-type order by score is untouched: a comparator mixing
  both would not be transitive), `cacheRetentionName`, `formatDurations`.
- `gc.Policy`: `BuildCacheMaxAge`, `BuildCacheDeadAfter`,
  `BuildCachePriority`. The retention root and the SAFE reasons use the
  category's retention; build cache candidates carry `Lifecycle`,
  `CachePriority` and a `lifecycle <stage>: <why>` reason. `PolicyRef`
  records the three keys. `Service.Policy()`.
- Config: `gc.build_cache` is now a `cacheRule` (`dead_after`, `max_age`,
  `priority` merged over the defaults).
- CLI: `orca cache` (table, totals per stage and category on stderr,
  `--json`), `Lifecycle` row in the explorer.

### Tests

- `TestCacheStages` (every stage, the creation fallback, max_age, the
  dependency demotion through a chain, a dead child keeps its parent dead,
  the reasons), `TestCacheStagesAtTheEdges`, `TestValidateCache`,
  `TestCacheOrderInPlan` (dead before stale, priority, unlisted last, the
  image keeps its score position, plan policy), `TestCacheMaxAge`,
  `TestParseBuildCache`, `TestCacheCommand`, `TestReportCacheLifecycle`,
  and `orca cache` in the wired end-to-end test.
- Mutations: 33, all caught (two first survived in the CLI test: no
  created record, and category names sorting like their priorities; the
  test was tightened).
- Smoke test, read-only, on the host: 1097 records: 515 dead (26.9 GB),
  392 stale (18.5 GB), 67 used, 123 created; the plan starts with dead
  source.local records; `dead_after=5d` is refused.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (175.8 s), no
  `orca-it-*` resource and no new dangling volume left.
- No new integration test: the driver is unchanged and the lifecycle is a
  pure function of the records the existing tests already read from a real
  build.

### Docs

- New `docs/build-cache.md`; `docs/gc-planning.md` (roots table, §8),
  `configs/example.yaml`, README, CHANGELOG (Added).

## Part 9: copy-on-write diagnostics and whiteouts (step 99) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`.

### What existed

`orca recommend` (step 96) read each container's change list and
recommended volumes for persistent-looking and large data; copy-on-write
had been deferred to this step. Docs described whiteouts
(storage-model.md §7) but nothing reported them.

### Decisions (made with the user)

- **docker diff + API stat**: modified leaf files from the change list,
  sized through `HEAD /containers/{id}/archive` (no root), capped at 100 per
  container; the copied-up size only (the original needs root).
- **In `orca recommend`**: a third kind, `copy-on-write`.
- **One threshold**, `recommend.cow_file_large` (100MB): for the writable
  layer examined and for the files reported.
- **Whiteouts: container-level + guarantee**: count a container's deleted
  files, document the accounting, forbid whiteout-capable calls in tests.

### Implemented

- Engine `ContainerStat(ctx, id, path) (PathStat, error)` with
  `PathStat{Size, Regular, ModTime}`; driver over `ContainerStatPath`;
  dockertest `SetFile`/`ContainerStat`; both allowlists
  (`readonly_test.go`, `architecture_test.go`: `ContainerStatPath`, a HEAD).
- `recommend`: `CopyOnWrite` kind (ranked between persistent data and
  large layers), `MaxStats` (100), `File`, `Recommendation.Files` and
  `.Deleted`, `Options.CoWFile`, `copiedUp` (a file gone since the change
  list is skipped; another failure stops that container with a warning,
  keeping the files found; only cancellation is an error),
  `modifiedFiles` (linear: ancestors of any change are directories),
  `deletions`, and `covered`, shared with `writes`.
- Config `recommend.cow_file_large` (positive), bootstrap, CLI text (the
  copied-up files; "It deleted N files of its image…").
- `tests/readonly_test.go`: mknod and xattr calls (`syscall`, `unix`)
  are mutations (checked: a probe calling `syscall.Mknod` fails the test;
  the probe was removed).
- Whiteout accounting is unchanged code-wise: layer sizes already count a
  whiteout as 0 and the hidden data in the lower layer, so reclaim is real;
  documented in storage-model.md §6 and §7.

### Tests

- `TestCopyOnWrite` (files sized, directories and mount paths and added
  files never sized, a non-regular file and a small file left out, the
  file threshold inclusive, a layer exactly at the threshold examined,
  largest first, deleted count excluding mounts, rank),
  `TestCopyOnWriteLimits` (the 100 cap and its warning, a failure stops
  the container and keeps earlier files, both warnings kept, cancellation),
  `TestParseRecommend`, `TestRecommendCopyOnWrite` (CLI through the fake
  daemon), and the real-Docker test: a 2MB file copied over the image's
  1MB file of a stopped container is found through the stat call.
- Mutations: 22, all caught (one survived first: no layer exactly at the
  threshold; two first broke the build and were redone as valid code).
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (176.6 s), no
  `orca-it-*` resource and no new dangling volume left.
- Bug found by the tests: a stat failure dropped the earlier "first 100
  checked" warning; `copiedUp` now returns every warning.
- Smoke test, read-only, on the host: nothing at 100MB (4 containers
  checked, 17 s); with `cow_file_large=1MB`, a 2MB JavaScript bundle
  modified in a stopped frontend container.

### Docs

- `docs/volumes.md` (recommendations table and text),
  `docs/storage-model.md` (§6 diagnostics, §7 accounting and guarantee),
  `configs/example.yaml`, README, CHANGELOG (Added).

## Part 10: container log analysis (step 100) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`.

### What existed

Per container: log driver and options, `Unlimited` (json-file without
max-size), size (root only) and `Large` (`logs.large_threshold`); the LOGS
section of `orca report`.

### Decisions (made with the user)

- **Growth = lifetime average**: size / time since the container was
  created, for unlimited logs; rotated logs show their cap. Snapshot rates
  wait for the telemetry store (step 104).
- **New `orca logs`**, plus an `In 30 days` row in `orca report`.
- **Generator**: daemon.json, Compose and `docker run` from
  `logs.rotation` (10m × 3), with the local driver as an alternative.
- **No truncation** in this step.

### Implemented

- New module `internal/modules/logs`: `Storage` (unlimited, rotated,
  external, none), `Entry`, `Analyze(inv, now)` (largest projection first),
  `Projected30`, `rotation` (Docker's defaults: json-file one file, local
  20MiB × 5; an unreadable option gives cap -1), `Rotation`,
  `DefaultRotation`, `Validate`, `Cap`. Growth needs a measured size and a
  container at least an hour old.
- Config `logs.rotation.{max_size,max_file}` (Docker's syntax, validated as
  Docker reads it), `Services.LogRotation`, bootstrap.
- CLI `orca logs` (table, warnings and summary on stderr, `--json`,
  `--rotation`); `report.Logs.Projected30` and the `In 30 days` row.
- The flag was first named `--config`, which is already the global
  config-file flag: the command panicked at start. Found in the smoke
  test, renamed `--rotation`; `TestLogsCommand` runs the command through
  `Run`, so a clash fails the tests.

### Tests

- `TestAnalyze` (every storage, the averages and the one-hour edge,
  unmeasured and young logs, Docker's rotation defaults, unreadable
  options, order, `Projected30`), `TestRotationValidate`,
  `TestParseLogRotation`, `TestLogsCommand` (table, stderr, `--rotation`,
  `--json`), `TestLogWarnings`, `TestReportLogProjection`, `TestSummarize`
  (the fixture now has times: 65 bytes in 30 days), and `orca logs
  --rotation` in the wired end-to-end test.
- Mutations: 26, all caught (three survived first: zero max-size and
  max-file options, and `--rotation` with no unlimited log; one first broke
  the build and was redone).
- Smoke test, read-only, on the host (not root): 14 containers, 9 with
  unlimited logs (sizes not measured without root); the 5 flare containers
  rotate at 10MiB × 5; an invalid `logs.rotation.max_size` is refused.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (177.5 s), no
  `orca-it-*` resource and no new dangling volume left.
- No new integration test: the driver is unchanged; the analysis is a pure
  function of the inventory the existing tests collect from Docker.

### Docs

- `docs/storage-model.md` §12, `configs/example.yaml`, README, CHANGELOG
  (Added).

## Part 11: heat model (step 101) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`. Steps 96-100
were committed before this part.

### What existed

The score (Sprint 2): reclaim side = size and age, safety side = risk,
project activity and ambiguity, weights in `gc.weights`. Last use for
containers, images (through their containers), volumes and build cache;
project last activity in the planner's index.

### Decisions (made with the user)

- **Recency + reuse + project**: age against `gc.heat.hot/warm/cold`
  (1d, 7d, 90d); reused, one tier warmer (build cache used twice or more,
  image or volume used by two containers or more); a project active within
  the HOT window, at least WARM. Time between uses waits for telemetry.
- **A new weighted term**, `gc.weights.heat` 0.3, on the reclaim side
  (HOT 0, WARM 1/3, COLD 2/3, ICE 1). Ranking changes modestly; classes
  never change.
- **Plan, explain, report**.

### Implemented

- `gc/heat.go`: `Heat`, `Heats`, `HeatInfo`, defaults, `heated`,
  `index.heat`, `reuse`, `heatTerm`, `HeatTotal`, `Policy.HeatTiers`
  (builds the index, so the same rules apply), `validateHeat`.
- `gc.Policy.HeatHot/HeatWarm/HeatCold`, `Weights.Heat`; the score term
  and `ScoreBreakdown.Heat`; `Candidate.Heat` and a `heat <TIER>: <why>`
  reason for SAFE and REVIEW; `Explanation.Heat` for any heated resource;
  `PolicyRef.HeatHot/HeatWarm/HeatCold`.
- Config `gc.heat.{hot,warm,cold}` and `gc.weights.heat`.
- CLI: `Heat:` in `orca explain`, `heat` in its score line; a USAGE
  section with `By heat` in `orca report`. `writeExplorer` now takes an
  `explorerExtras` struct (large layers, cache stages, heat) instead of
  growing positional parameters.

### Tests

- `TestHeatTiers` (every boundary, the creation fallback, unknown age,
  reuse per type and at 1, HOT stays HOT, active and idle and unknown
  projects, the score terms), `TestValidateHeat`, `TestHeatInPlan` (heat
  on candidates and kept resources, none on layers, the reason, the term,
  weight 0, plan policy, totals), `TestScoring` (the active project's image
  is now WARM: reclaim 81.8, score 32.7), `TestParseHeat`,
  `TestReportHeat`, `TestExplainShowsScoreParts`.
- Mutations: 30, all caught. Two survived first: an equivalent one (the
  never-active project guard was redundant, so it was removed) and a test
  gap (the layer check didn't pick a layer).
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (169.4 s), no
  `orca-it-*` resource and no new dangling volume left.
- Smoke test, read-only, on the host: 67 HOT, 270 WARM, 915 COLD, 292 ICE;
  SAFE candidates 85 WARM, 337 COLD, 141 ICE; `gc.heat.warm=12h` refused.
  Observed: a build cache record unused for 62 days but used 40 times is
  WARM (COLD, then one tier warmer for reuse) while its lifecycle is dead;
  heat and lifecycle answer different questions and both only rank.

### Docs

- `docs/gc-planning.md` §6 (formula, heat rules, explain example),
  `configs/example.yaml`, CHANGELOG (Added).
### Next

- Step 102 (07 §8.1): generational scan-tier bucketing as a scan-scheduling
  optimization only.

## Part 12: generational scanning, deferred (step 102) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`, alongside
step 101 (not committed yet).

### What was measured

Before designing generations (how often each resource is scanned again),
the cost of a scan on the host (about 1,500 resources, not root):
`orca inventory` 5.5 s, `orca plan` 5.7 s; of that, `docker system df -v`
(the disk usage call) 4.5 s; `docker inspect` of all containers 0.03 s,
listing images 0.05 s, volumes 0.02 s.

### Decision (made with the user)

**Defer generations, fix the real cost.** The dominant call is global (no
per-resource variant), and safety needs the whole graph every cycle (SAFE
means nothing anywhere uses it), so rescanning generations at different
rates saves almost nothing and risks staler plans. The one per-resource
cost that grows with data is the volume inode walk (root only), which no
plan uses. Generations are revisited after the events subscriber
(step 103). The step 102 box in the guide stays open.

### Implemented

- `inventory.Options.SkipInodes`: volumes keep `Inodes: -1`, not walked.
- `bootstrap.Wire`: a second collector, `planning`, with `SkipInodes`, for
  `gc.NewService` and `executor.NewPlanner`; `Services.Inventory`
  (orca volumes, inventory, report) keeps counting.

### Tests

- `TestCollectSkipInodes` (no walk, no inode warning, log sizes still
  measured, Docker's size kept); the real-daemon end-to-end test asserts
  `orca gc --dry-run` prints no inode warning (its volume would have caused
  one without root).
- Mutations: 3, all caught (option ignored; wiring removed; planner on the
  full collector, both by the real-daemon test).
- Smoke test, read-only: `orca plan --json` warnings no longer mention
  inodes; `orca volumes` and `orca inventory` still warn without root.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite; no `orca-it-*`
  resource and no new dangling volume left.

### Docs

- `docs/gc-planning.md` §12 (what a cycle costs, why no generations),
  `docs/volumes.md` (inodes), CHANGELOG (Changed).

### Next

- Step 103 (07 §9): the Docker events subscriber, wired to graph
  invalidation and telemetry.

## Part 13: Docker events subscriber, usage memory (step 103) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`, alongside
steps 101 and 102 (not committed yet).

### First: the CI failure and the Dependabot PR

- **CI** failed in `TestRecommendOnRealDocker`: it expected the throwaway
  image to be exactly 1 MiB (`ImageSize != 1<<20`). The runner's Docker
  uses the containerd image store, where an image's size counts the stored
  layer and its unpacked snapshot (2,104,464 bytes, as in the accounting
  and remover logs of the same run); locally, overlay2 gives 1 MiB. The
  recommendation itself was right (5.27MB writable layer flagged). The test
  now compares with the image size Docker reports in the inventory (and at
  least 1 MiB, and the layer above it). A mutant adding a byte to the
  reported size is caught.
- **Dependabot PR #23** (moby client 0.5.1 to 0.6.4, which brings api
  1.57.1 and go-connections 0.8.2): tried in a scratch copy, not in the
  repository: build, vet, unit tests and the full integration suite on
  local Docker pass, before and after step 103's code. The repository's
  `go.mod` is unchanged.

### Decisions (made with the user)

- Events drive **usage memory** and **early disk checks**; not partial
  graph refresh (step 102: a cycle's cost is a global call, and the
  classification needs the whole graph).
- Usage lives in a **JSON file**, `usage.json` in the history directory,
  until the telemetry store (step 104), which can import it.
- The subscriber runs in **`orca daemon` only**.

### Implemented

- Engine: `Event.Attributes`; `ContainerDetails.ImageID`; `WatchEvents`
  (stream from a time, until ctx ends or the stream fails), in the driver
  and dockertest (`Emit`, replay, `Unavailable` ends watchers). Listed in
  the read-only engine allowlist (the Moby call, `Events`, already was).
- `internal/modules/usage`: `Record` (last use, uses), `Memory` (version,
  daemon ID, through, images by ID, volumes by name), `Parse`, `Prune`;
  `Watcher`: container start counts a run of its image (ID from the event
  when a full ID, else from inspecting the container, remembered for its
  die), die updates the last use, volume mount counts, unmount updates,
  image delete and volume destroy forget; early events poke the wake
  channel; `Run` replays the backlog since `Through` (warning when it is as
  long as Docker's 256-event history), follows the stream after the
  daemon's time, each event once even when several share a time; a lost
  stream is logged, poked, and watched again after 5s; a memory of another
  daemon starts over; `Save` writes only when changed.
- Inventory: `Options.Usage`; `Image.Usage`, `Volume.Usage`; volumes'
  `LastUsed` includes the recorded one; applied only when the memory's
  daemon is the inventory's; unreadable: a warning.
- gc: an image's last use includes the recorded one; heat reuse counts
  recorded runs or mounts when more than the containers present ("runs
  recorded", "mounts recorded"); `Explanation.Usage`.
- Scheduler: `Run(..., wake, ...)`, `Sleep` returns a `Nap` (slept, woken,
  cancelled); a wake brings the due time forward to the later of now and
  the last cycle's end plus `EarlyGap` (1 minute), in disk-pressure mode
  only (daily/weekly ignore it, so GC never runs early there).
- `orca daemon`: a watcher (wake channel only in disk-pressure mode), saved
  every minute, before each cycle and at stop, after the watcher has
  stopped; pruned after each cycle with the cycle's inventory
  (`present`); `usage_file` logged at start. `orca explain`:
  `Recorded by orca daemon: N runs|mounts, last used …`.
- Bootstrap: `readUsage` (no file: empty), both collectors read it;
  `NewWatcher` starts an unreadable file over, with a warning.

### Found while testing

- Skipping events not after the last recorded time also dropped distinct
  events sharing a time (a mount and a start): events are now skipped only
  at the replay/stream boundary.
- The race detector caught `orca daemon` returning while the watcher still
  ran (and could still log or record after the final save): both
  goroutines are now waited for before the final save.

### Tests

- `usage`: `TestHandle` (every event kind, ID attribute, short ID
  inspected, gone containers, die of an unseen container, shared times,
  removal, save only when changed, failed save retried), `TestEarlyEvents`,
  `TestParse`, `TestPrune`, `TestRun` (replay, live, lost stream: logged,
  disk check, watched again), `TestRunWarnsOfGaps` (256 and 255),
  `TestRunStartsOverOnAnotherDaemon`, `TestRunCountsTheBoundaryOnce`.
- `TestCollectAppliesUsage`, `TestRecordedUsage`, a heat tier case (as many
  runs as containers), `TestRunWakes`, `TestSleep`,
  `TestDaemonRecordsUsage`, `TestDaemonEarlyDiskCheck`,
  `TestExplainShowsScoreParts`.
- Integration: `TestUsageWatcherOnRealDocker` (a container run by tag
  with a volume, removed: run and mount recorded, an early check; the
  watcher stopped, a second run by ID, restarted: replayed).
- Smoke test, read-only, with a scratch `usage.json` in a temporary state
  directory naming the host's daemon: an image SAFE and ICE (score 93.9)
  became REVIEW and HOT (19.7: "created or used 3 hours ago (under 1d)");
  `orca explain` showed `Recorded by orca daemon: 17 runs, last used 3
  hours ago`; a version 9 file gave the warning. No daemon was run.
- Mutations: 52, all caught after closing five gaps (boundary counted
  twice, short ID attribute trusted, the container map unused, equal runs
  and containers, a present volume pruned), and redoing five that only
  broke the build.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite; no `orca-it-*`
  resource and no new dangling volume left.

### Docs

- `docs/gc-planning.md` §6 (reuse) and §12 (usage it records, early disk
  checks), `docs/volumes.md` (last used), CHANGELOG (Added).

### Next

- Step 104 (07 §10): the optional telemetry store (SQLite); it can import
  `usage.json`.

## Part 14: telemetry store, `orca history` (step 104) (2026-12-26)

Released version at the time: v0.5.0; under `[Unreleased]`, alongside
steps 101 to 103 (steps up to 103 committed by the user; this one not).

### Decisions (asked before implementing)

- **Backend: JSON lines files, not SQLite.** Measured: the pure-Go SQLite
  driver (releases are built with `CGO_ENABLED=0`) adds about 4.7 MB to the
  stripped binary, and its current version needs Go 1.26 (Orca: 1.25).
  Orca stays light, so monthly `.jsonl` files in the history directory,
  appended to through `jsonl.Dir`, as the audit logs are.
- **What is recorded**: storage snapshots and usage events only, not the
  guide's whole schema (resources, layers, gc_cycles...): the audit logs
  already keep the GC cycles and actions, and the rest is what a fresh scan
  gives.
- **Consumers**: a new `orca history` command, measured log growth in
  `orca logs` / `orca report`, and time between uses in the heat model.
- **Off by default**, 90 days of retention.

### What was implemented

- `internal/modules/telemetry` (new): `Settings` (`enabled`, `retention`,
  at least 1d), `Use`, `Snapshot` (`NewSnapshot(inv)`: disk, the five
  storage totals, each volume's and log's size where measured), `Recorder`
  (`Use`, `Snapshot` at most `SnapshotEvery` = hourly), monthly files
  `telemetry-uses-YYYY-MM.jsonl` / `telemetry-snapshots-YYYY-MM.jsonl`
  (UTC months), `Trim` (removes months ended before now − retention),
  `ReadUses` / `ReadSnapshots` (by daemon and time, skipping months before
  the window and unreadable lines, sorted by time); `Intervals` (median gap
  between uses, from `MinUses` = 3), `LogRates` (from the first snapshot
  after the log last shrank, over at least `MinSpan` = 1 day),
  `Summarize` (then/now, growing volumes and logs, most used).
- `jsonl.Dir.Append`, `Remove`; `duration.Approx` (`Ago` uses it).
- `usage.Watcher.OnUse(usage.Use)` with the daemon ID; `usage.Interval`.
- inventory: `Options.Intervals`, `Image.Interval`, `Volume.Interval`
  ("telemetry not read" warning on error).
- gc heat rule 4: used every `E` ≤ `gc.heat.cold`, last use within `2E`:
  at least WARM ("used every ~7 days (4 uses recorded), next use due").
- logs: `Analyze(inv, now, measured)`, `Entry.Measured`; report:
  `Summarize(inv, measured)`.
- config: `telemetry:` section; `configs/example.yaml`.
- cli: `orca history` (`--days`, `--json`), `measuredLogRates` (only when
  enabled), `orca logs` `(measured)` and "measured by telemetry";
  `orca daemon`: when enabled, `OnUse` → `Recorder.Use`, after each cycle
  a snapshot and `Trim`, `telemetry=` logged at start.
- bootstrap: `Services.Telemetry`, `TelemetryStore` (the history
  directory); both collectors read intervals only when enabled.

### Found while testing

- The smoke test showed heat changing with `telemetry.enabled: false`:
  intervals were read whenever files existed, and files from an earlier
  enabled period are never trimmed while disabled. Now heat and log growth
  read telemetry only while it is enabled; `orca history` still shows old
  files.

### Tests

- `TestDirAppendRemove`, `TestApprox`, `TestParseTelemetry`,
  `TestNewSnapshot`, `TestRecordReadTrim` (UTC months, hourly limit, trim
  boundaries, failing store, daemon and time filters, order),
  `TestIntervals`, `TestLogRates` (rotation, shrink since the last
  snapshot, unknown size, one day exactly), `TestSummarize`,
  `TestGrownOrder`, `TestCollectAppliesIntervals`, `TestHeatRegularUse`,
  `TestAnalyzeMeasured`, `TestHandle` (uses told with the daemon).
- cli: `TestHistoryCommand` (tables, another daemon's snapshot ignored,
  `--json --days 1`, empty with telemetry on and off, `--days 0`),
  `TestHistoryRowsCapped`, `TestHistoryEdges` (no daemon clock, disk not
  measured at the end, a long name), `TestHistoryUnreadable`,
  `TestMeasuredLogRates`, `TestLogsAndReportUseMeasuredGrowth` (a local
  daemon with measured logs: `orca logs` and `orca report` end to end),
  `TestDaemonRecordsTelemetry` (a run and one snapshot recorded over
  several cycles, an old month removed and logged; nothing when off).
- Integration: `TestUsageWatcherOnRealDocker` checks the uses told (the
  real daemon ID, the image as named).
- Smoke test, read-only, scratch files in a temporary state directory
  naming the host's daemon: `orca history` showed the storage table, a
  growing volume and log, `helix-pyqtgraph-3596:stage4` used 8 times
  `every ~6 hours`; `docker-gate:latest` (62 days old, 4 weekly uses, last
  10 days ago, one run in `usage.json`) went from COLD to WARM ("used every
  ~7 days (4 uses recorded), next use due") with telemetry on, COLD with it
  off. Log sizes need root, so measured log growth was checked by the end
  to end test instead. Scratch files removed; no daemon was run.
- Mutations: 54. 51 caught, after closing gaps (local-time months, a log
  shrinking since the last snapshot, an interval from two uses, telemetry
  read while off, measured rates unused by `orca logs` / `orca report`,
  the `orca history` fallbacks) and redoing those that only broke the
  build; the 3 others showed redundant code, removed: a never-used check
  in heat rule 4 (never used is far older than `2E`), a zero-span branch
  (a grown item spans two snapshots, an hour apart at least), and a
  measured-size filter `LogRates` already applies.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite (169 s); no `orca-it-*`
  resource and no new dangling volume left.

### Docs

- `docs/gc-planning.md` §6 (heat rule 4), new §14 (telemetry), command
  list; `configs/example.yaml` (`telemetry:`); README (`orca history`);
  CHANGELOG (Added, Changed).

### Next

- Step 105 (07 §11): `orca daemon`: scheduler, disk-pressure triggers,
  concurrency lock, daemon-specific safety limits, Safety Level 1 by
  default (much of it exists since Sprint 3: check what is left).

## Part 15: `orca daemon` limits, interval mode, `disk.min_free` (step 105) (2026-12-28)

Released version at the time: v0.5.0; under `[Unreleased]`, alongside
steps 101 to 104 (committed by the user up to 104; this one not).

### What already existed (Sprint 3)

`orca daemon` itself (S3-022): daily, weekly and disk-pressure modes on
the NORMAL/WARNING/CRITICAL/EMERGENCY levels, the `gc.lock` run lock shared
with manual runs, safety level 1 by default (levels 2 opt-in, 3 and 4
refused), `on_error: abort` forced for daemon runs, `gc.max_deletion` as a
byte cap, structured logs (`--json`), never on top of an unfinished run.
Step 105 adds what guide 07 §11 / §11.1 still asked for.

### Decisions (asked before implementing)

- **Cycle caps**: max objects per run and max run time, both daemon-only;
  no separate daemon byte cap (`gc.max_deletion` stays the one).
- **Minimum free space**: `disk.min_free`.
- **Interval mode**: added.
- **Registry verification** (`require_registry_verification`): deferred
  and documented: network calls to registries and their credentials;
  level 1 deletes only SAFE images, and the other listed protections
  (external volumes, running containers) already hold at every level.
- The Unix-socket control surface is step 106, to be confirmed then.

### What was implemented

- `pressure.Thresholds.MinFree`, `Classify(used, free)` (at least WARNING
  below MinFree), `LowFree`; `Evaluate` uses it, so `orca report` and
  `orca metrics` show the raised level.
- gc: `Policy.MinFree` (recorded as `policy.min_free`); the target goal
  requires `max(target requirement, min_free − available)`;
  `Selection.DiskFree`; `Goal.MaxObjects` → `Selection.MaxObjects`,
  `HeldObjects` ("selecting it would exceed scheduler.max_objects (100 per
  orca daemon cycle)"), a dependency unit counted whole; a note when the
  goal is not reached.
- executor: `Policy.MaxRunTime`: checked before each operation, from the
  run's start; once reached, the rest is ABORTED ("the run reached
  scheduler.max_run_time (30m): left for the next cycle") unless the run
  already stopped for a failure (that reason stays); the run record has
  `max_run_time`.
- scheduler: `Interval` mode (at start, then every interval after the
  last cycle; wakes ignored), `Config.MaxObjects` (default 100),
  `MaxRunTime` (default 30m); the cycle passes the cap in its goal, uses
  `Classify` with the free bytes in disk-pressure mode (trigger
  `…, 8GB free (disk.min_free 10GB)`) and logs `left_for_next_cycle`.
- config: `disk.min_free`, `scheduler.mode: interval`,
  `scheduler.max_objects` (≥ 1), `scheduler.max_run_time` (≥ 1m).
- bootstrap: daemon runs get `MaxRunTime`; manual runs don't.
- `orca daemon` start log: `interval` (interval mode), `min_free`,
  `max_objects`, `max_run_time`.

### Tests

- `TestMinFree`, `TestSelectMinFree`, `TestSelectMaxObjects`,
  `TestRunStopsAtMaxRunTime`, `TestRunMaxRunTimeEdges` (exactly the
  limit; a failure's reason kept), `TestCycleMaxObjects`, the min-free
  trigger in `TestCycleDiskPressure`, interval in
  `TestCycleDeletesSafeCandidates`, `TestRunInterval`,
  `TestParseScheduler` (interval, caps and their errors),
  `TestParseMinFree`, `TestDaemonStartsAndStops` (interval),
  `TestDaemonLogsMinFree`.
- Integration: `TestDaemonMaxObjectsOnRealDocker` (two throwaway stopped
  containers, `max_objects=1`, interval mode: one deleted per cycle,
  `left_for_next_cycle=1`); `TestDaemonCycleOnRealDocker` checks
  `"max_run_time":"30m"` in the run record, `TestExecutorEndToEndOnRealDocker`
  its absence for a manual run. `ourCycle` now narrows the plan to the
  test's own candidates before selecting, so the host's own candidates
  never count toward the cap.
- Smoke test, read-only: with the thresholds above the host's 94.9%,
  `orca report` showed NORMAL, and WARNING with `disk.min_free=20GB`
  (15GB free); `orca plan` then required 5.02GB (20GB − free) with a met
  target; bad values refused (`max_objects=0`, `max_run_time=10s`,
  `mode=hourly`, `min_free=lots`). No daemon was run.
- Mutations: 28, all caught after closing three gaps (the exact time
  limit, a failure's reason overwritten, held kinds counted equal) and
  one weak check (free bytes on a full disk); one that only broke the
  build was redone as valid code. Two bootstrap mutants (no limit for the
  daemon, a limit for manual runs) are caught by the integration tests.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite; no `orca-it-*`
  resource and no new dangling volume left.

### Docs

- `docs/gc-planning.md` §5 (min_free, max_objects, JSON fields) and §12
  (interval mode, limits per cycle, registry verification deferred),
  `docs/deletion-strategy.md` (status), `configs/example.yaml`, README,
  CHANGELOG (Added, Changed).

### Next

- Step 106 (07 §11): the daemon's local control surface on a Unix domain
  socket (`01-developer-guide.md` §5.3): the protocol is an open decision,
  to confirm before implementing.

## Part 16: `orca daemon` control socket (step 106) (2026-12-30)

Released version at the time: v0.5.0; under `[Unreleased]`, alongside
steps 101 to 105 (committed by the user up to 105; this one not).

### Decisions (asked before implementing; guide 01 §5.3 left it open)

- **Protocol**: HTTP with JSON on a Unix domain socket (Go's net/http, no
  new dependency, no TCP port; `curl --unix-socket` works). Not raw JSON
  lines, not files and signals.
- **Operations**: `status` and `run now` only (no pause/resume, no
  config reload).
- **Socket**: always on while the daemon runs, `daemon.sock` in the
  history directory, so a client with the same configuration finds it as
  root or as a user.

### What was implemented

- `internal/extensions/control` (new): `Status`, `Cycle` (the JSON),
  `Daemon` (`Status`, `Run`), `Client`, `ErrBusy`, `ErrNotRunning`,
  `ErrRunning`.
- `internal/drivers/unixsock` (new): `Socket.Serve(d)` (refuses a socket
  a daemon answers on, replaces a stale one, makes its 0700 directory and
  the 0600 socket; `GET /status`, `POST /run` 202/409; stop closes it and
  removes the socket) and `Socket` as the client (`ErrNotRunning` when no
  socket answers, `ErrBusy` on 409). Only drivers may open connections
  (`TestOnlyDriversReachOut`); its three file calls are reviewed
  exceptions in `TestNoFilesystemMutation`.
- scheduler: `Cycle.Asked` (trigger `asked: …`), `Cycle.Done(Result)`
  (`Trigger`, `Message`, `Error`, `Report`, `AuditLog`): `Run` reports
  what each path did; its logs are unchanged.
- `orca daemon`: serves its `daemonState` first (another daemon: refused
  before the watcher starts; another failure: a warning), one cycle at a
  time (a mutex: an asked cycle is refused while one runs, a scheduled one
  waits), the status kept up to date (next due, running since, cycles,
  last cycle), the asked cycle waited for at stop; `socket` logged at
  start.
- `orca daemon status` (`--json`) and `orca daemon run`: two-word commands
  with `noDocker` (`Options.NoDocker`: bootstrap reads the configuration
  and returns only the socket client, no Docker connection).
- bootstrap: `ServeControl`, `Control`, `ControlSocket`.
- `orca help`: the command column widened to 13 for `daemon status`.

### Found while testing

- A due time already passed (a cycle at that time running) showed as
  "in under a minute": it now says "due now".
- The "Next GC:" line was a column off.

### Tests

- `TestServeAndAsk` (modes, status, run, busy, failure, wrong method or
  path, a second daemon, stop removes the socket),
  `TestServeReplacesAStaleSocket`, `TestServeFails` (no directory,
  something in the way, a path too long), `TestCycleResult` (every path,
  asked triggers), `TestDaemonControl` (end to end on a socket: status,
  run, busy, the asked cycle's result, `--json`, `NoDocker`, gone after
  stop), `TestDaemonSocketErrors`, `TestDaemonCyclesOneAtATime`,
  `TestDaemonWaitsForAnAskedCycle`, `TestDaemonStateStarting`,
  `TestWriteDaemonStatus`, `TestScheduleText`.
- Integration: `TestDaemonSocketOnRealDocker`: a real `orca daemon` at
  safety level 0 (deletes nothing) on the local Docker, in a temporary
  state directory: status, socket 0600, a second daemon refused,
  `orca daemon run` then `orca daemon status`; the socket gone at stop.
- Smoke test, read-only: `orca daemon status` / `run` with no daemon
  ("no orca daemon is running (no socket answers at …)"), also with an
  unreachable `DOCKER_HOST` (no Docker connection); `orca help`. No
  daemon was run by hand.
- Mutations: 29, all caught after closing three gaps (a remove error
  ignored, a scheduled cycle running beside an asked one, the asked cycle
  not waited for at stop) and redoing two that only broke the build; a
  fourth survivor showed code with no effect (waiting for the server
  goroutine at stop), removed.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite; no `orca-it-*`
  resource and no new dangling volume left.

### Docs

- `docs/gc-planning.md` §12 (control socket), README (commands, examples),
  `configs/systemd/orca-daemon.service` (status), CHANGELOG (Added,
  Changed).

### Next

- Step 107 (07 §12) is the Prometheus endpoint, replaced in Sprint 3 by
  `orca metrics` and `metrics.txt` (no server, nothing to install): to
  skip or reword with the user. Then step 108, the Sprint 4 gate.

## Part 17: metrics per project and of the daemon, `GET /metrics` (step 107) (2026-12-31)

Released version at the time: v0.5.0; under `[Unreleased]`, with steps
101 to 106 (committed by the user up to 105).

### Decisions (asked before implementing)

- **Endpoint**: guide 07 §12 asks for an opt-in `/metrics` HTTP endpoint on
  localhost for Prometheus. The user had rejected Prometheus in Sprint 3
  (no server, nothing to install), so the running daemon answers `GET
  /metrics` on its existing control socket (step 106) instead: no TCP port.
- **Metrics added**: per-project labels, and the daemon's state. Log
  growth from telemetry was not chosen.

### What was implemented

- `metrics.Metrics.Projects` (`Project`: name, storage, reclaimable by
  class) from `accounting.Account` with the configured
  `project_accounting`: each project, then `(none)`, `(shared)` (not in
  logical mode), `(unattributed images)` (only when some),
  `(build cache)`; `Compute` takes the mode. Text:
  `orca_project_storage_bytes{project}`,
  `orca_project_reclaimable_bytes{project,class}`, label values escaped.
- `metrics.Daemon` (cycles, last cycle's end, success), written only when
  set: `orca_daemon_cycles_total`,
  `orca_daemon_last_cycle_timestamp_seconds`,
  `orca_daemon_last_cycle_success` (the last two after a first cycle).
  cli `daemonOf(status)`: success is no error and no run or a SUCCESS run.
- `orca daemon`: `metrics.txt` and `GET /metrics` carry its state
  (`daemonMetrics`); `daemonState.Metrics` looks at Docker anew.
- `control.Daemon.Metrics`; unixsock `GET /metrics` (200 `text/plain;
  version=0.0.4`, 500 with the error) and `Socket.Metrics` (the client,
  for tests and scripts written in Go).

### Found while testing

- On this host, per-project storage adds up to `orca_storage_bytes`
  exactly (logs unreadable without root); per-project reclaimable is
  79.1 GB against 101.2 GB in the plan totals: the 22.1 GB difference is
  exactly `shared_layers_safe_and_review`, layers shared between
  candidate images, which no one project is given. Documented, not
  changed.

### Tests

- `TestCompute` (projects through a real analysis), `TestProjects`
  (shared-pool and logical, escaping, no daemon lines),
  `TestDaemonMetrics`, `TestDaemonOf` (each outcome, an error, before a
  cycle), `TestServeAndAsk` (`GET /metrics`, its content type and
  failure, `POST /metrics` refused), `TestDaemonControl` (`GET /metrics`
  and `metrics.txt` with the daemon's metrics after an asked cycle).
- Integration: `TestDaemonSocketOnRealDocker` also asks for `GET /metrics`.
- Smoke test, read-only: `orca metrics` and `--json` on the host.
- Mutations: 26, all caught after closing three gaps (an error, a run
  missing, the start time instead of the end) with `TestDaemonOf`, and
  redoing two that only broke the build; one deliberately equivalent.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite; no `orca-it-*`
  resource and no new dangling volume left.

### Docs

- `docs/gc-planning.md` §12 (`GET /metrics`) and §13 (the metrics, what
  the per-project figures leave out), README, CHANGELOG (Added).

### Next

- Step 108: the Sprint 4 gate (`09-implementation-order.md`).

## Part 18: Sprint 4 gate (step 108) (2026-12-31)

Released version at the time: v0.5.0; under `[Unreleased]`, with steps
101 to 107 (committed by the user up to 105).

### Decisions (asked before closing)

- **Generational scan scheduling: deferred, recorded.** Part 12's
  measurements stand; the gate passes with it as an exception, and it moves
  to `docs/storage-future.md` §6.
- **A gate test** for the last DoD item (no automated path around
  classification or policy), on top of the per-feature tests.

### What was checked

- Every DoD item against code and tests: `docs/sprint-4-dod.md` (done,
  replaced, deferred; every cited test checked to exist).
- Who can delete: only the executor reaches `remover.Remover`
  (`TestOnlyExecutorUsesRemover`), built once in bootstrap; its callers are
  `orca gc --execute`, `--interactive` and the daemon's cycle (scheduled or
  asked through the socket), which plans with `gc.Analyze`, selects only
  eligible candidates, refuses a class its level doesn't allow, and runs
  the executor (lock, audit log, `Recheck` before each removal).

### What was implemented

- `internal/modules/gc/sprint4_gate_test.go`: `TestSprint4OrderOnlyRefinements`
  (heat, budget priority, cache lifecycle and priority: order changes,
  classes and deletion decisions don't, in the plan and the analysis),
  `TestSprint4DeletesNothingNew` (keep-latest, project retention, stricter
  volume types, recorded usage: the deletion set only shrinks),
  `TestSprint4KeepsWhatClassificationKeeps` (the most aggressive settings
  never reach what Sprint 2 keeps or protects). Each checks it isn't
  vacuous.
- Docs: `docs/sprint-4-dod.md` (new), `docs/storage-future.md` §6, README
  link.

### Found while checking

- The first version read classes only from the analysis; selection and
  the executor read the plan's candidates, where budget and cache ordering
  write. A planted "over budget is SAFE" survived until the test compared
  both views.
- "May only keep more" holds for keep-latest, project retention, volume
  types and usage, not for per-category and per-project retentions, which
  may be shorter than the global one by the user's choice (as a shorter
  global retention could in Sprint 3). Hence the third test: whatever
  they are set to, classification still keeps what it keeps.

### Tests

- Planted bypasses, each tied to a Sprint 4 setting: 8, all caught (heat
  making ICE SAFE; budget and cache priority making SAFE; project
  policies, cache `max_age` and keep-latest un-keeping reachable
  resources; aggressive settings dropping EXTERNAL; used volumes
  unkept). Two first tries dropped a protection while the resource stayed
  reachable (still kept: not a bypass) and were redone.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; the full integration suite; no `orca-it-*`
  resource and no new dangling volume left.

### Next

- Sprint 4.1, the agentic skill (steps 108.1 to 108.8,
  `07-a-sprint-4.1-agentic-skill.md`); and, when the user wants it, a
  release of what is under `[Unreleased]` (steps 101 to 108).
