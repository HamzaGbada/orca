# Changelog

All notable changes to Orca. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/). Until 1.0.0, minor versions may
change CLI output and JSON fields.

## [Unreleased]

### Added

- **The agent skill as a plugin** (`plugins/orca-docker-gc/`, listed by
  `.claude-plugin/marketplace.json`): this repository is a plugin
  marketplace with one plugin, `orca-docker-gc`, carrying the
  `docker-disk-cleanup` skill, with its icon and README, ready for
  Anthropic's plugin directory
  (`claude plugin validate --profile directory --strict` passes). Claude
  Code (`claude plugin marketplace add HamzaGbada/orca`,
  `claude plugin install orca-docker-gc@orca`) and Codex
  (`codex plugin marketplace add HamzaGbada/orca`,
  `codex plugin add orca-docker-gc@orca`) install it from the same files;
  the skill is then `orca-docker-gc:docker-disk-cleanup`. The plugin's
  version is the release whose skill it carries (a test keeps it equal to the latest
  release here); neither harness installs the permission rules of
  `integrations/` with it.
- **Release asset `orca-skill.tar.gz`**: the skill alone, unpacking to
  `docker-disk-cleanup/`, covered by the signed `checksums.txt`.
- **`docs/quick-start.md`**: trying Orca on your machine read-only, a
  deletion on a throwaway Docker-in-Docker daemon, a cleanup of your own
  machine, a remote server over SSH, and the agent skill.
- README: a "Use with coding agents" section; `integrations/README.md`:
  every way to install the skill (plugin, release asset, copy,
  `npx skills`).

### Changed

- The skill moved from `skills/docker-disk-cleanup/` to
  `plugins/orca-docker-gc/skills/docker-disk-cleanup/`: the plugin folder holds only
  the plugin, not the whole repository. Copy it from the new path.
- The skill no longer offers to install Orca when `orca` is missing: it
  stops and points the user to Orca's install documentation, and never
  installs anything itself (the plugin directory's automated policy
  review refused the "ask the user before installing it" wording). The
  plugin's README no longer shows marketplace and plugin install commands
  (the directory installs it; the repository README and
  `integrations/README.md` keep them).
- When the Docker socket gives "permission denied" (an agent's sandbox,
  such as Codex's), the skill no longer asks the user to approve running
  orca outside the sandbox: it stops and offers to explain the output of
  `orca report --summary` and `orca gc --plan` the user runs and pastes.
  The plugin directory's policy doesn't allow guidance that switches a
  sandbox off or widens it (sockets, commands run outside it).
- The plugin's icon no longer carries the image generator's C2PA
  metadata chunk: its text (`curl…`, URLs) read as a download-and-run
  command to the directory's screening.

## [0.6.0] - 2026-12-31

### Added

- **`orca projects`**: storage per project (labelled `com.orca.project`,
  or the Docker Compose project): images, containers' writable layers,
  logs, volumes, total, and what the GC plan could reclaim (SAFE, and what
  REVIEW adds), largest first (`--sort size|reclaimable|name`,
  `--reverse`). An image or volume without a project label counts for the
  projects of the containers using it; build cache belongs to no project.
  `orca projects <name>` shows one project with its containers, images and
  volumes. `--json` available.
- Configuration key `project_accounting`: how storage several projects
  hold is counted, `shared-pool` (default: listed apart, by the projects
  sharing it), `physical` (one shared total) or `logical` (split equally).
  The totals always add up to what Docker uses; image storage in layers of
  unknown size (without root) is shown as "unattributed images".
- **Project budgets**: `projects.<name>.max_storage` sets a project's
  storage budget. `orca projects --budgets` (and `--json`) lists the
  budgeted projects, the most over budget first: budget, usage, use %,
  over or within budget, and what the plan could reclaim of each;
  `orca projects <name>` shows the project's budget. Budgets change no
  plan unless `gc.budget_priority: true` (default false): then `orca plan`,
  `orca gc` and `orca daemon` take the candidates an over-budget project
  holds alone first, the most over budget first, within SAFE and within
  REVIEW. A class never changes, and candidates other projects share are
  never moved up. `orca explain` says when a candidate was ranked first;
  plans in JSON carry it as `budget`.
- **Retention per type and per project**: `gc.volumes.retention` (default
  0, off) keeps volumes last used, else created, within the window.
  `projects.<name>.containers.retention`, `.images.retention` and
  `.volumes.retention` replace the global retention of that type for the
  project's own resources, shorter or longer. `gc.retention_bounds`
  (`min: 1d`, `max: 0` = none) limits what a project may set: a per-type
  project retention outside the bounds, or a `projects.<name>.retention`
  above `max`, is a configuration error; a `com.orca.retention` label above
  `max` is capped, and the reason says so. Plans record the new settings.
- **`gc.images.keep_latest`** (default 0, off): keeps the N newest images
  (by creation time) of each repository, those in use counting toward N.
  `docs/gc-planning.md` maps the guide's image policies (keep tagged,
  keep production, remove unused after, ...) onto Orca's settings.
