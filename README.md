# Orca

**A developer-aware, policy-driven garbage collector for Docker storage.**

`docker system prune` deletes whole categories of objects without knowing what
they are for. Orca aims to understand Docker's storage (images, shared layers,
containers, volumes, build cache, logs), work out what is safe and worthwhile
to reclaim, explain every decision, and reclaim space only through Docker's own
APIs.

> **Status: first deletion.** Orca computes an explained garbage-collection
> plan (`orca plan`), and `orca gc` can carry out its deletion set after you
> confirm: one candidate at a time (`--interactive`), or from a plan file you
> reviewed (`--plan`, then `--execute <plan>`). Every other command is
> read-only. There is no automatic deletion yet.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/HamzaGbada/orca/master/install.sh | sh
```

This installs a verified binary (Linux and macOS, amd64/arm64) into
`/usr/local/bin`. For pinning a version, verifying the signature yourself,
installing without sudo, or uninstalling, see [`docs/install.md`](docs/install.md).

## Build from source

Requires Go 1.25+ and a Docker Engine on Linux or another Unix. The SDK
supports Engine API 1.40 and later; Orca is tested on Engine 29.2.1 (API 1.53).

```sh
go build -o orca ./cmd/orca
./orca info
```

The user needs access to the Docker socket (member of the `docker` group, or
root).

## Usage

```text
orca <command> [flags]

  info        Show Docker daemon connection and server information
  containers  List containers            [--running | --stopped] [--size]
                                         [--sort created|name|size|state] [--reverse]
  images      List images and their classification
                                         [--dangling] [--untagged] [--used | --unused]
                                         [--sort created|name|size] [--reverse]
  volumes     List volumes with their safety classification
                                         [--sort name|size|state|created|last-used] [--reverse]
  networks    List networks
  layers      Show image layers, ChainIDs and shared layers
                                         [--image <ref>] [--all]
  storage     Show storage driver, data root and overlay2 usage
                                         [--no-measure]
  report      Storage report and potential reclaim [--summary]
  inventory   Full resource inventory as JSON
  graph       Dependency graph: interactive HTML page (default), JSON or DOT
                                         [--format html|json|dot] [-o <file>] [--open]
  projects    Storage and reclaimable space per project; one project's details [<project>]
                                         [--sort size|reclaimable|name] [--reverse] [--budgets]
  recommend   Volumes for data in containers' writable layers (advice only, never moves data)
  plan        GC plan: what could be reclaimed, what is protected, and why [--details]
  plan diff   Compare two saved plans          <old-plan> <new-plan>
  gc          Garbage collection: --dry-run (same as plan), --plan (write a plan file),
                                         --execute <plan> or --interactive (delete, after you confirm)
  explain     Why a resource is or is not a candidate   <resource> [--why-not]
  metrics     The orca_* metrics: storage, reclaimable, candidates, protected, GC runs
  recover     After a crash mid-run: reconcile its audit log with Docker (deletes nothing)
  daemon      Run GC on a schedule (scheduler: in the config, off by default)
  daemon status  The running daemon: schedule, next GC, the last cycle's result
  daemon run     Ask the running daemon for a cycle now (its safety level and limits)
  version     Print the Orca version

