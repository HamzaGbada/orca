# Storage beyond GC: design notes for Sprint 5

**Status:** design only. Sprint 3 leaves two things in code, and nothing
else: the layer eviction contract, answering `NOT_IMPLEMENTED`, and the
rehydration metadata of each layer. Everything below is for the
experimental storage-optimization work of Sprint 5, kept apart from the
garbage collector.

One rule holds throughout: **ordinary GC never touches `overlay2`**. Orca
removes whole resources through Docker's API (ADR 0002); anything that
works on single layers or moves Docker's data is a separate subsystem,
opt-in, with its own safety case.

## 1. Layer eviction (ORCA-S3-026)

The idea (06 §41): free a layer's disk space while images still list it,
for instance a large dependency layer a registry still holds, and fetch it
back when an image needs it.

In code: `internal/extensions/evictor.LayerEvictor`, with `CanEvict`,
`Evict` and `Restore`. Its one implementation,
`internal/drivers/docker.LayerEvictor`, holds no Docker client: `CanEvict`
answers `NOT_IMPLEMENTED` ("analysis only") and `Evict`/`Restore` return
`evictor.ErrNotImplemented`. Nothing wires it, and
`TestNothingUsesTheLayerEvictor` lets only drivers import the contract.

Why nothing more yet:

- A layer directory under `overlay2/` belongs to Docker's layer store, which
  counts references to it (images, containers' read-only stacks, BuildKit
  snapshots). Deleting it behind Docker's back corrupts every image and
  container above it; Docker has no API to drop a layer and keep the image.
- With the containerd image store, content and snapshots are held by
  leases and garbage-collected by containerd itself: eviction would have to
  go through containerd's API and leases, not the filesystem.
- Restoring needs the layer's compressed blob from a registry and the
  exact unpacking Docker did (the DiffID must match): see §2.

## 2. Rehydration metadata (ORCA-S3-027)

Every layer of the layer index (`orca layers --json`, `orca inventory`)
carries a `Rehydration` block:

| Field | Meaning |
|---|---|
| `repository` | a repository an image holding the layer was pulled from (its repository digest, without the digest); empty when every image holding it was built or loaded locally |
| `registry_available` | whether that registry still serves the layer: always `null` for now, since Orca makes no network calls |
| `possible` | a registry is known to have held the layer |

With the containerd image store all three say nothing is known: that
store gives local builds a repository digest too ([storage-model.md
§1](storage-model.md#1-which-image-store-is-in-use)).

The layer's identity is its ChainID and DiffID (already in the index).
What is **not** known locally, and would be needed to fetch a layer back:

- the compressed blob digest a registry addresses. Docker keeps the
  DiffID-to-blob mapping in its distribution metadata under the data root
  (`image/overlay2/distribution/`), readable only by root. **Observed** on
  the reference host (Docker 29.2.1, overlay2): permission denied for a
  normal user. A Sprint 5 design reads it through a privileged path or asks
  the registry for the image manifest.
- whether the registry still has the blob (it may have been deleted, or
  need credentials).

## 3. Registry abstraction (design)

A read-only contract, `internal/extensions/registry`, implemented by a
driver (`internal/drivers/registry`, the only kind of package
`TestOnlyDriversReachOut` lets open network connections):

- `Manifest(repository, digest)`: the image manifest, giving the blob
  digest and size of each layer;
- `HasBlob(repository, digest)`: whether the blob is still served (an HTTP
  HEAD);
- later, `Fetch(repository, digest)` for rehydration.

Constraints: opt-in and off by default (Orca works offline), credentials
from the user's Docker configuration, never part of the SAFE definition: a
registry answering "available" never makes a resource deletable, it only
fills `registry_available` and could lower a candidate's recovery cost in
the score.

## 4. Storage providers (design)

Where a layer's bytes may live (06 §43):

| Provider | Holds | Status |
|---|---|---|
| Local storage | Docker's data root | today: the only one |
| Remote registry | blobs Docker pulled | §3; read-only for Orca |
| Object storage | blobs Orca would upload itself | not planned before Sprint 5 results |
| Secondary disk | cold data on another filesystem | §5 |

A `StorageProvider` contract would only make sense together with a working
evictor (§1): until a layer can leave the data root safely, there is
nothing to place elsewhere. So no interface is defined yet.

## 5. Secondary disk: investigation

The question (06 §44): can cold Docker data go to another partition, and
hot data stay on the primary one?

**Observed** on the reference host: the data root `/var/lib/docker` is on
`/` (ext4, 288 GB, 95 % used), and a separate partition, `/home` (ext4,
383 GB), has room. This is the case the idea is about.

What Docker supports today:

1. **Moving the whole data root** (`data-root` in `daemon.json`, with the
   daemon stopped and the directory copied). All or nothing, manual, and it
   moves hot data too. Orca never moves Docker's storage; this stays a
   documented manual step.
2. **Volumes on another filesystem**: a `local` volume bound to a host
   directory (`docker volume create -o type=none -o o=bind -o device=/home/...`).
   Supported, per volume. Orca already classifies such a volume as
   `external` (its data is not in Docker-managed storage) and never deletes
   it ([volumes.md](volumes.md)).
3. **Per-layer placement** (hot layers on `/`, cold ones elsewhere): not
   supported. overlay2 keeps every layer under the data root; mounting
   lower layers from elsewhere is outside Docker's control and would break
   its accounting. It needs eviction and rehydration (§1, §2) first.

Conclusion for now: no migration in Orca. Possible next steps, in order:
recommend moving large, rarely used volumes to a bind-backed volume on a
roomier filesystem (Sprint 4's volume recommendation engine,
recommendation only), and revisit per-layer placement with the Sprint 5
eviction research.

## 6. Generational scanning (deferred from Sprint 4, step 102)

Scanning resources at different rates by age (generations) was measured
and deferred: on the reference host (about 1,500 resources) a scan takes
5.5 s, 4.5 s of it in `docker system df -v`, one global call with no
per-resource variant; listing and inspecting everything else takes under
0.1 s. And SAFE means nothing anywhere uses a resource, so every plan needs
the whole graph. Rescanning some resources less often would save little
and make plans staler. The per-resource cost that grows with data, the
volume inode walk, is already skipped for planning. Revisit if Docker
gains per-resource disk usage, or if hosts with far more resources show a
different profile ([sprint-4-dod.md](sprint-4-dod.md)).