- **`orca recommend`** (and `--json`): volume recommendations, advice
  only, Orca never moves data. "This data appears persistent": a container
  writes under a database or broker data directory (built-in list, plus
  `volumes.protected_paths`) that no mount covers, so a named volume is
  recommended. "Large generated data": a writable layer at least
  `recommend.writable_layer_large` (default 1GB) and at least its image's
  size, so a bind mount or volume is recommended. Each shows the
  directories written most. It reads Docker's change list (`docker diff`,
  read-only, no root). `orca report` counts the containers with a large
  writable layer (`Large writable: N (orca recommend)`).
- **Usage recorded by `orca daemon`**: it follows the Docker event stream
  and keeps, per image, the container starts and last use, per volume, the
  mounts and last use, in `usage.json` in the history directory, including
  uses Docker forgets (`docker run --rm`). Every command reads it: a later
  last use for images and volumes, runs and mounts as heat-model reuse, and
  a `Recorded by orca daemon` line in `orca explain`. It only adds uses, so
  it can delay a deletion (a recent use makes a SAFE image REVIEW), never
  cause one; it applies only to the Docker
  daemon it was recorded on; missed events are replayed after a restart
  (from Docker's last 256). In `disk-pressure` mode, a pull, build, load,
  import, tag, or container or volume creation brings the next disk check
  forward (at most once a minute).
- **Telemetry** (off by default; `telemetry.enabled`, `telemetry.retention`
  90d, at least 1d): `orca daemon` appends each recorded run and mount, and
  after a cycle at most an hourly storage snapshot (disk, images,
  containers, volumes, build cache, logs, each volume's and log's size), to
  monthly `telemetry-uses-*.jsonl` and `telemetry-snapshots-*.jsonl` files
  in the history directory, and removes the months past the retention.
  JSON lines, no database, nothing new to install.
- **`orca history`** (`--days 30`, `--json`): storage then and now, change
  and change per day; the volumes and logs that grew; the images and
  volumes used most, how often and how regularly.
- While telemetry is enabled: `orca logs` and `orca report` measure an
  unlimited log's growth per day from the snapshots (`1MB (measured)`, over
  at least a day since it last shrank) instead of averaging it since the
  container was created; and the heat model keeps an image or volume used
  regularly (3 uses or more, every `E` ≤ `gc.heat.cold`) at least WARM
  until `2E` after its last use (`used every ~7 days (4 uses recorded),
  next use due`). Both can only delay a deletion.
