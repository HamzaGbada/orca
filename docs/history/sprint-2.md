# Sprint 2: GC Planning & Analysis (2026-10-11)

Plan: internal sprint document `05-sprint-2-gc-planning.md` (not published).
Reference documentation: [docs/gc-planning.md](../gc-planning.md).

Orca still has **no deletion capability**. Everything below analyses an
inventory snapshot and prints a plan; `orca gc` without `--dry-run` refuses
to run.

This file says, point by point, what was implemented, where, and **how to
test it**. Commands assume a built binary:

```sh
cd ~/IdeaProjects/orca
go build -o orca ./cmd/orca      # a local build; installing: docs/install.md
```

All automated checks at once:

```sh
go vet ./... && go test -race ./...                 # 17 packages, no Docker needed
go test -tags integration ./tests/integration/      # against your local Docker
```

---

## 0. Prerequisite: per-layer sizes (new in the inventory)

**What.** Shared layers must be counted once, which needs each layer's size,
and the Docker API doesn't expose it. The inventory now sizes every layer
(`inventory.Layers[].Size`, `-1` = unknown) and records the source in
`inventory.LayerSizes`:

| Source | Code |
|---|---|
| `layerdb` (exact): reads `<root>/image/overlay2/layerdb/sha256/<chain>/size`; needs root, local daemon, classic store | `internal/extensions/layerstore`, `internal/drivers/filesystem/layerdb.go` |
| `inferred`: empty-layer DiffID = 0 bytes; image history mapped onto layers when unambiguous; per-image totals solved to a fixpoint. Never overwrites a known size; drops contradictions | `internal/modules/layers/sizes.go` (`InferSizes`) |
| new read-only Docker call: image history | `engine.ImageHistory`, `drivers/docker/resources.go` (allow-listed) |

History is fetched only when `layerdb` can't size every layer, so root runs
make no extra API calls.

**Measured on the reference host (non-root):** 245 of 775 layers sized
exactly, all consistent with Docker's image totals (92 images fully sized,
every sum equal to Docker's `Size`).

**Test.**
- `go test ./internal/modules/layers/ -run InferSizes -v`: empty layer,
  history mapping, ambiguous history skipped, fixpoint across images, known
  sizes trusted, never negative.
- `go test ./internal/modules/inventory/ -run 'Layer|Infers' -v`: layerdb
  used with **zero** history calls; a permission error falls back to
  inference.
- Manual: `./orca inventory | jq '.LayerSizes, ([.Layers[] | select(.Size >= 0)] | length)'`
  prints `"inferred"` and the number of sized layers. As root,
  `sudo ./orca inventory | jq .LayerSizes` should print `"layerdb"` with
  every layer sized (not run on the reference host, which has no root
  access in this environment).

---

## 1. GC roots

### 1.1 Absolute roots

| Item | Implementation (`internal/modules/gc/roots.go`) |
|---|---|
| Running containers | `RootRunning`: running, paused, restarting |
| Images of running containers, their layers, mounted volumes | reached by traversal from the container (mark phase) |
| `orca.gc.protected=true` | `RootLabel` on containers and images; volumes via the volume safety model (`RootVolumeProtection`) |
| (added) build cache in use / shared with images | `RootBuildInUse`, `RootBuildShared` |

**Test.** `go test ./internal/modules/gc/ -run 'AbsoluteRoots|MarkRunning' -v`.
Manual: `./orca explain <a running container> --why-not` shows
`KEPT … absolute root: container is running`.

### 1.2 Policy roots (operator-overridable)

| Item | Setting (`gc:` in config) | Default |
|---|---|---|
| Stopped containers within retention | `stopped_container_retention` | `7d` |
| Images tagged `latest` / protected tag patterns | `protected_tags` | `["*:latest"]` |
| Volumes (and all resources) of a project with an active retention policy | `project_retention` | `true` |
| Recent build cache lineage | `build_cache_retention` (kept records keep their parents) | `7d` |

Disable a category with `0`, `[]` or `false`.

**Deviation.** The plan says "the most-recently-built N layers of an active
build cache lineage". Orca keeps records **used within a time window**, plus
their parents (the lineage). A window is predictable and matches BuildKit's
own `keepDuration`; a count would keep stale records of rarely used builders.

