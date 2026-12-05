# Release preparation: v0.3.0 (2026-12-05)

Content: Sprint 2, GC planning ([sprint-2.md](sprint-2.md)). This is the last
release that cannot delete anything; Sprint 3 adds deletion. Minor version
bump: new commands (`plan`, `plan diff`, `explain`), per `docs/releasing.md`.

## Done

- `CHANGELOG.md`: the Unreleased section became `[0.3.0] - 2026-12-05`, with
  a new empty `[Unreleased]` above it and the `[0.3.0]` link reference.
- `.goreleaser.yaml`: the release-notes footer linked `docs/install.md` on
  the `main` branch, which does not exist (the branch is `master`); it now
  links `blob/master`. The `install.sh` URL above it already used `master`.

## Local checks (2026-12-05, Docker 29.2.1)

| Check | Result |
|---|---|
| `gofmt -l .` | clean |
| `go mod tidy -diff` | clean |
| `go vet ./...`, `go vet -tags integration ./tests/integration/` | clean |
| `go test -race ./...` | 17 packages pass |
| `go test -tags integration ./tests/integration/` | 10 tests pass, including `TestPlanInvariants` |
| Release-like build (`CGO_ENABLED=0 -trimpath`, version stamped) | `orca version` → `orca 0.3.0`; `orca plan` renders; `orca gc` exits 2 ("cannot delete anything") |
| `shellcheck`, `goreleaser --snapshot` | not run: tools not installed locally (CI runs both) |

## Open before tagging

- GoReleaser's generated notes would list the commits "deletation start" and
  "FIX docs"; replace them with the CHANGELOG section after publishing.
- Untracked files to keep out of the release: `docs/deletion-stratgey-old.md`,
  `file.json`, `graph.html`, `generate_graph.py`, `how_locally.md`,
  `features_to_add.md`, `TODO.md`.
