# Release preparation: v0.6.0 (2026-12-31)

Content: Sprint 4, developer-aware GC ([sprint-4.md](sprint-4.md), steps
91 to 108): projects and their storage, retention per type and project,
budgets, the heat model, usage and telemetry, `orca history`,
`orca logs`, `orca recommend`, `orca cache`, volume types, `orca daemon`
limits and modes, its control socket and metrics per project. Also the
first part of Sprint 4.1 ([sprint-4.1.md](sprint-4.1.md), steps 108.1 to
108.4): the `docker-disk-cleanup` agent skill and the harness rules, as a
**preview**. Minor version bump: new features and changed output, per
`docs/releasing.md`. Previous release: v0.5.0 (2026-12-25).

## Decisions (made with the user)

- **v0.6.0 now, the skill as a preview.** The skill, `integrations/` and
  `tests/agents/` ship in the repository, tested in Claude Code and
  Codex. The CHANGELOG calls the skill a preview. The README doesn't
  promote it until packaging (step 108.5), and the Sprint 4.1 gate (step
  108.8) comes after.
- **The `@dependabot` PR #23 (moby client 0.5.1 → 0.6.4) after the
  release:** v0.6.0 ships on the client every integration test of the
  sprint ran on. Merge #23 right after, so it gets a full CI cycle before
  the next release. It built and passed every test in a scratch copy at
  step 107.

## Done

- `CHANGELOG.md`: the Unreleased section became `[0.6.0] - 2026-12-31`,
  with a new empty `[Unreleased]` above it. Link references:
  `[Unreleased]` compares `v0.6.0...HEAD`, plus `[0.6.0]`. The skill's
  entry is marked preview, and the agent scenarios (step 108.4) have
  their own entry.
- `skills/docker-disk-cleanup/references/commands.md`: "later releases"
  became "from 0.6.0" (the per-project metrics).

## Local checks (2026-12-31, Docker 29.2.1)

| Check | Result |
|---|---|
| `gofmt -l .`, `go mod tidy -diff` | clean |
| `go vet ./...`, `go vet -tags integration ./...`, `GOOS=darwin go vet ./...` | clean |
| `go test -race ./...` | 28 packages pass |
| `go test -tags integration ./tests/integration/` | pass (232 s). They create and delete their own `orca-it-*` resources; none were left afterwards |
| Cross-compile linux/darwin × amd64/arm64 (`CGO_ENABLED=0 -trimpath`, GoReleaser's ldflags) | all four build |
| The stamped binary, read-only | `orca version` → `orca 0.6.0 (commit 9193b3f)`; `orca gc` without a mode exits 2; `orca gc -h` lists its four modes; `orca plan`, `orca projects` and `orca metrics --json` (26 projects) render; `orca daemon status` without a daemon: "no orca daemon is running" |
| Agent scenarios (`tests/agents/`, step 108.4) | 10 of 10 pass in Claude Code 2.1.358 and in Codex 0.166.0 |
| `shellcheck`, `goreleaser --snapshot` | not run: neither tool is installed here (CI runs both) |

As at every release, `orca gc --execute` was not run on the reference
host's real resources. The CLI tests and the real-Docker end-to-end
integration tests cover it.

## Open before tagging

- Commit the release edits: `CHANGELOG.md`, `docs/history/sprint-4.1.md`,
  `docs/history/release-v0.6.0.md`, `integrations/README.md`,
  `skills/docker-disk-cleanup/references/commands.md`,
  `tests/agents/README.md`, `tests/agents/run.py`.
- Keep these untracked files out: `docs/claude-skill-proposal.md` (step
  108.5 removes it), `docs/deletion-stratgey-old.md`, `file.json`,
  `graph.html`, `generate_graph.py`, `how_locally.md`,
  `features_to_add.md`, `TODO.md`.
- `ci` must be green on `master` with that commit before the tag.
