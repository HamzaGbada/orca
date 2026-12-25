# ADR 0002: The deletion boundary

**Status:** accepted (Sprint 3, 2026-12-22); amended 2026-12-23 with the
Docker implementation (images by ID, build cache by `All` plus an ID
filter, the builder's reclaimed bytes; see "Amendment"), and 2026-12-25
(deleted layers, the in-memory Docker, the layer evictor). Amends
[ADR 0001](0001-package-layout.md): the engine contract stays read-only, and
deletion gets its own contract.

## Context

Up to Sprint 3 step 56, Orca cannot change Docker, and three tests prove it
statically for every command at once:

- `TestEngineContractIsReadOnly`: `engine.Engine` has a fixed list of
  reviewed, read-only methods.
- `TestDockerDriverIsReadOnly`: the Docker driver calls only allowlisted,
  read-only Moby methods.
- `TestNoFilesystemMutation`: no code writes or removes files, except two
  reviewed cases in `orca graph`.

Sprint 3 now needs `orca gc` to delete images, stopped containers, volumes
and build cache (S3-011 to S3-014). The guide's S3-024 asks for one
`DockerClient` interface mixing listing and removing, with a real and a
mock implementation.

Adding removal methods to `engine.Engine` would hand the power to delete to
every module that reads Docker: `plan`, `report`, `explain`, `graph`. A bug
or a future change in any of them could then delete something, and the
read-only guarantee of those commands would rest on review alone.

## Decision

1. **A separate deletion contract**, `internal/extensions/remover`:

   ```go
   type Remover interface {
       RemoveImage(ctx context.Context, imageID string) error
       RemoveContainer(ctx context.Context, containerID string) error
       RemoveVolume(ctx context.Context, name string) error
       RemoveBuildCache(ctx context.Context, id string) (int64, error)
   }
   ```

   Listing stays in `engine.Engine`, which remains read-only. This is the
   guide's `DockerClient` split in two: the read side Orca already has, and
   the write side.

2. **Each method removes one named resource, and never forces.** The
   engine's own refusals (an image used by a container, a running
   container, a mounted volume, a cache record in use) come back as errors
   and are never overridden. A resource already gone is `engine.ErrNotFound`
   (wrapped). The Docker implementation must keep Moby's safe options:
   - images: `Force: false`, `PruneChildren: false` (Moby sends `noprune=1`,
     so untagged parents the plan did not select are kept);
   - containers: `Force: false`, `RemoveVolumes: false` (anonymous volumes
     are left for the volume policy);
   - volumes: `Force: false`;
   - build cache: a prune filtered to the one record ID, with `All` (see the
     amendment), and the driver checks that the report removed only that
     record.

   There are no bulk or prune-everything methods. A new method fails
   `TestRemoverContract` until it is reviewed and listed there and here.

3. **Only the executor may reach it.** `TestOnlyExecutorUsesRemover`
   allows the contract's package to be imported only by:
   - `internal/modules/executor` (the policy-gated executor, from step 57),
   - `internal/bootstrap` (the composition root that wires it),
   - `internal/drivers/` (implementations).

   No other module and no controller may import it. Since a Go interface is
   satisfied structurally, the test also rejects any use of a method named
   like the contract's methods elsewhere, so a look-alike interface can't
   bypass the rule. `plan`, `report`, `explain` and `graph` therefore stay
   unable to delete, checked statically.

4. **The bootstrap creates a Remover only for a deleting run** of `orca gc`
   and passes it only to the executor. Every other command is wired with the
   read-only `Engine` alone.

5. **Mutating Moby calls stay confined.** When the Docker driver implements
   `Remover` (with step 61 on), the four mutating Moby calls (`ImageRemove`,
   `ContainerRemove`, `VolumeRemove`, `BuildCachePrune`) are allowed in one
   driver file only; `TestDockerDriverIsReadOnly` keeps rejecting them
   anywhere else in the driver, and any other mutating call everywhere.

## Consequences

- The read-only guarantee changes from "Orca cannot change Docker" to "only
  the executor can, through four single-resource methods", and remains
  enforced by tests rather than by review.