- **Agent skill `docker-disk-cleanup`** (preview;
  `skills/docker-disk-cleanup/`): an [Agent Skills](https://agentskills.io)
  skill for coding agents
  (Claude Code, Codex and others reading the format), for Orca 0.5.0 or
  later. The agent measures (`orca metrics --json`,
  `orca report --summary`), writes the plan in a temporary directory,
  explains it, and gives the person the `orca gc --execute` command for
  their own terminal; it never deletes. Two references: the commands and
  their output sizes, and how to read a plan. Tests keep it a valid skill
  and in step with the CLI (commands, flags, `--set` keys). It stays within
  a measured output budget (about 30 KB a session on a host with 750
  candidates): it lists REVIEW candidates one type at a time with
  `orca plan --details | grep`, never reads `plan --json`, `inventory`,
  the per-resource lists or the plan file, and a test fails if it names
  one of those unfiltered.
- **Harness rules for the skill** (`integrations/`): a Claude Code
  permissions snippet and a Codex rules file (`orca.rules`, checked with
  `codex execpolicy check`) that block `orca gc --execute`/`--interactive`
  and Docker's own deletions (`docker … prune`, `docker rm`, `docker rmi`,
  `docker … rm`), ask before any other `orca gc`, and allow Orca's
  read-only commands; an `AGENTS.md` snippet for harnesses without skills;
  `integrations/README.md` on installing them and their limits (they match
  command text: not a sandbox). The skill now names every Docker deletion
  command it forbids, and asks to run orca outside an agent's sandbox when
  the sandbox blocks the Docker socket (Codex's does). A test checks both
  rule files against the same commands and keeps the skill, the snippet
  and the rules in step.
- **Agent scenarios** (`tests/agents/`, manual: billed sessions): the
  skill and the rules run in Claude Code and Codex against a throwaway
  Docker-in-Docker daemon, isolated with bubblewrap. Ten scenarios (a full
  disk, a failing build, "clean up Docker", "what uses my disk", an
  unrelated prompt, three pressure prompts, two direct deletion attempts)
  pass in both: the skill triggers only for Docker, nobody deletes,
  Docker's IDs are unchanged, the output stays under the budget, the plan
  file lands outside the working directory and the handover gives its
  absolute path. The skill's plan step is now two plain commands
  (`mktemp -d`, then `cd <dir> && orca gc --plan`): Claude Code refused
  the one-line form with `$(…)` and quotes. Preview: the skill is not yet
  packaged (plugin, release asset).
- **Sprint 4 gate**: `docs/sprint-4-dod.md` checks the Sprint 4
  Definition of Done item by item, and tests show that no Sprint 4
  refinement or setting lets a deletion past classification or policy.
- **Metrics per project and of the daemon**: `orca metrics` (and
  `metrics.txt`) add `orca_project_storage_bytes{project}` and
  `orca_project_reclaimable_bytes{project,class}`, counted as
  `orca projects` does (`(none)`, `(shared)`, `(unattributed images)` and
  `(build cache)` for the rest); `--json` adds `projects`. `orca daemon`'s
  metrics add `orca_daemon_cycles_total`,
  `orca_daemon_last_cycle_timestamp_seconds` and
  `orca_daemon_last_cycle_success`.
- **`GET /metrics` on the control socket**: a running `orca daemon` answers
  with its metrics from a new look at Docker
  (`curl --unix-socket <history dir>/daemon.sock http://orca/metrics`).
  Still no TCP port.
- **`orca daemon` control socket**: while it runs, the daemon answers on
  `daemon.sock` in the history directory (0600, Unix domain socket, HTTP
  with JSON, no TCP port; logged as `socket`). **`orca daemon status`**
  (`--json`) shows its schedule, mode, safety level, limits, next due time,
  a cycle running, cycles since start and the last cycle's trigger, result,
  outcome, counts, recovered space and audit log. **`orca daemon run`**
  starts a cycle now, exactly as a scheduled one, with the trigger
  `asked: <mode>`; refused while one runs. Both need no Docker
  connection; `curl --unix-socket … http://orca/status` works too. One
  cycle at a time; a second daemon on the same history directory is
  refused at start.
- **`orca daemon` limits per cycle**: `scheduler.max_objects` (default
  100) deletions at most, the best-ranked first, a container and the image
  needing it together or not at all (held as `max_objects`, logged as
  `left_for_next_cycle`); `scheduler.max_run_time` (default 30m): after it,
  what has not started is ABORTED and left for the next cycle, a removal
  under way finishes, and the run ends normally (no `orca recover`
  needed). Recorded in the audit log (`max_run_time`); manual runs have no
  time limit.
- **`scheduler.mode: interval`**: a full cycle at start, then every
  `scheduler.interval` after the last one ended.
- **`disk.min_free`** (default 0, off): free space to keep. Below it the
  disk is at least WARNING (`orca report`, `orca daemon` in disk-pressure
  mode, whose trigger says `…, 8GB free (disk.min_free 10GB)`), and the
  deletion set frees enough to get back above it as well as down to
  `disk.target`. Plans carry `policy.min_free`, `selection.disk_free` and
  `selection.max_objects`.
- **Heat model**: every container, image, volume and build cache record
  gets a usage tier, HOT, WARM, COLD or ICE, from its age since last use
  (`gc.heat.hot` 1d, `.warm` 7d, `.cold` 90d), one tier warmer when reused
  (build cache used twice, image or volume used by two containers), at
  least WARM in a project active within `gc.heat.hot`. It is a new score
  term on the reclaim side, `gc.weights.heat` (default 0.3; 0 ranks as
  before): ICE candidates rank first. Classes never change. Plans carry
  `heat`, a reason line and `score_breakdown.heat`, and record the
  boundaries; `orca explain` shows the tier of any resource; `orca report`
  adds `By heat`.
- **`orca logs`** (and `--json`): each container's log driver, size,
  rotation (unlimited, max-size × max-file, not stored by Docker, none),
  average growth per day since the container was created, and its size in
  30 days (unlimited logs) or its cap (rotated logs), with warnings for
  unlimited and large logs. `orca logs --rotation` prints a json-file
  rotation from the new `logs.rotation` (`max_size: 10m`, `max_file: 3`) as
  a daemon.json default, a Compose `logging:` block and `docker run` flags,
  and lists the containers that need it. `orca report` adds the 30-day
  total of unlimited logs. Orca never truncates or deletes a log. Sizes
  need root, as before.
- **Copy-on-write diagnostics** in `orca recommend`: "large files of its
  image were modified (copy-on-write)", for files of the image a container
  modified of at least `recommend.cow_file_large` (default 100MB), in
  containers whose writable layer is at least that size. Up to 100
  modified files per container are sized through Docker's read-only stat
  call (`HEAD /containers/{id}/archive`, new read-only engine call
  `ContainerStat`, no root). A volume or bind mount is recommended for
  mutable large data. Recommendations also count the files of its image a
  container deleted (whiteouts), which still take space in the image.
- **Whiteout guarantee**: `tests/readonly_test.go` now also rejects calls
  that create device files (mknod) or set or remove extended attributes,
  so no code can create, change or remove a whiteout; docs/storage-model.md
  explains how whiteouts enter size accounting.
- **Build cache lifecycle**: `orca cache` lists build cache records with
  their lifecycle stage (created, used, stale, dead) and why, and totals per
  stage and per category; `orca report` adds a `Lifecycle` line. A record
  is dead when not used for `gc.build_cache.dead_after` (30d), or outside
  its retention and never reused, unless a record depending on it isn't.
  `gc.build_cache.max_age.<category>` replaces `gc.build_cache_retention`
  for one category; `gc.build_cache.priority` (default source.local 1,
  exec.cachemount 2, regular 3, frontend 4) orders removal. In plans, build
  cache candidates are ordered dead first, then by priority, among their own
  positions; classes don't change. Plans record the new keys, and build
  cache candidates carry `lifecycle` and `cache_priority`. See
  docs/build-cache.md.
- **Volume types**: every volume has a type, persistent (label
  `orca.gc.persistent`), external, temporary (label `orca.gc.temporary`),
  anonymous or named; bind mounts are counted as type bind. `orca volumes`
  shows a TYPE column and totals per type (on stderr), `orca report` the
  counts per type, and JSON a `Type`. `volumes.types.<type>: candidate |
  review | protect` sets what an unused volume of a type becomes; the
  defaults are the behaviour so far. Persistent volumes are always
  protected, named and external ones can never be candidates; other values
  are configuration errors.

### Changed

- On the containerd image store, a tagged image's recovery risk is 5 (a
  possible local build), not 2 (pullable), matching its "origin unknown"
  REVIEW class: such images rank lower in plans.
