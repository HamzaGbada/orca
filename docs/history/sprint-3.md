# Sprint 3: Policy-Driven GC Execution

Plan: internal sprint document `06-sprint-3-policy-execution.md` (not
published). Sprint 3 is built in parts; each part is recorded here.
Reference documentation: [docs/gc-planning.md §7](../gc-planning.md#7-deletion-policy).

---

## Part 1: Policy engine, S3-001 to S3-003 (2026-12-05)

Orca still has **no deletion capability**. This part defines the policy
model, its configuration and its precedence. The deletion policy is
computed and shown, but nothing executes it yet.

### Decisions (made with the user)

| Topic | Decision |
|---|---|
| Configuration layout | Extend the v0.3.0 layout (`disk:`, `volumes:`, `gc:`) rather than the guide's top-level `storage:`/`images:`/… sections, so existing configuration files keep working. Per-type rules go under `gc:`, project rules under a new top-level `projects:` |
| Scope | S3-001 (model), S3-002 (configuration), S3-003 (precedence). Candidate selection and the disk target are S3-006 |

### Implemented

| Ticket item | Where |
|---|---|
| S3-001 policy model: per-type rules, global minimum score, project policies | `gc.Policy` (`Types`, `MinScore`, `Projects`, `ImageRetention`), `gc.TypeRule`, `gc.ProjectPolicy` in `internal/modules/gc/policy.go` |
| S3-002 YAML keys, defaults, validation, invalid-configuration detection | `internal/config/config.go`; `configs/example.yaml` (tested to equal the defaults; the commented `projects:` example is tested to parse) |
| S3-002 CLI override support | `--set key=value` (repeatable, global flag): applied to the YAML document before decoding (`config.override`), so overrides pass the same validation as the file |
| S3-003 precedence, rule resolution, inheritance | `Policy.deletionRule` in `internal/modules/gc/deletion.go`: `projects.<name>.<type>` → `gc.<type>` → `gc.min_score` → none; explicit protection is decided earlier by classification |
| S3-003 conflict detection | `Policy.Validate` (strict + enabled, project retention while `gc.project_retention: false`, unknown protection, non-numeric scores) and `config.Parse` (`projects.X.volumes.enabled: true` with X in `volumes.protected_projects`): errors naming both keys. Label vs configuration (`com.orca.retention` vs `projects.X.retention`): the longest wins, and the reason names the ignored one |
| Project protection (`protection: strict`) | new policy root `project-protection` on every member (`internal/modules/gc/roots.go`); dependencies are kept through the mark phase |
| Project retention from the configuration | `projectRoot` combines the label and `projects.<name>.retention` |
| Image retention | new policy root `image-retention` (`gc.images.retention`, last use by a container, else creation) |
| Visibility | `Candidate.Deletion` (plan JSON: enabled, min score, the deciding key, skip reason); `orca plan` "SKIPPED by the deletion policy" section; `--details` marks skipped rows; `orca explain` "Deletion policy" lines; `PolicyRef` records the new settings, and the policy version hash covers them |

### Deviations from the plan, and why

- **The deletion policy never changes a class or the totals.** The guide puts
  "policy" between candidates and the deletion set. Keeping classes
  ("can it go?") separate from the deletion policy ("should `orca gc` delete
  it?") keeps every Sprint 2 guarantee and test intact; S3-006 will turn
  the policy into the actual deletion set and its totals.
- **Deferred to S3-006, where they are used:** `disk.target` and
  `gc.max_deletion`. A key that does nothing yet would mislead users.
- **No `logs.enabled`:** Sprint 3 only analyses logs (S3-015), it never
  deletes them, so the key would have no effect.
- **No per-project build cache rule:** BuildKit records carry no labels, so
  build cache has no project (found in Sprint 1).
- **Image retention is off by default** (the guide's example uses 30 days),
  so v0.3.0 plans stay identical under the default configuration. Image
  "creation" is the build time Docker records, not the pull time.

### Changed behaviour

- **Volume deletion is disabled by default** (`gc.volumes.enabled: false`),
  as the guide requires ("conservative volume deletion requiring explicit
  policy permission"). Classes don't change: volumes stay SAFE/REVIEW and
  are listed as skipped.

### Verification

- Unit tests: `go test ./internal/modules/gc/ -run 'Deletion|Strict|ImageRetention|ProjectRetentionFromConfig|PolicyValidate|PolicyVersion' -v`,
  `go test ./internal/config/ -run 'DeletionPolicy|Overrides|ExampleProjects' -v`,
  `go test ./internal/controller/cli/ -run 'DeletionPolicy|PassesConnectionFlags' -v`.
- **Mutation checks**: 13 rules broken on purpose, all caught:

| Mutation | Caught by |
|---|---|
| project `min_score` ignored | TestDeletionPrecedence |
| project `enabled` ignored | TestDeletionPrecedence |
| minimum score not enforced | TestDeletionPolicyNeverChangesClass |
| `enabled: false` not enforced | TestDeletionPolicyNeverChangesClass |
| strict protection off | TestStrictProjectProtection |
| image retention off | TestImageRetention |
| the longest project retention not chosen | TestProjectRetentionFromConfig |
| strict + enabled accepted | TestPolicyValidateConflicts, TestParseDeletionPolicyRejects, TestLoadOverridesRejects |
| project retention while disabled accepted | TestPolicyValidateConflicts, TestParseDeletionPolicyRejects |
| volumes enabled by default | TestDeletionPrecedence, TestDeletionPolicyNeverChangesClass, TestPolicyVersionCoversDeletionRules |
| `protected_projects` conflict accepted | TestParseDeletionPolicyRejects |
| `--set` errors show line numbers of the merged document | TestLoadOverridesRejects |
| `--set` into an empty section (`web:`) fails | TestLoadOverrides |

- Full suite: gofmt, `go mod tidy -diff`, vet, `go test -race ./...`,
  integration tests (10, including `TestPlanInvariants`) against Docker
  29.2.1.

**Reference host (non-root, 2026-12-05).** With the default configuration,
the plan's classes are identical to v0.3.0 (same snapshot, same counts);
the new SKIPPED section lists 152 volumes (8.41 GB). Then:

```sh
orca plan --json --set projects.flare.protection=strict > flare.json
orca plan diff plan-default.json flare.json
#   same Docker state, different policy; flare's volumes and images → PROTECTED
orca plan --set projects.guemri.volumes.enabled=true --set gc.images.min_score=30
#   skipped: 141 volumes (the 11 of guemri are allowed), 18 images below 30
orca explain guemri_pgdata --set projects.guemri.volumes.enabled=true
#   deletion enabled: yes (projects.guemri.volumes.enabled)
orca plan --set projects.flare.protection=strict --set projects.flare.images.enabled=true
#   orca: --set: projects.flare.images.enabled: true contradicts projects.flare.protection: strict
```

### Not done / next

- S3-004/S3-005 remainder: protected-project visualization (in `orca graph`).
- S3-006: candidate selection with the disk target (`disk.target`) and a
  per-run cap (`gc.max_deletion`), the greedy algorithm, then the deletion
  boundary (a separate mutating interface) before any executor.
- A configuration error exits with status 1, like before; `--set` misuse is
  arguably a usage error (2).

---

## Part 2: Candidate selection, S3-006 and the greedy algorithm (2026-12-05)

Orca still has **no deletion capability**. This part computes the
**deletion set**, what `orca gc` would delete, and shows it; nothing
executes it yet. Guide steps 53 (S3-006) and 54 (greedy algorithm).
Reference: [docs/gc-planning.md §8](../gc-planning.md#8-deletion-set).

### Decisions (made with the user)

| Topic | Decision |
|---|---|
| Goal | The disk target by default: free just enough to bring the disk to `disk.target`; nothing when already below it or when the disk is unknown (remote daemon). Explicit `--free <size>` and `--all` for other goals |
| Default target | 65% (5 points below the 70% warning level, as in the guide's example) |

### Implemented

| Item | Where |
|---|---|
| Funnel: candidates → class filter (SAFE; REVIEW with `--include-review`) → deletion policy (enabled, minimum score; protection and retention already decided by classification) → goal → deletion set | `ineligible` and `Analysis.Select` in `internal/modules/gc/selection.go` |
| Greedy algorithm (step 54): plan order (SAFE before REVIEW, then score), stop when the goal is met | `Analysis.selection` |
| Disk target: `required = used − target × (used + available)` (df's formula) | `required`; `disk.target` in `internal/config/config.go` (must be below `disk.warning`; unset, `min(65%, warning − 5)` so existing files with a lowered warning level keep loading) |
| Dependencies: a candidate is selected with everything that must be removed before it, which comes first; one ineligible dependent blocks it | `Analysis.unit` |
| Shared layers freed by the selected images count toward the goal | `sharedLayers` over the selected images |
| `gc.max_deletion`: per-set cap, shared layers included | `Analysis.selection`, `Held{Kind: "max_deletion"}` |
| Visibility | plan file `selection`; `orca plan` DELETION SET section (goal, per type, projected disk after, why not reached, blocked/capped counts); `--details` numbers selected rows; `orca explain` "Deletion set:" line (`Analysis.SelectionStatus`) |
| Flags | `--all`, `--free <size>`, `--include-review` on `plan`, `gc --dry-run` and `explain`; `--all` with `--free`, or an invalid size, is a usage error (exit 2) |

### Bug found while testing on the reference host

`--free 30GB --set gc.max_deletion=20GB` selected **25.81 GB**. The cap
check added each unit's own sizes, but adding an image can also free layers
it shared with images already selected. The check now computes the
selection's total with the unit, shared layers included. Regression test:
`TestSelectMaxDeletionCountsSharedLayers` (mutation-checked).

### Deviations and limitations

- **Greedy, not optimal.** The guide's v1 ("sort by priority, select until
  target reached"); a knapsack-like selection is left for later, as the
  guide says.
- **The cap applies to lower bounds** when layer sizes are unknown (non-root),
  so the real amount freed can exceed `gc.max_deletion`. Run as root for
  exact sizes.
- **REVIEW candidates come after all SAFE ones**, whatever their score: the
  safest first.
- The three-part ranking (SafetyScore / ReclaimScore / PriorityScore, step
  55) is not done; the selection uses the Sprint 2 score.

### Verification

- Unit tests: `go test ./internal/modules/gc/ -run 'Select|Required' -v`,
  `go test ./internal/config/ -run DiskTargetAndMaxDeletion -v`,
  `go test ./internal/controller/cli/ -run 'GoalFlag|PlanShowsSelection' -v`.
- **Mutation checks**: 11 rules broken on purpose, all caught:

| Mutation | Caught by |
|---|---|
| greedy never stops | TestSelectGreedyStopsAtTarget, TestSelectNothingNeeded, TestSelectRemoteDaemon |
| dependencies ignored | TestSelectDependencyUnit |
| negative required amount | TestRequired, TestSelectNothingNeeded |
| cap ignores shared layers (the bug above) | TestSelectMaxDeletionCountsSharedLayers |
| cap off | TestSelectMaxDeletionCountsSharedLayers |
| REVIEW always eligible | TestSelectIncludeReview |
| deletion-policy skip ignored | TestSelectDependencyUnit, TestSelectNeverPicksProtectedOrSkipped |
| remote daemon treated as measured | TestSelectRemoteDaemon |
| target at or above warning accepted | TestParseDiskTargetAndMaxDeletion |
| default target ignores a lowered warning | TestParseDiskTargetAndMaxDeletion |
| `--all` with `--free` accepted | TestGoalFlagErrors |

- Full suite: gofmt, `go mod tidy -diff`, vet, `go test -race ./...`,
  integration tests against Docker 29.2.1.

**Reference host (non-root, 2026-12-05): the disk is at 85.3%** (71% in
October).

| Command | Deletion set |
|---|---|
| `orca plan` | 86 images, 249 build cache entries + 15.92 GB shared layers: at least 45.42 GB → 69.7%. Goal (59.3 GB) **not reached**; hint: `--include-review` adds 52 |
| `orca plan --include-review` | + 1 REVIEW image (23 GB): at least 68.72 GB → 61.8%, reached |
| `orca plan --free 10GB` | 14 images, 29 cache entries: 10.06 GB, stops there |
| `orca plan --free 30GB --set gc.max_deletion=20GB` | 20 GB, 150 candidates left out by the cap |
| `orca plan --json` | 335 selected; every `remove_first` dependency comes earlier in the order (checked with a script) |

### Not done / next

- Step 55: the three-part ranking.
- Step 56 (S3-007): deletion dependency graph, topological order, cycle
  detection. The selection already orders dependents first; S3-007 makes it
  the executor's verified order.
- Then the deletion boundary decision (a separate mutating engine interface)
  before any executor.

## Part 3: Three-part ranking (step 55) and deletion order, S3-007 (step 56) (2026-12-22)

Both steps are still read-only: they change how the deletion set is ranked
and ordered, and nothing deletes.

### Decision (made with the user)

- **The score becomes the priority.** `score = reclaim score × safety score
  / 100`, kept under the existing name `score` (plan JSON, `--details`,
  `gc.min_score`), with both parts shown in `orca explain` and the plan
  file. Rejected: keeping the old score beside a new priority (two ranking
  numbers), and adding a `gc.min_safety` threshold (more configuration than
  asked).

### Implemented

- **Step 55** (`gc/analyze.go`, `gc/plan.go`):
  - `ReclaimScore` (0–100) = `100 × (w.reclaim × size + w.age × age) /
    (w.reclaim + w.age)`, the same size and age terms as before, now
    normalised.
  - `SafetyScore` (0–100) = `100 / risk × max(0, 1 − w.activity ×
    activity) × max(0, 1 − w.ambiguity × ambiguity)`. Activity and
    ambiguity were subtracted from the score; they now lower safety, and
    the clamp keeps it within 0–100 whatever the weights.
  - `Score = round1(ReclaimScore × SafetyScore / 100)`, from the rounded
    parts, so an explanation multiplies exactly.
  - New plan fields `reclaim_score`, `safety_score` (additive: still
    `orca.plan/v1`). `orca explain` prints
    `Score 37.5 = reclaim 75.0 × safety 50.0 / 100` and the terms of each.
- **Step 56, S3-007** (`gc/order.go`, new):
  - `deletionOrder(ids)`: the deletion graph has an edge from each selected
    candidate to every selected candidate in its `RemoveFirst`. A topological
    order of it (Kahn's algorithm); ties go to the guide's order (build
    cache, containers, images, volumes), then the ranking. Candidates left
    with unordered dependents are a cycle and are returned separately.
  - The selection now lists its candidates in that order. A cycle empties
    the set, with a `BUG: dependency cycle between …` note and plan warning.
  - `Plan.CheckOrder()` re-verifies a plan's deletion set, for an executor
    reading a plan file that could have been edited by hand: each ID a
    candidate of the plan, listed once, SAFE (or REVIEW when the set
    includes REVIEW), allowed by the deletion policy, after each candidate
    in its `RemoveFirst`, and all of those in the set.
  - Wording: `--details` rows say `deletion order #n`, explain says
    `selected: number n of N in the deletion order`.
- Docs: `docs/gc-planning.md` §6 Scoring rewritten, §8 gains deletion
  order and the check, §9 plan fields; `configs/example.yaml` weights
  comment; `CHANGELOG.md`.

### Deviations and limitations

- The guide's ranking formula has no weights; Orca keeps `gc.weights` and
  applies them within each part.
- `CheckOrder` is not yet called by any command: `Select` builds sets that
  pass it by construction (a mutation removing such a call survived, so it
  was dropped as unreachable). Its user is step 71 (`--execute <plan>`).
  It runs today in the unit tests and against the real host in the
  integration test `TestPlanInvariants`.
- A cycle cannot come out of a Docker inventory: `RemoveFirst` follows the
  graph's use edges (a stopped container before its image and volumes, a
  child image before its parent), which Docker never makes circular. The
  cycle path is tested by injecting one.
- `docs/deletion-strategy.md` (untracked, not written in this part) still
  marks items 10, 11 and 13 as "Sprint 3".

### Verification

- New tests: `TestSafetyRanksEqualReclaim`, `TestSafetyStaysWithinBounds`,
  the updated `TestScoring` (`gc/plan_test.go`); `TestDeletionOrder`,
  `TestDeletionOrderDependencyBeatsTypeOrder`,
  `TestDeletionOrderWaitsForEveryDependent`,
  `TestDeletionOrderDetectsCycles`, `TestCheckOrderRejectsEditedPlans`
  (`gc/order_test.go`); `TestExplainShowsScoreParts` (`cli/plan_test.go`);
  `TestPlanInvariants` now checks the real host's deletion sets.
- **Mutation checks**: 17 rules broken on purpose, all caught (one more,
  "release a candidate before all its dependents", first survived and led
  to `TestDeletionOrderWaitsForEveryDependent`):

| Mutation | Caught by |
|---|---|
| safety ignores risk | TestSafetyRanksEqualReclaim, TestScoring |
| safety ignores project activity | TestSafetyStaysWithinBounds, TestScoring |
| activity factor not clamped at 0 | TestSafetyStaysWithinBounds |
| score = reclaim only | TestSafetyRanksEqualReclaim, TestScoring |
| reclaim score not normalised | TestSafetyRanksEqualReclaim, TestScoring |
| type order reversed | TestDeletionOrder |
| ranking tie-break reversed | TestDeletionOrder, TestSelectGreedyStopsAtTarget, TestSelectIncludeReview |
| candidate released before all its dependents | TestDeletionOrderWaitsForEveryDependent |
| cycles not reported | TestDeletionOrderDetectsCycles |
| selection not reordered | TestDeletionOrder |
| selection ignores a cycle | TestDeletionOrderDetectsCycles |
| CheckOrder: order, missing dependent, duplicate, REVIEW, PROTECTED, policy skip (6) | TestCheckOrderRejectsEditedPlans |

- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests against Docker 29.2.1: all pass.

**Reference host (non-root, 2026-12-22): the disk is at 94.4%.**

| Check | Result |
|---|---|
| `orca plan --json` | 404 selected, 0 order violations; types in runs build cache → containers → images; all 596 scores equal reclaim × safety / 100 (Go rounding) |
| `orca plan` | 156 images, 13 containers, 235 build cache + 16.15 GB shared: at least 40.89 GB → 80.5%; the 86.2 GB goal not reached |
| `orca plan --include-review` | at least 77.42 GB → 68.0%, still short |
| `orca plan --free 10GB` | 62 build cache entries and 3 images, 10.81 GB: safety now favours build cache |
| `orca explain <image>` | `Score 37.5 = reclaim 37.5 × safety 100.0 / 100`, its number in the deletion order |

### Not done / next

- The deletion boundary decision (a separate mutating engine interface,
  usable only by an executor module, recorded in ADR 0002), needed before
  step 57.
- Steps 57–60: execution model, `GCOperation` state machine, pre-deletion
  re-validation (TOCTOU).
- Open from earlier steps: protected projects in `orca graph` (S3-005),
  adaptive target by pressure level (S3-016), volume classes (step 65).

## Part 4: The deletion boundary, ADR 0002 (2026-12-22)

Approved by the user: a separate deletion contract that only the executor
may use, recorded in an ADR, before any code that deletes. Still read-only:
the contract has no implementation and no caller.

### Implemented

- `internal/extensions/remover/remover.go` (new): `Remover` with
  `RemoveImage(ref)`, `RemoveContainer(id)`, `RemoveVolume(name)`,
  `RemoveBuildCache(id)`. Each removes one named resource and never forces;
  the engine's refusals come back as errors, a resource already gone as
  `engine.ErrNotFound`. `RemoveImage` never prunes untagged parents;
  `RemoveContainer` keeps the container's volumes.
- A package of its own rather than `engine.Remover` (the earlier proposal):
  an import rule on a separate package is simpler and stronger than a rule
  on one type inside a package every module imports.
- Tests:
  - `TestRemoverContract` (`tests/readonly_test.go`): the four methods,
    exactly; a new one (prune, force...) fails until reviewed.
  - `TestOnlyExecutorUsesRemover` (`tests/architecture_test.go`): only
    `internal/modules/executor`, `internal/bootstrap` and
    `internal/drivers/` may import the contract, and no other package may
    use a method with one of its names, which closes Go's structural typing
    loophole (a look-alike interface declared in a module).
- Docs: `docs/adr/0002-deletion-boundary.md` (new); ADR 0001 status notes
  the amendment; `CONTRIBUTING.md` rule 5; `docs/gc-planning.md`
  Guarantees; comments in `engine.go` and `readonly_test.go`.

### Deviations and limitations

- The guide's S3-024 `DockerClient` mixes listing and removing; Orca splits
  it into the existing read-only `engine.Engine` and `remover.Remover`.
- Moved to later steps, as recorded in the ADR: the Docker implementation
  (with the four mutating Moby calls confined to one driver file and
  `TestDockerDriverIsReadOnly` updated then), the fake `Remover`, and the
  executor module.
- The bootstrap rule (a `Remover` is created only for a deleting `orca gc`
  run) is stated in the ADR; there is nothing to wire yet.

### Verification

Probes (temporary files, removed afterwards):

| Probe | Result |
|---|---|
| `internal/modules/report`, `internal/modules/gc`, `internal/controller/cli`, `internal/config` import the contract | each caught by TestOnlyExecutorUsesRemover |
| a look-alike `deleter` interface in `internal/modules/report` calling `RemoveImage` | caught by TestOnlyExecutorUsesRemover |
| `internal/modules/executor`, `internal/bootstrap`, `internal/drivers/docker` import the contract | allowed (must pass) |
| a `PruneImages` method added to `Remover` | caught by TestRemoverContract |
| `RemoveImage` added to `engine.Engine` | caught by TestEngineContractIsReadOnly |

Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
`go test -race ./...`, integration tests against Docker 29.2.1: all pass.

### Next

- Step 57: the transaction-like execution model, and step 58 (S3-008): the
  `GCOperation` state machine, in the new `internal/modules/executor`.
- Then steps 59–60 (S3-009/010): re-validation right before each removal.

## Part 5: Execution model (step 57) and GCOperation, S3-008 (step 58) (2026-12-22)

### Decisions (made with the user)

- **Unwired, fake only.** The executor is a module tested against a fake
  Docker; no command can run it, and `orca gc` stays a dry run. Wiring
  comes with the Docker implementation (step 61) and `--execute` (step 71).
- **On failure: skip dependents, go on.** An operation waiting for one that
  did not complete is SKIPPED; independent operations continue. Ctrl-C
  marks what has not started ABORTED. Retries: steps 74–75.

### Implemented (`internal/modules/executor`, new)

- `operation.go`, step 58:
  - `Operation` (the guide's `GCOperation`): `ID` (`op-001`, in deletion
    order), `ResourceID` (the plan's candidate ID), `ResourceType`, `Name`,
    `Action` (`remove_image`, `remove_container`, `remove_volume`,
    `remove_build_cache`), `DockerID`, `ExpectedSize`, `Score`, `After`
    (the operation IDs of its `remove_first`), `Status`, `StartedAt`,
    `CompletedAt`, `Reason`, `Error`, `Snapshot`. JSON tags for the
    audit log to come.
  - The eight statuses, and the state machine as a transition table:

    ```text
    PENDING    → VALIDATING | SKIPPED | ABORTED
    VALIDATING → EXECUTING  | SKIPPED | FAILED | ABORTED
    EXECUTING  → VERIFYING  | SKIPPED | FAILED
    VERIFYING  → COMPLETED  | FAILED
    COMPLETED, FAILED, SKIPPED, ABORTED: final
    ```

    An illegal transition panics: it is an executor bug, and stops it
    before any further removal. `StartedAt` is set on leaving PENDING,
    `CompletedAt` on reaching a final status.
  - Status meanings: FAILED = a check or the removal went wrong; SKIPPED =
    not removed because a check said no (a dependency did not complete, or
    the resource was already gone); ABORTED = not removed because the run
    was stopped.
- `executor.go`, step 57:
  - `Executor.Run(ctx, plan)`: refuses a plan without a deletion set, one
    that fails `Plan.CheckOrder`, or one with a type Orca cannot remove,
    before any call. Then, per operation in deletion order:
    1. dependencies: every `After` operation must be COMPLETED, or SKIPPED
       because its resource was already gone; otherwise SKIPPED;
    2. **validate + snapshot**: `Inspector.Inspect` re-reads the resource;
       gone → SKIPPED ("already removed by someone else"); error → FAILED;
       else the snapshot (names, size, state, labels, time) is kept;
    3. **execute**: one `Remover` call; `ErrNotFound` → SKIPPED (already
       gone); error → FAILED;
    4. **verify**: re-read; gone → COMPLETED; still there → FAILED ("still
       present after removal").
  - Cancellation is checked before an operation starts and again before
    its removal call. From the removal call on, the operation finishes with
    `context.WithoutCancel`, verification included: a removal cut off or
    left unverified would have an unknown outcome. A second Ctrl-C still
    ends the process (`cmd/orca` restores default signal handling).
  - `Inspector` is the executor's read seam. Step 59 (S3-009) provides the
    real one, which also re-checks references, protection and policy.

### Deviations and limitations

- `ExpectedSize` is `int64` (the guide: `uint64`), like every size in the
  plan.
- Step 57's "validate" checks only that the resource still exists; the
  full re-validation (state, protection, reference count, policy, graph) is
  S3-009/S3-010, steps 59–60.
- Removing an image by ID fails in Docker when it has several tags
  (Docker requires force, which the contract forbids). The image deletion
  adapter (step 61) must untag each reference, which deletes the image
  with the last one.
- There is no per-operation timeout yet; a hung daemon call after Ctrl-C
  needs a second Ctrl-C.

### Verification

- Tests (`executor_test.go`, a fake Docker implementing `Remover` and
  `Inspector`, honouring the context like real API calls, recording every
  call): `TestRunRemovesInDeletionOrder`, `TestRunIsTransactionLike` (the
  exact call sequence: inspect, remove, inspect, then the next one),
  `TestRunSkipsDependentsOfAFailure`, `TestRunSkipsAcrossChains`,
  `TestRunVerifiesRemoval`, `TestRunResourceAlreadyGone`,
  `TestRunValidationError`, `TestRunAborts`, `TestRunRefusesBadPlans`,
  `TestStateMachine` (all 64 status pairs: legal ones work, the others
  panic).
- **Mutation checks**: 20 rules broken on purpose, all caught (3 were
  first written badly, as a syntax error or a build failure, and redone):

| Mutation | Caught by |
|---|---|
| dependencies ignored | TestRunSkipsDependentsOfAFailure, TestRunSkipsAcrossChains, +2 |
| any skip satisfies a dependency | TestRunSkipsAcrossChains |
| already-gone doesn't satisfy a dependency | TestRunResourceAlreadyGone |
| no abort before an operation | TestRunAborts |
| no abort before the removal call | TestRunAborts |
| removal not protected from the cancel (no `WithoutCancel`) | TestRunAborts |
| verification trusts Docker | TestRunVerifiesRemoval |
| verification skipped | TestRunVerifiesRemoval, TestRunIsTransactionLike, TestRunAborts |
| gone at validation / at removal is a failure (2) | TestRunResourceAlreadyGone |
| validation error ignored | TestRunValidationError |
| no snapshot | TestRunRemovesInDeletionOrder, TestRunAborts |
| plan not checked | TestRunRefusesBadPlans |
| unsupported type accepted | TestRunRefusesBadPlans |
| image removed as a container | TestRunRemovesInDeletionOrder, TestRunIsTransactionLike |
| `After` not filled | TestRunRemovesInDeletionOrder, +4 |
| abort allowed after the removal call | TestStateMachine |
| illegal transitions allowed | TestStateMachine |
| `StartedAt` / `CompletedAt` never set (2) | TestRunRemovesInDeletionOrder |

- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests against Docker 29.2.1: all pass.
- `go list -deps ./cmd/orca`: the binary links neither
  `internal/modules/executor` nor `internal/extensions/remover`, so it
  is still read-only.

### Next

- Steps 59–60 (S3-009/010): the real `Inspector` over the read-only engine,
  and re-validation right before each removal: re-collect, re-analyze, and
  refuse if the resource's references, protection, project state or policy
  changed since the plan; record the race.

## Part 6: Re-validation before each removal, S3-009/S3-010 (steps 59–60) (2026-12-22)

### Decision (made with the user)

Measured on the reference host: a fresh plan takes **10 s**; a Docker list
or events call 0.03–0.11 s; a run holds ~400 operations. Options were:
re-plan before every removal (~67 min a run), targeted per-resource checks
only (duplicates gc's rules, misses project activity and retention), or
**re-plan when Docker changed**: chosen. One fresh look at the start;
before each removal, Docker's events since the last look; a fresh look
again only when an event could change a decision. Every gc rule is reused.

### Implemented

- **Engine contract** (`engine.go`): `Events(ctx, since, until)`, both on
  the daemon's clock, and `DaemonInfo.SystemTime`. `EventHistory = 256`
  (Docker keeps that many recent events). Docker driver: `Events` reads the
  stream until the daemon closes it at `until` (`io.EOF`), and Info
  parses `SystemTime`. `Events` added to the read-only Moby allowlist and
  to `readOnlyEngine`.
- **Inventory**: `Inventory.DaemonTime`, the daemon's clock when
  collection started (from Info).
- **`gc.Analysis.Recheck(candidate)`** (`gc/order.go`), the S3-009
  decision: a candidate of the plan being executed against a fresh
  analysis. Refused when it is no longer in Docker, no longer a candidate
  ("kept by <root>"), recreated (creation time changed), SAFE before but
  REVIEW now (REVIEW becoming SAFE is fine), skipped by the deletion policy
  now, or must now be removed after something the plan doesn't hold. Orca's
  own removals only shrink `remove_first`, so they pass.
- **Executor**:
  - `Planner` (a fresh look and the daemon's clock), `Checker` (`Recheck`),
    `Events` interfaces; `New(remover, inspector, events, planner)`.
  - Real implementations: `NewInspector(engine)` (one list call per
    inspection: images, containers, volumes, build cache) and
    `NewPlanner(collector, policy)` (collect, then `gc.Analyze`; an
    inconsistent collection is "Docker kept changing", a daemon without a
    clock an error).
  - Validation per operation: `current()` (a fresh look at the first
    operation; afterwards one events call, and a fresh look only after a
    relevant event, at most 3 per operation, then the operation is SKIPPED
    as "Docker kept changing"), then inspect (snapshot), then `Recheck`.
  - The events window runs on the daemon's clock: `until` = Orca's clock +
    the offset measured at the fresh look; each window starts where the
    previous one ended; a full history (256 events) counts as a change.
  - Harmless actions, which can't make a planned removal less safe:
    removals (destroy, delete, untag, prune, remove: Orca's own included)
    and actions that only observe or use a running container (health
    checks, exec, attach, top, export, push...). Any other action, unknown
    ones included, means a fresh look.
  - `Operation.Race` (S3-010's race record, for the audit log): set when the
    plan no longer covers the resource, or someone else removed it.

### Deviations and limitations

- S3-010 asks to "record race condition in audit log": the audit log is
  step 72; the race is recorded on the operation (`race`, `reason`).
- The guide's "candidate score hasn't become invalid" is covered by the
  fresh deletion policy (`min_score`); score changes alone don't refuse.
- A daemon restart between two checks empties its event history; only
  events after the restart are seen.
- Inspecting an image lists all images (~0.1 s here). A run of 400
  operations spends about 100 s validating.
- Still unwired: `NewPlanner` and `NewInspector` are used by the
  integration test only.

### Verification

- Unit tests: `TestRecheckUnchanged`, `TestRecheckDetectsChanges` (6
  changes), `TestRecheckAllowsSaferNow` (gc); `TestRunPlansOnceWhenDockerIsQuiet`
  (contiguous windows, the daemon 1 h ahead), `TestRunReplansWhenDockerChanges`,
  `TestRunWatchesOnTheDaemonClock`, `TestRunIgnoresHarmlessEvents`,
  `TestRunFullEventHistoryCountsAsChange`, `TestRunDockerKeepsChanging`,
  `TestRunValidationCannotLook`, `TestRunSkipsWhatThePlanNoLongerCovers`,
  `TestInspector`, `TestPlanner` (executor); `TestCollect` checks
  `DaemonTime` is the daemon's clock. The fake Docker now logs, for its
  removals, the events Docker logs.
- **Mutation checks**: 24 rules broken on purpose, all caught (3 first
  broke the build and were redone):

| Mutation | Caught by |
|---|---|
| daemon clock offset ignored | TestRunWatchesOnTheDaemonClock, +4 |
| window never advances | TestRunPlansOnceWhenDockerIsQuiet |
| window starts on Orca's clock | TestRunWatchesOnTheDaemonClock, +2 |
| full history trusted | TestRunFullEventHistoryCountsAsChange |
| events ignored | TestRunReplansWhenDockerChanges, +2 |
| every event relevant / health checks relevant (2) | TestRunIgnoresHarmlessEvents, +4 |
| still changing after the last look accepted | TestRunDockerKeepsChanging |
| one look only | TestRunDockerKeepsChanging |
| `Recheck` ignored | TestRunReplansWhenDockerChanges, TestRunSkipsWhatThePlanNoLongerCovers |
| race not recorded | same |
| inconsistent inventory / keeps changing treated as failures (2) | TestRunValidationCannotLook, TestRunDockerKeepsChanging |
| inspector: cache in-use not recorded, container found by any ID (2) | TestInspector |
| planner: inconsistent inventory / no daemon clock accepted (2) | TestPlanner |
| Recheck: recreation, SAFE→REVIEW, REVIEW→SAFE refused, policy, new dependents, gone vs kept, non-candidates (7) | TestRecheckDetectsChanges, TestRecheckAllowsSaferNow |

- **Reference host** (`TestExecutorReadsRealDocker`, Docker 29.2.1): the
  daemon reports its clock; a past events window ends at `until` promptly;
  after a plan and a fresh look with nothing changed, all **429** operations
  re-validate (`Recheck` "") and inspect. Nothing removed.
- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests: all pass. `orca` still links
  neither the executor nor the deletion contract.

### Next

- Steps 61–63, 66 (S3-011 to S3-014): the Docker implementation of
  `Remover` (image deletion by untagging each reference, stopped
  containers, volumes, build cache by ID), with the four mutating Moby calls
  confined to one driver file (ADR 0002), and the recovered space measured.

## Part 7: Docker removal, S3-011 to S3-014 (steps 61–63, 66) (2026-12-23)

### Decisions (made with the user)

- **Real-Docker tests on throwaway resources.** The integration tests may
  create and delete their own resources, all named `orca-it-<random>`, on
  the local daemon, and nothing else.
- **ADR 0002 amended**: build cache is pruned with `All` plus the one-record
  ID filter (without `All` the builder prunes only dangling records), and
  the report must list no other record.
- **Recovered space is measured**: the change of the data root's free
  space around each removal, and the builder's own report for build cache.

### Implemented

- **Contract** (`remover.go`): `RemoveImage(ctx, imageID)`, by ID only, never
  a name (a tag can move to another image between a check and the call);
  `RemoveBuildCache` returns the builder's reclaimed bytes.
- **Docker implementation**, `internal/drivers/docker/remove.go`, the only
  file calling mutating Moby methods:
  - images: inspect by ID (it must resolve to exactly that ID); tags in one
    repository → one `ImageRemove(ID)` (Docker removes all its tags); in
    several → first check what would make Docker refuse (a container using
    it, a child image), then untag the other repositories' references, each
    only while it still names the image, then remove the ID. Any answer
    reporting another image deleted is an error. `Force: false`,
    `PruneChildren: false`.
  - containers: `Force: false`, `RemoveVolumes: false`, `RemoveLinks: false`.
  - volumes: `Force: false`.
  - build cache: `BuildCachePrune{All: true, Filters: id=<id>}`; the report
    must list only that ID; an empty report means not found (record gone)
    or kept (in use).
  - Docker's "no such object" errors become `engine.ErrNotFound`.
- **Architecture**: `TestDockerDriverIsReadOnly` allows `ImageRemove`,
  `ContainerRemove`, `VolumeRemove`, `BuildCachePrune` in `remove.go` only,
  and any other mutating call nowhere.
- **Executor**:
  - S3-012: a container whose snapshot state is not `exited`, `created`
    or `dead` (running, paused, restarting, removing) is SKIPPED, marked as
    a race, and its image is kept.
  - Freed space: `Disk` interface (`NewDisk(measurer, dataRoot)`, nil for a
    remote daemon). `Operation.Freed` and `FreedFrom`: `builder report` for
    build cache, `free-space change` otherwise (free bytes read right before
    the removal call and after verification). A failed reading leaves it
    unknown and never fails a removal that is done.
- S3-013 (volumes need explicit permission): already holds. Volume deletion
  is disabled by default (`gc.volumes.enabled: false`), and `Recheck`
  re-applies the current configuration's policy before each removal, so a
  volume is only removed when the configuration explicitly allows it, even
  with an edited plan file.
- Docs: ADR 0002 amendment; `CONTRIBUTING.md` rule 3; the driver's package
  comment.

### Found by measuring (not fixed)

On the end-to-end test, a locally built image was expected to free 1 MiB
(its layer) but freed 12 KB: the layer's data is shared with the build's
cache record, which gc keeps ("shares its storage with images"), so the
data stays until that record is removed too. The plan counts it for the
image alone. That is a pre-existing inaccuracy of the plan's estimate for
images built locally with BuildKit.

### Deviations and limitations

- S3-014's "size policy" (keeping N GB of build cache) is not done; the
  retention (`gc.build_cache` rules, 7-day `BuildCacheRetention`) is.
- Steps 64–65 (volume path analysis, volume classes) are not done.
- Not provable on real Docker with a FROM-scratch build (no `RUN`): that
  `All` is needed. The test's record is dangling once its image is gone, so
  the mutation "build cache without All" survives. Also untestable without
  a race or a fake Moby API: the tag re-check before untagging, and the
  "Docker deleted another image" check.
- Still unwired: no command runs the executor.

### Verification

- Unit: `TestRunMeasuresFreed`, `TestRunRemovesOnlyStoppedContainers`
  (7 states) in the executor; `TestRepository` in the driver.
- **Reference host, Docker 29.2.1** (throwaway resources; none left
  afterwards):
  - `TestRemoverOnRealDocker`: an image used by a stopped container is
    refused with both its tags (two repositories) intact; the stopped
    container is removed, its anonymous volume kept; the image is removed
    by ID with both repositories' tags; the volume is removed; the build's
    cache record is removed, the builder reports exactly 1 048 576 bytes
    (the test file); removing any of them again is `ErrNotFound`.
  - `TestExecutorEndToEndOnRealDocker`: the whole executor with the real
    planner (the whole host analyzed), event watch, `Recheck`, driver,
    inspector and disk, on a deletion set cut down to the test's resources
    (and refused if anything else is in it): container, image and volume
    all COMPLETED, each freed amount measured.
- **Mutation checks**: 13 rules broken on purpose, 12 caught, 1 survives (1
  redone: it first moved the reading without changing behaviour):

| Mutation | Caught by |
|---|---|
| removability not checked before untagging | TestRemoverOnRealDocker (a tag was gone after the refusal) |
| container removal takes its volumes | TestRemoverOnRealDocker |
| container not-found not mapped | TestRemoverOnRealDocker |
| build cache gone reported as kept | TestRemoverOnRealDocker |
| other repositories not untagged | TestRemoverOnRealDocker |
| digest repository parsed wrong | TestRepository |
| running containers removed / paused counts as stopped (2) | TestRunRemovesOnlyStoppedContainers |
| builder report ignored | TestRunMeasuresFreed |
| freed not a difference | TestRunMeasuresFreed |
| failed reading claimed | TestRunMeasuresFreed |
| free space read after the removal | TestRunMeasuresFreed |
| build cache without `All` | **survives** (see limitations) |

- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests: all pass.
- `orca` binary: it imports the `remover` package (an interface type, via
  the driver's compile-time check), but `go tool nm` finds no removal
  method and no Moby removal function in it: the linker drops them, since
  no code path calls them.

### Next

- Steps 70–71 (S3-017/S3-018): `orca gc --interactive`, and
  `--plan`/`--execute <plan>` with plan integrity checks: the first wiring
  of the executor into a command, behind explicit confirmation.
- Open: the shared build-cache estimate above; S3-014's size policy;
  steps 64–65 (volume classes); S3-005 and S3-016 from earlier.

## Part 8: `orca gc --plan`, `--execute`, `--interactive`, S3-017/S3-018 (steps 70–71) (2026-12-23)

The first commands that delete. Released version at the time: v0.3.0 (tag);
everything here is under `[Unreleased]` in `CHANGELOG.md`.

### Decisions (made with the user)

- **`--interactive`: ask all, then delete.** Each candidate of the deletion
  set, in deletion order, `Delete? [y/N]`; nothing is deleted while
  answering; then one `[y/N]` for everything approved and one executor run.
  A candidate is kept without asking when something that must be removed
  before it was kept.
- **`--execute` confirmation: type `DELETE <size>`** (the size the plan
  frees, as shown). Anything else, or no terminal (stdin piped or a file),
  deletes nothing. No bypass flag until the scheduler and safety levels
  (steps 77–78).
- **Plan-level refusal: another daemon only.** The plan file records the
  daemon's ID (`daemon.id`); a plan from another daemon, data root or
  storage driver is refused, as is one without the ID (older orca). Age and
  Docker changes are left to the per-resource re-check.
- **`--plan` writes `gc-plan-<time>.json`** in the current directory (the
  existing JSON plan format), never overwriting.

### Implemented

- **Daemon ID**: `engine.DaemonInfo.ID` (driver: `Info().ID`) →
  `inventory.Host.ID` → `gc.DaemonRef.ID` (`daemon.id`). The inventory
  snapshot hash is unchanged.
- **gc**: `Analysis.RecheckDaemon(DaemonRef)` ("" or why: no ID, other
  daemon, data root or storage driver changed; a new daemon version or
  address is fine). `Plan.Subset(ids)`: the deletion set narrowed to the
  approved IDs, in the plan's order, `recovered` recounted as a lower bound.
- **Executor**: `Check(ctx, plan)`: no deletion set, `CheckOrder`, a type
  orca can't remove, then the first fresh look and `RecheckDaemon`. `Run`
  calls it, so a plan failing it is refused with nothing touched. A caller
  may call it first (before the prompt); `Run` keeps that look and looks
  again only if Docker reported a relevant change meanwhile. `Checker`
  gained `RecheckDaemon`.
  - Behaviour change: a failed *first* look (planner error, Docker kept
    changing, events unreadable) now refuses the whole run instead of
    marking every operation FAILED/SKIPPED. Later looks still fail or skip
    one operation.
- **Bootstrap**: `Services.NewExecutor(ctx)`, the factory of ADR 0002 rule
  4: the executor (driver as Remover, inspector, events, planner with the
  current policy, disk for a local daemon) is built only when a deleting
  mode asks. The CLI sees it as `cli.Executor` (`Check`, `Run`), never the
  Remover.
- **CLI** (`internal/controller/cli/gc.go`):
  - `orca gc` needs exactly one mode: `--dry-run`, `--plan`,
    `--execute <file>`, `--interactive`. `--details` only with `--dry-run`
    and `--plan`; goal flags not with `--execute` (the file fixes the set).
  - `--plan`: the plan as `--dry-run` shows it, plus the file (`savePlan`,
    `O_EXCL`, mode 0600); nothing written for an empty set.
  - `--execute`: terminal check, read the file, `Check` (refusal before any
    prompt), the list in deletion order, the typed phrase, `Run`.
  - `--interactive`: terminal check, plan, the cards (type, name, size,
    score, reason), final confirmation, `Run` on the subset.
  - Report: one line per operation (status, type, name, freed or reason or
    error) and a total; `--json` writes the operations. Exit 1 if any
    removal failed, 130 when interrupted (the report is still written).
  - Prompts go to stderr; `ask` returns at Ctrl-C even while waiting for a
    line. `Run` takes stdin, read only for confirmations.
- Readonly allowlist: `cli/gc.go os.OpenFile` (the plan file).
- Docs: README (status, commands, examples, Safety), `docs/gc-planning.md`
  §11 "Executing a plan" (and the guarantees), `docs/install.md`,
  `docs/remote.md`, `CONTRIBUTING.md` rule 4, ADR 0002 implementation note,
  `CHANGELOG.md` [Unreleased] (Added, Changed, compare link to v0.3.0).

### Deviations and limitations

- The guide's plan file is YAML (`gc-plan-<date>.yaml`); it is the existing
  JSON format (`orca.plan/v1`, additive `daemon.id`), readable by
  `orca plan diff`.
- No audit log yet (step 72, S3-019): the operations are only printed
  (`--json` for a record). Post-execution report (step 73) is minimal.
- Terminal detection is "stdin is a character device" (no new dependency):
  `< /dev/null` counts as a terminal, but then reads nothing, so it cancels.
- Not run on the reference host: `--execute` of a plan of the real host,
  even answered with a wrong phrase (blocked by the session's safety check
  as a deletion command on real resources). Covered instead by the CLI unit
  tests (fake executor and terminal) and the real-Docker end-to-end test
  through the same wiring (`bootstrap.Connect` → `NewExecutor`).
- `docs/deletion-strategy.md` (untracked, the user's) still describes these
  modes as planned.

### Verification

- Unit: `TestRecheckDaemon`, `TestSubset` (gc); `TestCheckRefusesAnotherDaemon`,
  `TestCheckKeepsItsLook`, rewritten `TestRunDockerKeepsChanging` and
  `TestRunValidationCannotLook` (first look vs later look) (executor);
  `TestGCModes`, `TestGCDeletesOnlyFromATerminal`, `TestGCExecute`,
  `TestGCExecuteNeedsTheExactPhrase`, `TestGCExecuteRefusals`,
  `TestGCExecuteReportsFailures`, `TestGCExecuteInterrupted`,
  `TestInteractive`, `TestAskReturnsOnInterrupt`, `TestSavePlan` (CLI);
  daemon ID asserted in `TestCollect`. `TestGCRequiresDryRun` removed
  (replaced by `TestGCModes`).
- **Reference host, Docker 29.2.1**: `TestExecutorEndToEndOnRealDocker` now
  goes through `bootstrap.Connect` with its own configuration (never the
  user's: `XDG_CONFIG_HOME` is a temp dir) and `NewExecutor`: a copy of the
  plan with another daemon ID is refused by `Check` and the image is still
  there; then container, image and volume COMPLETED, freed measured. No
  `orca-it-*` resource left. `orca gc --plan` on the real host (read-only):
  file written, mode 600, 404 candidates, `daemon.id` set.
- **Mutation checks**: 20 rules broken on purpose, 18 caught at first, 2
  survived. One was a real gap (an interrupted run exiting 0), now caught
  by `TestGCExecuteInterrupted`. The other was an equivalent mutant
  ("`Check` looks again"): the `if` it removed was unnecessary, so the code
  now has no `if`. Now 19 of 19 caught:

| Mutation | Caught by |
|---|---|
| execute / interactive without a terminal (2) | TestGCDeletesOnlyFromATerminal |
| confirmation phrase loosened | TestGCExecuteNeedsTheExactPhrase |
| no `Check` before the prompt | TestGCExecute, TestGCExecuteRefusals |
| dependents of a kept candidate asked | TestInteractive |
| final confirmation ignored | TestInteractive |
| failed removals exit 0 | TestGCExecuteReportsFailures |
| interrupted run exits 0 | TestGCExecuteInterrupted (added) |
| goal flags allowed with `--execute` | TestGCModes |
| plan file overwritten / world-readable (2) | TestSavePlan |
| `ask` ignores Ctrl-C | TestAskReturnsOnInterrupt |
| daemon ID not compared / missing ID accepted / data root not compared (3) | TestRecheckDaemon |
| executor skips the daemon check | TestCheckRefusesAnotherDaemon |
| `Run` ignores `Check` | TestRunRefusesBadPlans |
| subset in argument order / keeps the exact flag (2) | TestSubset |

- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests: all pass.
- `orca` binary: it now contains the removal code (12 symbols), reachable
  only from `orca gc --interactive` and `--execute`.

### Next

- Step 72 (S3-019): the JSON audit log under `/var/lib/orca/history/`
  (configurable), now that deletions happen: every operation, its snapshot,
  race flag and freed bytes.
- Step 73: the post-execution GC report.
- Open: the shared build-cache estimate (Part 7); S3-014's size policy;
  steps 64–65; S3-005, S3-015, S3-016.

## Part 9: Audit log, S3-019 (step 72) (2026-12-23)

Released version at the time: v0.3.0 (tag); under `[Unreleased]`.

### Decisions (made with the user)

- **Location**: `/var/lib/orca/history` as root, else
  `$XDG_STATE_HOME/orca/history` (`~/.local/state/orca/history`);
  `history.dir` in the configuration (and `--set`) overrides it.
- **Format**: one `gc-run-<time>.jsonl` per deleting run: a run record, a
  start record right before each removal call, an operation record when
  each operation ends, an end record; each line synced to disk as written
  (for crash recovery, step 76).
- **No log, no deletion**: if the log can't be created (or its first record
  written), nothing is deleted; if a write fails during the run, the run
  stops: no removal call without its start record, the rest ABORTED, exit 1.

### Implemented

- **Contract** `internal/extensions/journal`: `Store.Create(name)` (never an
  existing journal), `Journal.Append(record)` (one JSON line, synced before
  it returns), `Path`, `Close`. Records are `any`, so the storage knows
  nothing of the executor's types.
- **Driver** `internal/drivers/jsonl`: `Dir` creates the directory (0700)
  and one file per journal (`O_EXCL`, 0600); `Append` writes and `Sync`s.
  Readonly allowlist: its `os.MkdirAll` and `os.OpenFile`.
- **Config**: `history.dir` (absolute; `~/` expanded; relative refused),
  `config.DefaultHistoryDir(root)`.
- **Executor** (`audit.go`): `Origin` (orca version, mode, plan file);
  `New(…, journal.Store, Origin)`; `Run` creates the log after `Check` and
  before the first operation, writes the run record, a start record right
  before each removal call, an operation record for every operation (the
  guide's fields: timestamp, operation, resource, size, score, reason,
  status, recovered; plus id, type, name, recovered_from, why, race, error,
  snapshot), and the end record (counts, measured recovered bytes).
  A failed write is kept (`logErr`): nothing more is written, the next
  operations are ABORTED ("the audit log could not be written: …"), and
  `Run` returns the operations with the error. `Log()` gives the path.
- **Bootstrap**: `NewExecutor(ctx, Origin)` with `jsonl.Dir(history dir)`.
- **CLI**: `Origin` from each mode (`--execute`: the plan file's absolute
  path); after the report, `Audit log: <path>` on stderr; an audit failure
  after operations ran prints the report and fails (exit 1).
- Docs: `docs/gc-planning.md` §11 "Audit log", README (configuration,
  Safety), `configs/example.yaml` (commented `history:`), `CONTRIBUTING.md`
  rule 4, `CHANGELOG.md`.

### Deviations and limitations

- `status` uses the operation states (`COMPLETED`, `SKIPPED`, `FAILED`,
  `ABORTED`), not the guide's `success`, so the log matches `--json` and
  the state machine.
- Refused or cancelled runs write no log (nothing was attempted).
- No rotation or retention of old logs, and no command to read them yet.
- That records are synced can't be shown by a test without crashing the
  machine: the mutation "records not synced" survives.

### Verification

- Unit: `TestDir` (jsonl: lines, modes 0700/0600, never reused, not under a
  file); `TestParseHistoryDir`, `TestDefaultHistoryDir` (config);
  `TestRunWritesTheAuditLog` (record sequence, fields, start record right
  before each removal call, no start for a skipped operation),
  `TestRunNoAuditLogNoDeletion`, `TestRunStopsWhenTheAuditLogFails` (before
  a call, after a removal) (executor); `TestGCExecuteAuditLogFails`, origin
  and path checks in `TestGCExecute` and `TestInteractive` (CLI).
  `TestRunIsTransactionLike` now ignores the audit lines in the call list.
- **Reference host, Docker 29.2.1**: `TestExecutorEndToEndOnRealDocker`
  (through `bootstrap.Connect`, `XDG_STATE_HOME` a temp dir): a refused plan
  starts no log; the real run's log is in `<state>/orca/history`, mode 0600,
  8 records (run, 3 start, 3 operation, end), every operation COMPLETED
  with its recovered bytes. Nothing written to the user's own history, no
  `orca-it-*` resource left.
- **Mutation checks**: 21 rules broken on purpose, 20 caught (1 redone: it
  first broke the build); the survivor is "records not synced" (above).

| Mutation | Caught by |
|---|---|
| header write failure ignored | TestRunNoAuditLogNoDeletion |
| removal made after a failed start record | TestRunStopsWhenTheAuditLogFails |
| no start record | TestRunWritesTheAuditLog, TestRunStopsWhenTheAuditLogFails |
| run goes on after a failed write | TestRunStopsWhenTheAuditLogFails |
| a later write clears the failure | TestRunStopsWhenTheAuditLogFails |
| log failure not returned | TestRunStopsWhenTheAuditLogFails |
| no operation records / no end record (2) | TestRunWritesTheAuditLog |
| reasons not recorded / end counts wrong (2) | TestRunWritesTheAuditLog |
| report printed for a run that never started | TestGCExecuteAuditLogFails |
| audit failure exits 0 | TestGCExecuteAuditLogFails |
| audit log path not shown | TestGCExecute, TestGCExecuteAuditLogFails |
| plan file recorded without its directory | TestGCExecute |
| journal reused / dir or file world-readable (3) | TestDir |
| records not synced | **survives** |
| relative `history.dir` accepted | TestParseHistoryDir |
| root and user locations swapped | TestExecutorEndToEndOnRealDocker |

- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests: all pass.

### Next

- Step 73: the post-execution GC report (before/after disk, deleted and
  recovered by type, failed, skipped, protected).
- Then S3-020 (continue/abort-on-error policy) and step 75 (retries).
- Open: the shared build-cache estimate (Part 7); S3-014's size policy;
  steps 64–65; S3-005, S3-015, S3-016.

## Part 10: GC report (step 73) (2026-12-23)

Released version at the time: v0.4.0 (tag, published; it contains Parts 1
to 9). This part is under `[Unreleased]`.

### Decisions (made with the user)

- **Text output: the report, then the exceptions.** The guide's ORCA GC
  REPORT, then only the operations that did not complete, with their
  reason or error. Every operation stays in `--json` and the audit log.
- **`--json` becomes `{"report": {...}, "operations": [...]}`** (v0.4.0 wrote
  an array of operations; allowed before 1.0, noted under Changed). The
  audit log's `end` record holds the same report.

### Implemented

- **Executor** (`report.go`): `Report`: `started_at`, `ended_at`, `before`
  and `after` (`DiskUsage`: used, free; nil when not measured), `deleted`
  and `recovered_by_type` by type, `recovered` (total of the measured
  `Operation.Freed`), `unmeasured`, `completed`, `failed`, `skipped`,
  `aborted`, `protected` (the plan's PROTECTED resources). Built at the end
  of `Run` (disk read before the first operation and after the last; the
  reading ignores a cancelled run, so an interrupted run still has its
  "after"). `Executor.Report()`.
  - `Disk` now returns `DiskUsage` (used and free) instead of free bytes
    only; `fsDisk` maps `Capacity.UsedBytes`/`AvailBytes`.
  - The audit `end` record embeds the report; its v0.4.0 fields
    (`completed`, `skipped`, `failed`, `aborted`, `recovered` as total
    bytes) keep their names and meaning, the new ones are added.
- **CLI**: `writeReport` (Before, Deleted and Recovered by type in the
  guide's order: images, containers, build cache, volumes; Total, with the
  count of unmeasured removals; After; Failed, Skipped, Aborted when any,
  Protected), then "Not completed:" (status, type, name, why). Exit status
  from the report's failed count. `cli.Executor` gained `Report()`.
- Docs: `docs/gc-planning.md` §11 (report bullet, `end` record fields),
  `CHANGELOG.md` [Unreleased] (Added, Changed).

### Deviations and limitations

- The guide's "Recovered" lines are the measured amounts. For images,
  containers and volumes that is the free-space change around each removal,
  so other writes to the disk meanwhile show up in it; "Before" and "After"
  are the whole filesystem's figures.
- "Protected" counts the plan's PROTECTED resources (not EXTERNAL ones, nor
  in-use resources).

### Verification

- Unit: `TestRunReport` (disk before/after, deleted and recovered by type,
  builder figure for build cache, counts, protected only for PROTECTED, the
  `end` record), `TestRunReportWithoutDisk` (remote daemon; failed reading),
  `TestRunReportAfterAnInterrupt` (the fake disk now honours cancellation)
  (executor); `TestGCExecute` (report text, exceptions only, `--json`
  object, "not measured"), `TestGCExecuteReportsFailures`,
  `TestGCExecuteInterrupted` (CLI).
- **Reference host, Docker 29.2.1**: `TestExecutorEndToEndOnRealDocker`
  checks the real report: 3 completed (1 image, 1 container, 1 volume),
  `recovered` = the sum of the operations' measured bytes (135 168), and the
  disk's free space after minus before is exactly that; 41 protected
  resources on the host. No `orca-it-*` resource left.
- **Mutation checks**: 13 rules broken on purpose, 12 caught at first; the
  survivor ("protected" counting everything not SAFE) passed because the
  test plan had no REVIEW or EXTERNAL resource; it has both now, and the
  mutation is caught: 13 of 13.

| Mutation | Caught by |
|---|---|
| deleted not counted / recovered by type missing (2) | TestRunReport |
| unmeasured not counted | TestRunReportWithoutDisk |
| protected miscounted | TestRunReport (after the fix) |
| disk not read after an interrupt | TestRunReportAfterAnInterrupt |
| "after" is the "before" reading | TestRunReport, TestRunReportAfterAnInterrupt |
| end record without the report | TestRunReport, TestRunWritesTheAuditLog |
| completed operations listed / aborted line always shown / unmeasured hidden (3) | TestGCExecute |
| JSON stays an array | TestGCExecute |
| failed removals exit 0 / errors not shown (2) | TestGCExecuteReportsFailures |

- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests: all pass.

### Next

- Step 74 (S3-020): partial-failure policy: continue-on-error (today's
  behaviour) or abort-on-error, configurable.
- Step 75: retries (attempts, retryable vs not, backoff, final state).
- Open: the shared build-cache estimate (Part 7); S3-014's size policy;
  steps 64–65; S3-005, S3-015, S3-016.

## Part 11: Partial-failure policy, S3-020 (step 74) (2026-12-23)

Released version at the time: v0.4.0; under `[Unreleased]`.

### Decisions (made with the user)

- **`gc.on_error: continue | abort`, default `continue`** (v0.4.0's
  behaviour); one run can override it with `--set gc.on_error=abort`. No
  new flag.
- **Only FAILED operations trigger `abort`** (a removal call, its
  validation or its verification failed). Races (SKIPPED: changed since the
  plan, already gone, not stopped) are expected safety outcomes and never
  stop a run.
- **The report states the outcome**: `SUCCESS` (nothing failed or aborted;
  skips are fine), `PARTIAL SUCCESS` (some removed, some failed or aborted),
  `FAILED` (nothing removed, something failed or aborted).

### Implemented

- **Executor**: `ErrorPolicy` (`Continue`, `Abort`), a new parameter of
  `New`. With `Abort`, the first FAILED operation stops the run: every
  operation after it is ABORTED with "the run stopped after <type> <name>
  failed (gc.on_error: abort)". Nothing is rolled back. The audit run record
  has `on_error`.
- **Report**: `Outcome` (`SUCCESS`, `PARTIAL SUCCESS`, `FAILED`), also in
  `--json` and the audit `end` record; the text report starts with
  `Result: <outcome>`.
- **Config**: `gc.on_error` (validated; default `continue`), in
  `config.Config.OnError`, passed by the bootstrap; documented in
  `configs/example.yaml`.
- S3-020's other items were already there: failed operations recorded
  (report, `--json`, audit log), the final report, a failed deletion never
  reported as a success (exit 1 when any removal failed). "Retry safe
  operations" is step 75.
- Docs: `docs/gc-planning.md` §11, `docs/deletion-strategy.md` (strategy 14
  status), `CHANGELOG.md`.

### Verification

- Unit: `TestRunErrorPolicy` (continue vs abort after a failed container
  removal: statuses, removal calls, reason, outcome, audit `on_error`),
  `TestRunAbortIgnoresRaces`, `TestRunOutcome` (SUCCESS, FAILED, end
  record), the outcome of an interrupted run (`PARTIAL SUCCESS`) in
  `TestRunReportAfterAnInterrupt` (executor); `TestParseOnError` (default,
  abort, invalid value, `--set`) (config); `Result:` line in `TestGCExecute`
  (CLI).
- Integration tests (real Docker, default `continue`): pass; no
  `orca-it-*` resource left.
- **Mutation checks**: 10 rules broken on purpose, 8 caught at first. One
  survivor was a real gap (aborted operations ignored in the outcome, so
  an interrupted run read SUCCESS), now caught by
  `TestRunReportAfterAnInterrupt`. The other was equivalent (a guard
  keeping the first failure's name: after a stop nothing else can fail), so
  the guard was removed. Now 9 of 9:

| Mutation | Caught by |
|---|---|
| abort regardless of the policy | TestRunErrorPolicy and 5 more |
| races stop the run | TestRunAbortIgnoresRaces |
| abort never stops anything | TestRunErrorPolicy, TestRunOutcome |
| aborted ignored in the outcome | TestRunReportAfterAnInterrupt (added) |
| never FAILED | TestRunOutcome |
| policy not in the audit log | TestRunErrorPolicy |
| invalid `on_error` accepted / no default (2) | TestParseOnError, TestExampleFileIsValid |
| outcome not shown | TestGCExecute |

- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests: all pass.

### Next

- Step 75: retries (maximum attempts, retryable vs non-retryable errors,
  backoff, final failure state); S3-020's "retry safe operations".
- Then S3-021 (step 76): `orca recover`, reading the audit log.

## Part 12: Retry strategy (step 75) (2026-12-23)

Released version at the time: v0.4.0; under `[Unreleased]`.

### Decisions (made with the user)

- **Retry transient failures only**: the daemon not answering (503, a
  refused or timed-out connection), a connection dropped or timed out
  mid-request, and "device or resource busy" (a mount still being
  released). Never: in use or conflict, permission denied, invalid request,
  not implemented, other daemon errors.
- **Full re-validation before every retry**, exactly as before the first
  attempt (event check or fresh look, inspect, stopped check, Recheck):
  a resource changed during the wait is SKIPPED as a race.
- **Configurable**: `gc.retry.attempts` (in all, default 3; 1 = no retry)
  and `gc.retry.backoff` (first wait, default 2s, doubled: 2s, 4s).
- **Gone after a failed attempt = COMPLETED**, noted "gone after a failed
  attempt: the call likely took effect", with the space freed since before
  the first attempt.

### Implemented

- **Engine contract**: `engine.ErrTransient`; the `remover.Remover` doc says
  a passing failure is reported with it.
- **Docker driver** (`remove.go`): `removal(err)` replaces `notFound` on
  the removal path (the four removal calls, the image inspect before the
  removal, the untag inspect) and adds `transient(err)`. Probing the Moby
  client showed its "connection failed" error type also covers permission
  denied on the socket, a missing socket and TLS errors, and that a missing
  socket is a `net.Error` too. So only "Cannot connect to the Docker
  daemon" (refused or timed out) counts, and only `net.Error`s that timed
  out. A missing socket is treated as a wrong path (permanent).
- **Executor**:
  - `Policy{OnError, Retry{Attempts, Backoff}}` and `DefaultPolicy`
    replace the `ErrorPolicy` parameter of `New`.
  - `run()` is split into `validate` (before every attempt), the attempt
    loop, `verify`, `goneAfterFailure` and `stop`.
  - After a transient failure it inspects: gone means COMPLETED (noted);
    present or unknown means wait, then retry (an inspect error doesn't
    stop the retry: when the connection is down, the check fails too).
  - New transitions: VERIFYING → VALIDATING (a retry) and VALIDATING →
    VERIFYING (found gone while validating a retry).
  - Ctrl-C during a wait gives FAILED with the last error and "; the run
    was stopped before retrying"; the remaining operations are ABORTED.
  - The last failure reads "(after N attempts)". Freed space is measured
    from before the first attempt (partial effects included); for build
    cache found gone it is unknown (no builder report).
  - `Operation.Attempts` and `FailedAttempts`.
  - Audit: `retry` records, `attempt` in `start`, `attempts` and
    `failed_attempts` in `operation`, the policy in `run`. A retry that
    can't be logged is not made (FAILED).
- **Config**: `gc.retry.attempts` (1 to 10) and `gc.retry.backoff` (more
  than 0, up to 1m), in `config.Config.Failures` (with `on_error`);
  `configs/example.yaml`.
- Docs: `docs/gc-planning.md` §11 (behaviour, audit fields),
  `docs/deletion-strategy.md` (strategy 14), `CHANGELOG.md`.

### Verification

- Unit, executor (`retry_test.go`):
  - `TestRunRetriesATransientFailure`: second validated call, waits,
    freed from before the first attempt, audit records.
  - `TestRunGivesUpAfterTheLastAttempt`: 2s then 4s, "(after 3 attempts)",
    dependent skipped.
  - `TestRunRetryPolicy`: attempts 1; a permanent error is not retried.
  - `TestRunGoneAfterAFailedAttempt`: right after, during the wait, at the
    retry, build cache.
  - `TestRunRetryIsValidatedAgain`: started during the wait, so a race.
  - `TestRunRetriesWhenDockerCannotSay`.
  - `TestRunInterruptedBeforeARetry`.
  - `TestStateMachine`: 14 transitions.
- Unit, driver: `TestRemovalErrors` (each class of error) and
  `TestRemovalErrorsFromTheClient`: the real Moby client against Unix
  sockets that refuse, drop, are missing or are denied, and every removal
  method classifying its errors.
- Unit, config: `TestParseRetry`.
- Integration tests (real Docker): pass; no `orca-it-*` resource left. A
  transient Docker failure can't be caused on purpose against the real
  daemon, hence the socket tests.
- **Mutation checks**: 29 rules broken on purpose.
  - The first round found real gaps: "a freed-space measure taken from
    the last attempt", "a removal call not classified", "a took-effect
    check skipped", and two broken classification rules. Tests were added
    for each.
  - It also showed that the first classification treated permission
    denied as transient. That is fixed, and the real-socket test covers
    it.
  - Now 28 of 29 caught. The survivor is the untag inspect's
    classification, only reachable with an image tagged in several
    repositories while Docker fails.
- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests: all pass.

### Next

- Step 76 (S3-021): `orca recover`, reading the audit log of an
  interrupted run.

## Part 13: Crash recovery, S3-021 (step 76) (2026-12-23)

Released version at the time: v0.4.0; under `[Unreleased]`.

### Decisions (made with the user)

- **Append recovery to the crashed run's own log**: `reconciled` records,
  then a `recovered` record. One file tells the whole story; orca only
  appends.
- **File lock** tells a crashed run from a running one: a deleting run
  holds an exclusive `flock` on its log, which the system releases however
  the process ends. A held log is left alone.
- **Deleting commands refuse until recovered**: "an earlier run did not
  finish (<log>): run orca recover first". Read-only commands are
  unaffected.
- **The run record lists every operation** (`order`), so operations that
  never started are known. Logs of orca 0.4.0 are reconciled from their
  start records only.

### Implemented

- **Journal contract** (`extensions/journal`): `Names`, `Open` (hold an
  existing journal, return its records; `ErrBusy` if another process
  holds it), and `Create` now holds the journal until Close.
- **JSONL driver**: `flock(LOCK_EX|LOCK_NB)` on Create and Open; `Names`
  (regular files, sorted; none if the directory doesn't exist); `Open`
  reads the records and skips lines that are not JSON (records cut short
  by a crash). If the last line was cut, it writes the missing newline so
  the next record starts a line of its own.
- **Executor** (`recover.go`):
  - `Recover(ctx, store, inspector, version, now)` reads each
    `gc-run-*.jsonl`. A log that has an `end` or `recovered` record is
    done. A held log is `running`. Otherwise:
    - operations with an `operation` record finished, and count with
      their status;
    - operations with a `start` record only are inspected: gone means
      COMPLETED, present means ABORTED;
    - operations in `order` that never started are ABORTED, with no
      Docker call.
  - It writes the reconciled records and the `recovered` record (the
    run's recalculated totals and outcome). If anything can't be
    inspected, nothing is written (state `failed`, "run orca recover
    again").
  - `Check` refuses while `unfinished(store)` finds a log (or can't read
    one). Recover takes no Remover.
  - `outcome()` is now shared by the report and the recovery totals. The
    run record has `order`.
- **Bootstrap**: `Services.Recover`, plus a `history(cfg)` helper shared
  with NewExecutor.
- **CLI**: `orca recover [--json]`. It prints, for each log, the
  reconciled operations and the recalculated result, then "Nothing was
  deleted or resumed" and, if anything was not removed, "make a new plan
  … (orca gc --plan)". It exits 1 if a log could not be recovered. The
  usage text says recover writes only to orca's own audit logs.
- The guide's items: persistent operation state (the audit log with
  `order` and `start` records), detect incomplete GC (no end record, not
  held), reconcile Docker state, mark completed and interrupted operations
  (`reconciled`), recalculate GC state (the run's totals and outcome; the
  next plan always takes a fresh look at Docker), never blindly resume
  (recover never deletes; deletion waits for it).
- Docs: `docs/gc-planning.md` §11 (recovery, the gate, audit table),
  `docs/deletion-strategy.md`, `README.md` (command, Safety), `CHANGELOG.md`.

### Bug found by the smoke test

Running the built binary twice against a log with a record cut short
showed the second `orca recover` failing with "line 3 is not a JSON record".
The newline written after the cut record turned it into a complete invalid
line, which made the recovered log unreadable, and the gate would then
have refused deletion for good. The driver now skips non-JSON lines in
every read. That is safe in every case:
- a lost `operation` record gets the resource inspected again;
- a lost `end` record gets the run reconciled;
- a lost `run` record reads as "no run record".

`TestDirReadsAfterACrash` covers the second read.

### Verification

- Driver: `TestDirLocksJournals`, `TestDirLockOfAnotherProcess` (a real
  child process holds the lock, then is killed: the lock is released),
  `TestDirReadsAfterACrash` (cut record, reread, names).
- Executor (`recover_test.go`, on logs cut from a real run's records):
  - `TestRecover`: the container still present, or gone; the records
    written; never recovered twice.
  - `TestRecoverLeavesOtherLogsAlone`, `TestRecoverBeforeAnyRemoval`,
    `TestRecoverAfterTheLastOperation`, `TestRecoverALogOfOrca040`.
  - `TestRecoverFailures`: Docker can't say, unreadable, no run record,
    can't write.
  - `TestCheckRefusesWhileARunIsUnfinished`, `TestRunLogListsItsOperations`.
- CLI: `TestRecoverCommand`, `TestRecoverCommandOutcomes`.
- Integration (real Docker): `TestRecoverOnRealDocker` plants a crashed
  log naming the test's own `orca-it-*` container, image and a volume that
  never existed. Check refuses; Recover gives COMPLETED (the missing
  volume), ABORTED (the container), ABORTED (the image, never started);
  the container and image are still there; Check passes after; a second
  recover finds nothing. All integration tests pass; no `orca-it-*`
  resource left.
- Smoke: the built binary with temporary `XDG_STATE_HOME` and
  `XDG_CONFIG_HOME`; the user's history was never touched.
- Cross-compiles for linux and darwin, amd64 and arm64 (`flock` on both).
- **Mutation checks**: 27 rules broken on purpose, 27 caught (2 first
  broke the build, and were redone).
- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests: all pass.

### Next

- Step 77 (S3-022): the automatic GC scheduler (`orca daemon` /
  `orca schedule`: daily, weekly, disk pressure).

## Part 14: Automatic GC scheduler, S3-022 (step 77) (2026-12-24)

Released version at the time: v0.4.0; under `[Unreleased]`.

### Decisions (made with the user)

- **Level 1 only, built in**: scheduled runs delete SAFE candidates only,
  within `gc.max_deletion`. Configurable levels 0–4 are step 78.
- **`orca daemon`, a foreground process**, kept up by systemd or launchd
  (example unit shipped). Sprint 4's daemon (step 105) extends it.
- **Daily and weekly runs select every SAFE candidate**; disk-pressure runs
  check every `scheduler.interval`, run at WARNING or above, and free down
  to `disk.target`.
- **Unattended safety**: `scheduler.enabled: true` is required (the guide's
  "bypassed only through explicit configuration"); `on_error: abort` is
  always used; one deleting run at a time (a lock); while a run is
  unfinished, every cycle is skipped and logged until a person runs
  `orca recover`.

### Implemented

- **`internal/modules/scheduler`** (new; no Docker, no Remover):
  - `Config` (`Enabled`, `Mode`, `At`, `Day`, `Interval`), `Default`
    (disabled; daily at 03:00).
  - `Next`: calendar days, so a daylight-saving change keeps the time of
    day.
  - `Run`: the wait loop. It naps at most a minute and rereads the wall
    clock, so a machine that slept past a due time runs once when it
    wakes; disk-pressure checks at once.
  - `Sleep`, `ParseClock`.
  - `Cycle.Run`: a fresh plan (goal "all", or "target" for disk-pressure;
    never `IncludeReview`); the pressure check; a refusal if the deletion
    set holds anything not SAFE; then the executor with
    `Origin{Mode: daemon, Trigger}`. Everything is logged with `slog`. It
    returns only `ErrNoDisk`, which ends the daemon (disk-pressure on a
    remote daemon).
- **Executor**: `ModeDaemon` forces `Abort`; `Origin.Trigger`; `Run` holds
  the run lock `gc.lock` (journal `Store.Lock`) from start to end, and
  another run is refused ("another orca run is deleting (gc.lock): nothing
  was deleted").
- **Journal / JSONL**: `Lock(name)`, an flocked lock file (0600).
- **Config**: the `scheduler:` section (mode, `at` HH:MM, `day` name,
  `interval` 1m to 24h), documented with its defaults in
  `configs/example.yaml`.
- **CLI**: `orca daemon` (refuses unless enabled; text or `--json` logs on
  stderr; exits 0 when stopped); usage text; `Services.Scheduler` and
  `Services.Disk`.
- `configs/systemd/orca-daemon.service`.
- Docs: `docs/gc-planning.md` §12 (new) and §11, `docs/deletion-strategy.md`
  (strategies 15 and 21), `README.md`, `CHANGELOG.md`.

### Verification

- Scheduler:
  - `TestNext`: daily and weekly, year end, both daylight-saving changes
    in Europe/Paris.
  - `TestParseClock`.
  - `TestRun`, `TestRunAfterASuspend`, `TestRunDiskPressure`,
    `TestRunStopsDuringACycle` (fake wall clock).
  - `TestCycleDeletesSafeCandidates`, `TestCycleDiskPressure` (below
    WARNING, each level, remote), `TestCycleDeletesNothing` (empty set,
    not SAFE, planning fails), `TestCycleRunOutcomes`.
- Executor: `TestRunOfTheDaemonAlwaysAborts`, `TestRunTakesTheRunLock`.
- Driver: `TestDirLock`. Config: `TestParseScheduler`.
- CLI: `TestDaemonNeedsTheOptIn`, `TestDaemonStartsAndStops`,
  `TestDaemonDiskPressureStart`.
- Integration (real Docker): `TestDaemonCycleOnRealDocker` runs one daily
  cycle through bootstrap, with the plans cut to the test's own resources.
  Only the SAFE container was deleted; the REVIEW image and volume stayed;
  the audit log says `mode: daemon`, `trigger: daily`, `on_error: abort`.
  All integration tests pass; no `orca-it-*` resource left.
- Smoke: the built binary refuses without the opt-in. Enabled (daily, the
  run time six hours away, temporary state and config directories), it
  starts, logs the next run and stops cleanly on SIGTERM (exit 0). Nothing
  ran against the real host.
- **Mutation checks**: 23 rules broken on purpose, 23 caught.
  - The first run crashed the machine: "due time repeats" made the
    fake-clock test loop without end. The interrupted run had left that
    mutation in `schedule.go`; it was restored from its backup.
  - The scheduler tests now fail fast past 20 cycles, and the helper runs
    each mutation with a timeout.
  - "No opt-in needed" was first caught only by the timeout; its test now
    has a 1s deadline and fails at once.
- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests, cross-compiles: all pass.

### Known limits

- The run lock and the crash gate cover runs that share a history
  directory: run the daemon and manual `orca gc` as the same user, or set
  the same `history.dir`.
- Per-run object-count and run-time limits are Sprint 4 (§11.1).

### Next

- Step 78: automatic GC safety levels 0–4, Level 1 by default.

## Part 15: Automatic GC safety levels (step 78) (2026-12-24)

Released version at the time: v0.4.0; under `[Unreleased]`.

### Decisions (made with the user)

- **Level 2 = SAFE + REVIEW the deletion policy allows**, the same path as
  `orca gc --include-review` (type and project rules, `min_score`; volumes
  only with `gc.volumes.enabled`). Never PROTECTED or EXTERNAL.
- **Levels 3 and 4 are refused until defined**: nothing in orca backs
  "aggressive" or "experimental" yet.
- **`scheduler.level`, for `orca daemon` only**; default 1. Manual
  `orca gc` keeps its own choices.
- **Level 0 plans and logs only**: no executor, no audit log.

### Implemented

- `scheduler.Level` (`AnalysisOnly`, `SafeOnly`, `PolicyApproved`) and
  `Level.Allows(class)`; `Config.Level`, default `SafeOnly`.
- `Cycle.Run`: the plan's goal has `IncludeReview` from Level 2 up. Level 0
  logs "analysis only (safety level 0): nothing deleted", what it would
  delete, and the estimate. The guard refuses a deletion set holding a
  class the level doesn't allow (it replaces the SAFE-only check). The
  level goes to the executor's `Origin.SafetyLevel` (audit log
  `safety_level`) and to the logs.
- Config: `scheduler.level` (0, 1, 2; 3 and 4 "not available yet"; anything
  else rejected), in `configs/example.yaml`.
- CLI: `orca daemon`'s start log shows the configured level.
- Docs: `docs/gc-planning.md` §12, `docs/deletion-strategy.md` (strategies
  15 and 21), `README.md`, `CHANGELOG.md`.

### Verification

- Unit:
  - scheduler: `TestLevelAllows`, `TestCycleLevel0OnlyLogs`,
    `TestCycleLevel2TakesReview` (also: never PROTECTED or EXTERNAL),
    and the existing cycle tests now at Level 1;
  - config: levels and refusals in `TestParseScheduler`;
  - executor: `safety_level` in the run record;
  - CLI: the level in the start log.
- Integration (real Docker), plans cut to the test's own resources:
  - `TestDaemonLevelsOnRealDocker`: Level 0 selects but deletes nothing;
    Level 2 (volumes allowed) deletes the SAFE container and the REVIEW
    image and volume.
  - `TestDaemonCycleOnRealDocker` (Level 1) still deletes only the SAFE
    container.
  - All integration tests pass; no `orca-it-*` resource left.
- **Mutation checks**: 13 rules broken on purpose, 12 caught at first.
  The survivor ("the start log always says level 1") is now caught, since
  one CLI test runs at Level 2. One mutation first broke the build and was
  redone. Now 13 of 13. The helper ran with its timeouts; nothing was left
  mutated.
- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`, integration tests: all pass.

### Next

- Step 79: the formal "SAFE" definition as an executable predicate that
  every execution path checks (06 §34).

## Part 16: The SAFE definition as an executable predicate (step 79) (2026-12-24)

Released version at the time: v0.4.0; under `[Unreleased]`.

### Decisions (made with the user)

- **One predicate, enforced at compile and run time.** `gc.Analysis.Safe`
  checks the clauses a fresh look at Docker decides; the executor adds the
  resource's live state and pre-delete validation, right before every
  removal attempt (retries included). The removal call takes a proof
  (`cleared`) that only a passing check makes, for that operation and that
  attempt; without it, it panics before calling Docker. Every deleting path
  (`orca gc --interactive`, `--execute`, `orca daemon`) runs through it.
- **The predicate is the floor, not the class.** The six clauses say
  nothing about REVIEW heuristics, so a REVIEW candidate someone selected
  (`--include-review`, daemon level 2) can pass. The class and selection
  checks (CheckOrder, Recheck, the level guard) stay on top, unchanged.
- **A failing clause makes the operation SKIPPED, as a race**, never
  FAILED: Docker changed under the run. It never stops a run, even with
  `on_error: abort`. The reason names the clause.

### Implemented

- `internal/modules/gc/safe.go`: `Clause` (the six clauses of 06 §34),
  `Unsafe{Clause, Why}` (`not SAFE (<clause>): <why>`), `Deletable(type)`
  (containers, images, volumes, build cache), and `Analysis.Safe(id,
  removed)`:
  - type: not deletable, or an EXTERNAL volume;
  - not a GC root: any root of the resource (running, in use, protected);
  - not reachable: names the root's resource ("kept by container web
    (container is running)");
  - no active references: every incoming dependency edge (not project
    membership) from a resource the run has not removed;
  - policy: the current deletion policy's skip;
  - unknown to the look: fails (validation).
- `internal/modules/executor/safe.go`: `safe()` checks, in order, the
  snapshot (a container not stopped, build cache "in use": not a GC root),
  `Checker.Safe` (with the run's removed operations, tracked by candidate
  ID in `byResource`), then `Checker.Recheck` as pre-delete validation.
  `validate` returns the proof; `remove` refuses any other. The container
  state check moved there from `validate`.
- `Checker` gains `Safe`; `*gc.Analysis` implements it.
- Behaviour change: build cache that is in use by a build right before its
  removal is now skipped from the snapshot, not only when a new look sees
  it. Skip reasons gain the `not SAFE (<clause>): ` prefix.
- Docs: `docs/gc-planning.md` §10 and §11 (the clause table),
  `docs/deletion-strategy.md` strategy 14 (the definition and its
  pseudocode), `README.md` Safety, `CHANGELOG.md`.

### Verification

- Unit:
  - gc: `TestSafeHolds` (a REVIEW candidate passes once its container is
    removed), `TestSafeClauses` (each clause, on fixtures: running
    container, protected volume, build in use, reachable image, image and
    volume of a stopped container, disabled type, score too low, bind mount,
    external volume, unknown resource), `TestSafeLayersAreNeverDeleted`,
    `TestSafeIgnoresWhatTheRunRemoved` (and project membership is not a
    reference), `TestUnsafeError`, `TestDeletable`;
  - executor: `TestRunChecksSafeBeforeRemoving` (no `start` record, no
    removal), `TestRunSafeKnowsWhatTheRunRemoved` (removed, outside the run,
    and failed in the run with a plan that missed the dependency),
    `TestRunSkipsBuildCacheInUse`, `TestRemoveNeedsTheProof` (no proof,
    another operation's, an earlier or later attempt's).
- Integration (real Docker, the test's own `orca-it-*` resources):
  `TestSafeOnRealDocker`: on a fresh look the container and the volume are
  SAFE, the image is not (its container uses it) until the container counts
  as removed; then a container created after the plan uses the image and
  mounts the volume: the run removes the planned container and skips both,
  "not SAFE (no active references): container orca-it-...-late uses it" /
  "mounts it". All integration tests pass (231 s); no `orca-it-*` resource
  left.
- **Mutation checks**: 20 rules broken on purpose. Two first broke the build
  and were redone; one survived ("an operation the run holds counts as
  removed even if it failed"): the test I first added for it ran the
  referencing operation after the image, where the mutation changes
  nothing. Now a test fails the container first, in a plan that misses the
  dependency. 20 of 20 caught; nothing left mutated.
- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`: all pass.

### Next

- Step 80 (`ORCA-S3-023`): all GC modes, `--dry-run`, `--interactive`,
  `--plan`, `--execute` (06 §35); most exist, so the step starts by checking
  what is missing.

## Part 17: GC modes, ORCA-S3-023 (step 80) (2026-12-25)

Released version at the time: v0.4.0; under `[Unreleased]`.

### What was already there

Steps 70 and 71 built the four modes of 06 §35: `--dry-run` (as
`orca plan`), `--interactive`, `--plan` and `--execute <plan>`, with the
typed confirmations. Run again on the reference host (read-only, scratch
`XDG_*` directories): `orca gc` without a mode is a usage error (exit 2),
`--dry-run` and `--plan` work, and `--plan --json` writes the same plan to
stdout and to the file. The one deviation from the guide (§25) left by step
71: the plan file was JSON, not YAML.

### Decisions (made with the user)

- **Plan files become YAML** (`gc-plan-<time>.yaml`), and `--execute`
  reads YAML or JSON, so 0.4.0 plan files keep working.
- **`--json` keeps writing JSON to stdout**: it is for scripts; the file is
  for people.

### Implemented

- `gc.Plan.WriteYAML`: the plan marshalled to JSON, parsed as a YAML node
  tree (JSON is YAML, so the fields keep their JSON names and order),
  restyled to block style without quotes, and encoded with a 2-space
  indent. The encoder still quotes strings that would read as something
  else (`"true"`, `"123"`, dates, `"a: b"`).
- `gc.ReadPlan`: a file not starting with `{` is read as YAML, converted
  to JSON, then read exactly as before (same format check, same errors
  prefixed "not an Orca plan"). JSON files take the old path unchanged.
  YAML duplicate keys are refused; comments are fine.
- CLI: `savePlan` writes `gc-plan-<time>.yaml` (still mode 0600, never
  overwriting); flag help; `orca plan diff` arguments `<old-plan>
  <new-plan>` (it reads both formats).
- Fixed on the way (left by step 78, never released): the usage text and
  the `orca daemon` command summary and opt-in error still said it deletes
  SAFE resources only; they now refer to `scheduler.level`.
- Docs: `docs/gc-planning.md` §9 (both formats) and §11, the quick
  reference; `docs/deletion-strategy.md` strategy 15; `README.md`;
  `CHANGELOG.md` (Changed).

### Verification

- The reference host's real plan (858 candidates, 439 selected): JSON →
  YAML → read back gives the identical plan; 845 KB of JSON become 699 KB
  of YAML. `orca plan diff` of the 0.4.0-style JSON file and the new YAML
  file: "same Docker state and same policy, No changes."
- Unit: `TestPlanYAML` (block style, indent, tricky strings, YAML and JSON
  read back identically, comments, refusals: other format version, not a
  plan, a list, broken YAML, a duplicate key); `TestSavePlan` (name and
  YAML content); the `--execute` tests now read YAML plan files;
  `TestGCExecuteReadsJSONPlans`.
- Integration: `TestExecutorEndToEndOnRealDocker` now executes the plan
  read back from its YAML file, as `--plan` then `--execute` do; all
  integration tests pass, no `orca-it-*` resource left.
- **Mutation checks**: 10 rules broken on purpose, 8 caught; "indent 4"
  survived first and is caught now that the test pins the layout. Two
  survivors change nothing observable: reading JSON through the YAML path
  (JSON is YAML; the separate path only keeps 0.4.0's reading exactly), and
  not calling the encoder's `Close` (the single document is already
  written by `Encode`).
- Full suite: gofmt, `go mod tidy -diff` (`go.yaml.in/yaml/v3` was already
  a dependency), vet (also `-tags integration`), `go test -race ./...`.

### Not done

- `docs/claude-skill-proposal.md` (untracked, the user's file) still names
  `gc-plan-<time>.json`.

### Next

- Step 81: the CLI safety confirmation (06 §36): the warning listing what
  will be deleted by type, then `Type: DELETE 54.2 GB to continue`.

## Part 18: CLI safety confirmation (step 81) (2026-12-25)

Released version at the time: v0.4.0; under `[Unreleased]`.

### What was already there

Since step 71, `orca gc --execute` listed the deletion set and asked for
`DELETE <size>`, typed on a terminal. Missing against 06 §36: the
`WARNING` block that counts what will be deleted by type and gives the
estimated reclaim. `--interactive` ended with a plain `[y/N]`.

### Decisions (made with the user)

- **Both deleting modes** show the warning and need the typed phrase:
  `--execute`, and `--interactive`'s last question (it was `[y/N]`), with the
  size the approved candidates free.
- **The list stays**: `--execute` still lists every resource, then ends
  with the warning and the prompt.
- **No bypass**: unattended deletion stays with `orca daemon`
  (`scheduler.enabled`, `scheduler.level`), the "explicit configuration"
  of §36. `--execute` always needs a terminal and the phrase.

### Implemented

- `cli.confirm(ctx, env, plan)`: writes `WARNING`, `Orca will delete:`, one
  line per type with candidates in the deletion set, in the report's order
  (images, containers, build cache, volumes: `typeCount`, so "1 image",
  "31 build cache entries"), `Estimated reclaim:` (`at least ...` when part
  is unknown), then `Type:` / `    DELETE <size>` / `to continue (anything
  else cancels): `. The answer must be the phrase exactly (spaces around it
  aside); anything else prints "Cancelled: nothing was deleted." Ctrl-C at
  the prompt returns the interruption, and nothing runs.
- `runExecute` and `interactive` both call it; the old prompt and the
  `[y/N]` final question are gone. The size in the phrase is `size()` of
  the selection's `recovered`, as before (`DELETE 300B`, `DELETE 54.2GB`:
  no space, as orca prints sizes everywhere).

### Docs

- `docs/gc-planning.md` §11: the warning, with the guide's example; the
  `--interactive` row and quick reference.
- `docs/deletion-strategy.md` strategy 15: the modes table and diagram
  (`DELETE 54.2GB`, as printed).
- `README.md` usage example; `CHANGELOG.md` `[Unreleased]` → Changed.

### Tests

- `TestGCExecute`: the warning, byte for byte, after the list.
- `TestInteractive`: the warning with `at least`, the phrase with the
  approved size (`DELETE 100B` for the volume alone); `y` and the size of
  the whole set no longer confirm.
- New `TestGCExecuteInterruptedAtThePrompt`: Ctrl-C instead of the phrase
  exits as interrupted, with no executor run.
- **Mutation checks**: 9 rules broken on purpose, all caught after one fix:
  "an interrupted prompt confirms" survived first, and is caught by the new
  test. Also caught: any answer confirms; counting candidates outside the
  set; listing types with zero; never "at least"; `--interactive`
  confirming the whole set; `--execute` ignoring the answer; map order
  instead of the guide's; no cancel message.
- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`. The integration tests don't reach the prompt (they
  drive the executor), and the deleting modes are never run on the
  reference host, so the prompt is covered by the unit tests only.

### Next

- Step 82: confirm every Docker call is isolated in the Docker driver
  (06 §37); `TestOnlyDockerDriverImportsMoby` already enforces the import
  side.

## Part 19: Docker API isolation (step 82) (2026-12-25)

Released version at the time: v0.4.0; under `[Unreleased]`.

### Audit

06 §37: no Docker API calls outside the Docker package. Already true:

- Only `internal/drivers/docker` imports the Moby SDK
  (`TestOnlyDockerDriverImportsMoby`); the guide's `internal/docker` is
  `internal/drivers/docker` by ADR 0001.
- Every other match for Docker is configuration text (`DOCKER_HOST`,
  `unix://` URLs, the `unix://` prefix check of `engine.DaemonInfo`), not a
  call. `os/exec` outside the drivers: only `graph.go`'s browser opener.
  `internal/drivers/filesystem` reads the layer database under the data
  root Docker reports: files, not the API.

### Decisions (made with the user)

- **Split the driver by resource type**, as §37 lays out, moving code
  unchanged.
- **Removals stay in `remove.go`** (ADR 0002: one file holds every deleting
  call, enforced by `TestDockerDriverIsReadOnly`). Offered first as
  "each resource file with its removal"; the conflict with ADR 0002 was
  found while reading that test and put back to the user.
- **Extend the architecture test** to the other ways around the driver.

### Implemented

- `internal/drivers/docker/resources.go` split into `containers.go`
  (`Containers`, `ContainerDetails`), `images.go` (`Images`, `ImageLayers`,
  `ImageHistory`, `overlay2LayerDirs`, `realTags`, `realDigests`),
  `volumes.go` (`Volumes`, `VolumeUsage`), `networks.go` (`Networks`) and
  `cache.go` (`BuildCache`). The shared helpers `notFound` and `parseTime`
  (the latter also used by `Events`) moved to `client.go`, which otherwise
  keeps connection, info, events and disk usage. Checked by script: all 14
  declarations moved verbatim, each exactly once. `TestOverlay2LayerDirs`
  moved to `images_test.go`.
- `TestOnlyDriversReachOut` (`tests/architecture_test.go`): outside
  `internal/drivers/`, no import of `os/exec`, `net` or `net/http(/…)`,
  with a reviewed allowlist (`graph.go os/exec`). This catches reaching
  Docker through the `docker` command or the socket over HTTP; it
  complements `TestNoFilesystemMutation`, which already flags
  `exec.Command` calls.

### Docs

- ADR 0001: the rule's second half and the file split (removals excepted).
- `CONTRIBUTING.md` rule 1; `docs/storage-model.md` points at `images.go`.
- `CHANGELOG.md` `[Unreleased]` → Changed: a contributors' note, no
  behaviour change.

### Tests

- Mutations: emptying the allowlist and dropping the drivers' exemption are
  both caught; planted `net/http/httputil` and `net` imports in a module
  fail the test. The read-only rule still covers the new files: an
  `ImageRemove` in `images.go` and a `BuildCachePrune` in `cache.go` are
  caught by `TestDockerDriverIsReadOnly`.
- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; integration tests on real Docker pass (132.8 s),
  no `orca-it-*` resource left.

### Mishap

- The first run of the split script stopped at its own check (it expected
  17 declarations, there are 14), but the next shell line deleted
  `resources.go` anyway. Restored from the copy taken just before; `git
  status` showed the driver identical to the committed version, and the
  split was redone with the deletion chained to the script's success.

### Next

- Step 83 (ORCA-S3-024): the `DockerClient` interface with
  `RealDockerClient` and `MockDockerClient` (06 §38). `engine.Engine` plus
  `remover.Remover` and the fakes in module tests already cover much of it.

## Part 20: Mock Docker backend, ORCA-S3-024 (step 83) (2026-12-25)

Released version at the time: v0.4.0; under `[Unreleased]`.

### Decisions (made with the user)

- **No new `DockerClient` interface.** The guide's interface is
  `engine.Engine` (read) + `remover.Remover` (delete), kept apart by ADR
  0002; `RealDockerClient` = `internal/drivers/docker.Client`;
  `MockDockerClient` = `dockertest.Docker`, implementing both.
- **Location `internal/drivers/docker/dockertest`**, next to the real
  driver, like `net/http/httptest`; only tests import it.
- **A shared contract**, run against the mock (unit tests) and real Docker
  (integration tests, `orca-it-*` resources only).

### Implemented

- `dockertest.Docker` (`docker.go`): an in-memory daemon, safe for
  concurrent use. State: `AddImage` (with `Layer`s: DiffID and size),
  `AddContainer` (creates the named volumes it mounts that don't exist,
  names anonymous ones), `SetState`, `AddVolume` (with a size),
  `AddNetwork`, `AddCache`. Failures: `Fail(id, errs...)` (the next
  removals naming it fail with these, in turn) and `Unavailable(err)`
  (every call but `Close`). Reads return copies; `Images` computes
  `SharedSize` from the layers, `ImagesSize`/`DiskUsage` count each layer
  once, `VolumeUsage` counts the containers mounting a volume, `Info`
  counts containers by state with the wall clock as `SystemTime`, and
  every change is logged as Docker's event (tag, untag, delete, create,
  start, die, destroy, prune). Its address is `dockertest://`, not a Unix
  socket, so nothing measures a local data root. Removals refuse what
  Docker refuses without force: a running, paused or restarting container;
  an image a container uses (any state), an image another is built on, an
  image named by a tag; a volume a container mounts (any state); build
  cache in use. Missing resources are `engine.ErrNotFound`.
- `dockertest.Contract(t, engine, remover, Fixture, prefix)`
  (`contract.go`): the lists (states `running`/`created`, image IDs,
  mounts, both tags of an image in two repositories, a volume's
  RefCount); the refusals, with nothing untagged; each removal once, then
  `ErrNotFound`, taking only its resource (a volume outlives its container;
  the running container and its image stay); a child image, then the two,
  top first; a build cache record; the destroy/delete events. `Fixture`
  makes the resources: `Image`, `Child`, `Container`, `Volume`,
  `CacheRecord`.
- `TestContract` (in-memory fixture) and `TestDockerContractOnRealDocker`
  (`tests/integration/contract_test.go`). The real fixture imports images
  from a tarball (`docker import`: no build, no build cache) holding a
  static `sleeper` binary built by the test, so a container can run
  without pulling anything; `Child` is a `docker commit` of a container
  with a file copied in (a commit of an unchanged container adds no layer:
  observed).

### Bug found by the contract (fixed)

The first real run failed: "remove image ...: Docker also deleted image
sha256:f3cb...". On the classic store `ImageRemove` lists, besides the
image, each layer it deleted (by ChainID); the driver's check (ADR 0002,
2026-12-23) took them for other images. The images of the earlier tests
were built, and the build cache kept their layers, so this never showed;
a pulled or imported image loses its layers with it. In v0.4.0, removing
such an image is reported FAILED although it is gone (and `orca daemon`
stops at that first failure).

- Fix (`remove.go`): `RemoveImage` computes the image's ChainIDs from the
  `RootFS.Layers` it already inspects (`chainIDs`, the formula of
  `layers.ChainIDs`, which a driver can't import;
  `TestChainIDsMatchTheLayersModule` keeps them equal), and
  `removeImage` accepts those; any other deleted ID is still an error.
- CHANGELOG `### Fixed`; ADR 0002 amendment (2026-12-25).

### Tests

- Mock mutations: 16 broken on purpose, all caught (one first broke the
  build and was redone; "AddContainer changes the caller's mounts" survived
  first, now checked).
- Fix mutations, against real Docker: dropping the accepted layers (the
  v0.4.0 bug), keeping only the bottom layer's ChainID, and a wrong ChainID
  formula are all caught by `TestDockerContractOnRealDocker`. The last two
  survived at first: the committed child had no layer of its own; caught
  once a file is copied in before the commit.
- Full suite: gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`; all integration tests pass (136.3 s), no
  `orca-it-*` resource left.

### Docs

- ADR 0002 (status line, amendment), ADR 0001 (consequences),
  `CONTRIBUTING.md` (the in-memory Docker and the contract), CHANGELOG
  (Fixed; the contributors' line).

### Not done

- The containerd image store answers removals with other digests
  (manifests, configs); not checked: this host uses the classic store.
- The existing per-module fakes are left as they are.

### Next

- Step 84: the executor test suite against the in-memory Docker (06 §39):
  image/container/volume deletion, shared layers, protected resources,
  running containers, races, failed deletion, daemon unavailable, partial
  failure.

## Part 21: Executor suite on the mock Docker, 06 §39 (step 84) (2026-12-25)

Released version at the time: v0.4.0; under `[Unreleased]`.

### Implemented

- `dockertest.Docker.BeforeRemove(f)`: `f(id)` runs at the start of every
  removal, without the lock held, so a test can change Docker between the
  executor's last check and its removal call. `TestBeforeRemove`.
- `internal/modules/executor/mockdocker_test.go`: the real executor
  (`executor.New` with `NewInspector`, `NewPlanner`, `jsonl.Dir`, the
  configuration's defaults, retry backoff 1 ms) on one in-memory host: two
  images sharing a base layer, an untagged image, a protected one, an
  image a running container uses, a stopped container mounting a volume,
  an orphan volume and a build cache record. Ten tests, the guide's list:
  `TestMockImageDeletion`, `…ContainerDeletion`, `…VolumeDeletion`,
  `…SharedLayers` (a shared layer stays while an image holds it),
  `…ProtectedImages`, `…RunningContainers`, `…RaceConditions` (a container
  created on the image right before its removal: skipped, "kept by
  container late"), `…FailedDeletion` (the dependents wait, reason pinned),
  `…DaemonUnavailable`, `…PartialFailure`.

### Tests

- 7 mutations (snapshot check, the SAFE predicate, `on_error` abort, no
  retry, dependents, daemon mode, the mock's hook): all caught. "Dependents
  run after a failure" first survived (the SAFE check also stops them);
  caught once the dependency reason is pinned.

## Part 22: The first end-to-end GC cycle, ORCA-S3-025 (step 85) (2026-12-25)

### Decisions (made with the user)

- **Mock and real**: the whole CLI cycle runs on the in-memory Docker in
  the unit tests, and on the local Docker in the integration tests.

### Implemented

- `bootstrap.Wire(cfg, Docker)`: what `Connect` did after connecting,
  split out so a test can wire the in-memory Docker (`bootstrap.Docker` =
  `engine.Engine` + `remover.Remover`). No behaviour change.
- `tests/ptytest`: opens a pseudo-terminal (`/dev/ptmx`, unlock, `/dev/pts/N`;
  Linux), so tests type the confirmation on a terminal, as a person does.
- `tests/e2e_test.go`, `TestEndToEndCycleOnMockDocker`: `orca report` →
  `gc --dry-run` → `gc --plan` → review (`gc.ReadPlan`: the exact deletion
  set) → `gc --execute` with `DELETE <size>` typed → the GC report
  (SUCCESS, counts by type) → Docker keeps exactly the protected image,
  the running container and its image; one audit log; a new dry run frees
  nothing.
- `tests/integration/e2e_test.go`, `TestEndToEndCycleOnRealDocker`: the
  built `orca` binary, temporary XDG directories (never the user's
  configuration or history), on the local daemon. The plan it writes covers
  the whole host: the review trims it to the test's own `orca-it-*`
  resources by Docker ID (`Plan.Subset`), writes it, reads it back and
  stops unless every candidate left is the test's. After the run, only the
  test's resources are gone; the audit log is checked.

### Tests

- Both pass (real: 25.8 s); no `orca-it-*` resource left. The real run's
  report: Images 1, Containers 1, Volumes 1, Build cache 0: the test
  build's cache records were not in the deletion set, most likely marked
  `Shared` with the test's image (a protecting root); not confirmed.

### Not done

- `orca scan`, `candidates`, `inspect` (the guide's names) are not added:
  the user chose to map them in the docs to `orca report`/`inventory`,
  `plan --details` and `explain`.

## Part 23: LayerEvictor interface, ORCA-S3-026 (step 86) (2026-12-25)

### Decisions (made with the user)

- **Interface only in code**; registries, storage providers and the
  secondary disk get a design document (Part 26).

### Implemented

- `internal/extensions/evictor`: `LayerEvictor` (`CanEvict`, `Evict`,
  `Restore`), `LayerInfo`, `Decision`, `Verdict` `NOT_IMPLEMENTED`,
  `ErrNotImplemented`.
- `internal/drivers/docker.LayerEvictor`: holds no client; `CanEvict`
  answers `NOT_IMPLEMENTED` ("analysis only"), `Evict`/`Restore` return
  `ErrNotImplemented`. `TestLayerEvictorIsAnalysisOnly`.
- `TestNothingUsesTheLayerEvictor`: only drivers may import the contract
  (a planted import in a module was caught).
- ADR 0002 amendment: eviction is outside the deletion boundary;
  CONTRIBUTING rule 6.

## Part 24: Layer rehydration metadata, ORCA-S3-027 (step 87) (2026-12-25)

### Implemented

- `layers.Layer.Rehydration` (`repository`, `registry_available`,
  `possible`), filled by `Index.NoteRehydration(images)`: the first, in
  order, repository among the repository digests of the images holding the
  layer. `registry_available` stays `null`: Orca makes no network calls.
  Called after every `BuildIndex` (`layers.Service.Snapshot`, the
  inventory collector). In `orca layers --json` and `orca inventory`.
- `TestNoteRehydration`. The plan's snapshot ID doesn't cover layers, so
  plan files and `plan diff` are unchanged.
- `storage-model.md` §4.

## Part 25: Metrics without Prometheus, ORCA-S3-028 (step 88) (2026-12-25)

### Decisions (made with the user)

- **No Prometheus endpoint** (06 §46): Orca stays light, nothing else to
  install, no port. Instead **`orca metrics`** (on demand; `--json`) and
  **a file `orca daemon` rewrites** after each cycle. The text is the
  Prometheus exposition format anyway, so existing tools can read it.

### Implemented

- `journal.Store.Read(name)`: a journal's records without holding it,
  leaving out an incomplete last line; never writes (`jsonl.Dir.Read`, the
  executor's test store). `TestDirReadWhileHeld`.
- `executor.ReadHistory`: every run log's outcome (`end` or `recovered`
  record; none: `UNFINISHED`), freed bytes and failed operations.
  `TestReadHistory`.
- `gc.Analysis.Inventory()`: the look the plan was made from, so storage
  and plan come from the same snapshot.
- `internal/modules/metrics`: `Compute(analysis, history)` and `WriteText`
  (`# HELP`, `# TYPE`, samples): `orca_storage_bytes`,
  `orca_storage_usage_ratio` (local daemon only), `orca_reclaimable_bytes`
  and `orca_candidates_total` by class, `orca_protected_objects`,
  `orca_gc_runs_total` by outcome, `orca_gc_reclaimed_bytes`,
  `orca_gc_failed_operations`. `TestCompute` (exact text, on the mock).
- `orca metrics [--json]` (`cli/metrics.go`); `Services.History`,
  `WriteMetrics`, `MetricsFile`, wired in `bootstrap`.
- `jsonl.Dir.Replace`: writes a file whole, atomically (temporary file,
  sync, rename; mode 0600). `TestNoFilesystemMutation` allows its
  `os.CreateTemp`, `os.Rename`, `os.Remove`. `TestDirReplace`.
- `orca daemon` writes `<history dir>/metrics.txt` after each cycle: from
  the cycle's own analysis, or a new one if the cycle deleted something;
  nothing if the cycle couldn't look at Docker; a write failure is logged
  ("metrics not updated"). Logged at start as `metrics_file`. The
  scheduler loop is a package variable (`schedule`) so a test runs one
  cycle. `TestMetricsCommand`, `TestDaemonWritesMetrics`.

### Tests

- 6 mutations (the daemon keeps the pre-run analysis, a stale analysis
  after a failed cycle, REVIEW includes SAFE, PROTECTED not counted,
  skipped counted as failed, recovered runs stay unfinished): all caught
  in the end. Two survived first ("stale analysis",
  "skipped counted as failed"): tests added (a second cycle with Docker
  unavailable; skipped and aborted operations in the history).
- Smoke test, read-only, on the host with temporary XDG directories:
  `orca metrics` and `--json` work (189 GB used, 94.5 % disk, 563 SAFE
  candidates, empty history).

### Docs

- README (the command, the command-name mapping, metrics), `gc-planning.md`
  §12 and new §13, CHANGELOG (Added), CONTRIBUTING rule 4.

## Part 26: Future-architecture design, and the Definition of Done (step 89) (2026-12-25)

### Implemented

- `docs/storage-future.md`: layer eviction and why nothing more is done,
  rehydration fields and what is missing to fetch a layer back (the
  distribution metadata is root-only: observed), a registry contract
  (read-only, opt-in, never part of SAFE), storage providers (none until
  eviction works), and the secondary-disk investigation, observed on this
  host: the data root shares `/` (95 % used) while `/home` has room;
  Docker supports moving the whole data root or bind-backed volumes, not
  per-layer placement. No migration in Orca.
- `docs/sprint-3-dod.md`: every item of the Sprint 3 Definition of Done
  with its code and tests. All done, except: `scan`/`candidates`/`inspect`
  mapped to existing commands, registry/storage-provider/secondary disk
  design only, the Prometheus endpoint replaced by `orca metrics`; all by
  the user's decisions.

## Part 27: Milestone, Sprint 3 complete (step 90) (2026-12-25)

Orca is a policy-gated, audited GC system: it plans from a reachability
graph and policy, deletes only through Docker's API with the SAFE check
right before each removal, writes a synced audit log, recovers from
crashes, runs on a schedule when enabled, and reports metrics without any
other tool. Ordinary GC never touches `overlay2`.

### Checks

- gofmt, `go mod tidy -diff`, `go vet ./...` (also `-tags integration`),
  `go test -race ./...`: pass.
- Integration suite on Docker 29.2.1: all 19 tests pass (161.4 s); no
  `orca-it-*` container, volume or image left.

### Before releasing

- v0.4.0 has the image removal bug (FAILED although removed, Part 20),
  fixed in v0.5.0 (prepared 2026-12-25, below).
- The untracked `docs/claude-skill-proposal.md` still names
  `gc-plan-<time>.json` (now `.yaml`).

## Release preparation: v0.5.0 (2026-12-25)

- Version **0.5.0**: new features and output changes since v0.4.0, a minor
  bump under the releasing rule (before 1.0). It also carries the fix for
  0.4.0's image removal bug.
- CHANGELOG: `[Unreleased]` became `[0.5.0] - 2026-12-25` with a summary and
  upgrade notes (the `--json` shape of `orca gc --execute/--interactive`,
  YAML plan files, `orca recover` once after a crashed 0.4.0 run); the
  compare links now start from v0.5.0.
- Checks: gofmt, `go mod tidy -diff`, vet (also `-tags integration`, and for
  linux/darwin × amd64/arm64), `go test -race ./...`, CGO-free builds of
  the four release targets, the integration suite (19 tests, 161.4 s, no
  `orca-it-*` left), a binary stamped as GoReleaser does (`orca 0.5.0`),
  read-only `orca metrics` and `orca gc --dry-run` smoke tests.
- Not run locally: shellcheck and the GoReleaser snapshot (neither is
  installed); CI runs both, and `install.sh`, `.goreleaser.yaml`, the
  workflows, `go.mod` and `go.sum` are unchanged since v0.4.0.
- Tagging, committing and pushing are left to the maintainer.

## Fix before v0.5.0: the containerd image store (2026-12-25)

CI failed in the integration tests: GitHub's runners use Docker's
containerd image store (Orca logged "layer sizes: unavailable", which it
prints only for that store); the reference host uses the classic one.

### Found (reproduced on Docker 29.10.2 in Docker-in-Docker, with the user's approval)

- **A safety bug**: the containerd store gives a locally built image a
  repository digest (`orca-it-probe@sha256:<image ID>`), the same shape a
  pulled image has, and Docker's API says nothing about where an image came
  from. Orca took the digest for "can be pulled again", so a tagged local
  build was SAFE, and `orca daemon` at level 1 would delete it
  (`TestDaemonLevelsOnRealDocker`: "image ... (SAFE) not selected" as
  REVIEW). Present in 0.4.0. Rehydration (step 87) also said `possible`.
- **A classic-store assumption in the contract**: the containerd store
  removes an image another is built on (no parent records); the classic
  store refuses (`TestDockerContractOnRealDocker`). Orca doesn't rely on
  the refusal: children always go first.

### Decisions (made with the user)

- On the containerd store, every tagged image is REVIEW, "origin unknown
  (containerd image store)"; rehydration says nothing is known. Classic
  store unchanged.
- Verify on Docker-in-Docker before tagging.

### Implemented

- `gc/analyze.go` `describeImage`: the containerd case before the digest
  one. `TestImageOriginByStore`; `TestOrphanedSubtreeCountedOnce` checks
  the containerd lower bound on SAFE+REVIEW (its images are REVIEW there).
- `layers.Index.NoteRehydration(images, containerdStore)`; the layers
  service now reads `Info` for it, the collector passes it.
  `TestNoteRehydration` covers the containerd case.
- `dockertest.Contract`: on the containerd store the parent goes first and
  the child still exists; on the classic store the refusal is checked as
  before.

### Tests

- Docker-in-Docker (containerd store, over TCP): the contract, the
  daemon cycle and levels, recover, the SAFE check pass. The two tests
  that check measured freed space fail over TCP (a remote daemon is not
  measured), and `TestExecutorEndToEndOnRealDocker` panics on the missing
  measurement, which stops the tests after it; they were run separately.
  The container, its volume and the `docker:dind` image were removed.
- Mutations: trusting the digest on the containerd store, and in
  rehydration: both caught.
- Local (classic store): gofmt, vet (also `-tags integration`),
  `go test -race ./...`, the integration suite (163.7 s); no `orca-it-*`
  left.

## Planning: Sprint 4.1, agentic skill (2026-12-25)

- New guide chapter `dev-staff/orca-developer-guide/07-a-sprint-4.1-agentic-skill.md`,
  rewriting `docs/claude-skill-proposal.md` for any harness that reads the
  open Agent Skills format (Claude Code, Codex, Cursor, Gemini CLI,
  Copilot, OpenCode…), not Claude Code only.
- Decisions it records: the skill lives in the Orca repository (not a
  branch), versioned with Orca; one harness-neutral `SKILL.md` plus thin
  per-harness adapters (Claude Code permissions/plugin, Codex
  `prefix_rule` rules, an AGENTS.md fallback); the agent never deletes.
- Facts measured for it: output sizes on the reference host
  (`orca plan --json` 849 KB, `plan --details` 112 KB, `plan` 2.3 KB,
  `metrics` 1.4 KB, `report --summary` 0.5 KB); `orca gc --plan` writes into
  the current directory, so the skill plans in a temporary one. Codex's
  skill paths and rules come from OpenAI's documentation; other harnesses'
  paths are marked "to verify".
- Planning only: no code. Steps 108.1–108.8 are not yet in
  `09-implementation-order.md`.

## v0.5.0 released; Sprint 4.1 scheduled (2026-12-25)

- The maintainer released v0.5.0: tag `v0.5.0` on `5da08fa`, which includes
  the containerd image store fix.
- `09-implementation-order.md`: new section "Sprint 4.1 — Agentic Skill
  (Steps 108.1–108.8)" between Sprint 4 and Sprint 5, and a row in the
  cross-reference table.
- Decided with the user: `install.sh` does not install the skill; recorded
  in the chapter (§3, step 108.5; the open question is closed).