- The executor is tested against a fake `Remover` (S3-024's mock), without
  a daemon; its fake records every call, so tests can assert exactly what
  would have been deleted and in which order.
- The executor still owns every safety check: the plan's deletion order
  (`Plan.CheckOrder`), re-validation right before each removal (S3-009,
  S3-010), the audit log. The contract only guarantees that one call
  removes one resource, unforced.
- Not done by this decision: the Docker implementation, the fake, and the
  executor itself. They come with steps 57 to 63 and 82 to 84.

## Amendment (2026-12-23): the Docker implementation

Writing `internal/drivers/docker/remove.go` against Docker 29 changed three
details; the boundary itself is unchanged.

- **Images are removed by ID only.** A tag can move to another image
  between a check and the call, so `RemoveImage` never takes a name.
  Docker removes an ID tagged in one repository with all its tags, but
  wants force when the tags span several repositories. The driver then
  untags the references of all repositories but one, each only while it
  still names the image (checked right before the call; a digest
  reference can't move), and removes the ID. Untagging can't be undone,
  so before it the driver checks what would make Docker refuse the final
  removal (a container using the image, a child image), as Docker does
  itself for a single call. Every Docker answer is checked: if it reports
  deleting any image but this one, the removal is an error.
- **Build cache: `All` with the ID filter.** Without `All` the builder
  prunes only dangling records, so a candidate still referenced would never
  go. With it, the ID filter is what limits the prune to one record, and
  the report must list no other. The Moby client refuses daemons below API
  1.40, and prune filters exist since 1.39, so the filter is never ignored.
- **`RemoveBuildCache` returns the bytes the builder reports reclaimed**:
  the executor's measure of what a build cache removal freed. For the other
  types it measures the change of free space on the data root.

Mutating Moby calls are confined to `remove.go`:
`TestDockerDriverIsReadOnly` allows `ImageRemove`, `ContainerRemove`,
`VolumeRemove` and `BuildCachePrune` there, and nowhere else.

## Implementation note (2026-12-23): wiring into `orca gc`

Rule 4 as built: the bootstrap gives the CLI a factory,
`Services.NewExecutor`, called only by `orca gc --interactive` (after the
final confirmation) and `orca gc --execute` (before the prompt, so that a
bad plan file is refused first; `Run` only after the typed confirmation).
The CLI sees the
executor only as an interface with two methods, `Check` (refuse a plan
before anything is touched: no deletion set, a set failing
`Plan.CheckOrder`, another daemon, data root or storage driver) and `Run`;
it never holds the `Remover`, and `TestOnlyExecutorUsesRemover` still
rejects it there. The plan file records the daemon's ID (`daemon.id`) for
that check.

## Amendment (2026-12-25): deleted layers, and the in-memory Docker

- **Docker lists the layers it deletes.** On the classic image store,
  `ImageRemove` answers `Deleted:` for the image and for each of its layers
  no other image holds, by layer store ID (the OCI ChainID). The check of
  the 2026-12-23 amendment took those for other images, so removing such an
  image (a pulled one, typically: the images the tests built kept their
  layers in the build cache) failed although it took effect. The driver now
  accepts the image's own ChainIDs, computed from its `RootFS.Layers` read
  before the removal; any other ID is still an error. Observed on Docker
  29.2.1 (overlay2), with an imported image and a committed child of it.
- **The guide's `DockerClient` (S3-024) is the two contracts**:
  `engine.Engine` to read and `remover.Remover` to delete, kept apart as
  this ADR decided. `RealDockerClient` is `internal/drivers/docker.Client`;
  `MockDockerClient` is `internal/drivers/docker/dockertest.Docker`, an
  in-memory Docker implementing both, used only by tests (bootstrap never
  wires it). `dockertest.Contract` holds what Orca relies on (what the
  lists report, what a removal without force refuses, `ErrNotFound` once
  gone, the events): it runs against the in-memory Docker in the unit tests
  and against Docker in the integration tests, so the two can't drift
  apart. It is how the deleted-layers bug above was found.
- **Layer eviction is not deletion.** The guide's `LayerEvictor` (S3-026)
  is a third contract, `internal/extensions/evictor`, kept outside this
  boundary: its only implementation (`internal/drivers/docker.LayerEvictor`)
  holds no Docker client and answers `NOT_IMPLEMENTED`, and
  `TestNothingUsesTheLayerEvictor` lets no module, controller or
  `bootstrap` import it. Removing a single layer behind Docker's back is
  exactly what this ADR rules out; any real implementation is Sprint 5
  research and needs its own ADR ([storage-future.md](../storage-future.md)).