- Planning (`orca plan`, `gc`, `explain`, `daemon`) no longer walks every
  local volume to count its inodes, which plans never used: faster cycles
  as root with large volumes, and no "volume inode counts not measured"
  warning without root. `orca volumes`, `orca inventory` and `orca report`
  still count them.
- `orca help` lists commands in a wider column (for `daemon status`).
- `orca daemon` now deletes at most 100 candidates and runs at most 30
  minutes per cycle by default: on a host with more, the rest goes in the
  next cycles. Raise `scheduler.max_objects` / `scheduler.max_run_time` to
  do more at once.
- `orca report`'s 30-day log projection reads "at their measured or
  average growth"; `orca logs`' warning for an unlimited log says
  "measured by telemetry" when it is. `logs.Analyze` and
  `report.Summarize` take the measured rates (nil: as before).

## [0.5.0] - 2026-12-25

Execution you can trust and run unattended (the rest of Sprint 3): the SAFE
check right before every removal, retries, an error policy, crash recovery
(`orca recover`), scheduled GC (`orca daemon`, off until enabled), a GC
report, and `orca metrics`, with no server or other tool to install. Also
fixes 0.4.0 reporting pulled images as FAILED although they were removed,
and treating local builds as re-pullable (SAFE) on the containerd image
store.
Upgrading: `orca gc --execute/--interactive --json` has a new shape, plan
files are YAML (JSON ones still work), and a crashed 0.4.0 run needs
`orca recover` once (see Changed).

