# GC Planning

`orca plan` computes a **garbage-collection plan**: which Docker resources
could be removed, how much disk that would free, which resources are
protected or out of scope, and a plain-English reason for every decision.
**It never changes anything.** Only `orca gc --interactive` and
`orca gc --execute` delete, after you confirm ([§11](#11-executing-a-plan)).

```sh
orca plan                      # the report
orca plan --details            # ...plus every candidate, score and main reason
orca plan --json > plan.json   # the plan file (versioned format)
orca plan diff old.json new.json
orca explain <resource>        # why is this a candidate, or protected, or kept?
orca explain <resource> --why-not
orca gc --dry-run              # same as orca plan
orca gc --plan                 # write the deletion set to gc-plan-<time>.yaml
orca gc --execute <plan>       # delete it, after you type DELETE <size>
orca gc --interactive          # Delete? [y/N] per candidate, then type DELETE <size> for the approved ones
orca plan --free 20GB          # deletion set: free 20GB instead of reaching disk.target
orca plan --all                # deletion set: every candidate the policy allows
orca plan --include-review     # deletion set: REVIEW candidates too, after SAFE ones
orca metrics                   # the plan's totals and the runs' history as orca_* metrics (§13)
orca history                   # storage growth and usage over time, from telemetry (§14)
```

Implementation: `internal/modules/gc` (pure analysis of an inventory
snapshot), commands in `internal/controller/cli/plan.go`.

## 1. Pipeline

```text
inventory snapshot ─► resource graph ─► GC roots ─► mark (reachability)
   ─► classify (SAFE / REVIEW / PROTECTED / EXTERNAL) ─► dependencies
   ─► reclaimable sizes ─► scores ─► GCPlan
```

Everything is computed from one inventory snapshot. Ages are measured from
the snapshot's collection time, never from the clock, so **the same
inventory and policy always give the same plan, byte for byte** (tested with
shuffled input order).

## 2. GC roots

A root keeps a resource, and everything it depends on, out of the candidates.

| Root | Kind | Protects? | Rule |
|---|---|---|---|
| running container | absolute | no (in use) | running, paused or restarting |
| `orca.gc.protected` | absolute | yes | on a container, image or volume; any value except an explicit false |
| volume protection | absolute | yes | the volume safety model protects it (labels, patterns, paths, projects; see [volumes.md](volumes.md)) |
| build cache in use | absolute | no | used by a running build |
| build cache shared | absolute | no | shares storage with images: removing it frees nothing |
| stopped-container retention | policy | yes | stopped container last used within `gc.stopped_container_retention` (7d), or its project's `projects.<name>.containers.retention` |
| protected tag | policy | yes | image tag matches `gc.protected_tags` (`*:latest`; `*` matches any characters, including `/`) |
| project retention | policy | yes | every resource of a project whose `com.orca.retention` label or `projects.<name>.retention` has not elapsed since its last activity (the longer of the two wins, capped at `gc.retention_bounds.max`; an unreadable label keeps the project) |
| project protection | policy | yes | every container, image and volume of a project with `projects.<name>.protection: strict`; what they use is kept through the mark phase |
| image retention | policy | yes | image created, or last used by a container, within `gc.images.retention` (off by default), or its project's `projects.<name>.images.retention` |
| newest of its repository | policy | yes | one of the `gc.images.keep_latest` newest images (by creation time) of a repository (off by default); images in use count toward the number, an image tagged in several repositories counts in each, and a registry port (`host:5000/app`) is part of the repository |
| volume retention | policy | yes | volume last used (else created) within `gc.volumes.retention` (off by default), or its project's `projects.<name>.volumes.retention` |
| build cache retention | policy | yes | record used within `gc.build_cache_retention` (7d), or `gc.build_cache.max_age.<category>` for its category ([build-cache.md](build-cache.md)) |

Absolute roots can't be overridden by configuration. Each policy root is
disabled by setting it to `0`, `[]` or `false`.

**Per-project retention.** `projects.<name>.containers.retention`,
`.images.retention` and `.volumes.retention` replace the global retention
of that type for the project's own resources (its `com.orca.project` or
Compose label), shorter or longer; other projects keep the global value.
Build cache has no project. Precedence is unchanged: explicit protection
(labels, volume rules, strict projects) first, then the project's value,
then the type's, then the global defaults.

**Image policies.** The guide's image keys map onto Orca's settings:

| Guide | Orca |
|---|---|
| `remove_dangling` | dangling images are SAFE candidates (nothing to lose); the image deletion rule (`gc.images.enabled`, `min_score`) applies to them like to any image |
| `remove_unused_after: 30d` | `gc.images.retention: 30d` |
| `keep_latest: 3` | `gc.images.keep_latest: 3` |
| `keep_tagged: true` | `gc.protected_tags: ["*"]` (every tag), or narrower patterns |
| `keep_production: true` | the `orca.gc.protected` label on an image, `projects.<name>.protection: strict`, or `gc.protected_tags` such as `"*:prod*"` |
| registry availability | offline: a repository digest means the image can be pulled again (risk 2); a local build, or any tagged image on the containerd store, can only be rebuilt (risk 5, and REVIEW). Orca does not contact registries |

**Retention bounds** (`gc.retention_bounds`, `min: 1d`, `max: 0` = none)
limit what a project may set: a per-type project retention must lie
between `min` and `max`, so no project makes its resources removable sooner
than `min`; `projects.<name>.retention` only adds protection, so only `max`
applies to it. Outside the bounds the configuration is refused. A
`com.orca.retention` label above `max` is capped at it (labels can't fail
the configuration), and the reason says so. The global retentions are not
bounded.

## 3. Mark phase

From every root, Orca follows dependency edges of the
[resource graph](resource-graph.md): container → image → every layer,
container → volumes, image → parent image, layer → parent layer, build cache
→ parent record. Everything reached is **marked** (kept). Absolute roots are
traversed first, so a resource reachable from both kinds is explained by the
absolute root.

- **Shared layers:** a layer is marked as soon as *any* image containing it
  is marked. It is never freed because one of its images goes.
- **Bind mounts** are never entered: host paths are outside Docker's storage.

## 4. Classification

Every resource Orca could act on gets exactly one class. The order of the
rules makes it impossible for a protected resource to become SAFE:

1. **EXTERNAL**: bind-mount sources, and unused volumes whose data lives
   outside Docker (non-local drivers, bind-backed local volumes). Never
   touched.
2. **PROTECTED**: the resource is itself a protecting root (label or
   policy). Never touched.
3. **Kept**: marked (reachable) without being protected: in use. Not in the
   candidate list; counted under KEPT.
4. **REVIEW**: unreachable, but a heuristic asks for a human decision.
5. **SAFE**: unreachable, unprotected, outside every retention window.

REVIEW heuristics:

| Heuristic | Applies to | Setting |
|---|---|---|
| created or used recently | all | `gc.review.recent` (24h) |
| large | all | `gc.review.large` (10GB) |
| built locally, never pushed (tagged, no registry digest): can only be rebuilt | images | – |
| origin unknown: any tagged image on the containerd image store, which gives local builds a registry digest too | images | – |
| named or Compose volume: may hold persistent data | volumes | – |
| size unknown | all | – |
| ambiguous project ownership (`com.orca.project` ≠ Compose project) | all | – |
| must be removed after a candidate that needs review | all | – |

**Dependencies.** Some candidates can only be removed after others: a
stopped container before its image and volumes, a child image before its
parent. `remove_first` lists them, and a resource is never classified safer
than what must go before it.

Layers and logs are never candidates on their own: layers are freed with
their images, logs with their containers.

## 5. Reclaimable size

**Total size** is a resource's own size. **Reclaimable size** is what
removing it *alone, now* frees:

| Type | Reclaimable |
|---|---|
| container | writable layer + log files |
| image | exclusive layers: Docker's `Size − SharedSize` (layers no other image uses) |
| volume | its size |
| build cache | its size |

A layer **shared only between candidate images** is freed only when all of
them are removed. It belongs to no single candidate, and is counted **once**
in the plan totals ("+ layers shared between them"), in the class set that
frees it (SAFE, or SAFE + REVIEW).

That needs per-layer sizes, which the Docker API doesn't expose:

| Source | When | Result |
|---|---|---|
| layer database (`<root>/image/overlay2/layerdb/sha256/<chain>/size`) | local daemon, classic store, root | exact |
| inference: empty-layer DiffID, image history, per-image totals (`layers.InferSizes`) | otherwise | exact where derivable |
| lower bound: known sizes + non-overlapping per-image totals (`gc.sizer`) | unknown layers | never more than the truth |

Figures that aren't exact are shown as **"at least"**. Orca never overstates
reclaimable space. As a guard, the plan carries a `BUG:` warning if
projected reclaim ever exceeds Docker's own usage figures (tested).

On the reference host without root, 245 of 775 layer sizes were derivable.
Run `sudo orca plan` for exact figures.

## 6. Scoring

SAFE and REVIEW candidates are ranked by a score, a **priority** made of two
parts: what removing a resource is worth, and how safe it is. **The score
never changes a class.**

```text
reclaim score = 100 × ( reclaim × log(1+reclaimable) / log(1+largest reclaimable in the plan)
                      + age     × min(days since last use / 90, 1)
                      + heat    × tier (HOT 0, WARM 1/3, COLD 2/3, ICE 1) ) / (reclaim + age + heat)
safety score  = 100 / risk
                × max(0, 1 − activity  × (1 − min(days since the project's last activity / 30, 1)))
                × max(0, 1 − ambiguity × (1 if ownership or size is uncertain, else 0))
score         = reclaim score × safety score / 100
```

All three run from 0 to 100 and are rounded to 0.1; the score is computed
from the rounded parts. Weights (`gc.weights`): reclaim 0.5, age 0.3,
activity 0.2, ambiguity 0.3, heat 0.3.

**Heat** (guide 07 §8) is a usage tier of every container, image, volume and
build cache record, protected and kept ones included. It comes from recency,
reuse and project activity, never from size or sharing:

1. age since last use, else creation: HOT within `gc.heat.hot` (1d), WARM
   within `gc.heat.warm` (7d), COLD within `gc.heat.cold` (90d), ICE beyond;
   an unknown age is COLD;
2. reused, one tier warmer: a build cache record used twice or more, an
   image or a volume used by two containers or more, or run or mounted
   twice or more as recorded by `orca daemon` (§12; containers have no
   reuse count);
3. a resource of a project active within `gc.heat.hot` is at least WARM;
4. used regularly, at least WARM: with telemetry (§14), an image or volume
   used at least 3 times over the retention window, every `E` on median
   with `E` at most `gc.heat.cold`, and last used within `2E` (its next
   use is due): `used every ~7 days (4 uses recorded), next use due: at
   least WARM`. A weekly job's image stays WARM between its runs.

The boundaries must be positive and increasing. Heat
refines the score: with the default weight, an ICE candidate ranks above a
COLD one of the same size and age. Set `gc.weights.heat: 0` to rank as
before. It never changes a class or what is protected. Plans show it per
candidate (`heat`, a `heat <TIER>: <why>` reason, `score_breakdown.heat`),
`orca explain` for any resource, and `orca report` the count per tier
(USAGE, `By heat`).

**Risk** is the cost of being wrong: build cache and untagged images 1,
pullable images 2, containers 3, anonymous volumes 4, locally built images 5
(on the containerd image store, where a local build has a repository digest
too, every tagged image counts as possibly local: 5),
named volumes 8, doubled for REVIEW. So, at equal size and age, build cache
ranks above a pullable image (safety 100 against 50), which ranks above a
named volume (12.5). **Efficiency** = reclaimable / risk (bytes per risk
unit).

`orca explain` shows both parts:

```text
Heat: COLD (created 40 days ago)

Score 37.5 = reclaim 75.0 × safety 50.0 / 100
  reclaim: size 0.800, age 0.667, heat 0.667
  safety:  risk 2, project activity 0.000, ambiguity 0
```

## 7. Deletion policy

Classes answer *can it go?*. The deletion policy answers *should `orca gc`
delete it?*. It never changes a class or the totals. It only decides which
SAFE and REVIEW candidates `orca gc` would skip. `orca plan` lists them under
**SKIPPED**; `orca explain` shows each value and the key that decided it.

| Setting | Key | Default |
|---|---|---|
| deletion enabled, per type | `gc.images.enabled`, `gc.containers.enabled`, `gc.volumes.enabled`, `gc.build_cache.enabled` | `true`, except volumes: `false` |
| minimum score, per type | `gc.<type>.min_score` | none |
| minimum score, global | `gc.min_score` | none |
| project override | `projects.<name>.images`/`containers`/`volumes`: `{enabled, min_score}` | none |

Build cache has no project, so it has no project override.

**Precedence.** The most specific setting wins:

```text
explicit protection   labels, volume protection rules, strict projects:
        │             PROTECTED before any of this is consulted
        ▼
projects.<name>.<type>
        ▼
gc.<type>
        ▼
gc.min_score          (minimum score only)
        ▼
none                  (no minimum score)
```

A project can loosen a type rule (enable volume deletion for a test project)
or tighten it (a higher minimum score). It can never undo explicit
protection.

**Conflicts in the configuration are errors, not silently resolved:**

| Conflict | Error |
|---|---|
| `projects.X.protection: strict` with `projects.X.<type>.enabled: true` | the strict project can't delete anything |
| `projects.X.volumes.enabled: true` with X in `volumes.protected_projects` | every volume of X is protected |
| `projects.X.retention` with `gc.project_retention: false` | project retention is turned off |
| `projects.X.<type>.retention` below `gc.retention_bounds.min` or above `max`; `projects.X.retention` above `max` | outside the retention bounds |
| `gc.retention_bounds.min` above `max` | the bounds contradict each other |

A conflict between a label and the configuration is resolved instead,
because both come from different people: `com.orca.retention` and
`projects.X.retention` → the longer retention wins, and the reason names
the ignored one.

**Command-line overrides.** `--set key=value` (repeatable) sets any key for
one run, over the file and with the same validation:

```sh
orca plan --set gc.volumes.enabled=true --set projects.web.images.min_score=40
orca explain web_data --set projects.web.volumes.enabled=true
```

Values are YAML (`--set gc.protected_tags='["*:prod"]'`); an empty value
keeps the default. Project names containing a dot can only be set in the
file.

## 8. Deletion set

The deletion set is what `orca gc` would delete: candidates chosen, highest
ranked first, until a **goal** is met. `orca plan` shows it under
**DELETION SET**, `--details` numbers the selected rows in deletion order, and
`orca explain <resource>` says whether a candidate is selected and, if not,
why. Choosing never changes a class.

| Goal | Flag | Required |
|---|---|---|
| reach the disk target | (default) | used − `disk.target` × (used + available), with df's formula, or `disk.min_free` − available if that is more; nothing if already below the target with enough free, and nothing on a remote daemon, whose disk Orca can't measure |
| free a fixed amount | `--free <size>` | the size |
| everything allowed | `--all` | — |

`disk.target` (default 65%, or 5 points below `disk.warning` if that is
lower) must be below `disk.warning`. `disk.min_free` (default 0, off) is
the free space to keep: below it, the disk is at least WARNING whatever its
percentage (`orca report`, `orca metrics`, `orca daemon` in disk-pressure
mode), and the deletion set frees enough to get back above it.

**Funnel.** A candidate is eligible when it is SAFE (or REVIEW, with
`--include-review`) and the [deletion policy](#7-deletion-policy) doesn't
skip it. Protected, kept and external resources never are.

**Greedy selection** (the guide's v1 minimum-deletion algorithm): take
eligible candidates in plan order (SAFE before REVIEW, then by score) and
stop as soon as the goal is met.

**Project budgets** (`gc.budget_priority`, off by default). With budgets
set (`projects.<name>.max_storage`) and the switch on, plan order inside a
class puts first the candidates an over-budget project holds alone (as
`orca projects` attributes them), the most over budget (usage / budget)
first, then everything else by score. A smaller candidate of an
over-budget project is therefore selected before a larger one of a project
within budget. It never changes a class: REVIEW candidates stay after
every SAFE one, PROTECTED and EXTERNAL resources are never candidates, and
a candidate several projects hold (a shared image or volume) is never
moved up. Usage is counted as `project_accounting` says, and is a lower
bound without root. `orca projects --budgets` reports the budgets either
way; `orca explain` shows `Ranked before other SAFE candidates: …` for a
candidate moved up.

**Build cache lifecycle and priority.** Build cache candidates are
reordered among their own positions within a class: dead records before
stale ones, then by `gc.build_cache.priority` (1 first). Other candidates
keep their places. See [build-cache.md](build-cache.md).

- **Dependencies.** A candidate is taken together with everything that must
  be removed before it (`remove_first`, transitively), and those come first
  in the set. If one of them is not eligible (for example a stopped
  container whose type is disabled), the candidate is **blocked**.
- **Shared layers.** What the set frees includes layers shared only between
  selected images, which no single image frees.
- **Cap.** `gc.max_deletion` (default 0, no cap) bounds what one set frees,
  shared layers included. A candidate that would cross it is left out, and
  smaller ones may still fit. Without root, some layer sizes are lower
  bounds, so the cap applies to the lower bound. `orca daemon` also caps
  the number of candidates (`scheduler.max_objects`, §12), held as
  `max_objects`.

Projected recovery is a lower bound ("at least") whenever a size is, so a
target reported as reached is reached.

**Deletion order.** The set is listed in the order `orca gc` would delete
it: a topological order of the deletion graph, in which each candidate
comes after everything that must be removed before it (a stopped container
before its image). Between candidates that don't depend on each other, the
guide's order applies (build cache, containers, images, volumes), then the
ranking. A dependency cycle has no safe order: the set is then empty and the
plan warns (`BUG: dependency cycle …`); Docker's data can't produce one.

Before a set is used, it is checked again, as a hand-edited plan file could
break it: every ID must be a candidate of the plan, listed once, SAFE (or
REVIEW, if the set includes REVIEW), allowed by the deletion policy, and
after every candidate in its `remove_first`, all of which must be in the
set.

## 9. The plan file

`orca plan --json` writes the plan, format `orca.plan/v1`; `orca gc --plan`
writes the same fields, in the same order, as YAML, to be read by people
(`gc-plan-<time>.yaml`). Orca reads either (`orca gc --execute`,
`orca plan diff`), so JSON plan files from orca 0.4.0 still work:

| Field | Meaning |
|---|---|
| `format` | `orca.plan/v1`; readers refuse other versions |
| `generated_at`, `inventory.collected_at` | snapshot time |
| `inventory.snapshot` | hash of every resource's identity and state: same hash, same Docker state |
| `daemon` | `id` (the daemon's ID, stable across restarts), `address`, `version`, `data_root`, `storage_driver` |
| `policy` | effective settings, including `types`, `projects` (deletion policy), `disk_target`, `min_free` and `max_deletion`, and `version` (hash): same hash, same policy |
| `totals` | `safe`, `safe_and_review`, their `_exact` flags, shared-layer parts |
| `kept` | counts of in-use resources by type |
| `candidates[]` | `id`, `type`, `name`, `resource_id`, `class`, `summary`, `reasons`, `total_size`, `reclaimable_size`, `reclaim_exact`, `score`, `reclaim_score`, `safety_score`, `score_breakdown`, `risk`, `efficiency`, `remove_first`, `deletion` (`enabled`, `enabled_by`, `min_score`, `min_score_by`, `skip`), `project`, `created`, `last_used` |
| `selection` | the deletion set: `goal` (`target`, `free`, `all`), `include_review`, `disk_target`, `disk_used`, `disk_free`, `required`, `max_deletion`, `max_objects` (daemon cycles), `candidates` (IDs, in deletion order), `recovered`, `recovered_exact`, `disk_after`, `reached`, `note`, `held` (`id`, `kind`: `blocked`, `max_deletion` or `max_objects`, `reason`) |
| `layer_sizes` | `layerdb`, `inferred` or `unavailable` |
| `warnings` | data that could not be collected |

`orca plan diff old.json new.yaml` lists added (`+`), removed (`-`) and
changed (`~`, class or reclaimable size) candidates, the totals before and
after, and whether the Docker state and the policy are the same.

## 10. Guarantees

- **Read-only**, except `orca gc --interactive` and `--execute`. Tests
  enforce it for every other command, `orca plan` included:
  - the Docker driver may call only allow-listed read-only API methods,
    and the four removals in one file (`remove.go`);
  - the `engine.Engine` contract may only contain reviewed, read-only
    methods;
  - no source file may write, rename or remove files or run programs,
    except `orca graph -o` writing your output file, `--open` starting
    your browser, and `orca gc --plan` creating its plan file.

  See `tests/architecture_test.go` and `tests/readonly_test.go`. Deletion
  goes through a separate contract that only the executor can reach, which
  only `orca gc --interactive` and `--execute` use; `orca plan` can't
  ([ADR 0002](adr/0002-deletion-boundary.md)).
- **Protected stays protected.** Protection is decided before
  reachability and heuristics, and nothing re-classifies it.
- **Nothing is deleted that is not SAFE**, checked right before each
  removal attempt, whatever started the run ([§11](#11-executing-a-plan)).
- **No double counting.** Exclusive layers are counted per image; shared
  layers once per plan; unknown sizes only as lower bounds.
- **Explainable.** Every entry has at least one reason. `orca explain`
  shows the whole chain for any resource, including the exact root and path
  that keep it.
- **Deterministic.** Same inventory and policy, same plan.

## 11. Executing a plan

`orca gc` has four modes; exactly one is required:

| Mode | What it does |
|---|---|
| `--dry-run` | the plan, as `orca plan` (same goal flags) |
| `--plan` | the plan, and its deletion set written to a new `gc-plan-<time>.yaml` in the current directory (mode 0600, never overwriting); nothing if the set is empty |
| `--execute <plan>` | deletes the deletion set of a plan file, after you type `DELETE <size>` (the size the plan frees, as shown) |
| `--interactive` | shows each candidate of the deletion set in deletion order and asks `Delete? [y/N]`; a candidate is kept without asking when something that must be removed before it was kept; then the warning and `DELETE <size>` (the size the approved ones free) for everything approved, then one run |

Both deleting modes:

- **Warn, then ask for a typed phrase** (§36 of the Sprint 3 plan): what
  will be deleted, counted by type, and what it frees, then the phrase to
  type. Anything else, or the end of input, deletes nothing:

  ```text
  WARNING

  Orca will delete:

    12 images
    7 containers
    31 build cache entries

  Estimated reclaim:
    54.2GB

  Type:

      DELETE 54.2GB

  to continue (anything else cancels):
  ```

  The reclaim reads `at least 54.2GB` when part of it is unknown
  (`--interactive` always: the approved ones are recounted as a lower
  bound); the phrase is the same size, without "at least".
- **Need a terminal.** With stdin piped or redirected from a file, nothing
  is deleted. There is no flag to skip the confirmation; the only way to
  delete without one is `orca daemon` ([§12](#12-scheduled-gc-orca-daemon)),
  enabled in the configuration.
- **Refuse a plan file before asking**: no deletion set, a set that fails the
  [§8](#8-deletion-set) check (a hand-edited file), or a file made on another
  daemon, data root or storage driver (`daemon.id`; files without it, made
  by an older orca, are refused too: make a new one). A plan's age or Docker
  changes since are no reason to refuse it: each resource is checked again.
- **Re-validate each resource right before removing it**, against a fresh
  look at Docker and the *current* configuration: one look before the
  prompt, a new one whenever Docker reports an event that could change a
  decision. Every attempt (retries included) must clear the **SAFE
  check**, the definition of `01-developer-guide.md` §4.6 and §34 of the
  Sprint 3 plan in code (`gc.Analysis.Safe`, then the executor):

  | Clause | Fails when |
  |---|---|
  | resource type supports safe deletion | not a container, image, volume or build cache; an external volume |
  | not a GC root | protected, a container not stopped (`exited`, `created`, `dead`), build cache in use by a build: also from the resource itself, read right before |
  | not reachable from a GC root | something a root keeps uses it |
  | no active references | anything still uses or mounts it that this run hasn't removed |
  | policy permits deletion | the current deletion policy skips it |
  | pre-delete validation succeeds | removing it is no longer what the plan decided: recreated, riskier (SAFE → REVIEW), now needing something removed first the plan doesn't hold |

  A resource that fails is SKIPPED as a race, and the reason names the
  clause: `not SAFE (no active references): container web uses it`. The
  removal call can't be made without the proof of a passing check for that
  attempt. REVIEW candidates you selected (`--include-review`) can clear
  it: the class says who chooses, not whether deleting is safe.
- **Remove one resource per call, unforced**, in deletion order, and verify
  it is gone. Nothing is ever rolled back: a Docker deletion can't be
  undone. If a removal (or its validation or verification) FAILS,
  `gc.on_error` decides: `continue` (default) skips only what must wait for
  it and goes on; `abort` starts nothing more, and the rest is ABORTED. A
  race (SKIPPED) never stops a run. Ctrl-C stops before the next removal;
  the one in progress finishes and is verified.
- **Retry transient failures**: a removal call that fails in a way that can
  pass by itself (the daemon answering 503, a refused or timed-out
  connection, one dropped mid-request, "device or resource busy") is tried
  again, up to `gc.retry.attempts` in all (default 3), after waiting
  `gc.retry.backoff` (default 2s), then twice as long each time. Each retry
  is validated again first, exactly like the first attempt: a resource that
  changed during the wait is SKIPPED as a race. Every other error (in use,
  conflict, permission denied, socket missing, invalid request, other
  daemon errors) fails at once. If the resource is gone after a failed
  attempt, the call took effect: COMPLETED, noted "gone after a failed
  attempt", with the space freed since before the first attempt (unknown
  for build cache). Ctrl-C during a wait ends the operation as FAILED with
  its last error. The last failure reads "(after N attempts)".
- **End with the GC report**: the result (`SUCCESS`: nothing failed or
  aborted, skips included; `PARTIAL SUCCESS`: some removed, some failed or
  aborted; `FAILED`: nothing removed, something failed or aborted), the data
  root's used and free space before
  and after the run (local daemon only), what was deleted and recovered by
  type (images, containers, build cache, volumes), the total, and the
  failed, skipped, aborted and protected counts; then the operations that
  did not complete, each with its reason or error. What a removal freed is
  measured: the builder's report for build cache, the change of the data
  root's free space for the rest. `--json` writes
  `{"report": {...}, "operations": [...]}`, every operation included. The
  command fails (exit 1) if any removal failed, and exits 130 when
  interrupted (the report is still written).

### Audit log

Every deleting run writes one audit log, `gc-run-<time>.jsonl`, in
`history.dir` (default `/var/lib/orca/history` as root, else
`$XDG_STATE_HOME/orca/history`, i.e. `~/.local/state/orca/history`;
directory 0700, file 0600). The command prints where. It is JSON Lines,
each line synced to disk before the run goes on:

| `record` | When | Fields |
|---|---|---|
| `run` | before the first operation | `run_id`, `timestamp`, `orca_version`, `mode` (`execute`, `interactive`), `plan_file`, `on_error`, `retry` (`attempts`, `backoff`), `plan` (`generated_at`, `snapshot`, `policy_version`, `daemon`, `goal`), `operations` (how many), `order` (each one: `id`, `type`, `resource`, `name`, in deletion order) |
| `start` | right before each removal call | `timestamp`, `id`, `operation`, `resource`, `name`, `attempt` |
| `retry` | after a transient failure, before the wait | `timestamp`, `id`, `attempt` (the one that failed), `error`, `wait` |
| `operation` | when an operation ends, whatever its status | `timestamp`, `id`, `operation` (`remove_image`…), `type`, `resource` (the Docker ID), `name`, `size` (the plan's estimate), `score`, `reason` (why the plan chose it), `status`, `recovered`, `recovered_from`, `why` (skipped or aborted, or "gone after a failed attempt"), `race`, `error`, `attempts`, `failed_attempts`, `snapshot` |
| `end` | after the last operation | `timestamp` and the GC report: `outcome`, `started_at`, `ended_at`, `before` and `after` (`used`, `free`; absent when not measured), `deleted` and `recovered_by_type` (by type), `recovered` (measured bytes), `unmeasured`, `completed`, `skipped`, `failed`, `aborted`, `protected` |
| `reconciled` | written by `orca recover`, for each operation unfinished at a crash | `timestamp`, `id`, `type`, `resource`, `name`, `status` (`COMPLETED`: gone now; `ABORTED`: still present, or never started), `why` |
| `recovered` | written by `orca recover`, last | `timestamp`, `orca_version`, `finished` (operations that ended before the crash), the run's totals recalculated (`completed`, `failed`, `skipped`, `aborted`) and its `outcome` |

A `start` without its `operation` record means the run stopped during that
removal call (a crash); a missing `end`, that it stopped before the end.

**Crash recovery** (`orca recover`). While a run goes on, it holds an
exclusive lock (`flock`) on its log; the system releases it when the
process ends, however it ends (a crash, `kill -9`). A log with neither an
`end` nor a `recovered` record, and not held, is a run that did not finish.
`orca recover` reconciles each one with Docker as it is now:

- an operation with its `operation` record finished before the crash, and
  is counted as it ended;
- one stopped during its removal call (a `start` record only) is looked
  up: gone means `COMPLETED` (the call took effect, or something removed it
  since); still present means `ABORTED`, not removed;
- one listed in the run record's `order` but never started is `ABORTED`.

It then closes the log with `reconciled` records and a `recovered` record,
and prints the run's recalculated result. It never deletes or resumes
anything: what is still there is decided again by a new plan. If a
resource can't be inspected (Docker unreachable), nothing is written, and
recover can be run again. Logs held by a running orca are left alone. Logs
of orca 0.4.0 have no `order`: their operations that never started are not
known. A record cut short by the crash is left out.

**Deletion waits for recovery.** While a log is unfinished (or can't be
read), `orca gc --execute` and `--interactive` refuse before asking for
confirmation: "an earlier run did not finish (<log>): run orca recover
first".

**No audit log, no deletion.** If the log can't be created or its first
record written, nothing is deleted. If a write fails later, the run stops
as if interrupted: no removal call is made without its `start` record, the
remaining operations are ABORTED, and the command fails.

A refused or cancelled run (wrong confirmation, plan from another daemon)
writes no log: nothing was attempted.

## 12. Scheduled GC (orca daemon)

`orca daemon` runs garbage collection on its own until it is stopped
(SIGTERM, Ctrl-C). It is the only way orca deletes with nobody confirming,
so:

- **It starts only with `scheduler.enabled: true`** in the configuration
  (or `--set`): that setting replaces the typed confirmation.
- **Only what its safety level allows** (`scheduler.level`): every cycle
  takes a fresh look at Docker, makes a new plan, and selects within
  `gc.max_deletion` and at most `scheduler.max_objects` candidates
  (default 100, the best-ranked first; a container and the image that
  needs it go together or wait together):

  | Level | What a cycle deletes |
  |---|---|
  | 0 | nothing: it plans and logs what it would delete (count, estimate) |
  | 1 (default) | SAFE candidates |
  | 2 | SAFE candidates, then REVIEW ones the deletion policy allows (as `orca gc --include-review`: `gc.<type>.enabled`, `min_score`, project rules; volumes only with `gc.volumes.enabled`) |
  | 3, 4 | not available yet (aggressive cleanup, experimental): refused in the configuration |

  Never PROTECTED or EXTERNAL candidates, at any level. A deletion set
  holding a class the level doesn't allow is refused. The level applies to
  `orca daemon` only; it is recorded in its logs and audit log
  (`safety_level`).
- **Each deletion is the executor's**, exactly as for `orca gc --execute`:
  checked again right before each removal, verified, written to the audit
  log (`mode: daemon`, `trigger`: `daily`, `weekly` or
  `disk-pressure WARNING 87.0%`, `safety_level`). It **always stops at the first failure**
  (`on_error` is `abort`, whatever `gc.on_error` says).
- **One deleting run at a time**: every deleting run, manual or scheduled,
  holds the lock `gc.lock` in the history directory; another one is refused
  ("another orca run is deleting"). This covers runs sharing a history
  directory (the same user, or the same `history.dir`).
- **Never on top of a crash**: while an earlier run is unfinished, each
  cycle is refused and logged ("run orca recover first") until a person has
  run `orca recover`.

When it runs (`scheduler.mode`):

| Mode | When | What it selects |
|---|---|---|
| `daily` | every day at `scheduler.at` (local time, default 03:00) | every candidate the level allows |
| `weekly` | every `scheduler.day` (default sunday) at `scheduler.at` | every candidate the level allows |
| `interval` | at start, then every `scheduler.interval` (1m to 24h) after the last cycle ended | every candidate the level allows |
| `disk-pressure` | at start, then every `scheduler.interval` (default 15m, 1m to 24h) | nothing below the WARNING threshold (`disk.warning`) with `disk.min_free` free; otherwise allowed candidates until `disk.target` and `disk.min_free` |

**Limits per cycle.** What a cycle leaves is for the next one, never lost:
- `scheduler.max_objects` (default 100, at least 1): the candidates one
  cycle deletes; the rest are logged (`left_for_next_cycle=N`);
- `scheduler.max_run_time` (default 30m, at least 1m): after it, the
  operations not started yet are ABORTED ("the run reached
  scheduler.max_run_time (30m): left for the next cycle"); a removal under
  way finishes. The run ends normally (PARTIAL SUCCESS), so no
  `orca recover` is needed. The audit log records it (`max_run_time`);
  manual runs have no time limit.

Not implemented: checking that a pulled image is still in its registry
before the daemon deletes it (the guide's `require_registry_verification`):
it needs network calls to registries and their credentials. Level 1 deletes
only SAFE images, and EXTERNAL volumes and running containers are never
candidates at any level.

Times follow the calendar (a daylight-saving change keeps 03:00). The clock
is read at least every minute, so a machine that slept past a due time runs
once when it wakes. `disk-pressure` needs the disk usage of a local daemon:
on a remote one the daemon stops with an error.

It logs to stderr (`--json`: JSON lines): start, each next due time, each
run's trigger, outcome, counts, recovered space and audit log, and why a
cycle deleted nothing. A failed cycle is logged and the daemon goes on.
After each cycle it replaces its metrics file (§13), `metrics.txt` in the
history directory (logged at start as `metrics_file`): from the cycle's own
look at Docker, or a new look when the cycle deleted something. A cycle that
couldn't look at Docker leaves the file as it was; failing to write it is
logged and never stops the daemon.
`configs/systemd/orca-daemon.service` is an example unit.

**Control socket.** While it runs, `orca daemon` answers on a Unix domain
socket, `daemon.sock` in the history directory (logged at start as
`socket`): mode 0600 in the 0700 directory, so only its user (root, for
the systemd unit) can ask, and no TCP port is opened. It speaks HTTP with
JSON (guide 01 §5.3):

| Request | Answer |
|---|---|
| `GET /status` | 200: version, pid, start time, schedule, mode, safety level, limits, the next due time, whether a cycle runs (since when), cycles since start, the last cycle (trigger, start and end, result, error, outcome and counts, recovered, audit log), socket, metrics and usage files, telemetry |
| `POST /run` | 202 `{"started":true}`: a cycle starts now; 409 while one runs |
| `GET /metrics` | 200, `text/plain; version=0.0.4`: the metrics (§13) from a new look at Docker, with the daemon's own; 500 if Docker can't be looked at |

`orca daemon status` (`--json`: the same object) and `orca daemon run` ask
it, with the same configuration as the daemon (the history directory);
they need no Docker connection. Scripts can too:
`curl --unix-socket <history dir>/daemon.sock http://orca/status`.

An asked cycle is a scheduled one in every respect (safety level, limits,
lock, audit log), its trigger prefixed `asked: ` (`asked: daily`,
`asked: disk-pressure WARNING 87.0%`); in disk-pressure mode it still
deletes nothing below WARNING. It doesn't move the schedule. One cycle runs
at a time: a scheduled one due meanwhile waits for it; at stop, the daemon
waits for it to end. A second daemon on the same history directory is
refused at start ("another orca daemon is running"), before it watches or
records anything; a socket left by one that died is replaced. A socket
that can't be made (e.g. a path over the 108 bytes Unix allows) is a
warning: the daemon runs without it.

**Usage it records.** While it runs, `orca daemon` follows the Docker
event stream and records, per image, how many containers started from it
and when it was last used, and per volume, how many times it was mounted
and when last. Docker forgets a use once the container is removed
(`docker run --rm`, Compose recreating a service): this memory keeps it.
It is saved every minute, before each cycle and at stop, in `usage.json`
in the history directory (logged at start as `usage_file`), and read by
every command that looks at Docker (`orca plan`, `gc`, `explain`,
`volumes`, `report`...):

- an image's last use is the later of its containers' and the recorded
  one; a volume's likewise (`orca volumes` LAST USED). Like any last use,
  a recent one can move a SAFE candidate to REVIEW (`created or used 3
  hours ago (under 1d)`);
- recorded runs and mounts count as reuse for the heat model (§6) when
  more than the containers present (`reused (5 runs recorded)`);
- `orca explain` shows `Recorded by orca daemon: 17 runs, last used 3
  hours ago`.

It only ever adds uses, so it can only make a resource look more recently
used, never less: it can delay a deletion, never cause one. It applies only
to the Docker daemon it was recorded on (the file names it), and starts over
on another one. Images and volumes that no longer exist are forgotten after
each cycle. A stopped daemon picks up where it left off: it replays the
events it missed, but Docker keeps only its last 256, so after a long stop
some may be lost (logged: `usage may lack events`). A lost event stream is
logged and followed again after 5 seconds. Without `orca daemon`, nothing is
recorded and Orca works as before. An unreadable file is a warning, and the
daemon starts it over.

**Early disk checks.** In `disk-pressure` mode, events that may take disk
space at once (an image pulled, loaded, imported, built or tagged, a
container or volume created), and a lost event stream, bring the next disk
check forward, at the earliest one minute after the last cycle, instead of
waiting up to `scheduler.interval`. It is still only a check: nothing is
deleted below the WARNING threshold. In `daily` and `weekly` modes, events
never change when GC runs.

**What a cycle costs.** Every cycle looks at all of Docker again; there is
no generational rescan (guide 07 §8.1, deferred). Measured on a host with
about 1,500 resources: a scan takes 5.5 s, of which 4.5 s is one global
call, the daemon's disk usage (`docker system df -v`), which cannot be
asked for a subset of resources; listing and inspecting take tens of
milliseconds. And the classification needs the whole graph every time: a
resource is SAFE only once nothing anywhere uses it. So scanning some
resources less often would save almost nothing, and could only make a plan
staler. The per-resource cost that grows with data, walking every local
volume to count its inodes (root only), is skipped when planning
(`orca plan`, `gc`, `explain`, `daemon`, the executor's fresh plan): plans
never use inode counts. `orca volumes`, `orca inventory` and `orca report`
still count them. Generations may come back with the Docker events
subscriber, to decide how often unchanged resources are verified again;
the subscriber (above) records usage and brings disk checks forward, but a
cycle still looks at everything: its classification needs the whole graph.

## 13. Metrics

`orca metrics` prints Orca's metrics: a fresh look at Docker (as
`orca plan`, with the configuration's policy) and the audit logs of every
deleting run in the history directory, read without locking them (a run
going on counts as unfinished). Nothing to install, no server, no port:
the text is one `name value` line per metric, after a `# HELP` and a
`# TYPE` line, i.e. the Prometheus text format, which people read as is and
tools that know it parse. `--json` gives the same as one object.
`orca daemon` writes the same text, with its own metrics, to
`<history dir>/metrics.txt` after each cycle (§12), atomically (a
temporary file renamed over it). While it runs, it also answers `GET
/metrics` on its control socket (§12) with a new look at Docker:
`curl --unix-socket <history dir>/daemon.sock http://orca/metrics`. This is
for a local scraper or script; no TCP port is opened (guide 07 §12's
network endpoint was left out: Orca stays one binary with no server).

| Metric | Type | What |
|---|---|---|
| `orca_storage_bytes` | gauge | what Docker uses: image layers (each counted once), container writable layers, volumes, build cache |
| `orca_storage_usage_ratio` | gauge | used fraction of the data root's filesystem; only for a local daemon |
| `orca_reclaimable_bytes{class="safe"\|"review"}` | gauge | the plan's totals (§5): SAFE, and what REVIEW adds |
| `orca_candidates_total{class="safe"\|"review"}` | gauge | candidates by class |
| `orca_protected_objects` | gauge | PROTECTED resources |
| `orca_gc_runs_total{outcome="success"\|"partial_success"\|"failed"\|"unfinished"}` | counter | deleting runs, by outcome (a recovered run counts with the outcome `orca recover` gave it) |
| `orca_gc_reclaimed_bytes` | counter | what the runs freed, as measured |
| `orca_gc_failed_operations` | counter | failed removals |
| `orca_project_storage_bytes{project}` | gauge | what each project holds, logs included, counted as `orca projects` does (`project_accounting`, `docs/labels.md`); then `(none)` (no project), `(shared)` (held by several; not in `logical` mode, which splits it), `(unattributed images)` (layers of unknown size; only when there are some) and `(build cache)`: together, everything measured |
| `orca_project_reclaimable_bytes{project,class}` | gauge | what the plan could reclaim of each, SAFE and REVIEW |
| `orca_daemon_cycles_total` | counter | only from `orca daemon`: cycles finished since it started |
| `orca_daemon_last_cycle_timestamp_seconds` | gauge | only from `orca daemon`, after a cycle: when the last ended (Unix time) |
| `orca_daemon_last_cycle_success` | gauge | only from `orca daemon`, after a cycle: 1 if it ended without error and its run, if any, was SUCCESS; else 0 |

The counters come from the audit logs, so deleting old logs lowers them.
The per-project reclaimable bytes add up to `orca_reclaimable_bytes` less
the layers several candidate images share (the plan's
`shared_layers_safe` / `shared_layers_safe_and_review`): those are freed
only when all those images go, so no one project is given them. Project
names are escaped as the text format requires (`\`, `"`, newline).
`orca_daemon_last_cycle_timestamp_seconds` with
`orca_daemon_last_cycle_success` tells whether a daemon still cleans.
Implementation: `internal/modules/metrics`, `executor.ReadHistory`, command in
`internal/controller/cli/metrics.go`.

## 14. Telemetry (orca history)

Off by default. With `telemetry.enabled: true`, `orca daemon` keeps a
history of the host, in JSON lines files in the history directory, one
file per month and kind:

- `telemetry-uses-<YYYY-MM>.jsonl`: each container start (its image) and
  each volume mount the watcher records (§12), with its time and Docker
  daemon;
- `telemetry-snapshots-<YYYY-MM>.jsonl`: after a cycle, at most hourly,
  what Docker used: the disk, images, containers, volumes, build cache and
  logs, each volume's size and each container log's size (where measured,
  i.e. as root).

Months that ended more than `telemetry.retention` (90d, at least 1d) ago
are removed after each cycle. Nothing else is stored, and nothing leaves
the host. Files are appended to, never rewritten; a line that cannot be
read is skipped. No database: SQLite (guide 07 §10) would add about 5 MB
to Orca and need a newer Go; JSON lines need nothing.

What reads it, while telemetry is enabled, for the Docker daemon it was
recorded on:

- `orca history [--days 30] [--json]`: storage then and now, its change
  and change per day; the volumes and logs that grew, the most first; the
  images and volumes used most, how often and how regularly
  (`every ~6 hours`, from 3 uses). It reads the files whatever
  `telemetry.enabled` says, so old files stay viewable;
- `orca logs`, `orca report`: an unlimited log's growth per day is
  measured (`1MB (measured)`) from the first snapshot after it last shrank
  (rotated or truncated), over at least a day; else the average since the
  container was created, as before;
- the heat model (§6, rule 4): time between uses.

Like recorded usage, it can only make a resource look more used, never
less: it can delay a deletion, never cause one, and it changes no class.
Implementation: `internal/modules/telemetry`, `jsonl.Dir.Append`, command
in `internal/controller/cli/history.go`.
