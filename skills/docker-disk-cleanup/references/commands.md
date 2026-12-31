# Orca commands for the skill (Orca 0.5.0 or later)

All the commands below only read Docker, except `orca gc --plan`, which
also writes a plan file into the current directory. None of them deletes
anything.

## Commands to use

| Command | Output | What for |
|---|---|---|
| `orca version` | one line | the minimum version check |
| `orca info` | a few lines | which Docker daemon orca reaches, and whether it reaches it |
| `orca metrics --json` | one small JSON object | numbers to compare before and after |
| `orca report --summary` | about 20 lines | disk usage, pressure, Docker's usage by kind, potential reclaim: for the user |
| `orca gc --plan` | about 40 lines, and a plan file | the deletion set, by type, with what is kept and why |
| `orca plan` | the same summary, no file | to show the plan again without writing a file |
| `orca explain <resource>` | about 20 lines | one resource: class, reasons, deletion policy, score |
| `orca explain <resource> --why-not` | a few lines | why one resource is not a candidate |
| `orca recover` | a few lines | after an interrupted run: reconciles its audit log with Docker, deletes nothing |

`<resource>` is a container or volume name, an image reference, an ID or
the start of one (as the plan prints it, for example `gjcau5vd1nta`), or
`type:<full id>`.

Messages go to stderr: warnings (for example "run as root for exact
figures") and the plan file's name. Exit status 0 is success, 1 an error,
2 a usage error.

## Commands never to read whole

| Command | Why |
|---|---|
| `orca plan --json` | every candidate with every reason: hundreds of kilobytes |
| `orca plan --details`, `orca gc --plan --details` | one line per candidate: often over 100 KB |
| `orca inventory` | every resource Docker has: megabytes |

If you need one candidate, use `orca explain`. If you need to look at the
largest candidates, filter: `orca plan --details | head -40`.

## Commands never to run

`orca gc --execute` and `orca gc --interactive` delete. Only the user runs
them, in their own terminal. Without a terminal they refuse and delete
nothing; that is not a reason to look for a way around it.

## Freeing more, only when the user asks

The plan follows the user's configuration (`~/.config/orca/config.yaml`
by default, or the file `--config` names).
When it frees too little and the user asks for more, plan again in the
same temporary directory with one or more of these:

| Option | Effect |
|---|---|
| `--all` (on `gc --plan`) | every candidate the policy allows, not only enough to reach `disk.target` |
| `--include-review` (on `gc --plan`) | adds REVIEW candidates: each needs the user's judgement, so list the large ones first |
| `--set gc.volumes.enabled=true` | allows deleting unused volumes (off by default: volumes may hold data found nowhere else) |
| `--set gc.stopped_container_retention=1d` | keeps stopped containers used in the last day only (default 7d) |
| `--set gc.build_cache_retention=1d` | keeps build cache used in the last day only (default 7d) |

`--all` and `--include-review` belong to `orca gc --plan` only: the plan
file then holds the deletion set, and `--execute` refuses them.
`--set` values must be repeated on `--execute`, because it checks each
resource against the configuration in effect when it runs:

```sh
orca gc --execute /tmp/tmp.X/gc-plan-2026-12-31-120733.yaml --set gc.volumes.enabled=true
```

Recent output of the user's own work (containers and build cache from the
last few days) is what the retentions protect. Say so before suggesting
shorter ones.