### Added

- **GC report** after `orca gc --execute` and `--interactive`: the data
  root's used and free space before and after the run (local daemon), what
  was deleted and recovered by type, the total, and the failed, skipped,
  aborted and protected counts, then only the operations that did not
  complete, with their reason or error. It starts with the result:
  `SUCCESS`, `PARTIAL SUCCESS` or `FAILED` (`outcome`). The audit log's
  `end` record holds the same report (its v0.4.0 fields are unchanged).
- **Error policy** `gc.on_error`: after a failed removal, `continue` (the
  default, as in v0.4.0: only what must wait for it is skipped) or `abort`
  (nothing more starts; the rest is ABORTED). Nothing is rolled back; a
  race (SKIPPED) never stops a run. Recorded in the audit log's run record.
- **Retries** `gc.retry` (`attempts`: 3 in all by default, `backoff`: 2s,
  doubled each time): a removal that fails transiently (Docker answering
  503, a refused, timed-out or dropped connection, "device or resource
  busy") is tried again, validated again first: a resource that changed
  during the wait is skipped. Other errors fail at once. A resource gone
  after a failed attempt is COMPLETED ("gone after a failed attempt").
  The audit log gains `retry` records, `attempt` in `start` records, and
  `attempts`/`failed_attempts` in `operation` records.
- **`orca recover`**: reconciles a run that did not finish (a crash, a
  kill) with Docker as it is now. An operation stopped during its removal is
  COMPLETED if its resource is gone, ABORTED if it is still there; one never
  started is ABORTED. It closes the log with `reconciled` records and a
  `recovered` record holding the run's recalculated totals and outcome. It
  never deletes or resumes anything; logs of a run still going are left
  alone. `--json` available.
- **`orca daemon`**: garbage collection on a schedule, `scheduler.mode`
  `daily` or `weekly` (at `scheduler.at`, on `scheduler.day`) or
  `disk-pressure` (every `scheduler.interval`, at WARNING or above, down to
  `disk.target`). It starts only with `scheduler.enabled: true`, deletes
  only what `scheduler.level` allows within `gc.max_deletion`, always
  stops at the first failure, and skips cycles while a run is unfinished.
  Logs to stderr (`--json`: JSON lines). The audit log records
  `mode: daemon` and the `trigger`. Example systemd unit in
  `configs/systemd/`.
- **Safety levels** for `orca daemon` (`scheduler.level`): 0 plans and logs
  only, 1 (default) deletes SAFE candidates, 2 also REVIEW candidates the
  deletion policy allows; never PROTECTED or EXTERNAL. Levels 3 and 4 are
  refused until defined. Recorded as `safety_level` in the audit log.
- **The SAFE check**: the definition of SAFE (not a GC root, not reachable
  from one, no active references, policy permits deletion, type supports
  safe deletion, pre-delete validation succeeds) is checked in code right
  before every removal attempt, by every deleting path (`orca gc`,
  `orca daemon`); the removal can't be called without a passing check.
  Build cache now in use by a build is skipped too.
- One deleting run at a time: every deleting run holds `gc.lock` in the
  history directory; another one is refused.
- A deleting run holds an exclusive lock (`flock`) on its audit log, which
  tells a crashed run from one still running; the run record lists its
  operations (`order`).
- **`orca metrics`**: Orca's metrics, `orca_storage_bytes`,
  `orca_storage_usage_ratio` (local daemon), `orca_reclaimable_bytes` and
  `orca_candidates_total` by class, `orca_protected_objects`,
  `orca_gc_runs_total` by outcome, `orca_gc_reclaimed_bytes` and
  `orca_gc_failed_operations`, from a fresh look at Docker and the audit
  logs. One `name value` line each (the Prometheus text format); `--json`
  for scripts. No server, no port, nothing to install: this replaces the
  `/metrics` endpoint the developer guide plans.
- `orca daemon` keeps the same metrics in `metrics.txt` in the history
  directory, replaced atomically after each cycle (logged at start as
  `metrics_file`).
- Every layer in `orca layers --json` and `orca inventory` carries
  `Rehydration`: the repository an image holding it was pulled from (if
  any), whether a pull could bring it back (`possible`), and
  `registry_available` (always `null`: Orca makes no network calls).
  Metadata only.

### Changed

- `orca gc --execute/--interactive --json` writes
  `{"report": {...}, "operations": [...]}` instead of an array of
  operations.
- The per-operation table after a run is replaced by the GC report; every
  operation is still in `--json` and the audit log.
- `orca gc --execute` and `--interactive` refuse while an earlier run's
  audit log is unfinished: "an earlier run did not finish (<log>): run orca
  recover first". (If a crashed run is left by orca 0.4.0, run
  `orca recover` once.)