**Test.** `go test ./internal/modules/gc/ -run 'PolicyRoots|ProjectRetention' -v`:
each category protects, each can be disabled, an elapsed retention no
longer protects, and an unreadable `com.orca.retention` value protects (fails
safe). Manual: compare `./orca plan` with a config containing
`gc: {protected_tags: []}`. The `*:latest` images move from PROTECTED to
SAFE/REVIEW (see §7).

### 1.3 Bind mounts are external

Bind-mount sources are never entered by the mark phase and always appear as
`EXTERNAL` ("host path").

**Test.** `go test ./internal/modules/gc/ -run BindMount -v` (mutation-checked:
letting the mark phase enter bind mounts makes it fail). Manual: the plan's
`EXTERNAL` section lists your bind mounts; `./orca explain /a/bind/source`
says "Orca never deletes it".

---

## 2. Mark phase

**What.** `internal/modules/gc/mark.go`: breadth-first transitive closure over
the Sprint 1 resource graph (container → image → layers, container → volumes,
image → parent image, layer → parent layer, cache → parent cache). Absolute
roots are traversed first, then policy roots. Each reached resource records
its root and predecessor, so `explain` can print the exact path. Per-type
results: every resource's status is SAFE/REVIEW (unmarked), kept (marked),
PROTECTED or EXTERNAL; layers and logs are marked or "freed with" candidates.

**Shared-layer awareness.** A layer is marked when *any* image containing it
is marked.

**Test.** `go test ./internal/modules/gc/ -run 'Mark|SharedLayer|MultiParent|Orphaned' -v`:
- running chain marked, unrelated image unmarked;
- the shared base layer stays marked while one image needs it;
- multi-parent (classic builder) chains: the parent must go after the child,
  and the whole chain is kept once the child is used;
- an orphaned subtree's shared base is counted once.

Mutation-checked: dropping image→layer edges makes 4 tests fail.

Manual: `./orca explain <a layer of a kept image> --why-not` prints the root
and the path, e.g. `image vrd-backend:latest ─contains→ layer 411a86676185`.

---

## 3. Reclaimability engine

**What.** `internal/modules/gc/reclaim.go`.

| Item | How |
|---|---|
| Per-image reclaimable | exclusive layers = Docker's `Size − SharedSize`, **exact without root** |
| Per-container | writable layer + logs (logs need root, otherwise "at least") |
| Per-volume, per-cache-entry | their size (shared cache records are roots) |
| Shared layers, never double-counted | layers shared only between candidate images are counted **once** in the plan totals, per class set (SAFE; SAFE + REVIEW) |
| Unknown layer sizes | lower bound: known sizes + non-overlapping per-image totals; marked "at least" |
| Never exceeds measured usage | `checkTotals` adds a `BUG:` warning if image reclaim > Docker's image total, or total reclaim > measured Docker usage |

**Test.** `go test ./internal/modules/gc/ -run 'SharedLayer|Orphaned|TotalsNeverExceed' -v`
(an exact case, a containerd-store lower bound, a corrupted inventory that
must raise `BUG:`). Live: `go test -tags integration ./tests/integration/ -run PlanInvariants -v`.

Manual cross-check with Docker:

```sh
./orca plan
docker system df
```

