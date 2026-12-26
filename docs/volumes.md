# Volume Safety Model

A volume is never garbage just because no container mounts it right now. It may
hold the only copy of a database. Orca therefore classifies every volume, and
only anonymous or explicitly temporary volumes can ever become GC candidates
(and only while `volumes.types` allows it).

Implementation: `internal/modules/volumes` (a pure function, fully unit-tested).
Shown by `orca volumes`, `orca report` and `orca inventory`.

## Kinds

| Kind | Detection |
|---|---|
| `anonymous` | label `com.docker.volume.anonymous` (Docker 23+), or a 64-hex-character name without a Compose label |
| `compose` | label `com.docker.compose.volume` (created by Docker Compose) |
| `external` | driver is not `local`, or a `local` volume bound to a host directory (`-o type=none -o o=bind -o device=<dir>`). The data is not in Docker-managed storage |
| `named` | any other volume |

## Types

Besides its kind (how it was created), every volume has a **type**, what its
data is for (guide 07 §4.1). A volume has the first type that applies:

| Type | Rule | Default policy (`volumes.types.<type>`) | Allowed |
|---|---|---|---|
| `persistent` | label `orca.gc.persistent` | `protect` | `protect` only |
| `external` | kind `external` (comes before `temporary`: a label can't make data outside Docker disposable) | `review` | `review`, `protect` |
| `temporary` | label `orca.gc.temporary` (an explicit true) | `candidate` | all |
| `anonymous` | kind `anonymous` | `candidate` | all |
| `named` | kinds `named` and `compose` | `review` | `review`, `protect` |
| `bind` | a bind mount: a host directory, not a Docker volume | none: never collected, only counted | — |

A policy says what an unused volume of the type becomes: `candidate` (a GC
candidate), `review` (it needs human review), or `protect` (protected, used
or not, on top of the protection rules below). For example
`volumes.types: {anonymous: review}` sends every unused anonymous volume to
REVIEW, and `{named: protect}` protects every named volume. A value outside
the allowed ones is a configuration error.

`orca volumes` shows the TYPE of each volume and, on stderr, totals per type
(count, size, referenced, protected, candidates, need review; bind mounts by
distinct host path). `orca report` lists the counts per type.

## States

Rules are checked in this order. The first match decides the state:

| State | Rule | Can be deleted later? |
|---|---|---|
| `protected` | any protection rule below matches (including a `protect` type policy) | never |
| `referenced` | mounted by at least one container, running **or stopped** | no, it's in use |
| `unreferenced` | unused `external` or `named` volume | only after human review |
| `unreferenced` | unused `temporary` or `anonymous` volume whose type policy is `review` | only after human review |
| `candidate` | unused `temporary` or `anonymous` volume whose type policy is `candidate` (the default) | yes, by policy |

Every classification carries **reasons**, one per matching rule (Safety Rule #9),
for example `mounted at protected path /var/lib/mysql`.

**GC roots:** a volume is a root when it is protected or mounted by a live
(running, paused, restarting) container (`Classification.Root`).

## Protection rules

A volume is `protected` when any of these match:

| Rule | Source |
|---|---|
| label `orca.gc.protected` | volume label; any value except an explicit false |
| label `orca.gc.persistent` | volume label; any value except an explicit false (the `persistent` type) |
| type policy `protect` | `volumes.types.<type>: protect` |
| label `com.orca.retention` set | a retention policy exists (evaluated in Sprint 3) |
| name matches a pattern | `volumes.protected_patterns` (glob, e.g. `*_production`) |
| project is protected | `volumes.protected_projects`, matched against `com.orca.project` or the Compose project |
| mounted at a protected path | a container mounts it at or below a `volumes.protected_paths` entry, e.g. `/var/lib/postgresql/data` under `/var/lib/postgresql` |
| stored at a protected path | its host mountpoint, or the host directory of a bind-backed volume, is under a protected path |

Paths are compared per component: `/var/lib/mysql2` is not under
`/var/lib/mysql`. Defaults are listed in `configs/example.yaml`.

Label values fail safe. A protective label with a mistyped value
(`orca.gc.protected=yes`) still protects, while `orca.gc.temporary=yes` does
**not** make a volume disposable. Only an explicit true value
(`true`, `1`, `t`…) does. Protection always wins over `temporary`.

## Observed on the reference host (2026-09-22)

85 volumes: 5 referenced, 4 protected, 45 candidates (all anonymous), and 31
unused named or Compose volumes that need review. Among those 31 are
`medical-saas_postgres-data`, `kafka-microservices_pgdata` and
`dicom-platform_postgres-data`: database volumes of stopped projects that the
model keeps out of the candidate set. `hr-agent_mariadb_data` and two anonymous
volumes are protected because stopped containers mount them at `/var/lib/mysql`
or `/var/lib/postgresql/data`.

## Known limitation

An anonymous volume left behind by a removed database container is a
`candidate`. Once its container is gone, Docker no longer records where it was
mounted, so path protection can't apply. `docker volume prune` treats the same
volumes as garbage by default. Sprint 2's REVIEW heuristics should look at
content indicators before any deletion is allowed.

## Sizes and usage

- **Size:** computed by the daemon (`docker system df -v`), without root; `-1`
  for non-local drivers.
- **Inodes:** a read-only walk of the mountpoint; needs root, `-1` otherwise.
  Only `orca volumes`, `orca inventory` and `orca report` count them;
  planning skips the walk (plans never use inode counts).
- **Last used:** the latest start/stop time of the containers mounting the
  volume, or now if one of them is live; or the last mount recorded by
  `orca daemon` when later (a container removed since: see
  [gc-planning.md §12](gc-planning.md#12-scheduled-gc-orca-daemon)).
  Filesystem access times are not used because they are unreliable under
  `relatime`/`noatime`.

## Recommendations (orca recommend)

Volumes protect data; `orca recommend` finds data that should be in one
and isn't. It reads each container's change list (the API behind
`docker diff`: read-only, no root; containers whose writable layer is known
to be empty are skipped) and reports:

| Recommendation | When | Recommended |
|---|---|---|
| this data appears persistent | the container added or modified paths under a data directory that no mount covers. Data directories: `/var/lib/postgresql`, `/var/lib/mysql`, `/var/lib/mongodb`, `/data/db`, `/var/lib/redis`, `/var/lib/rabbitmq`, `/usr/share/elasticsearch/data`, `/var/lib/clickhouse`, plus `volumes.protected_paths` | a named volume at the data directory |
| large files of its image were modified (copy-on-write) | the writable layer is at least `recommend.cow_file_large` (100MB), and files of the image the container modified are at least that size: OverlayFS copies a whole file into the writable layer on its first change | a volume or bind mount for mutable large data |
| large generated data detected | the writable layer is at least `recommend.writable_layer_large` (1GB) and at least its image's size | a bind mount or a dedicated volume for the directories it writes |

Each recommendation shows the directories with the most changed paths, or,
for copy-on-write, the copied-up files, largest first, with their size and
modification time. Deleted paths, mount points and the directories Docker
creates on the way to them don't count. For copy-on-write, Orca sizes up to
100 modified files per container through Docker's read-only stat call
(`HEAD /containers/{id}/archive`, no root; for a stopped container the
daemon mounts its filesystem for the call). The size shown is the copy in
the writable layer; the original's size in the image needs root and isn't
shown. When the container deleted files of its image, the recommendation
says how many: they still take space in the image, since a deletion in a
layer is only a whiteout marker (see storage-model.md §7). `orca report` shows how many containers have a large
writable layer (from sizes alone; it reads no change list).

Orca never moves data, and never will: changing where an application keeps
its data (the container's mounts, then a copy) is the application's
operation, not a storage GC's. The size is a snapshot, not growth over
time.