Common flags: --host <host>     daemon URL (unix://, tcp://, ssh://) or a name from the
                                config's hosts (default $DOCKER_HOST, then unix:///var/run/docker.sock)
              --timeout <dur>   connection timeout (default 5s)
              --config <file>   configuration (default $XDG_CONFIG_HOME/orca/config.yaml)
              --json            JSON on stdout
```

Examples:

```sh
orca plan                               # what could be reclaimed, by class, with totals
orca plan --details                     # every candidate, its score and main reason
orca explain postgres:16 --why-not      # why is this image (not) a candidate?
orca plan --json > plan.json            # save a plan; compare later with orca plan diff
orca gc --plan                          # write the deletion set to gc-plan-<time>.yaml to review
orca gc --execute gc-plan-<time>.yaml   # delete it, after you type DELETE <size>
orca gc --interactive                   # Delete? [y/N] for each candidate, then DELETE <size> for the approved ones
orca recover                            # after a crash mid-run: reconcile its log with Docker (deletes nothing)
orca daemon                             # GC on a schedule (scheduler: in the config, off by default), safety level 1: SAFE only
orca daemon --set scheduler.mode=interval --set scheduler.interval=6h   # every 6 hours instead of daily
orca daemon status                      # the running daemon: schedule, next GC, last cycle (its control socket)
orca daemon run                         # a cycle now, as a scheduled one; orca daemon status shows its result
curl --unix-socket ~/.local/state/orca/history/daemon.sock http://orca/status   # the same status, for scripts
orca metrics                            # orca_storage_bytes, orca_reclaimable_bytes{class="safe"}, ...: one "name value" per line
orca metrics --json | jq .storage_bytes # the same for scripts; orca daemon also rewrites <history dir>/metrics.txt each cycle
curl --unix-socket ~/.local/state/orca/history/daemon.sock http://orca/metrics  # a running daemon's, with its own (cycles, last success)
orca report                             # what Docker uses and what could be reclaimed
orca history                            # storage growth and usage over the last 30 days (telemetry.enabled, recorded by orca daemon)
orca projects                           # the same per project (com.orca.project or Compose), largest first
orca projects medical-saas              # one project: storage, reclaimable, what it shares, its resources
orca projects --set project_accounting=logical   # split shared layers and volumes between projects
orca projects --budgets                 # projects against projects.<name>.max_storage, the most over first
orca recommend                          # data that belongs in a volume: database files, copied-up image files, large output
orca cache                              # build cache records: created, used, stale or dead, and their category
orca report --summary                   # the short version
orca logs                               # each container's log: size, rotation, growth/day, size in 30 days
orca logs --rotation                    # a rotation setup: daemon.json, Compose logging:, docker run flags
orca volumes --sort size                # every volume, largest first: kind, safety state, reason
orca volumes --sort last-used           # least recently used first
orca graph --open                       # interactive dependency graph in your browser
orca graph --format dot -o g.dot        # the same graph for Graphviz; --format json for tools
orca report --host prod                 # a remote server from the config (ssh://, tcp:// + TLS)
orca inventory | jq '.Containers[] | select(.Log.Unlimited) | .Name'
orca images --dangling                  # untagged images with no child image
orca images --unused --json | jq length # images no container was created from
orca layers                             # layers shared by more than one image
orca layers --image postgres:16         # one image's layers: DiffID, ChainID, overlay2 dir
sudo orca storage                       # measure /var/lib/docker/overlay2 (needs root)
sudo orca report --config ~/.config/orca/config.yaml   # also sizes logs and volume inodes
```

Without root, Orca still reports everything the Docker API exposes. Log sizes,
volume inode counts and the on-disk `overlay2` measurement need read access to
`/var/lib/docker`; they are reported as "not measured" with a warning on stderr.

The guide's command names map to these: *scan* is `orca report` (or
`orca inventory` for everything as JSON), *candidates* is
`orca plan --details`, *inspect* is `orca explain <resource>`.

Metrics need nothing installed and no server: `orca metrics` computes them
when run, and a running `orca daemon` keeps them in `metrics.txt` next to
its audit logs, replaced whole after each cycle, and answers `GET /metrics`
on its control socket. They include storage and reclaimable bytes per
project, and the daemon's cycles and whether its last one succeeded. The
text is the Prometheus exposition format, so a node exporter's textfile
collector or any script can read the file if you already have such tools;
Orca itself never listens on a TCP port
([gc-planning.md §13](docs/gc-planning.md#13-metrics)).

## Use with coding agents

The [`docker-disk-cleanup`](plugins/orca-docker-gc/skills/docker-disk-cleanup/SKILL.md) skill
(preview) teaches a coding agent (Claude Code, Codex, or any harness
reading [Agent Skills](https://agentskills.io)) to answer "my disk is
full" with Orca: it measures, writes a plan in a temporary directory,
explains it, and gives you the `orca gc --execute` command to run in your
own terminal. It never deletes, and never uses `docker … prune`,
`docker rm` or `docker rmi`.

```sh
claude plugin marketplace add HamzaGbada/orca && claude plugin install orca-docker-gc@orca   # Claude Code
codex plugin marketplace add HamzaGbada/orca && codex plugin add orca-docker-gc@orca         # Codex
```

Other ways to install (copy, release asset, `npx skills`) and the
permission rules that block deletions in the harness:
[`integrations/README.md`](integrations/README.md).

## Configuration

Optional YAML file: `--config <file>`, else `$XDG_CONFIG_HOME/orca/config.yaml`
(`~/.config/orca/config.yaml`), else built-in defaults. With `sudo`, `$HOME`
is root's, so pass `--config`. Unknown keys are rejected, so a typo can't
silently disable a protection rule. [`configs/example.yaml`](configs/example.yaml)
documents every key with its default:

```yaml
disk:     { warning: 70%, critical: 85%, emergency: 95% }   # pressure of the data-root filesystem
logs:     { large_threshold: 100MB }
volumes:
  protected_paths:    [/var/lib/postgresql, /var/lib/mysql]
  protected_patterns: ["*_production", "*_backup"]
  protected_projects: []
gc:                                      # the planner; every key in configs/example.yaml
  stopped_container_retention: 7d
  protected_tags: ["*:latest"]
  volumes: { enabled: false }            # deletion policy: volumes need an explicit opt-in
projects:                                # optional per-project rules
  medical-rag: { protection: strict }
  ci: { containers: { retention: 1d }, max_storage: 20GB }   # own retention (within gc.retention_bounds), budget
hosts:                                   # optional: --host <name>, see docs/remote.md
  prod: { url: ssh://admin@prod.example.com }
project_accounting: shared-pool          # how project reports count storage several projects share (physical, logical)
history:                                 # optional: where orca gc keeps its audit logs
  dir: /srv/orca/history                 # default /var/lib/orca/history (root), ~/.local/state/orca/history
```

`--set key=value` overrides any key for one run, e.g.
`orca plan --set gc.volumes.enabled=true`.

Tables go to stdout and summaries/diagnostics to stderr, so output pipes
cleanly. Exit status: `0` success, `1` error (including daemon unavailable),
`2` usage error, `130` interrupted (SIGINT/SIGTERM).

## What Orca shows that Docker doesn't

- **A conservative reclaim estimate:** it never counts running or protected
  resources, or volumes that need review. Image figures are lower bounds, and
  unlike Docker 29's `system df`, they aren't inverted (see
  [`docs/storage-model.md`](docs/storage-model.md)).
- **Volume safety:** every volume is protected, referenced, a candidate, or
  needs review, with the reason ([`docs/volumes.md`](docs/volumes.md)).
- **Logs growing without limit:** `json-file` logs without `max-size`.
- **Image kinds:** tagged, *dangling* (untagged, no child) and *intermediate*
  (untagged parent of another image), plus which containers use each image. A
  dangling image can still be used by a stopped container.
- **Layer identity:** DiffID, ChainID, and the `overlay2` directory each layer
  uses, with both directions mapped (image → layers, layer → images) and
  reference counts.
- **Hidden duplication:** identical content stored under several ChainIDs, and
  layers BuildKit stored twice.
- **API vs disk:** `docker system df` accounting compared with a read-only walk
  of `overlay2`.

See [`docs/storage-model.md`](docs/storage-model.md) for how Docker stores all of
this.

## Safety

Orca never deletes files from `/var/lib/docker`. Filesystem access is read-only
and used for measurement only. Deletion goes through the Docker API only, one
resource per call, never forced, and only from `orca gc --interactive` or
`orca gc --execute`, after a confirmation typed on a terminal, or from
`orca daemon` once `scheduler.enabled: true` is set, and then only what its
safety level allows (by default SAFE resources only, never PROTECTED or
EXTERNAL ones), at most 100 deletions and 30 minutes per cycle
(`scheduler.max_objects`, `scheduler.max_run_time`), stopping at the first
failure. Right before
each removal Orca looks at Docker again and deletes only what is still SAFE,
in the exact sense of the [developer guide](docs/gc-planning.md#11-executing-a-plan):
not a GC root nor reachable from one, nothing referencing it, allowed by your
current configuration, a type Orca deletes, unchanged since the plan; the
rest is skipped, with the failing rule named. It removes only stopped
containers, and verifies each removal. A plan file made on another Docker daemon is refused. Every deleting
run writes an audit log (`gc-run-<time>.jsonl`, each line synced to disk as
it happens, so a crash leaves an exact trace), and nothing is deleted if it
can't be written. After a crash, nothing more is deleted until
`orca recover` has reconciled that trace with Docker; it never resumes the
run. Tests enforce
that every other command is read-only, and that only the executor can reach
the removal calls (`tests/architecture_test.go`,
[ADR 0002](docs/adr/0002-deletion-boundary.md)).

## Documentation

- [`docs/quick-start.md`](docs/quick-start.md): try Orca on your machine, a throwaway daemon and a remote server
- [`docs/install.md`](docs/install.md): installing, verifying, upgrading, uninstalling
- [`integrations/README.md`](integrations/README.md): the agent skill: installing it, and the harness rules that block deletions
- [`docs/releasing.md`](docs/releasing.md): the release pipeline (maintainers)
- [`docs/gc-planning.md`](docs/gc-planning.md): how the GC plan is computed (roots, classes, reclaim, scoring, plan format)
- [`docs/deletion-strategy.md`](docs/deletion-strategy.md): every deletion strategy, implemented and planned, explained in plain terms
- [`docs/storage-model.md`](docs/storage-model.md): Docker storage internals, as observed
- [`docs/labels.md`](docs/labels.md): the `com.orca.*` / `orca.gc.*` labels
- [`docs/volumes.md`](docs/volumes.md): the volume safety model
- [`docs/resource-graph.md`](docs/resource-graph.md): the dependency graph and its interactive view
- [`docs/remote.md`](docs/remote.md): inspecting remote Docker hosts (SSH, TLS)
- [`docs/sprint-3-dod.md`](docs/sprint-3-dod.md): the Sprint 3 Definition of Done, item by item, with its evidence
- [`docs/sprint-4-dod.md`](docs/sprint-4-dod.md): the Sprint 4 Definition of Done, and why no Sprint 4 path gets around classification or policy
- [`docs/storage-future.md`](docs/storage-future.md): design notes for Sprint 5 (layer eviction, rehydration, registries, a secondary disk)
- [`docs/history/`](docs/history/): what each sprint implemented
- [`docs/adr/`](docs/adr/): architecture decisions
- [`CONTRIBUTING.md`](CONTRIBUTING.md): development workflow and rules
- [`SECURITY.md`](SECURITY.md): reporting vulnerabilities
- [`CHANGELOG.md`](CHANGELOG.md): release notes

## License

Apache License 2.0. See [`LICENSE`](LICENSE).