On the reference host, containers matched exactly (29 SAFE = 1.216 GB =
Docker's reclaimable; 5 more kept by the 7-day retention), and all 109
volumes were accounted for (68 SAFE + 33 REVIEW + 6 protected + 2 kept).
Image reclaim (SAFE + REVIEW, 70.4 GB) stayed below Docker's 102.6 GB
image total, and with tag protection off it was 96.6 GB, still below.

---

## 4. Candidate classification

**What.** `classify` in `internal/modules/gc/analyze.go`, a pure function of
(resource, roots, mark result, policy). Order: EXTERNAL → PROTECTED → kept →
REVIEW heuristics → SAFE.

| Item | Detail |
|---|---|
| Pure function | no I/O, no clock: ages come from the snapshot time |
| REVIEW heuristics | recent (`gc.review.recent`, 24h), large (`gc.review.large`, 10GB), locally built image (no registry digest), named/Compose volume, size unknown, ambiguous ownership (`com.orca.project` ≠ Compose project), depends on a REVIEW candidate |
| PROTECTED short-circuit | decided before anything else; never re-classified |
| EXTERNAL filtering | bind mounts; unused volumes with non-local drivers or host-directory binds |

**Fix found while testing.** A stopped container with an empty writable
layer and an unmeasured log (any non-root run) was wrongly sent to REVIEW
as "size unknown". The rule now looks only at each type's primary size; a
regression test covers it (`container:zero` in `TestReviewHeuristics`).

**Test.** `go test ./internal/modules/gc/ -run 'Protected|Review|External|Dependency' -v`.
Mutation-checked: removing the PROTECTED short-circuit makes 3 tests fail.

---

## 5. Candidate scoring

**What.** `score` in `analyze.go`; formula and defaults in
[gc-planning.md §6](../gc-planning.md#6-scoring). Weights come from
`gc.weights` in the config. **Efficiency** = reclaimable / risk.

| Item | How |
|---|---|
| Configurable weights | `gc.weights.{reclaim,age,activity,ambiguity}` |
| Eviction efficiency | `reclaimable_size / risk` (risk table in the docs) |
| Deterministic | no randomness, no clock; same input, same score |
| Never overrides a class | only orders candidates |

**Test.** `go test ./internal/modules/gc/ -run 'Scoring|Deterministic' -v`:
- larger, older and less active rank higher;
- a hand-computed breakdown (score 80 = 100 × (0.5 × 1 + 0.3 × 1));
- weights change order, never classes;
- a byte-identical plan across 20 shuffled input orders.

Manual: `./orca plan --details` (SCORE column) and `./orca explain <image>`
(`Score … (reclaim, age, project activity, ambiguity) · risk`).

---

## 6. Explainability

| Item | How |
|---|---|
| `Candidate.Reasons` | every entry has at least one reason; REVIEW reasons are prefixed "needs review:" |
| `orca explain <resource>` | resolves a container name/ID prefix, image tag/ID prefix, volume name, build cache or layer ID prefix, or bind path; prints class, reasons, score, dependencies and neighbours |
| `orca explain --why-not <resource>` | for kept resources: the root and the exact path; for protected/external: the rule; for candidates: "It IS a candidate, because…" |

**Test.** `go test ./internal/modules/gc/ -run 'Explain|Resolve|EveryCandidate' -v`.
Live: `TestPlanInvariants` explains every candidate on your host. Manual:

```sh
./orca explain postgres:17-alpine          # a SAFE image: reasons, score, layers
./orca explain vrd-backend:latest --why-not # PROTECTED by the *:latest pattern
./orca explain hr-agent_mariadb_data --why-not  # PROTECTED: mounted at /var/lib/mysql
./orca explain <12-char layer id> --why-not     # KEPT, with root and path
./orca explain 4f3                           # an ID prefix: one match → that resource;
                                             # several → an error listing them
```

---

## 7. GC plan

| Item | How |
|---|---|
| Generation | `gc.Analyze(inventory, policy)` → `Analysis.Plan` (`internal/modules/gc/analyze.go`) |
| Serialization | `orca plan --json` (`Plan.WriteJSON`); stable snake_case fields |
| Versioned format | `"format": "orca.plan/v1"`; `gc.ReadPlan` refuses unknown versions |
| Snapshot link | `inventory.snapshot`: hash of every resource's identity and state |
| Policy version | `policy.version`: hash of the effective GC policy |
| Diffing | `orca plan diff old.json new.json` (`gc.DiffPlans`), offline, no Docker needed |
| (for Sprint 3) | `resource_id`, `remove_first`, `daemon` (address, version, data root, driver) |

**Test.** `go test ./internal/modules/gc/ -run 'RoundTrip|DiffPlans' -v` and
`go test ./internal/controller/cli/ -run PlanDiff -v`. Manual:

```sh
./orca plan --json > plan-default.json
printf 'gc:\n  protected_tags: []\n' > /tmp/notags.yaml
./orca plan --json --config /tmp/notags.yaml > plan-notags.json
./orca plan diff plan-default.json plan-notags.json
#   "same Docker state, different policy: differences come from the policy"
#   + lines for the images *:latest no longer protects
./orca plan diff plan-default.json plan-default.json   # "No changes."
```

---

## 8. Dry-run reporting

| Item | How |
|---|---|
| `orca plan` / `orca gc --dry-run` | same report (§8 format: SAFE, REVIEW, PROTECTED, plus EXTERNAL and KEPT) |
| `--details` | every candidate: class, type, name, reclaim, score, main reason |
| `orca plan --json` | machine-readable plan |
| No mutation reachable | `tests/readonly_test.go` + `tests/architecture_test.go` |

The no-mutation guarantee is enforced by three tests:
1. `TestDockerDriverIsReadOnly`: the driver calls only allow-listed read-only
   Docker API methods (`ImageHistory` was added after review).
2. `TestEngineContractIsReadOnly`: the `engine.Engine` interface has exactly
   the reviewed read-only methods; adding one fails until it is reviewed.
3. `TestNoFilesystemMutation`: no source file writes, renames, removes or
   chmods files or runs programs, except `orca graph -o` (your output file)
   and `--open` (your browser). A planted `os.Remove` in the planner was
   caught.

**Test.**

```sh
go test ./tests/ -v
./orca gc                  # exit 2: "this version of orca cannot delete anything"
./orca gc --dry-run        # identical to ./orca plan
```

**Reference host, non-root** (2026-10-11): 718 entries.

| | |
|---|---|
| SAFE | 129 images 11.59 GB, 29 containers 1.216 GB, 68 volumes 4.672 GB, 260 build cache entries 10.08 GB, + 15.33 GB of layers shared between them, so **at least 42.89 GB** |
| SAFE + REVIEW | **at least 89.04 GB** |
| REVIEW | 2 images over 10 GB (40.35 GB), 5 locally built images, 33 named/Compose volumes |
| PROTECTED | 23 `*:latest` images, 5 recently stopped containers, 6 volumes, 142 recent build cache records |
| EXTERNAL | 10 bind mounts |

A plan takes about 10 s without root (212 history calls), less with root.

---

## Optional hands-on scenario

These commands change Docker (you run them, not Orca) to see each class,
then clean up. The comments are the **expected** results: this scenario was
not run during implementation, to leave your Docker state untouched.

```sh
docker volume create --label orca.gc.protected=true orca-demo-protected
docker volume create orca-demo-named
docker volume create --label orca.gc.temporary=true orca-demo-temp
docker run --name orca-demo-stopped alpine true
docker tag alpine orca-demo:latest

./orca explain orca-demo-protected --why-not   # PROTECTED: label orca.gc.protected
./orca explain orca-demo-named                 # REVIEW: named volume, may hold persistent data
./orca explain orca-demo-temp                  # REVIEW (created < 24h), then SAFE after 24h
./orca explain orca-demo-stopped --why-not     # PROTECTED: within the 7d stopped-container retention
./orca explain orca-demo:latest --why-not      # PROTECTED: tag matches "*:latest"

docker rm orca-demo-stopped
docker volume rm orca-demo-protected orca-demo-named orca-demo-temp
docker rmi orca-demo:latest
```

## Mutation checks

Five safety rules were broken on purpose; each time the suite failed:

| Mutation | Caught by |
|---|---|
| skip image→layer edges | TestMarkRunningContainerChain, TestSharedLayerStaysMarked, TestMultiParentChain, TestExplainAndWhyNot |
| enter bind mounts | TestBindMountsAreExternalAndNeverTraversed |
| remove PROTECTED short-circuit | TestAbsoluteRoots, TestProtectedIsNeverSafe, TestPolicyRootsAndOperatorOverrides |
| count exclusive layers again in totals | TestSharedLayerStaysMarked, TestMultiParentChain, TestOrphanedSubtreeCountedOnce |
| drop REVIEW propagation | TestDependencyPropagation |

(One check first reported "missed" because the mutated code didn't
compile; redone in a compiling form, it was caught.)

## Known limitations

- Without root, shared-layer totals and log sizes are lower bounds ("at
  least"). Run `sudo ./orca plan --config ~/.config/orca/config.yaml` for
  exact figures.
- With the containerd image store, layer sizes are unavailable. Per-image
  figures stay exact (Docker's `Size − SharedSize`), but layers shared
  between candidates are not counted.
- `orca report` (Sprint 1) estimates reclaim without policy roots, so its
  figure differs from `orca plan`'s, which is the policy-aware one.
- `--include-review` and interactive confirmation belong to Sprint 3's
  executor; the plan only labels what would need them.
