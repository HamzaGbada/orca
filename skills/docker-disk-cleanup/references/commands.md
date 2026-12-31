# Orca commands for the skill (Orca 0.5.0 or later)

All the commands below only read Docker, except `orca gc --plan`, which
also writes a plan file into the current directory. None of them deletes
anything.

## Commands to use

| Command | Output | What for |
|---|---|---|
| `orca version` | one line | the minimum version check |
| `orca info` | 0.4 KB | which Docker daemon orca reaches, and whether it reaches it |
| `orca metrics --json` | 0.4 KB in 0.5.0; later releases add about 0.16 KB per Compose project | numbers to compare before and after |
| `orca report --summary` | 0.8 KB | disk usage, pressure, Docker's usage by kind, potential reclaim: for the user |
| `orca gc --plan` | 2.7 KB, and a plan file | the deletion set, by type, with what is kept and why |
| `orca plan` | the same summary, no file | to show the plan again without writing a file |
| `orca plan --details \| grep '^REVIEW *image'` | about 0.15 KB per candidate of that type | the REVIEW candidates of one type, one line each |
| `orca explain <resource>` | up to about 2 KB | one resource: class, reasons, deletion policy, score |
| `orca explain <resource> --why-not` | up to about 0.9 KB | why one resource is not a candidate |
| `orca recover` | a few lines | after an interrupted run: reconciles its audit log with Docker, deletes nothing |

`<resource>` is a container or volume name, an image reference, an ID or
the start of one (as the plan prints it, for example `gjcau5vd1nta`), or
`type:<full id>`.

Messages go to stderr: warnings (for example "run as root for exact
figures") and the plan file's name. Exit status 0 is success, 1 an error,
2 a usage error.

## Commands never to read whole

Their output grows with the number of resources Docker has.

| Command | Why |
|---|---|
| `orca plan --json`, `orca gc --plan --json` | every candidate with every reason: hundreds of kilobytes |
| `orca plan --details`, `orca gc --plan --details` | the summary, then one line per candidate: often 100 KB |
| the plan file (`gc-plan-….yaml`) | every candidate with its checks: hundreds of kilobytes. Note its path, hand it over |
| `orca inventory` | every resource Docker has: megabytes |
| `orca images`, `orca volumes`, `orca layers`, `orca containers`, `orca networks`, `orca graph` | one line or node per resource: tens of kilobytes |

If you need one candidate, use `orca explain`. To list candidates, list
the REVIEW candidates of one type, as above: a few kilobytes. Don't list
SAFE candidates: they need no judgement, the summary's totals cover them,
and their lists are long (here 20 to 30 KB a type). `head` does not help:
the summary comes first, and the candidates are ordered by score, not size.

## Output budget

Measured on a host with 750 candidates and 26 Compose projects, the whole
workflow reads about 30 KB (8k tokens) in all: the measures twice, one
plan, the REVIEW lists of two types and three `orca explain`. Keep a
session under 32 KB: plan again only when the user asks, and list one
type at a time.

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
