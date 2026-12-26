# Build Cache Lifecycle and Priority

BuildKit keeps one record per build step, source snapshot and cache mount.
Orca never touches BuildKit's database: it reads the records through the
Docker API (`docker system df -v`) and removes one with BuildKit's own prune,
filtered to its ID. This page covers how Orca ranks those records (guide
07 §5).

Implementation: `internal/modules/gc/cache.go`. Shown by `orca cache`,
`orca report` (BUILD CACHE, `Lifecycle`) and every build cache candidate of
`orca plan` (`lifecycle`, `cache_priority` in JSON; a `lifecycle …` reason).

## Lifecycle

A record's age runs from its last use, else its creation. Its retention is
`gc.build_cache.max_age.<category>` if set, else `gc.build_cache_retention`
(7d).

| Stage | Rule |
|---|---|
| `created` | within its retention, used once |
| `used` | within its retention, reused (2 uses or more) |
| `stale` | outside its retention and reused |
| `dead` | not used for `gc.build_cache.dead_after` (30d), or outside its retention and never reused |

**Dependencies.** Some records are only useful together with their
ancestors. A record that would be dead stays `stale` while a record that
depends on it (a child) isn't dead, and so on up the chain.

Records within their retention are protected (the build cache retention
policy root). So SAFE build cache candidates are always `stale` or `dead`.

## What the lifecycle and priority change

Only the order: classes don't change (a record outside its retention is
SAFE, as before). Within a class, build cache candidates are reordered
among their own positions in the plan, so their place relative to images,
containers and volumes (the score) stays the same:

1. dead before stale;
2. by category priority, 1 first; unlisted categories last;
3. then by score, as before.

When a goal picks a subset (`disk.target`, `--free`), dead records of the
cheapest categories go first.

## Configuration

```yaml
gc:
  build_cache_retention: 7d
  build_cache:
    enabled: true
    dead_after: 30d        # must be longer than the retention and every max_age
    max_age:               # replaces build_cache_retention for a category
      exec.cachemount: 14d
    priority:              # removal order, 1 first; merged over the defaults
      source.local: 1
      exec.cachemount: 2
      regular: 3
      frontend: 4
```

Categories are BuildKit's record types: `regular`, `source.local`,
`source.git.checkout`, `exec.cachemount`, `frontend`, `internal`. Any other
key, a priority below 1, or a non-positive `max_age` or `dead_after` is a
configuration error. Plans record `dead_after`, `max_age` and `priority`.
`--set` reads a dot as a level, so it works for `regular`, `frontend` and
`internal` (`--set gc.build_cache.priority.regular=1`); set dotted
categories in the file.

Not implemented: a global cache size cap (`max_size`) and per-project cache
policies. BuildKit records carry no project label, so active and inactive
projects can't be told apart.

## orca cache

```
orca cache            # records: ID TYPE LIFECYCLE SIZE USES LAST USED PARENTS REASON
orca cache --json     # the same with every field, LifecycleReason and Priority
```

Records are listed dead first, then the largest. stderr shows the totals
per lifecycle stage and per category (records, size, priority, retention).
