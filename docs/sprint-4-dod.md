# Sprint 4 Definition of Done: gate (step 108)

Checked 2026-12-31 against the checklist closing
`07-sprint-4-developer-aware-gc.md`. Each item names the code and the tests
that show it; `docs/history/sprint-4.md` (Parts 1 to 17) has the decisions.
Unit tests run with `go test -race ./...`; integration tests
(`go test -tags integration ./tests/integration/`) run on a live Docker
29.2.1 (overlay2) and touch only `orca-it-*` resources.

Legend: **done**, **replaced** (done differently, by decision), **deferred**
(not done, by decision, with the reason).

## Checklist

| Item | Status | Evidence |
|---|---|---|
| Project labels, discovery, logical and physical accounting | done | `com.orca.project` and Compose projects (`project`), `project_accounting: physical \| logical \| shared-pool` (`accounting`), `orca projects`; `TestAccountModes`, `TestLogicalSplitAddsUp`, `TestAccountReclaimable`, `TestProjectsTable`, `TestProjectAccountingOnRealDocker` |
| Budgets, violations, fair-share priority (report-only; enforcement opt-in) | done | `projects.<name>.max_storage`, `orca projects --budgets`; plans reorder only with `gc.budget_priority: true`, within a class; `TestBudgetsAndPressure`, `TestProjectsBudgets`, `TestBudgetPriorityThroughTheCLI`. Automatic enforcement stays out, as the guide says |
| Per-resource and per-project retention, in Sprint 3's precedence order | done | `gc.<type>.retention`, `projects.<name>.<type>.retention` (within the retention bounds), image keep-latest, keep-tagged, keep-production; `TestRetentionOverrides`, `TestDeletionPrecedence`, `TestKeepLatest`, `TestImageRetention`, `TestProjectRetentionFromConfig`. The registry-aware recovery penalty works offline (Part 5: no registry calls; on the containerd store a tagged image scores as a possible local build) |
| Volume Recommendation Engine, full volume-type classification (no auto-migration) | done | `orca recommend` (writable-layer growth, persistent paths), `volumes.types.<type>` (named and external can never become candidates); `TestRecommend`, `TestRecommendOnRealDocker`, `TestTypesAndRules`, `TestVolumeTypeRules`, `TestValidateTypes`. Recommendations print commands; Orca runs none |
| Build cache lifecycle, category priority, per-project cache policy, on BuildKit's pruning | done, one part impossible | created/used/stale/dead, `gc.build_cache.priority` and `max_age.<category>`, `orca cache`; removal is BuildKit's prune filtered to one record ID; `TestCacheStages`, `TestCacheOrderInPlan`, `TestCacheMaxAge`, `TestRunSkipsBuildCacheInUse`, `TestCacheCommand`. No per-project cache policy: BuildKit records carry no project (Part 8) |
| Copy-on-Write diagnostics, whiteout-aware accounting, no whiteout manipulation | done | `orca recommend` copy-on-write kind (docker diff + stat through the API), deleted files counted per container; `TestCopyOnWrite`, `TestRecommendCopyOnWrite`; `TestNoFilesystemMutation` forbids mknod and overlay xattr calls anywhere |
| Container log growth, rotation recommendations, no blind active-log deletion | done | `orca logs`, the `In 30 days` row of `orca report`, generated daemon.json / Compose / `docker run` rotation; `TestAnalyze`, `TestAnalyzeMeasured`, `TestLogsCommand`, `TestLogsAndReportUseMeasuredGrowth`. Nothing truncates a log (`os.Truncate` is forbidden by `TestNoFilesystemMutation`) |
| Heat model (HOT/WARM/COLD/ICE) as scoring only | done | `gc.heat.*`, `gc.weights.heat`; `TestHeatTiers`, `TestHeatInPlan`, `TestHeatRegularUse`, `TestSprint4OrderOnlyRefinements` |
| Generational scan scheduling as scheduling only | **deferred** | Part 12: one global `docker system df` call is about 80% of a scan and has no per-resource variant, and SAFE needs the whole graph every cycle, so rescanning generations at different rates saves almost nothing and risks staler plans. The real per-resource cost (the volume inode walk) is skipped for planning (`TestCollectSkipInodes`). Moved to the future list (`docs/storage-future.md`) |
| Docker events feeding graph invalidation and telemetry | done, invalidation replaced | Events feed usage memory (`usage.json`), telemetry usage events and early disk checks (`TestUsageWatcherOnRealDocker`, `TestDaemonRecordsUsage`, `TestDaemonRecordsTelemetry`, `TestDaemonEarlyDiskCheck`). There is no cached graph to invalidate: each cycle builds a fresh one (Part 13), and a run replans when events show Docker changed (`TestRunReplansWhenDockerChanges`) |
| Telemetry store, fully optional | replaced | JSON lines files instead of SQLite (Part 14: about 4.7 MB more binary, and a Go version Orca doesn't use); off by default (`telemetry.enabled`), `orca history`; `TestParseTelemetry`, `TestRecordReadTrim`, `TestHistoryCommand`, `TestDaemonRecordsTelemetry` |
| `orca daemon`: scheduler, disk-pressure triggers, lock, daemon limits; Safety Level 1 by default | done | daily, weekly, interval, disk-pressure; `scheduler.max_objects`, `max_run_time`, `disk.min_free`; one cycle at a time and the run lock; control socket (`orca daemon status` / `run`); `TestParseScheduler` (level 1 and off by default), `TestDaemonNeedsTheOptIn`, `TestCycleLevel0OnlyLogs`, `TestCycleLevel2TakesReview`, `TestCycleMaxObjects`, `TestRunTakesTheRunLock`, `TestDaemonCyclesOneAtATime`, `TestDaemonLevelsOnRealDocker`, `TestDaemonSocketOnRealDocker` |
| Prometheus metrics on an opt-in, localhost-bound endpoint | replaced | No server, by the user's decision (Sprint 3, step 107): `orca metrics`, `metrics.txt`, and `GET /metrics` on the daemon's Unix socket (0600, no TCP port), in the Prometheus text format, with per-project and daemon metrics; `TestCompute`, `TestProjects`, `TestDaemonMetrics`, `TestServeAndAsk`, `TestDaemonControl` |
| Every automated path funnels through Sprint 2 classification and Sprint 3 policy, safety and execution | done | below |

## No new way around safety

**Who can delete.** Only `internal/modules/executor` calls the deletion
contract (`remover.Remover`), and bootstrap builds it in one place;
`TestOnlyExecutorUsesRemover` fails on any other importer or caller, and
`TestRemoverContract` on any new deletion method (one resource, never
forced). Its three callers: `orca gc --execute`, `orca gc --interactive`
(Sprint 3) and the daemon's cycle (Sprint 4).

**The daemon's path.** A scheduled cycle and one asked for through the
control socket (`orca daemon run`) run the same `scheduler.Cycle`:

1. a fresh `gc.Analyze` through `Services.GC`, with the configured policy
   (classification, roots, retention, deletion policy), as `orca plan`;
2. `Select` takes only eligible candidates: SAFE (REVIEW at level 2), with
   a deletion policy that doesn't skip them;
3. the cycle refuses the run if its deletion set holds a class the level
   doesn't allow (`TestLevelAllows`, `TestCycleDeletesNothing`); level 0
   deletes nothing;
4. the executor: the run lock, the audit log first, the daemon checked,
   and before each removal `Recheck` against a fresh analysis (no longer
   SAFE, recreated, now skipped by the deletion policy, or a new
   dependent: skipped), events watched mid-run (`TestRunChecksSafeBeforeRemoving`,
   `TestRecheckDetectsChanges`, `TestRunReplansWhenDockerChanges`).

The events subscriber, telemetry, `orca history`, `orca metrics`,
`GET /status` and `GET /metrics` only read Docker and write Orca's own files.

**Sprint 4's refinements** (`internal/modules/gc/sprint4_gate_test.go`):

- `TestSprint4OrderOnlyRefinements`: heat, budget priority and the cache's
  lifecycle and priority reorder candidates (checked: the order changes)
  and leave every class and deletion decision as it was, in the plan and
  in the analysis.
- `TestSprint4DeletesNothingNew`: keep-latest, a project's retention,
  stricter volume types and recorded usage, with the refinements, on top
  of the defaults: the deletion set only shrinks (checked: it does).
- `TestSprint4KeepsWhatClassificationKeeps`: the most aggressive settings
  (no global retention, the shortest per-category and per-project ones,
  volumes on, every refinement): nothing Sprint 2 keeps or protects (a
  running container and what it uses, a protected label, a `:latest` tag,
  production and external volumes, bind mounts) enters the deletion set.

Shorter per-category or per-project retentions make more deletable by
the user's choice, as a shorter global retention did in Sprint 3; they
never reach past classification.

Planted bypasses, each tied to a Sprint 4 setting, all caught: heat making
ICE resources SAFE; budget priority making candidates SAFE; cache
priority making records SAFE; project policies, a cache `max_age` or
keep-latest un-keeping reachable resources; aggressive settings dropping
EXTERNAL; used volumes no longer kept.

## Not done in Sprint 4 (by decision)

- Generational scan scheduling (above).
- Registry lookups: the recovery penalty stays offline (Part 5).
- Automatic budget enforcement (guide: opt-in later).
- Per-project build cache policy (BuildKit records carry no project).
- A TCP metrics endpoint; SQLite.

## Gate

Passed, with the exceptions above recorded. Orca now knows projects,
usage history and heat, and runs unattended, with every deletion still
decided by Sprint 2's classification and Sprint 3's policy and executor.
