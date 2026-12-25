# Sprint 3 Definition of Done: gate (step 89)

Checked 2026-12-25 against the checklist closing
`06-sprint-3-policy-execution.md`. Each item names the code and the tests that
show it. Unit tests run with `go test -race ./...`; integration tests
(`go test -tags integration ./tests/integration/`) run on a live Docker 29.2.1
(overlay2, classic image store) and touch only `orca-it-*` resources.

Legend: **done**, **replaced** (done differently, by decision), **design
only** (a document, by decision; no code).

## Core GC

| Item | Status | Evidence |
|---|---|---|
| Policy engine | done | `gc.Policy`, `gc.Analyze`; `TestPolicyRootsAndOperatorOverrides`, `TestDeletionPolicyNeverChangesClass` |
| Configuration file | done | `internal/config` (unknown keys rejected, `--set`); `TestParse*`, `TestExampleFileIsValid` |
| Policy precedence | done | `gc/deletion.go`; `TestDeletionPrecedence`, `TestPolicyValidateConflicts` |
| Protection system | done | labels, tags, projects, paths; `TestProtectedIsNeverSafe`, `TestMockProtectedImages` |
| Project policies | done | `projects:` rules; `TestStrictProjectProtection`, `TestProjectRetentionFromConfig` |
| Candidate filtering | done | classes SAFE/REVIEW/PROTECTED/EXTERNAL; `TestReviewHeuristics`, `TestExternalVolume` |
| Candidate ranking | done | `gc/score.go`; `TestScoring`, `TestSafetyRanksEqualReclaim` |
| Disk-pressure mode | done | `disk.target`, `orca plan --free`, daemon `disk-pressure`; `TestSelectGreedyStopsAtTarget`, `TestCycleDiskPressure`, `TestRunDiskPressure` |
| Minimum-deletion algorithm | done | `gc.Select`; `TestSelectNothingNeeded`, `TestSelectMaxDeletionCountsSharedLayers`, `TestSelectDependencyUnit` |

## Execution

| Item | Status | Evidence |
|---|---|---|
| GC operation model | done | `executor.Operation`, state machine; `TestStateMachine` |
| Pre-deletion validation | done | `gc.Recheck`, `executor.Inspector`; `TestRecheckDetectsChanges`, `TestRunValidationError` |
| TOCTOU protection | done | the SAFE check right before each removal, events watched; `TestRunChecksSafeBeforeRemoving`, `TestRunReplansWhenDockerChanges`, `TestMockRaceConditions` |
| Dependency-aware deletion | done | `gc.DeletionOrder`; `TestDeletionOrderWaitsForEveryDependent`, `TestRunSkipsDependentsOfAFailure` |
| Image deletion | done | `TestMockImageDeletion`, `TestRemoverOnRealDocker`, `TestDockerContractOnRealDocker` |
| Stopped-container deletion | done | `TestMockContainerDeletion`, `TestRunRemovesOnlyStoppedContainers` |
| Conservative volume deletion | done | opt-in `gc.volumes.enabled`, REVIEW by default; `TestMockVolumeDeletion`, `TestClassify` |
| Build-cache deletion | done | `TestRunSkipsBuildCacheInUse`, `TestEndToEndCycleOnMockDocker` |
| Verification | done | `TestRunVerifiesRemoval`, `TestRunMeasuresFreed` |
| Retry mechanism | done | `gc.retry`; `TestRunRetriesATransientFailure`, `TestRunRetryIsValidatedAgain` |
| Partial failure handling | done | `gc.on_error`, `PARTIAL SUCCESS`; `TestRunErrorPolicy`, `TestMockPartialFailure` |
| Crash recovery | done | `orca recover`; `TestRecover*`, `TestRecoverOnRealDocker` |

## User interface

| Item | Status | Evidence |
|---|---|---|
| `scan` | done, mapped | `orca report` (and `orca inventory` as JSON); `TestReportRendering`, E2E tests |
| `candidates` | done, mapped | `orca plan --details`; `TestPlanShowsSelection` |
| `inspect` | done, mapped | `orca explain <resource> [--why-not]`; `TestExplainAndWhyNot` |
| `gc --dry-run` | done | `TestGCModes`, E2E tests |
| `gc --interactive` | done | `TestInteractive` |
| `gc --plan` | done | YAML plan file; `TestSavePlan`, `TestPlanYAML` |
| `gc --execute` | done | `TestGCExecute*`, `TestEndToEndCycleOnRealDocker` |
| GC reports | done | `executor.Report`; `TestRunReport`, E2E tests |
| Audit history | done | `gc-run-<time>.jsonl`, each line synced; `TestRunWritesTheAuditLog`, `checkAuditLog` in the integration tests |

