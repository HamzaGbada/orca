# Release preparation: v0.4.0 (2026-12-23)

Content: Sprint 3 so far ([sprint-3.md](sprint-3.md), Parts 1 to 9): policy
engine, deletion set and order, and the first deletion (`orca gc --plan`,
`--execute`, `--interactive`) with its audit log. **The first release that
can delete.** Minor version bump: new features and changed output
(`orca gc` needs a mode, scores changed), per `docs/releasing.md`. Previous
release: v0.3.0 (2026-12-05).

## Decisions (made with the user)

- Version **v0.4.0**, a normal release (not a release candidate first).
- `docs/deletion-strategy.md` (linked from the README), `docs/history/sprint-2.md`
  and `docs/history/sprint-3.md` are published with the release; the
  stale status lines of `deletion-strategy.md` were updated.

## Done

- `CHANGELOG.md`: the Unreleased section became `[0.4.0] - 2026-12-23`, with
  a new empty `[Unreleased]` above it; link references `[Unreleased]`
  (compare `v0.4.0...HEAD`) and `[0.4.0]`. A stray blank line that split the
  Added list was removed.
- `docs/deletion-strategy.md`: the banner ("Orca does not delete anything
  yet") and the statuses of strategies 10 to 16 now match the code
  (selection funnel, greedy selection, deletion order, check-delete-verify
  with the audit log, and the modes are done; stopping on measured free
  space, error policy, retries, recovery and safety levels are not), and
  the pipeline diagram. Nothing else in it was changed.

## Local checks (2026-12-23, Docker 29.2.1)

| Check | Result |
|---|---|
| `gofmt -l .` | clean |
| `go mod tidy -diff` | clean |
| `go vet ./...`, `go vet -tags integration ./tests/integration/`, `GOOS=darwin go vet ./...` | clean |
| `go test -race ./...` | 19 packages pass |
| `go test -tags integration ./tests/integration/` | 13 tests pass, including `TestRemoverOnRealDocker` and `TestExecutorEndToEndOnRealDocker` (they create and delete their own `orca-it-*` resources; none left afterwards) |
| Cross-compile linux/darwin × amd64/arm64 (`CGO_ENABLED=0 -trimpath`) | all four build |
| Release-like build (GoReleaser's ldflags, version stamped) | `orca version` → `orca 0.4.0`; `orca gc` exits 2 ("choose one of --dry-run, --interactive, --plan or --execute <file>"); `orca gc -h` lists the four modes; `orca plan` renders |
| `shellcheck`, `goreleaser --snapshot` | not run: tools not installed locally (CI runs both) |

Not run on the reference host: `orca gc --execute` of a plan of the real
host (a deletion command on real resources); covered by the CLI tests and
the real-Docker end-to-end test through the same wiring.

## Open before tagging

- **CI has not run on any of this yet**: 7 commits are unpushed, plus the
  uncommitted work. The new integration tests create, build (BuildKit) and
  delete throwaway resources on the GitHub runner's Docker for the first
  time; `ci` must be green on `master` before the tag.
- Files to commit with the release: everything modified, and the untracked
  `internal/drivers/jsonl/`, `internal/extensions/journal/`,
  `internal/modules/executor/audit.go`, `audit_test.go`,
  `docs/deletion-strategy.md`, `docs/history/sprint-2.md`,
  `docs/history/sprint-3.md` and this file.
- Untracked files to keep out of the release: `docs/deletion-stratgey-old.md`,
  `file.json`, `graph.html`, `generate_graph.py`, `how_locally.md`,
  `features_to_add.md`, `TODO.md`.
- GoReleaser's generated notes would list the commits "deletation priority"
  and "deletion strategy"; replace them with the CHANGELOG section after
  publishing.
- Known estimate inaccuracy, documented in sprint-3.md Part 7: for images
  built locally with BuildKit, the plan may overestimate what removing the
  image frees (its data is shared with a kept build cache record).