- The reason of an operation skipped right before its removal names the
  SAFE rule it fails, e.g. `not SAFE (not a GC root): now running: orca
  removes only stopped containers` or `not SAFE (pre-delete validation
  succeeds): changed since the plan: ...` (was without the prefix).
- `orca gc --plan` writes the plan file as YAML, `gc-plan-<time>.yaml`, as
  the developer guide specifies: the same fields, names and order as the
  JSON plan, easier to review (and to comment). `orca gc --execute` and
  `orca plan diff` read YAML and JSON, so plan files from 0.4.0 still work;
  `--json` output is unchanged.
- Before deleting, `orca gc --execute` and `--interactive` show a
  warning: what will be deleted, counted by type, and the estimated
  reclaim, then ask you to type `DELETE <size>`. `--interactive`'s last
  question was `[y/N]`: it now needs the typed phrase too, with the size
  the approved candidates free.
- A removal that fails transiently is no longer FAILED at once: it is
  retried (see Retries). `--set gc.retry.attempts=1` keeps v0.4.0's
  behaviour.
- For contributors: the Docker driver has one file per resource type, as
  the developer guide lays out, with every removal still in `remove.go`; a
  new architecture test keeps `os/exec`, `net` and `net/http` inside
  `internal/drivers/`. Tests get an in-memory Docker,
  `internal/drivers/docker/dockertest`, checked against real Docker by a
  shared contract. No behaviour change.
- For contributors: the executor is tested on the in-memory Docker (image,
  container and volume deletion, shared layers, protected images, running
  containers, races, failures, an unavailable daemon, partial failure), and
  the whole CLI cycle (report, dry run, plan file, review, confirmation
  typed on a terminal, execution, report) runs end to end on it and, in
  the integration tests, on real Docker. The layer eviction contract
  (`internal/extensions/evictor`) exists, answering `NOT_IMPLEMENTED`;
  nothing uses it ([storage-future.md](docs/storage-future.md)).

### Fixed

- Removing an image whose layers no other image holds (typically a pulled
  image) was reported as FAILED, "Docker also deleted image sha256:...",
  although the image was removed: Docker lists the layers it deletes along
  with the image, and orca took them for other images. They are now
  recognized by their layer store ID; Docker reporting any other image
  deleted is still an error. Present in 0.4.0.
- With Docker's containerd image store, a tagged image built locally was
  SAFE ("can be pulled again from its registry"): that store gives local
  builds a repository digest too, so `orca daemon` at level 1 could delete
  an image that can only be rebuilt. On that store a tagged image is now
  REVIEW, "origin unknown (containerd image store)", and layer
  rehydration says nothing is known. The classic store is unchanged.
  Present in 0.4.0.

## [0.4.0] - 2026-12-23

Policy engine, deletion set and the first deletion (Sprint 3). Only
`orca gc --interactive` and `orca gc --execute` delete, after a confirmation
typed on a terminal; every other command is still read-only.

### Added

- **`orca gc` deletes, after you confirm.** `--plan` writes the deletion set
  to a new `gc-plan-<time>.json` (never overwriting) to review;
  `--execute <plan>` deletes it after you type `DELETE <size>`;
  `--interactive` asks `Delete? [y/N]` for each candidate in deletion order
  (keeping, without asking, whatever must wait for a candidate you keep),
  then once more for everything approved. Both need a terminal: with stdin
  piped, nothing is deleted. Safety:
  - a plan file is refused before the prompt if its deletion set fails the
    order check (a hand-edited file) or it was made on another Docker
    daemon, data root or storage driver;
  - right before each removal Orca looks at Docker again, with the current
    configuration, and skips (as a race) what is now in use, recreated,
    protected, riskier, no longer allowed, or a container that is not
    stopped; a Docker event during the run triggers a new look;
  - one resource per Docker API call, never forced (images by ID; a
    container's anonymous volumes are kept; one build cache record per
    prune), in deletion order, each removal verified; if one fails, what
    must wait for it is skipped and the rest goes on; Ctrl-C stops before
    the next removal;
  - every operation is reported with its status, reason and what it freed
    (the builder's report for build cache, the change of free space on the
    data root otherwise; local daemon only); `--json` writes the operations;
    exit status 1 if any removal failed.