The guide's `scan`, `candidates` and `inspect` are not added as aliases (a
decision of 2026-12-25): the commands above already do it, and the README
maps the names.

## Safety

| Item | Status | Evidence |
|---|---|---|
| Absolute GC roots | done | `TestAbsoluteRoots`, `TestMarkRunningContainerChain` |
| Protected labels | done | `orca.gc.protected`; `TestMockProtectedImages`, [labels.md](labels.md) |
| Protected projects | done | `protection: strict`; `TestStrictProjectProtection`, `TestClassifyProject` |
| Volume safety | done | [volumes.md](volumes.md); `TestClassify`, `TestBindMountsAreExternalAndNeverTraversed` |
| Race-condition protection | done | see TOCTOU; `TestMockRaceConditions`, `TestSafeOnRealDocker` |
| Execution confirmation | done | the warning and the typed `DELETE <size>` on a terminal; `TestGCDeletesOnlyFromATerminal`, `TestGCExecuteNeedsTheExactPhrase`, E2E through a pseudo-terminal |
| Mock Docker backend | done | `internal/drivers/docker/dockertest`; `TestContract` and `TestDockerContractOnRealDocker` |
| Integration tests | done | `tests/integration/`, 19 tests, including the full CLI cycle (`TestEndToEndCycleOnRealDocker`) |

Architecture tests keep the boundaries: `TestOnlyExecutorUsesRemover`,
`TestDockerDriverIsReadOnly`, `TestEngineContractIsReadOnly`,
`TestNoFilesystemMutation`, `TestOnlyDriversReachOut`,
`TestNothingUsesTheLayerEvictor`.

## Future architecture

| Item | Status | Evidence |
|---|---|---|
| Layer evictor interface | done | `internal/extensions/evictor`, `NOT_IMPLEMENTED`; `TestLayerEvictorIsAnalysisOnly` |
| Layer rehydration metadata | done | `layers.Layer.Rehydration`; `TestNoteRehydration` |
| Registry abstraction | design only | [storage-future.md §3](storage-future.md#3-registry-abstraction-design) |
| Storage-provider abstraction | design only | [storage-future.md §4](storage-future.md#4-storage-providers-design) |
| Secondary-storage investigation | design only | [storage-future.md §5](storage-future.md#5-secondary-disk-investigation), observed on the reference host |
| Metrics | done | `orca metrics`, the daemon's `metrics.txt`; `TestCompute`, `TestMetricsCommand`, `TestDaemonWritesMetrics` |
| Prometheus endpoint | replaced | no HTTP server, by decision (Orca stays light, nothing else to install): the same metrics in the Prometheus text format, from `orca metrics` and the daemon's file ([gc-planning.md §13](gc-planning.md#13-metrics)) |

## Known gaps

- The reference host uses the classic image store. The containerd store is
  exercised by CI (GitHub's runners use it) and was checked on Docker
  29.10.2 in Docker-in-Docker: it found that local builds get a repository
  digest there (fixed in v0.5.0: tagged images are REVIEW on that store).
  The integration tests assume a local daemon: over TCP the two that check
  measured freed space fail, and one panics on the missing measurement.
- In `TestEndToEndCycleOnRealDocker` the build cache records of the test's
  own build were not in the deletion set (retention is set to 0 there), so
  the real E2E deleted an image, a container and a volume, but no build
  cache. Most likely Docker marks them `Shared` with the test's image, a
  root that protects them while the image exists (`RootBuildShared`); not
  confirmed. Build cache removal on real Docker is covered by
  `TestRemoverOnRealDocker`, and the whole cycle including build cache by
  `TestEndToEndCycleOnMockDocker`.
- v0.4.0 has the image removal bug ("Docker also deleted image ..."),
  fixed in v0.5.0.
