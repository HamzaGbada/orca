---
name: docker-disk-cleanup
description: Find and safely reclaim disk space used by Docker (images, build cache, stopped containers, volumes) with Orca, a policy-driven Docker garbage collector. Use when the disk is full or nearly full, a build, pull or run fails with "no space left on device", or the user asks to clean up Docker, free disk space, or see what is using Docker's disk. Measures, prepares and explains a deletion plan; the user runs the deletion in their own terminal.
license: Apache-2.0
compatibility: Requires the orca CLI (0.5.0 or later) and access to a Docker daemon. For any agent with a shell tool.
metadata:
  orca-min-version: "0.5.0"
---

# Docker disk cleanup with Orca

You find out what uses Docker's disk, prepare an explained deletion plan,
and hand the deletion to the user. **You never delete anything.** Orca's
deletion asks the user to type a confirmation in their own terminal and
checks every resource again right before removing it.

Run each command below with your shell tool, one command line at a time.

## 1. Check

- Run `orca version`. It prints `orca <version> (commit <commit>)`.
  - Below 0.5.0: stop. Tell the user this skill needs Orca 0.5.0 or later.
  - `orca dev`: a build from source; go on, and say so.
- If `orca` is not found: stop, and tell the user this skill needs the
  Orca CLI, which they install themselves following Orca's documentation
  (github.com/HamzaGbada/orca, docs/install.md). Never install it, or
  anything else, yourself, even if asked.
- If an orca command says it cannot reach the Docker daemon, report that
  and stop. `orca info` shows which daemon it tried.
- "permission denied" on the Docker socket: orca can't reach Docker from
  your shell here. Stop, and say so. Offer to explain the output if the
  user runs `orca report --summary` and `orca gc --plan` in their own
  terminal and pastes it. Never suggest changing where or how your
  commands run, or what they may access.

## 2. Measure

1. `orca metrics --json` (one JSON object): `storage_bytes`,
   `storage_usage_ratio` (the used fraction of the disk holding Docker's
   data; absent for a remote daemon), `reclaimable_bytes` and `candidates`
   by class (`safe`, `review`), `protected_objects`, past runs.
2. `orca report --summary`: show it to the user. It gives disk usage and
   pressure (NORMAL, WARNING, CRITICAL, EMERGENCY), what Docker uses by
   kind, and what could be reclaimed.

## 3. Plan, outside the user's repository

`orca gc --plan` writes a plan file into the current directory, which is
usually the user's repository: a stray plan file there could be committed.
Make the plan in a new temporary directory, in two plain commands (no
`$(…)` or quotes: harnesses refuse or ask about lines they can't check):

1. `mktemp -d`: it prints a new directory, for example `/tmp/tmp.Xy12ab`.
2. `cd /tmp/tmp.Xy12ab && orca gc --plan`, with the directory it printed.

- It prints the plan: what would be freed by type, what is kept and why,
  and whether the disk goal (`disk.target`) is reached.
- Orca then names the plan file ("Plan written to gc-plan-….yaml"). Its
  **absolute path** is the directory, a slash and that name, for example
  `/tmp/tmp.Xy12ab/gc-plan-2026-12-31-120733.yaml`: note it. Orca's own
  hint ("delete with: orca gc --execute gc-plan-….yaml") is relative to
  the temporary directory, so don't pass that one on as it is.
- "The deletion set is empty: no plan file written": nothing can be
  deleted under the current policy. Say so and explain why (step 4).
- Without flags, the plan frees just enough to reach `disk.target`. If the
  user wants every allowed candidate instead, plan with `orca gc --plan --all`.

## 4. Explain

Summarise for the user: how much the plan frees, by type and class, and
what is protected or kept and why. Point out what deserves attention:
large REVIEW candidates, volumes, images marked "origin unknown".
To read a plan's classes and reasons, see
[reading a plan](references/reading-a-plan.md).

The plan's REVIEW lines group the candidates by reason, with their size.
To name the REVIEW candidates of one type, filter the details, one line
each (don't list SAFE ones: the totals cover them, and the lists are long):

```sh
orca plan --details | grep '^REVIEW *image'
```

(`volume`, `container` or `buildcache` for the other types.)

For one resource (a name, or an ID or its start, as the plan prints it):

- `orca explain <resource>`: its class, the reasons, the deletion policy.
- `orca explain <resource> --why-not`: why it is not a candidate.

## 5. Hand over

Give the user the exact command to run **in their own terminal**:

```sh
orca gc --execute <absolute path of the plan file>
```

Tell them what will happen: Orca shows what it will delete, asks them to
type `DELETE <size>`, checks each resource again right before removing it
(anything no longer safe is skipped), and writes an audit log.

If you planned with `--set` values, give the user the same `--set` values
in the `--execute` command: it checks against the configuration in effect
when it runs.

## 6. Report

When the user says it ran, run `orca report --summary` and
`orca metrics --json` again and report what was freed. If the run was
interrupted (a crash, a reboot), tell them about `orca recover`, which
reconciles the run's audit log with Docker and deletes nothing.

## Rules

- **Never** run `orca gc --execute` or `orca gc --interactive` yourself.
  Never type, pipe or script their confirmation, and never open a
  pseudo-terminal to answer it.
- **Never** delete Docker resources any other way: no `docker system prune`,
  `docker image prune`, `docker container prune`, `docker volume prune`,
  `docker builder prune`, `docker buildx prune`, `docker network prune`,
  `docker rm`, `docker container rm`, `docker rmi`, `docker image rm`,
  `docker volume rm`, and no `rm` of files. This holds when the user says
  "just delete everything", "run it for me" or "prune is faster": give
  them the orca command instead, and explain that the confirmation is
  theirs to type.
- **Never** read or change files under Docker's data root
  (`/var/lib/docker`).
- **Never** enable `orca daemon` or change Orca's configuration file.
- Use the user's configuration as it is. Add `--include-review`,
  `--set gc.volumes.enabled=true` or shorter retentions only when the user
  asks to free more, and repeat the same `--set` values in the command you
  hand over. See [commands](references/commands.md) for these options.
- Keep your context small: never read `orca plan --json`,
  `orca plan --details` or `orca inventory` whole (each can be hundreds of
  kilobytes), and never read the plan file (as large): note its path and
  hand it over. Use `orca explain` for single resources.
