# Contributing to Orca

## Setup

```sh
go build ./...
go vet ./...
go test ./...                                         # unit + architecture tests, no daemon needed
go test -tags integration ./tests/integration/        # compares Orca with the docker CLI on a live daemon
```

Code must be `gofmt`-formatted and pass `go vet`.

Tests that need a Docker without a daemon use the in-memory one,
`internal/drivers/docker/dockertest`: it implements `engine.Engine` and
`remover.Remover`, refuses what Docker refuses, and can fail on demand
(`Fail`, `Unavailable`). `dockertest.Contract` checks it against Docker
(`TestContract`, and `TestDockerContractOnRealDocker` in the integration
tests): a change to how it behaves goes with the contract, checked on a real
daemon. The integration tests create and remove only resources named
`orca-it-*`.

`internal/modules/executor/mockdocker_test.go` runs the executor on it, and
`tests/e2e_test.go` the whole CLI cycle (`bootstrap.Wire` with the
in-memory Docker, the confirmation typed through a pseudo-terminal,
`tests/ptytest`). `TestEndToEndCycleOnRealDocker` (integration) runs the
built binary through the same cycle on a live daemon, with the plan trimmed
to its own `orca-it-*` resources before `--execute`.

## Layout

See [ADR 0001](docs/adr/0001-package-layout.md) and
[ADR 0002](docs/adr/0002-deletion-boundary.md) (the deletion boundary).

```text
cmd/orca/               entry point
internal/bootstrap/     wires drivers into modules
internal/controller/    CLI: flags, rendering (no business rules)
internal/config/        YAML configuration file
internal/modules/       business capabilities (discovery, layers, storage)
internal/extensions/    interfaces + plain data types (no SDK imports)
internal/drivers/       implementations (docker, filesystem)
internal/shared/        cross-cutting definitions (labels)
tests/                  architecture and integration tests
```

Rules, enforced by `tests/architecture_test.go`:

1. Only `internal/drivers/docker` imports the Moby SDK, and only
   `internal/drivers/` may import `os/exec`, `net` or `net/http`
   (reviewed exception: `orca graph --open`'s URL opener), so nothing
   reaches Docker around the driver: no `docker` command, no raw socket.
   The driver has one file per resource type (`images.go`,
   `containers.go`, `volumes.go`, `networks.go`, `cache.go`), `client.go`
   for the connection, daemon info, events and disk usage, and `remove.go`
   for every removal.
2. Dependencies flow `controller → modules → extensions ← drivers`. Only
   `bootstrap` picks drivers. Modules never read the configuration file; they
   receive their policy types from `bootstrap`.
3. The Docker driver calls only allow-listed read-only API methods, except
   the four removals (`ImageRemove`, `ContainerRemove`, `VolumeRemove`,
   `BuildCachePrune`), allowed in `internal/drivers/docker/remove.go` only.
   Adding a method to either list is a design decision and must be justified
   in review.
4. Read-only outside the executor (`tests/readonly_test.go`): the
   `engine.Engine` contract only has reviewed read-only methods, and no code
   writes, renames or removes files or runs programs outside the reviewed
   exceptions (`orca graph -o`/`--open`, `orca gc --plan`'s plan file, the
   audit log's journal files and `orca daemon`'s metrics file in
   `internal/drivers/jsonl`).
5. Deletion has its own contract, `internal/extensions/remover`: four
   methods, each removing one named resource, never forced. Only the
   executor (`internal/modules/executor`), `bootstrap` and drivers may use
   it; no other module or controller may import it or call its methods.
   See [ADR 0002](docs/adr/0002-deletion-boundary.md).
6. The layer eviction contract, `internal/extensions/evictor`, is analysis
   only (`NOT_IMPLEMENTED`): no module, controller or `bootstrap` may use
   it. See [storage-future.md](docs/storage-future.md).

## Safety rules

These apply to every change:

1. Never delete running-container dependencies.
2. Never automatically delete bind-mounted host data.
3. Never manually delete arbitrary files from `/var/lib/docker`. Filesystem
   access is read-only, for measurement.
4. Never delete a shared layer without recomputing references.
5. Never assume an object's total size equals its reclaimable size.
6. Never assume an evicted layer can be recovered.
7. Never manipulate containerd content without understanding leases.
8. Always provide a dry-run mode.
9. Every deletion must have an explanation.
10. Every GC operation must be auditable.

Until Sprint 3, Orca has **no** deletion capability at all.

## Changes

- Record what each sprint implemented in `docs/history/`.
- User-visible changes go in `CHANGELOG.md`. Releases: `docs/releasing.md`.
- One logical change per commit, with a message explaining *why*.
- New behavior comes with tests. A bug fix starts with a test that reproduces it.
- Claims about Docker internals in `docs/` state whether they were observed,
  read in the Moby source, or come from reference documentation.
- By contributing you agree your work is licensed under the Apache License 2.0.