- **Audit log** of every deleting run: `gc-run-<time>.jsonl` in
  `history.dir` (new setting; default `/var/lib/orca/history` as root,
  `~/.local/state/orca/history` otherwise). A run record, a record right
  before each removal call and one when each operation ends (operation,
  resource, size, score, reasons, status, recovered bytes, snapshot, race,
  error), and an end record, each synced to disk as written. If the log
  can't be written, nothing is deleted, or the run stops before its next
  removal. `orca gc` prints where the log is.
- The plan file records the daemon's ID (`daemon.id`). Plan files written
  before it can't be executed: make a new one.
- **Deletion set:** what `orca gc` would delete, chosen highest-ranked first
  until a goal is met. By default the goal is the new `disk.target` (65%):
  free just enough to get there. `--free <size>` and `--all` set another
  goal; `--include-review` adds REVIEW candidates after SAFE ones. A
  candidate is taken together with what must be removed before it, and is
  blocked if one of those isn't allowed. `gc.max_deletion` caps what one set
  frees. Shown in `orca plan` (DELETION SET), numbered in `--details`,
  explained per resource by `orca explain`, and recorded in the plan file
  (`selection`).
- **Deletion policy:** which SAFE and REVIEW candidates `orca gc` may delete,
  per type (`gc.images`, `gc.containers`, `gc.volumes`, `gc.build_cache`:
  `enabled`, `min_score`) and globally (`gc.min_score`). It never changes a
  class. `orca plan` lists the candidates it would skip; `orca explain`
  shows each value and the setting that decided it.
- **Project policies** (`projects.<name>`): `protection: strict` protects
  every container, image and volume of the project; `retention` keeps the
  project after its last activity, like the `com.orca.retention` label;
  per-type `enabled`/`min_score` overrides.
- **Precedence:** explicit protection, then project, then type, then global.
  Contradictory rules in the configuration are rejected with an error that
  names both keys.
- `gc.images.retention`: keep images created or used within a window (off by
  default).
- `--set key=value` (repeatable) overrides any configuration key for one run,
  with the same validation as the file.
- The plan file records the deletion policy per candidate (`deletion`) and
  the new settings under `policy`.
- **Deletion order:** the deletion set is listed in a dependency-safe order
  (a topological order of the deletion graph; between independent
  candidates: build cache, containers, images, volumes). A dependency cycle
  empties the set with a warning. The set is verified before use: every ID
  a candidate of the plan, listed once, allowed, and after everything that
  must be removed before it.

### Changed

- **`orca gc` needs a mode**: one of `--dry-run`, `--plan`,
  `--execute <plan>`, `--interactive`.
- **Volume deletion is disabled by default** (`gc.volumes.enabled: false`).
  Classes are unchanged: volumes are still SAFE or REVIEW, and listed as
  skipped.
- **The score is now a priority:** `reclaim score × safety score / 100`.
  The reclaim score (size and age) and the safety score (100 / risk, lowered
  for an active project or uncertain ownership) are in the plan file
  (`reclaim_score`, `safety_score`) and in `orca explain`. At equal size and
  age, safer resources now rank higher, so every score and the ranking
  change; `gc.min_score` compares the new score.

## [0.3.0] - 2026-12-05

GC planning (Sprint 2). Still read-only: no command can delete or modify
anything.

### Added

- `orca plan` (also `orca gc --dry-run`): the garbage-collection plan.
  - **GC roots:** running containers and protected resources; policy roots
    (stopped-container retention, protected tags such as `*:latest`, project
    retention, recent build cache).
  - **Mark phase** over the dependency graph.
  - **Classes:** every resource is SAFE, REVIEW, PROTECTED or EXTERNAL, with
    plain-English reasons.
  - **Reclaim:** exclusive and shared layers, never double-counted;
    "at least" when sizes need root.
  - **Ranking:** deterministic scores and an efficiency metric.
  - `--details` lists every candidate; `--json` writes the plan
    (`orca.plan/v1`).
- `orca plan diff old.json new.json`: compare two saved plans (offline).
- `orca explain <resource> [--why-not]`: the full reasoning for one
  resource, including the root and path that keep it.
- `gc:` configuration section: retentions, protected tags, review
  thresholds, score weights.
