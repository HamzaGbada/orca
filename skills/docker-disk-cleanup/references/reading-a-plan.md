# Reading an Orca plan

Orca builds a graph of what uses what (containers, images, layers,
volumes, build cache) and starts from what must stay: running containers,
protected labels and tags, and recent use (retentions). Everything those
reach is kept. Each remaining resource gets exactly one class, in this
order, so a protected resource can never become SAFE.

## Classes

| Class | Meaning | Deleted by `orca gc --execute`? |
|---|---|---|
| EXTERNAL | data outside Docker's storage: bind-mount sources on the host, volumes of other drivers or bound to a host directory | never |
| PROTECTED | protected itself: a label (`orca.gc.protected=true`), a protected tag (`*:latest` by default), a protected volume path or name pattern (for example `/var/lib/postgresql`, `*_production`), a retention window | never |
| kept | used by something that stays (a running container's image and layers, a volume a container mounts): not a candidate, counted under KEPT | never |
| REVIEW | unused, but Orca wants a person's judgement (below) | only if the plan was made with `--include-review` |
| SAFE | unused, unprotected, outside every retention window | yes, if the deletion policy allows its type |

Layers and logs are never candidates themselves: layers go with their
images, a log with its container. A stopped container must go before its
image and volumes, a child image before its parent: the plan orders them,
and a resource is never safer than what must go before it.

## Why something is REVIEW

| Reason | What to tell the user |
|---|---|
| created or used recently (24h by default) | it may still be in use by their work |
| large (10GB by default) | worth a look before deleting so much at once |
| built locally, never pushed (a tag and no registry digest) | it can only be rebuilt, not pulled again |
| origin unknown (any tagged image on the containerd image store) | on that store local builds also get a digest, so Orca can't tell a pulled image from a local build: ask the user which it is. Don't push them to `--include-review` |
| named or Compose volume | it may hold data that exists nowhere else |
| size unknown | Orca can't say how much it frees |
| ambiguous project (`com.orca.project` and the Compose project differ) | ownership is unclear |
| must be removed after a REVIEW candidate | it waits for that decision |

## The deletion policy

Separately from the class, the deletion policy says which types may be
deleted at all (images, containers and build cache by default; volumes
only with `gc.volumes.enabled: true`) and can set a minimum score. A SAFE
candidate the policy skips stays. `orca explain <resource>` shows both.

## What the plan's numbers mean

- **frees at least**: what removing the deletion set would free. "At
  least" because some sizes need root to measure; layers shared between
  candidate images are counted once, and only when all of them go.
- **disk about N% used**: the disk after the run, for a local daemon.
- **goal NOT reached**: the allowed candidates don't free enough to bring
  the disk under `disk.target`; the plan says what `--include-review`
  would add. Don't add it on your own (see the skill's rules).
- **KEPT**: what stays because something uses it, with the main reasons.

## Before and after

`orca gc --execute` checks every resource again right before removing it.
Anything that changed since the plan (started again, now used, recreated,
no longer SAFE) is skipped, not deleted. So the run can free less than the
plan said. Report what `orca report --summary` and `orca metrics --json`
show afterwards, not the plan's estimate.
