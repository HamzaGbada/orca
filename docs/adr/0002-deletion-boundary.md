# ADR 0002: The deletion boundary

**Status:** accepted (Sprint 3, 2026-12-22). Amends [ADR 0001](0001-package-layout.md):
the engine contract stays read-only, and deletion gets its own contract.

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
       RemoveImage(ctx context.Context, ref string) error
       RemoveContainer(ctx context.Context, containerID string) error
       RemoveVolume(ctx context.Context, name string) error
       RemoveBuildCache(ctx context.Context, id string) error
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
   - build cache: a prune filtered to the one record ID, never `All`, and
     the driver checks that the report removed only that record.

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