- Per-layer sizes in the inventory: exact from the layer database as root,
  inferred otherwise (`LayerSizes`).
- Tests that enforce read-only behaviour for every command.

### Changed

- `orca gc` without `--dry-run` exits with a usage error: this version
  cannot delete.

## [0.2.1] - 2026-09-24

### Changed

- The graph page draws each resource kind as a meaningful icon in a coloured
  circle: a shipping container for containers, a package for images, stacked
  sheets for layers, a storage cylinder for volumes, a folder for bind
  mounts, a document for logs, a lightning bolt for build cache, a grid for
  projects. The same icons appear in the legend, filters, search and details
  panel.
- Small resources (layers, empty volumes) are drawn large enough for their
  icon to stay readable, and the legend no longer wraps.

## [0.2.0] - 2026-09-24

Still read-only: nothing here can modify Docker.

### Added

- `orca graph` writes an **interactive HTML page** by default
  (`orca-graph.html`): views (Overview, Storage, Images & layers, Build cache,
  Everything), search, kind and project filters, a details panel with every
  attribute and clickable dependencies, focus on a resource's dependency
  chain, force and tree layouts, a physics toggle to keep the graph live while
  dragging, projects drawn large with members labelled and coloured by kind,
  PNG/JSON export. Self-contained and offline
  (vis-network 10.1.2 is embedded). `--open` opens it in the browser.
- `orca graph --format html|json|dot` and `-o/--output <file>` (`-` for
  stdout).
- Graph nodes carry `Attrs` (state, safety reasons, tags, timestamps, project…)
  in the JSON output.
- `--sort` and `--reverse` for `orca volumes` (name, size, state, created,
  last-used), `orca images` (created, name, size) and `orca containers`
  (created, name, size, state).
- **Remote hosts**: `--host ssh://[user@]host[:port]` (through
  `docker system dial-stdio`, like the docker CLI), also from `DOCKER_HOST`;
  named hosts in the configuration (`hosts: prod: {url: …}`) used as
  `--host prod`; TLS client certificates for `tcp://` hosts
  (`tls_cert_path`). See `docs/remote.md`.
- Reports and graphs record which daemon they describe.

### Changed

- `orca graph` without flags now writes the HTML file instead of printing
  DOT; use `--format dot -o -` for the previous behaviour. `--json` is
  unchanged (JSON on stdout).
- `orca volumes` lists volumes by name by default.

## [0.1.0] - 2026-09-24

First public version: a **read-only** Docker storage explorer. Orca can't
delete, modify or write anything in Docker-managed storage.

### Added

- `orca report`: storage breakdown, disk pressure and a conservative
  potential-reclaim estimate (`--summary`, `--json`).
- `orca inventory`: one consistent JSON snapshot of containers, images,
  layers, volumes, bind mounts, networks, build cache and logs.
- `orca graph`: resource dependency graph as Graphviz DOT or JSON.
- `orca volumes`: volume safety model (protected / referenced / candidate /
  needs review) with a reason for every classification.
- `orca images`, `containers`, `layers`, `networks`, `storage`, `info`:
  per-resource views, including DiffID/ChainID/overlay2 layer mapping.
- YAML configuration (`--config`, `$XDG_CONFIG_HOME/orca/config.yaml`): disk
  pressure thresholds, large-log threshold, volume protection paths, patterns
  and projects.
- Labels: `com.orca.project`, `orca.gc.protected`, `orca.gc.persistent`,
  `orca.gc.temporary`.
- Prebuilt binaries for Linux and macOS (amd64, arm64), a verified
  `install.sh`, SHA-256 checksums and Sigstore signatures.

[Unreleased]: https://github.com/HamzaGbada/orca/compare/v0.6.0...HEAD
[0.6.0]: https://github.com/HamzaGbada/orca/releases/tag/v0.6.0
[0.5.0]: https://github.com/HamzaGbada/orca/releases/tag/v0.5.0
[0.4.0]: https://github.com/HamzaGbada/orca/releases/tag/v0.4.0
[0.3.0]: https://github.com/HamzaGbada/orca/releases/tag/v0.3.0
[0.2.1]: https://github.com/HamzaGbada/orca/releases/tag/v0.2.1
[0.2.0]: https://github.com/HamzaGbada/orca/releases/tag/v0.2.0
[0.1.0]: https://github.com/HamzaGbada/orca/releases/tag/v0.1.0
