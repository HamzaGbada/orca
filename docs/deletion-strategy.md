# How Orca Decides What to Delete

*A guide for students. It explains each deletion strategy step by step.*

> **Important: Orca deletes only when you confirm.** Since v0.4.0,
> `orca gc --interactive` and `orca gc --execute <plan>` delete, after a
> confirmation typed on a terminal. Every other command only *looks* at
> Docker. Automatic runs, without a person confirming, come later.

This guide explains the ideas in simple words. For the exact settings and
the plan file format, see [`gc-planning.md`](gc-planning.md). The full sprint
plans are in `dev-staff/orca-developer-guide/` (files `05` to `08`).

## How to read this guide

Every strategy has the same parts:

| Part | What it tells you |
|---|---|
| **In one sentence** | the main idea |
| **Picture it** | a comparison with everyday life (only when it helps) |
| **Algorithm** | the **input**, the **output**, and the **steps** in pseudocode |
| **Example** | the algorithm running on our small example Docker host |
| **Why** | why Orca does it this way |
| **Status** | **Done** (in the code today), **Sprint 3**, **Sprint 4** or **Experimental** |

The pseudocode looks like Python. It is shorter than the real Go code, but it
follows the same steps. For strategies that are not built yet, the
pseudocode is a **sketch** of the sprint plan, and it says so.

The diagrams use these colors:

```mermaid
flowchart LR
  k["kept<br/>in use"]:::kept
  s["SAFE"]:::safe
  r["REVIEW"]:::review
  p["PROTECTED"]:::protected
  e["EXTERNAL"]:::external
  c["candidate<br/>not classified yet"]:::cand
  classDef kept fill:#d1e7dd,stroke:#198754,color:#0b3d22
  classDef safe fill:#cfe2ff,stroke:#0d6efd,color:#052c65
  classDef review fill:#fff3cd,stroke:#cc9a06,color:#4d3800
  classDef protected fill:#e2d9f3,stroke:#6f42c1,color:#2a1a4a
  classDef external fill:#e9ecef,stroke:#6c757d,color:#212529
  classDef cand fill:#ffe5d0,stroke:#fd7e14,color:#4a2400
```

## Contents

| Part | # | Strategy | Status |
|---|---|---|---|
| 0. Background | | [What Docker stores](#what-docker-stores), [What garbage collection means](#what-garbage-collection-means), [The example host](#the-example-host), [The big picture](#the-big-picture) | |
| 1. Can it go? | 1 | [Find the roots](#1-find-the-roots) | Done |
| | 2 | [Mark everything the roots need](#2-mark-everything-the-roots-need) | Done |
| | 3 | [Shared layers](#3-shared-layers) | Done |
| | 4 | [Host data is never Docker's](#4-host-data-is-never-dockers) | Done |
| 2. Is it allowed, and how much space? | 5 | [Give each resource a class](#5-give-each-resource-a-class) | Done |
| | 6 | [Dependencies](#6-dependencies) | Done |
| | 7 | [Reclaimable size](#7-reclaimable-size) | Done |
| 3. Which one first? | 8 | [Score](#8-score) | Done |
| | 9 | [Risk and efficiency](#9-risk-and-efficiency) | Done |
| 4. Deleting | 10 | [The selection funnel](#10-the-selection-funnel) | Done |
| | 11 | [Greedy selection until the target](#11-greedy-selection-until-the-target) | Done, except stopping on the measured free space |
| | 12 | [Disk pressure](#12-disk-pressure) | levels and the required amount done, the rest Sprint 3 |
| | 13 | [Deleting in a safe order](#13-deleting-in-a-safe-order) | Done |
| | 14 | [Check again, delete, verify](#14-check-again-delete-verify) | Done, with the SAFE check, the audit log, the error policy, retries and crash recovery |
| | 15 | [Modes and safety levels](#15-modes-and-safety-levels) | modes and levels 0–2 done; levels 3–4 later |
| 5. Smarter decisions | 16 | [Rules and their priority](#16-rules-and-their-priority) | partly done, the rest Sprint 4 |
| | 17 | [The heat model](#17-the-heat-model) | Sprint 4 |
| | 18 | [Project budgets](#18-project-budgets) | Sprint 4 |
| | 19 | [Build cache lifecycle](#19-build-cache-lifecycle) | partly done, the rest Sprint 4 |
| | 20 | [Generations](#20-generations) | Sprint 4 |
| | 21 | [Limits for automatic runs](#21-limits-for-automatic-runs) | lock, stop on error, Level 1 done; per-run limits Sprint 4 |
| 6. Research | 22 | [Removing single layers](#22-removing-single-layers) | Experimental (Sprint 5) |
| End | | [Ideas Orca rejects](#ideas-orca-rejects), [The ten safety rules](#the-ten-safety-rules), [Open questions for the team](#open-questions-for-the-team), [Questions for students](#questions-for-students), [Glossary](#glossary) | |

"Done" means the code is in `internal/modules/gc`, and `orca plan` and
`orca explain` use it; for deleting (strategies 13 to 15), in
`internal/modules/executor`, used by `orca gc`.

---

## Part 0: Background

### What Docker stores

| Thing | What it is | Example |
|---|---|---|
| **Image** | a read-only template to start containers from. It is made of layers. | `postgres:16` |
| **Layer** | one read-only slice of an image's files. Images that start the same way share their bottom layers. | the Debian base files |
| **Container** | a copy of an image that runs (or ran) a program | `my-api` |
| **Writable layer** | the files a container wrote. Each container has its own. | temporary files |
| **Log file** | what the container printed on its screen (stdout and stderr) | `<id>-json.log` |
| **Volume** | a folder that Docker manages to keep data, even after the container is removed | database files |
| **Bind mount** | a folder from your own computer, shown inside a container | `/home/me/project` |
| **Build cache** | saved steps of `docker build`, so the next build is faster | the result of `RUN pip install` |

```mermaid
flowchart LR
  C["Container"] -->|"runs from"| I["Image"]
  I -->|"made of"| L["Layers<br/>read-only, can be shared"]
  C -->|"has its own"| W["Writable layer"]
  C -->|"writes"| G["Log file"]
  C -->|"mounts"| V["Volume<br/>Docker keeps the data"]
  C -->|"mounts"| B["Bind mount<br/>a folder of the host"]
  BC["Build cache"] -.->|"makes builds faster"| I
```

**One key idea about layers.** A layer's ID (its *ChainID*) is computed from
the layer **and every layer under it**. So two images can share a layer only
if they also share all the layers below it. Think of towers of blocks: two
towers can share blocks only from the ground up.

### What garbage collection means

In programming languages like Java, Go or Python, a *garbage collector*
frees the memory that the program can no longer reach. Orca does the same
thing for Docker's disk. The "objects" are images, containers, volumes and
build cache. The "memory" is the disk.

There are two classic ways to find garbage:

| Method | Idea | Problem |
|---|---|---|
| **Reference counting** | Each object counts how many others use it. At 0, it is garbage. | It only knows *used* or *not used*. It cannot follow rules such as "keep `latest` images". |
| **Tracing** (mark-and-sweep) | Start from the objects you surely need, follow every link, and keep what you reach. The rest is garbage. | It must walk through the whole graph each time. |

Orca uses **tracing**, with rules on top. Strategy 2 explains why.

### The example host

All the examples in this guide use this small Docker host:

```text
Containers
  api           running                  uses image api:2.1
  old-job       stopped 40 days ago      uses image job:0.9
                                         writable layer: 0.1 GB
                                         mounts volume 3f9c and the host folder /home/me/data
Images
  api:2.1       layers L1, L2
  job:0.9       layers L1, L5, L3        pulled from a registry
  test:dev      layers L1, L5, L4        built on this machine 60 days ago, never pushed, no container
  redis:latest  layer  L6                pulled from a registry, no container
Volumes
  3f9c          anonymous, 0.2 GB        used by old-job
  pgdata        named, 4 GB              created 100 days ago, never used
Layer sizes
  L1 1.0 GB   L2 0.3 GB   L3 0.5 GB   L4 2.0 GB   L5 0.4 GB   L6 0.1 GB
```

`job:0.9` and `test:dev` both have `L5` on top of `L1`, so they share `L1`
and `L5`. All three of the first images share `L1`.

In the diagram, an arrow means **"needs"**:

```mermaid
flowchart LR
  api["api<br/>container, running"]
  oldjob["old-job<br/>container, stopped 40 days"]
  iapi["api:2.1<br/>image"]
  ijob["job:0.9<br/>image, pulled"]
  itest["test:dev<br/>image, built here"]
  iredis["redis:latest<br/>image, pulled"]
  v3f9c["3f9c<br/>anonymous volume, 0.2 GB"]
  pgdata["pgdata<br/>named volume, 4 GB"]
  bind["/home/me/data<br/>host folder"]
  L1["L1 1.0 GB"]
  L2["L2 0.3 GB"]
  L3["L3 0.5 GB"]
  L4["L4 2.0 GB"]
  L5["L5 0.4 GB"]
  L6["L6 0.1 GB"]
  api -->|uses| iapi
  oldjob -->|uses| ijob
  oldjob -->|mounts| v3f9c
  oldjob -->|mounts| bind
  iapi --> L1 & L2
  ijob --> L1 & L5 & L3
  itest --> L1 & L5 & L4
  iredis --> L6
```

### The big picture

Orca answers four different questions, with four different tools:

- **Can** I delete this? Does anything still need it? → *reference analysis* (strategies 1 to 4)
- **Am I allowed** to delete this? → *policy* (strategies 5, 6, 10, 16)
- **Which one first?** → *scoring* (strategies 8, 9)
- **Which group** of deletions gives me the space I need? → *the planner* (strategies 11, 12)

The whole pipeline (green is done, yellow is planned):

```mermaid
flowchart TD
  inv["Inventory<br/>everything Docker has"] --> g["Resource graph<br/>who needs whom"]
  g --> s1["1. Find the roots"]
  s1 --> s2["2-4. Mark what the roots need"]
  s2 --> s5["5. Give each resource a class"]
  s5 --> s6["6. Dependencies"]
  s6 --> s7["7. Reclaimable size"]
  s7 --> s8["8-9. Score and risk"]
  s8 --> plan[("GC plan<br/>orca plan")]
  plan --> s10["10-12. Choose what to delete<br/>and how much"]
  smart["16-21. Rules, heat, budgets<br/>Sprint 4"] -.-> s10
  s10 --> s13["13. Safe order"]
  s13 --> s14["14. Check again, delete, verify"]
  s14 --> audit["Report<br/>the audit log is done"]
  class inv,g,s1,s2,s5,s6,s7,s8,plan,s10,s13,s14 done
  class audit,smart planned
  classDef done fill:#d1e7dd,stroke:#198754,color:#0b3d22
  classDef planned fill:#fff3cd,stroke:#cc9a06,color:#4d3800
```

---

## Part 1: Can it go?

### 1. Find the roots

**In one sentence.** A *root* is something Orca must keep for sure. Every
decision starts from the roots.

There are two kinds of roots:

| Kind | Can the config turn it off? | Examples |
|---|---|---|
| **Absolute** | no, never | a running container; the label `orca.gc.protected`; a volume protected by the volume rules; build cache in use; build cache that shares storage with images |
| **Policy** | yes, each one | a stopped container used in the last 7 days; an image tag that matches `*:latest`; the resources of a project whose `com.orca.retention` time has not passed; build cache used in the last 7 days |

```mermaid
flowchart LR
  subgraph ABS["Absolute roots: the config cannot turn them off"]
    a1["running container"]
    a2["label orca.gc.protected"]
    a3["volume protected by the volume rules"]
    a4["build cache in use"]
    a5["build cache that shares storage with images"]
  end
  subgraph POL["Policy roots: each one can be turned off"]
    p1["stopped container used in the last 7 days"]
    p2["image tag that matches *:latest"]
    p3["project whose retention time has not passed"]
    p4["build cache used in the last 7 days"]
  end
```

A root also says **why** it keeps something:

- a **using** root keeps a resource because it is in use (a running
  container);
- a **protecting** root keeps it because a rule says so (a label or a
  policy).

This difference matters in strategy 5: a protected resource is shown as
PROTECTED, and a used one as "kept".

**Algorithm: find the roots**

- **Input:**
  - the inventory: every container, image, volume, build cache record and
    project, with their labels and times;
  - the policy: the `gc:` settings of the config file;
  - `now`: the time the inventory was collected.
- **Output:** a list of roots. Each root has the resource, a category,
  "absolute" or "policy", "using" or "protecting", and a reason in words.

```text
function findRoots(inventory, policy, now):
    absolute = []
    byPolicy = []
    for r in inventory:
        if r is a container:
            if r is running, paused or restarting:
                absolute.add(r, "running", using)
            if r has the label orca.gc.protected:
                absolute.add(r, "label", protecting)
            if r is stopped and now - r.lastUsed <= policy.stopped_container_retention:
                byPolicy.add(r, "container-retention", protecting)
        if r is an image:
            if r has the label orca.gc.protected:
                absolute.add(r, "label", protecting)
            if one of the tags of r matches policy.protected_tags:
                byPolicy.add(r, "protected-tag", protecting)
        if r is a volume:
            if the volume rules say PROTECTED:
                absolute.add(r, "volume-protection", protecting)
        if r is a build cache record:
            if r is in use by a running build:
                absolute.add(r, "build-in-use", using)
            if r shares its storage with images:
                absolute.add(r, "build-shared", using)
            if now - r.lastUsed <= policy.build_cache_retention:
                byPolicy.add(r, "cache-retention", protecting)
        if r is a project and policy.project_retention is on:
            if the retention time has not passed, or cannot be read:
                for m in the members of r:
                    byPolicy.add(m, "project-retention", protecting)
    return absolute + byPolicy          # absolute roots come first
```

Notes:

- `lastUsed` is the last time the resource was used, if Docker knows it.
  Otherwise it is the time the resource was created.
- Ages are measured from `now` (the inventory time), not from the clock. So
  the same inventory always gives the same roots.
- If the retention cannot be read (for example `com.orca.retention=abc`),
  Orca keeps the project. **When in doubt, Orca keeps.**
- **Cost:** one pass over all the resources, so O(N) for N resources.

**Example.**

| Root | Kind | Using or protecting | Reason |
|---|---|---|---|
| `api` | absolute | using | the container is running |
| `redis:latest` | policy | protecting | its tag matches `*:latest` |

`old-job` is not a root: it stopped 40 days ago, which is more than the
7-day retention.

**Why.** With roots, every rule has the same shape: "this is a root". A new
rule only adds roots; the rest of the algorithm does not change.

**Status: Done.** Code: `internal/modules/gc/roots.go`.

### 2. Mark everything the roots need

**In one sentence.** Start at the roots, follow every "needs" arrow, and
mark everything you reach. Whatever is never reached is a candidate for
deletion.

**Picture it.** Climbers on a cliff are tied to anchors with ropes. The
anchors are the roots. Anyone connected to an anchor, directly or through
other climbers, is safe. Only a climber with no rope to any anchor can fall.

The arrows that Orca follows:

| From | Arrow | To |
|---|---|---|
| container | uses | its image |
| container | mounts | its volumes |
| image | contains | each of its layers |
| image | built on | its parent image |
| layer | built on | the layer under it |
| build cache record | built on | its parent record |

Orca never follows an arrow into a bind mount (strategy 4).

**Algorithm: mark (a breadth-first search)**

- **Input:** the resource graph (the resources and the arrows), and the roots
  from strategy 1.
- **Output:** the set of marked resources. For each one, Orca also remembers
  which root reached it and from which resource, so it can explain the path
  later.

```text
function mark(graph, roots):
    reached = {}                          # resource -> (its root, where we came from)
    for kind in [absolute, policy]:       # absolute roots first
        queue = []
        for root in the roots of this kind:
            if root.resource not in reached:
                reached[root.resource] = (root, nothing)
                queue.append(root.resource)
        while queue is not empty:         # breadth-first search
            node = queue.pop_first()
            for next in graph.arrows_from(node):
                if next is a bind mount:
                    continue              # host data: never entered
                if next not in reached:
                    reached[next] = (reached[node].root, node)
                    queue.append(next)
    return reached
```

- **Why absolute roots first?** If a resource is kept by both kinds of root,
  Orca explains it with the absolute one, which is the stronger reason.
- **Cost:** each resource and each arrow is looked at once, so O(N + E) for
  N resources and E arrows.
- **The sweep.** After marking, everything not marked is a candidate. Today,
  the "sweep" only writes the plan. Deleting is Sprint 3.

**Example.** Step by step:

| Step | Taken from the queue | Newly marked | Queue after |
|---|---|---|---|
| start (absolute roots) | – | `api` | `api` |
| 1 | `api` | `api:2.1` | `api:2.1` |
| 2 | `api:2.1` | `L1`, `L2` | `L1`, `L2` |
| 3 | `L1` | – | `L2` |
| 4 | `L2` | – (`L1` is already marked) | empty |
| start (policy roots) | – | `redis:latest` | `redis:latest` |
| 5 | `redis:latest` | `L6` | `L6` |
| 6 | `L6` | – | empty |

```mermaid
flowchart LR
  api["api · ROOT<br/>container, running"]
  oldjob["old-job<br/>container"]
  iapi["api:2.1"]
  ijob["job:0.9"]
  itest["test:dev"]
  iredis["redis:latest · ROOT"]
  v3f9c["3f9c<br/>volume"]
  pgdata["pgdata<br/>volume"]
  bind["/home/me/data<br/>never entered"]
  L1["L1"]
  L2["L2"]
  L3["L3"]
  L4["L4"]
  L5["L5"]
  L6["L6"]
  api --> iapi
  oldjob --> ijob
  oldjob --> v3f9c
  oldjob --> bind
  iapi --> L1 & L2
  ijob --> L1 & L5 & L3
  itest --> L1 & L5 & L4
  iredis --> L6
  class api,iapi,L1,L2,iredis,L6 kept
  class oldjob,ijob,itest,v3f9c,pgdata,L3,L4,L5 cand
  class bind external
  classDef kept fill:#d1e7dd,stroke:#198754,color:#0b3d22
  classDef cand fill:#ffe5d0,stroke:#fd7e14,color:#4a2400
  classDef external fill:#e9ecef,stroke:#6c757d,color:#212529
```

Marked (green): `api`, `api:2.1`, `L1`, `L2`, `redis:latest`, `L6`.
Not marked (orange): `old-job`, `job:0.9`, `test:dev`, `3f9c`, `pgdata`,
`L3`, `L4`, `L5`.

**Explaining a decision.** Because Orca remembers where it came from, it can
print the whole path. `orca explain <layer L1> --why-not` prints something
like this:

```text
layer L1
KEPT: not a candidate, because it is reachable from a GC root:
  root: container api (absolute root: container is running)
  path: container api ─uses→ image api:2.1 ─contains→ layer L1
```

**Why not reference counting?** Docker already counts users ("is a
container using this image?"). That only says *used* or *not used*. Orca
also needs rules: keep a container that stopped yesterday, keep `latest`
images, keep an active project. With tracing, each rule is just one more
root, and the search gives the path that explains every decision.

**Status: Done.** Code: `internal/modules/gc/mark.go`.

### 3. Shared layers

**In one sentence.** A layer stays as long as at least **one** kept image
contains it.

This needs no extra code: it comes from strategy 2. The search marks a layer
as soon as it reaches it from *any* kept image.

The layers on a host form a tree: each layer points to the layer under it.
Images point to their top layer:

```mermaid
flowchart TD
  iapi["api:2.1"] -.->|top layer| L2["L2 0.3 GB"]
  ijob["job:0.9"] -.->|top layer| L3["L3 0.5 GB"]
  itest["test:dev"] -.->|top layer| L4["L4 2.0 GB"]
  iredis["redis:latest"] -.->|top layer| L6["L6 0.1 GB"]
  L2 -->|built on| L1["L1 1.0 GB<br/>shared by 3 images"]
  L3 -->|built on| L5["L5 0.4 GB<br/>shared by 2 images"]
  L4 -->|built on| L5
  L5 -->|built on| L1
  class iapi,iredis,L1,L2,L6 kept
  class ijob,itest,L3,L4,L5 cand
  classDef kept fill:#d1e7dd,stroke:#198754,color:#0b3d22
  classDef cand fill:#ffe5d0,stroke:#fd7e14,color:#4a2400
```

**Algorithm: is a layer kept?**

- **Input:** a layer, and the marks from strategy 2.
- **Output:** "kept" or "not kept".

```text
function layerIsKept(layer, reached):
    for image in the images that contain layer:
        if image in reached:
            return true          # one kept image is enough
    return false
```

**Example.**

- `L1` is in `api:2.1`, which is kept. So `L1` stays, even if every other
  image is deleted.
- `L5` is in `job:0.9` and `test:dev`. Neither is kept, so `L5` can go, but
  only when **both** images go (strategy 7).
- Deleting `job:0.9` alone frees only `L3` (0.5 GB), not its full 1.9 GB.

**Why.** Docker stores each layer only once. When you remove an image,
Docker keeps every layer that another image still uses. Counting such a
layer would promise space that never comes back. This is safety rule 4:
never delete a shared layer without recomputing who uses it.

**Status: Done.** Part of `internal/modules/gc/mark.go`.

### 4. Host data is never Docker's

**In one sentence.** Data that lives outside Docker's storage is shown as
**EXTERNAL**, and Orca never plans to delete it.

These are EXTERNAL:

- the folder of a bind mount, such as `/home/me/data`;
- an unused volume whose data is outside Docker: a volume with a non-local
  driver (NFS, cloud storage), or a local volume that points to a host
  folder.

```mermaid
flowchart LR
  subgraph DOCKER["Docker-owned: Orca may manage it, following the rules"]
    ctr["containers and their writable layers"]
    img["images and layers"]
    vol["local volumes"]
    bc["build cache"]
  end
  subgraph HOST["Host-owned: Orca never deletes it"]
    bind["bind mount folders<br/>for example /home/me/data"]
    ext["volumes stored outside Docker<br/>NFS, cloud, host folders"]
  end
  ctr -->|mounts| vol
  ctr -->|mounts| bind
  class bind,ext external
  classDef external fill:#e9ecef,stroke:#6c757d,color:#212529
```

**Algorithm: is it external?**

- **Input:** one resource, and the marks from strategy 2.
- **Output:** "external" or "not external".

```text
function isExternal(r, reached):
    if r is a bind mount:
        return true
    if r is a volume and its data is outside Docker and r not in reached:
        return true
    return false
```

An external volume that a running container uses is simply "kept". Also,
the search of strategy 2 never enters a bind mount, so a host folder is
never "reached" either.

**Example.** `/home/me/data` is EXTERNAL.

**Why.** The rule is simple:

- Docker-owned data: Orca may manage it, following the rules.
- Host-owned data: Orca never deletes it.

Even Docker never deletes a bind-mount folder when it removes a container.
Orca must not either.

**Status: Done.** Code: `classify` in `internal/modules/gc/analyze.go`, and
`mark.go`.

---

## Part 2: Is it allowed, and how much space?

### 5. Give each resource a class

**In one sentence.** Each resource gets exactly one class. Orca asks
questions in a fixed order, and the first "yes" decides.

| Class | Meaning | Can Sprint 3 delete it? |
|---|---|---|
| **SAFE** | not needed, no rule protects it, no doubt | yes, if it is selected |
| **REVIEW** | not needed, but a person should decide | only with a person's confirmation |
| **PROTECTED** | a rule protects it | never |
| **EXTERNAL** | its data is outside Docker | never |
| kept | in use: the search reached it | never (it is not in the candidate list) |

```mermaid
flowchart TD
  start["A resource"] --> q0{"Is it a layer<br/>or a log?"}
  q0 -->|yes| none["Not in the plan:<br/>freed with its image or container"]
  q0 -->|no| q1{"Is its data<br/>outside Docker?"}
  q1 -->|yes| EXT["EXTERNAL"]
  q1 -->|no| q2{"Does one of its own<br/>roots protect it?"}
  q2 -->|yes| PRO["PROTECTED"]
  q2 -->|no| q3{"Was it marked?"}
  q3 -->|yes| KEPT["kept, in use"]
  q3 -->|no| q4{"Is there any doubt?"}
  q4 -->|yes| REV["REVIEW"]
  q4 -->|no| SAFE["SAFE"]
  class EXT external
  class PRO protected
  class KEPT kept
  class REV review
  class SAFE safe
  classDef kept fill:#d1e7dd,stroke:#198754,color:#0b3d22
  classDef safe fill:#cfe2ff,stroke:#0d6efd,color:#052c65
  classDef review fill:#fff3cd,stroke:#cc9a06,color:#4d3800
  classDef protected fill:#e2d9f3,stroke:#6f42c1,color:#2a1a4a
  classDef external fill:#e9ecef,stroke:#6c757d,color:#212529
```

**Algorithm: classify**

- **Input:** one resource; the marks from strategy 2; the roots of this
  resource itself; the policy.
- **Output:** one class and a list of reasons, or "not in the plan".

```text
function classify(r, reached, rootsOf, policy):
    if r is a layer or a log:
        return "not in the plan"       # layers go with images, logs with containers
    if isExternal(r, reached):
        return EXTERNAL
    protecting = [root for root in rootsOf[r] if root is protecting]
    if protecting is not empty:
        return PROTECTED, reasons = protecting   # nothing after this can change it
    if r in reached:
        return "kept"                            # in use
    doubts = reviewChecks(r, policy)
    if doubts is empty:
        return SAFE
    return REVIEW, reasons = doubts
```

The doubts (the "review checks"):

```text
function reviewChecks(r, policy):
    doubts = []
    if now - r.lastUsed < policy.review.recent:              # default 24 hours
        doubts.add("created or used recently")
    if reclaimable(r) >= policy.review.large:                # default 10 GB
        doubts.add("large")
    if r is a tagged image with no registry digest:
        doubts.add("built locally: it can only be rebuilt")
    if r is a volume that is not anonymous and not labelled orca.gc.temporary:
        doubts.add("named or Compose volume: it may hold real data")
    if the size of r is unknown:
        doubts.add("size unknown")
    if r's label com.orca.project is not its Compose project:
        doubts.add("unclear project owner")
    return doubts
```

Strategy 6 adds one more doubt: "it can only be removed after something that
needs review".

**Cost:** one pass over all the resources, so O(N).

**Example.**

ADD that before deleting count the size of SAFE and REVIEW candidates, so the user can see how much space will be freed.

| Resource | The question that decided | Class |
|---|---|---|
| `/home/me/data` | outside Docker? yes | EXTERNAL |
| `redis:latest` | protected by its own root? yes (`*:latest`) | PROTECTED |
| `api`, `api:2.1` | marked? yes | kept |
| `old-job` | no doubt | SAFE |
| `job:0.9` | no doubt (pulled, so it can be pulled again) | SAFE |
| `3f9c` | no doubt (anonymous volume) | SAFE |
| `test:dev` | doubt: built locally | REVIEW |
| `pgdata` | doubt: named volume | REVIEW |

```mermaid
flowchart LR
  api["api<br/>kept"]
  oldjob["old-job<br/>SAFE"]
  iapi["api:2.1<br/>kept"]
  ijob["job:0.9<br/>SAFE"]
  itest["test:dev<br/>REVIEW"]
  iredis["redis:latest<br/>PROTECTED"]
  v3f9c["3f9c<br/>SAFE"]
  pgdata["pgdata<br/>REVIEW"]
  bind["/home/me/data<br/>EXTERNAL"]
  api --> iapi
  oldjob --> ijob
  oldjob --> v3f9c
  oldjob --> bind
  class api,iapi kept
  class oldjob,ijob,v3f9c safe
  class itest,pgdata review
  class iredis protected
  class bind external
  classDef kept fill:#d1e7dd,stroke:#198754,color:#0b3d22
  classDef safe fill:#cfe2ff,stroke:#0d6efd,color:#052c65
  classDef review fill:#fff3cd,stroke:#cc9a06,color:#4d3800
  classDef protected fill:#e2d9f3,stroke:#6f42c1,color:#2a1a4a
  classDef external fill:#e9ecef,stroke:#6c757d,color:#212529
```

**Why the order matters.** Protection is checked *before* "is it used?" and
before the doubts. So nothing that comes later (size, age, score) can turn a
PROTECTED resource into SAFE. This was tested in Sprint 2: when this check
was removed on purpose, 3 tests failed.

**Status: Done.** Code: `classify` in `internal/modules/gc/analyze.go`.

### 6. Dependencies

**In one sentence.** If A can only be deleted after B, Orca writes it down,
and A can never be "safer" than B.

Docker refuses to remove:

- an image while a container uses it, even a stopped container;
- a volume while a container mounts it;
- a parent image while a child image is built on it.

So a container must go **before** its image and its volumes, and a child
image **before** its parent. The plan lists these in `remove_first`.

Note that a "must go before" arrow points the **opposite way** from a
"needs" arrow: the container needs the image, so the container must go
first.

**Algorithm: dependencies**

- **Input:** the SAFE and REVIEW candidates, and the graph.
- **Output:** for each candidate, its `remove_first` list. Some SAFE
  candidates become REVIEW, with a reason.

```text
function dependencies(candidates, graph):
    # Part 1: who must go first?
    for c in candidates:
        for d in graph.resources_with_an_arrow_to(c):    # d needs c (project links ignored)
            if d is a SAFE or REVIEW candidate:
                c.remove_first.add(d)

    # Part 2: spread the doubts, until nothing changes
    repeat:
        changed = false
        for c in candidates:
            for d in c.remove_first:
                if d is REVIEW and this pair (c, d) was not handled yet:
                    c.reasons.add("can only be removed after " + d + ", which needs review")
                    if c is SAFE:
                        c.class = REVIEW
                    changed = true
    until not changed
```

**Why repeat?** A doubt can travel along a chain. Take a container, its
image (a child image), and the parent of that image. If the container is
REVIEW, the child image becomes REVIEW in round 1, and then the parent image
becomes REVIEW in round 2:

```mermaid
flowchart LR
  c["container<br/>REVIEW: 12 GB, large"] -->|"must go before"| child["child image<br/>SAFE → REVIEW, round 1"]
  child -->|"must go before"| parent["parent image<br/>SAFE → REVIEW, round 2"]
  c -->|"must go before"| v["volume<br/>SAFE → REVIEW, round 1"]
  class c,child,parent,v review
  classDef review fill:#fff3cd,stroke:#cc9a06,color:#4d3800
```

**Cost:** part 1 looks at each arrow once, O(E). Part 2 needs at most one
round per link of the longest chain, so O(depth × E).

**Example.**

- In the example host: `job:0.9` has `remove_first = [old-job]`, and so does
  `3f9c`. `old-job` is SAFE, so no class changes.
- Now imagine `old-job` had a 12 GB writable layer. It would be REVIEW
  (large). Then `job:0.9` and `3f9c` would become REVIEW too, with the
  reason *"can only be removed after container old-job, which needs
  review"*.

**Why.** Without this rule, an automatic run would try to delete a "SAFE"
image whose container needs a person's decision. Docker would refuse. Or
worse, the program might delete the container first, without asking anyone.

**Status: Done.** Code: `propagateDependencies` in
`internal/modules/gc/analyze.go`. The real deletion order is Sprint 3
(strategy 13).

### 7. Reclaimable size

**In one sentence.** Count only the space that really comes back, count
shared layers once, and when unsure, say "at least" instead of guessing
high.

A resource has two sizes:

- **total size:** how big it is;
- **reclaimable size:** how much disk comes back if you delete *only this
  one, now*.

```mermaid
flowchart TD
  t["test:dev<br/>total size 3.4 GB"] --> L4["L4 2.0 GB<br/>only test:dev uses it:<br/>counted for test:dev"]
  t --> L5["L5 0.4 GB<br/>shared with job:0.9 only:<br/>counted once, in the SAFE + REVIEW total"]
  t --> L1["L1 1.0 GB<br/>a kept image uses it:<br/>never counted"]
  class L4 review
  class L5 cand
  class L1 kept
  classDef kept fill:#d1e7dd,stroke:#198754,color:#0b3d22
  classDef review fill:#fff3cd,stroke:#cc9a06,color:#4d3800
  classDef cand fill:#ffe5d0,stroke:#fd7e14,color:#4a2400
```

**Algorithm A: the reclaimable size of one candidate**

- **Input:** one SAFE or REVIEW candidate.
- **Output:** a number of bytes, and "exact" or "at least".

```text
function ownReclaim(c):
    if c is a container:          return its writable layer + its log files
    if c is an image:             return the layers no other image uses   # Docker's Size - SharedSize
    if c is a volume:             return its size
    if c is a build cache record: return its size
    # if a part is unknown: count it as 0 and mark the result "at least"
```

For an image, a layer that only this image uses cannot be kept by another
image, so it surely comes back. Shared layers are not counted here, but in
algorithm B.

**Algorithm B: layers shared only by candidates**

- **Input:** a set S of candidate images (all the SAFE images, or all the
  SAFE and REVIEW images), and the marks.
- **Output:** the layers that come back only if *every* image in S is
  deleted.

```text
function sharedOnlyBy(S, layers, reached):
    result = []
    for l in layers:
        if fewer than 2 images use l:
            continue                     # already counted by algorithm A
        if l in reached:
            continue                     # a kept image needs it
        if every image that uses l is in S:
            result.add(l)
    return result
```

The plan totals:

```text
SAFE total          = sum of ownReclaim(SAFE candidates)
                      + size of sharedOnlyBy(SAFE images)
SAFE + REVIEW total = sum of ownReclaim(SAFE and REVIEW candidates)
                      + size of sharedOnlyBy(SAFE and REVIEW images)
```

**Example.**

| Candidate | Class | Total size | Reclaimable size |
|---|---|---|---|
| `old-job` | SAFE | 0.1 GB | 0.1 GB (its writable layer) |
| `job:0.9` | SAFE | 1.9 GB (L1 + L5 + L3) | 0.5 GB (L3) |
| `3f9c` | SAFE | 0.2 GB | 0.2 GB |
| `test:dev` | REVIEW | 3.4 GB (L1 + L5 + L4) | 2.0 GB (L4) |
| `pgdata` | REVIEW | 4.0 GB | 4.0 GB |

`L5` (0.4 GB) is used by `job:0.9` and `test:dev` only.

- SAFE images = {`job:0.9`}. `L5` is also used by `test:dev`, which is not
  in the set, so `L5` is not counted. **SAFE total = 0.1 + 0.5 + 0.2 =
  0.8 GB.**
- SAFE and REVIEW images = {`job:0.9`, `test:dev`}. Now `L5` is counted,
  once. **SAFE + REVIEW total = 0.8 + 2.0 + 4.0 + 0.4 = 7.2 GB.**

Adding up the total sizes would give 9.6 GB: 2.4 GB too much. It would count
`L1` twice (1.0 GB each time), although `L1` never goes, and `L5` twice.

**Algorithm C: finding the size of each layer**

The Docker API gives the size of each image, but not the size of each layer.
Orca finds layer sizes in this order:

```mermaid
flowchart TD
  q{"Running as root,<br/>on the local machine?"} -->|yes| db["Read Docker's layer database<br/>read-only: exact"]
  q -->|no| inf["Work the sizes out from the API:<br/>empty layer, build history, image totals<br/>exact when it works"]
  inf --> left{"Any size still unknown?"}
  left -->|no| ok["Exact total"]
  left -->|yes| lb["Count a lower bound<br/>shown as 'at least'"]
```

The "work it out" rules:

1. A layer with the special "empty layer" ID has size 0.
2. If an image's build history has exactly one non-zero step per real layer,
   each layer has the size of its step.
3. If an image has only **one** layer of unknown size, that size is the
   image size minus the sizes of its other layers. Repeat until nothing
   changes.

For example, `job:0.9` is 1.9 GB. If `L1` (1.0 GB) and `L5` (0.4 GB) are
known, then `L3` = 1.9 − 1.0 − 0.4 = 0.5 GB.

For the lower bound, Orca uses facts such as "the unknown layers of image X
add up to 3 GB". It counts a fact only when all of its layers are in the set
being added up. Rules 2, 3 and the lower bound work with Docker's classic
image store.

**Safety check.** If a total in the plan is ever bigger than what Docker
itself reports as used, the plan prints a `BUG:` warning.

**Why.** This is safety rule 5: never assume that the total size is the
reclaimable size. If the plan promised 9.6 GB and only 7.2 GB came back,
people would delete more than they need, for space that never comes back.

**Status: Done.** Code: `internal/modules/gc/reclaim.go` and
`internal/modules/layers/sizes.go`.

---

## Part 3: Which one first?

### 8. Score

**In one sentence.** A number that puts the SAFE and REVIEW candidates in
order, best first. **It never changes a class.**

The score has four parts:

| Part | Weight | Meaning in simple words | Value |
|---|---|---|---|
| reclaim | +0.5 | how much space it frees, on a log scale, compared with the largest candidate | 0 to 1 |
| age | +0.3 | how long it has not been used; full points at 90 days | 0 to 1 |
| activity | −0.2 | its project was active recently; full penalty if active today, none after 30 days | 0 to 1 |
| ambiguity | −0.3 | unclear owner or unknown size | 0 or 1 |

```mermaid
flowchart LR
  r["reclaim<br/>0 to 1"] -->|"× 0.5"| s(("score"))
  a["age<br/>0 to 1"] -->|"× 0.3"| s
  act["project activity<br/>0 to 1"] -->|"× −0.2"| s
  amb["ambiguity<br/>0 or 1"] -->|"× −0.3"| s
```

**Algorithm: score**

- **Input:** one candidate; `maxReclaim`, the largest reclaimable size of
  all the candidates; `now`; the weights `w`.
- **Output:** a score between −50 and 80, and its four parts.

```text
function score(c, maxReclaim, now, w):
    reclaim = log(1 + c.reclaimable) / log(1 + maxReclaim)        # 0 to 1
    age = min((now - c.lastUsed) / 90 days, 1)                    # 0 to 1
    activity = 0
    if c belongs to a project:
        activity = 1 - min((now - project.lastActivity) / 30 days, 1)   # 1 = active today
    ambiguity = 1 if (unclear owner or unknown size) else 0
    return 100 * (w.reclaim * reclaim + w.age * age
                  - w.activity * activity - w.ambiguity * ambiguity)
```

With the default weights (0.5, 0.3, 0.2, 0.3), the best possible score is
100 × (0.5 + 0.3) = 80, and the worst is 100 × (−0.2 − 0.3) = −50. You can
change the weights in `gc.weights`.

**Why a log scale for size?** Compare a 1 GB candidate with a 50 GB one:

| Scale | 1 GB gets | 50 GB gets |
|---|---|---|
| linear (1 / 50) | 0.02 | 1 |
| log (what Orca uses) | 0.84 | 1 |

With a linear scale, one huge image would make every other candidate look
worthless. With a log scale, size still counts a lot, but age matters too.

**Example.** The largest candidate is `pgdata` (4 GB). No resource belongs to
a project, so activity is 0 for all of them.

| Candidate | Class | reclaim | age | Score |
|---|---|---|---|---|
| `pgdata` | REVIEW | 1.000 (4 GB) | 1.000 (100 days) | 80.0 |
| `test:dev` | REVIEW | 0.969 (2 GB) | 0.667 (60 days) | 68.4 |
| `job:0.9` | SAFE | 0.906 (0.5 GB) | 0.444 (40 days) | 58.6 |
| `3f9c` | SAFE | 0.865 (0.2 GB) | 0.444 (40 days) | 56.6 |
| `old-job` | SAFE | 0.833 (0.1 GB) | 0.444 (40 days) | 55.0 |

The plan sorts by class first, then by score: `job:0.9`, `3f9c`, `old-job`
(SAFE), then `pgdata`, `test:dev` (REVIEW). `pgdata` has the best score, but
it is still REVIEW: **a high score never makes something safe.**

**Status: Done.** Code: `score` in `internal/modules/gc/analyze.go`. Planned
for Sprint 3 (§8 of its plan): split it into a safety score, a reclaim score
and a priority score (`priority = reclaim × safety`).

### 9. Risk and efficiency

**In one sentence.** *Risk* says how bad it would be if deleting this was a
mistake. *Efficiency* is the space freed for each unit of risk.

**Algorithm: risk and efficiency**

- **Input:** one SAFE or REVIEW candidate.
- **Output:** a risk number (1 to 16) and an efficiency (bytes per unit of
  risk).

```text
function risk(c):
    if c is build cache:                n = 1   # the next build makes it again
    if c is an untagged image:          n = 1   # nothing uses its name
    if c is a pullable image:           n = 2   # docker pull it again
    if c is a container:                n = 3   # the files it wrote are lost
    if c is an anonymous volume:        n = 4   # its data is lost (usually scratch data)
    if c is a locally built image:      n = 5   # it must be rebuilt from source
    if c is a named or Compose volume:  n = 8   # it may be real data
    if c is REVIEW:                     n = n * 2
    return n

function efficiency(c):
    return c.reclaimable / risk(c)
```

**Example.**

| Candidate | Reclaimable | Risk | Efficiency |
|---|---|---|---|
| `job:0.9` | 0.5 GB | 2 (pullable image) | 250 MB |
| `pgdata` | 4.0 GB | 16 (named volume, 8, doubled for REVIEW) | 250 MB |
| `test:dev` | 2.0 GB | 10 (local build, 5, doubled for REVIEW) | 200 MB |
| `3f9c` | 0.2 GB | 4 (anonymous volume) | 50 MB |
| `old-job` | 0.1 GB | 3 (container) | 33 MB |

`job:0.9` and `pgdata` have the same efficiency, but `pgdata` is REVIEW.
Efficiency helps to order the work. It does not decide what is allowed: the
class does.

**Status: Done.** It is shown in `orca plan --details` and in the JSON plan.
Sprint 3 will use it to order the work.

---

## Part 4: Deleting (Sprint 3)

The plan for this part is in
`dev-staff/orca-developer-guide/06-sprint-3-policy-execution.md`.

### 10. The selection funnel

**In one sentence.** Each run filters the candidates down to the set it is
allowed to delete. A filter can only remove candidates, never add them.

```mermaid
flowchart TD
  all["SAFE and REVIEW candidates"] --> f1{"REVIEW, and no<br/>--include-review?"}
  f1 -->|yes| out["Not deleted in this run"]
  f1 -->|no| f2{"Is this type enabled?<br/>volumes are off by default"}
  f2 -->|no| out
  f2 -->|yes| f3{"Do the rules allow it?"}
  f3 -->|no| out
  f3 -->|yes| f4{"Score at least min_score?"}
  f4 -->|no| out
  f4 -->|yes| f5{"Has its retention<br/>time passed?"}
  f5 -->|no| out
  f5 -->|yes| ok["Allowed set<br/>strategy 11 decides how many"]
```

**Algorithm: allowed set (sketch)**

- **Input:** the plan; the policy; the options of the command (for example
  `--include-review`).
- **Output:** the allowed candidates, not yet ordered and not yet limited.

```text
function allowed(plan, policy, options):
    result = []
    for c in plan.candidates:
        if c.class is PROTECTED or EXTERNAL:          continue   # never
        if c.class is REVIEW and not options.include_review: continue
        if not policy.enabled(c.type):                continue   # volumes: off by default
        if not policy.allows(c):                      continue   # rules, strategy 16
        if c.score < policy.min_score(c.type):        continue   # for example 60 for images
        if c is still inside its retention time:      continue
        result.add(c)
    return result
```

**Volumes need explicit permission.** Even an unused volume is kept, unless
a rule says it may go, because *unused* does not mean *not needed*.

**Example.** Volumes are off, there is no `--include-review`, and `min_score`
is 50. The allowed set is `old-job` and `job:0.9`.

**Status: Done.** Code: `internal/modules/gc/deletion.go`.

### 11. Greedy selection until the target

**In one sentence.** Sort the allowed candidates, best first. Take the best
one, then the next one, until enough space is freed.

**Algorithm: greedy selection (sketch)**

- **Input:** the allowed candidates (strategy 10), and `required`, the
  number of bytes to free (strategy 12).
- **Output:** the selected candidates.

```text
function greedy(allowed, required):
    sort allowed by priority, best first
    selected = []
    recovered = 0
    for c in allowed:
        if recovered >= required:
            break                         # target reached
        if c is still safe:
            selected.add(c)
            recovered = recovered + c.reclaimable
    return selected
```

**Cost:** O(n log n), because of the sort.

```mermaid
flowchart TD
  sort["Sort the allowed candidates, best first"] --> check{"recovered ≥ required?"}
  check -->|yes| stop1(["Stop: target reached"])
  check -->|no| more{"Any candidate left?"}
  more -->|no| stop2(["Stop: not enough candidates"])
  more -->|yes| next["Take the next candidate"]
  next --> safe{"Is it still safe?"}
  safe -->|no| check
  safe -->|yes| take["Select it<br/>recovered = recovered + its size"]
  take --> check
```

**Example** (from the Sprint 3 plan). We must free 25 GB.

| Candidate | Size | Score |
|---|---|---|
| A | 10 GB | 97 |
| B | 8 GB | 93 |
| C | 20 GB | 90 |
| D | 2 GB | 82 |

| Step | Candidate | recovered before | Action | recovered after |
|---|---|---|---|---|
| 1 | A | 0 GB | take | 10 GB |
| 2 | B | 10 GB | take | 18 GB |
| 3 | C | 18 GB | take | 38 GB |
| 4 | D | 38 GB, that is 25 GB or more | stop | 38 GB |

**Why greedy first.** It is simple, fast and predictable. Every choice is
easy to explain: "it was the best candidate left".

**Its weakness.** C + A (30 GB) would reach the target with **2** deletions
instead of 3. Finding the smallest group of deletions that frees enough
space is a version of the **knapsack problem**. Trying every group takes
2ⁿ steps: with 30 candidates, that is more than a billion groups. So version
1 stays greedy, and a smarter "minimum-deletion" selection comes later
(§23 of the Sprint 3 plan).

> **Think about it.** If the only goal were "as few deletions as possible",
> taking the *largest* candidates first would always give the best answer.
> The problem becomes hard when we also want low risk and a good score at
> the same time.

**Notes for the implementation.** These are suggestions from the Sprint 2
work. The sprint plan does not cover them yet.

- **Dependencies travel together.** In the example host, `job:0.9` can only
  go after `old-job`. So the selection should treat `{old-job, job:0.9}` as
  one unit of 0.6 GB, with the least safe class of its members.
- **Shared layers come back only in groups** (strategy 7). Choosing
  candidates one by one counts too little for a group.
- **Stop on the measured number.** After each deletion, measure the free
  space and stop on the real number. The estimates can be lower bounds, and
  stopping on them would delete more than needed.

**Status: Done**, except stopping on the measured free space: a run
deletes the whole set it selected. Code: `internal/modules/gc/selection.go`.

### 12. Disk pressure

**In one sentence.** How full the disk is decides whether GC should run, and
how much it must free.

```mermaid
flowchart LR
  N["NORMAL<br/>under 70%"] --> W["WARNING<br/>70% to 85%"] --> C["CRITICAL<br/>85% to 95%"] --> E["EMERGENCY<br/>95% and more"]
  class N ok
  class W warn
  class C crit
  class E emer
  classDef ok fill:#d1e7dd,stroke:#198754,color:#0b3d22
  classDef warn fill:#fff3cd,stroke:#cc9a06,color:#4d3800
  classDef crit fill:#ffe5d0,stroke:#fd7e14,color:#4a2400
  classDef emer fill:#f8d7da,stroke:#dc3545,color:#58151c
```

**Algorithm: pressure level and required space**

- **Input:** the size of the disk, the used bytes, the thresholds (warning,
  critical, emergency) and the target (for example 75%).
- **Output:** the level, and `required`, the number of bytes to free.

```text
function pressure(capacity, used, t, target):
    percent = 100 * used / capacity
    if percent >= t.emergency:   level = EMERGENCY
    elif percent >= t.critical:  level = CRITICAL
    elif percent >= t.warning:   level = WARNING
    else:                        level = NORMAL
    required = max(0, used - target * capacity)
    return level, required
```

The level part exists today: `orca report` shows it, and the thresholds are
under `disk:` in the config. The `required` part is done too: it is the
default goal of the deletion set (`disk.target`).

**Example.** The disk is 288 GB and 280 GB are used: 97%, so EMERGENCY. The
target is 75%, which is 216 GB. So `required` = 280 − 216 = 64 GB. Orca does
not "delete until 75%": it computes the amount, then picks just enough
candidates (strategy 11).

| Level | Planned behavior |
|---|---|
| NORMAL | nothing to do |
| WARNING | warn, and suggest a plan |
| CRITICAL | start GC down to the target (the planned daemon default: start at 85%, target 70%) |
| EMERGENCY | `orca gc --emergency`: stronger cleanup, but still inside the rules, and never running containers |

The Sprint 3 plan names the third level PRESSURE and uses 80/85/95%. The
code names it CRITICAL and uses 70/85/95%. See
[Open questions for the team](#open-questions-for-the-team).

**Status:** the levels are **Done** (`internal/modules/pressure`). Using them
to start GC is **Sprint 3** (§21, §22) and **Sprint 4** (§11).

### 13. Deleting in a safe order

**In one sentence.** Delete things in an order where nothing is removed
while something else still needs it. This is a **topological sort**.

**Picture it.** Getting dressed: socks must go on before shoes, but a shirt
can go on at any time. A topological sort finds an order that respects every
"before" rule.

**Algorithm: deletion order (Kahn's algorithm)**

- **Input:** the selected candidates, and the arrows "a must go before b"
  (from `remove_first`).
- **Output:** an ordered list, or an error if the arrows form a loop.

```text
function deletionOrder(items, arrows):
    waiting = {}                      # how many items must go before each item
    for item in items:
        waiting[item] = 0
    for (a, b) in arrows:
        waiting[b] = waiting[b] + 1
    ready = [item for item in items if waiting[item] == 0]
    order = []
    while ready is not empty:
        a = remove the first item of ready     # sorted, so the order is always the same
        order.append(a)
        for each arrow (a, b):
            waiting[b] = waiting[b] - 1
            if waiting[b] == 0:
                ready.add(b)
    if length(order) < length(items):
        error "the arrows form a loop: refuse to delete"
    return order
```

**Cost:** O(N + E).

**Example.** Suppose every SAFE and REVIEW candidate was selected:

```mermaid
flowchart LR
  oldjob["old-job<br/>container"] -->|"must go before"| ijob["job:0.9<br/>image"]
  oldjob -->|"must go before"| v["3f9c<br/>volume"]
  itest["test:dev<br/>image"]
  pg["pgdata<br/>volume"]
```

| Step | ready (sorted by name) | Take | Now ready |
|---|---|---|---|
| start | `old-job`, `pgdata`, `test:dev` | – | – |
| 1 | `old-job`, `pgdata`, `test:dev` | `old-job` | `3f9c`, `job:0.9` |
| 2 | `3f9c`, `job:0.9`, `pgdata`, `test:dev` | `3f9c` | – |
| 3 | `job:0.9`, `pgdata`, `test:dev` | `job:0.9` | – |
| 4 | `pgdata`, `test:dev` | `pgdata` | – |
| 5 | `test:dev` | `test:dev` | – |

Order: `old-job`, `3f9c`, `job:0.9`, `pgdata`, `test:dev`.

When several items are ready, a fixed rule picks one, so the order is always
the same. The Sprint 3 plan gives a typical order: build cache, stopped
containers, images, volumes. But the arrows always come first.

If the arrows form a loop, the data is wrong (Docker's graph has no loops),
so Orca refuses to delete rather than guess. Orca already computes the
arrows today: they are the `remove_first` lists of the plan.

**Status: Done.** Code: `internal/modules/gc/order.go`; `orca gc` deletes in
this order.

### 14. Check again, delete, verify

**In one sentence.** Just before each deletion, check again that the
resource is still garbage. Then delete it through Docker, check that it is
gone, measure the space that came back, and write it in the audit log.

**Why check again?** A plan can be minutes or days old. Things change in the
meantime. This is called the *time-of-check to time-of-use* problem
(TOCTOU):

```mermaid
sequenceDiagram
    participant O as Orca
    participant D as Docker
    actor Dev as Developer
    O->>D: 10:00 make a plan. Is job:0.9 used?
    D-->>O: No
    Dev->>D: 10:02 docker run job:0.9
    O->>D: 10:03 before deleting. Is job:0.9 used?
    D-->>O: Yes, by a new container
    Note over O: SKIP job:0.9 and write the reason in the audit log
```

**Is the plan still valid?** Every plan already contains `inventory.snapshot`
(a hash of the Docker state) and `policy.version` (a hash of the rules). At
execution time, Orca compares them with the current ones. If they are
different, it stops and asks for a new plan.

**Algorithm: execute (sketch)**

- **Input:** the plan file; the ordered list (strategy 13); the policy;
  `required`, if there is a target.
- **Output:** a report (completed, skipped and failed items, with reasons),
  and one audit record per item.

```text
function execute(plan, order, policy, required):
    if plan.snapshot != snapshot of Docker now or plan.policy_version != policy.version:
        stop: "Docker or the rules changed since the plan: make a new plan"
    freed = 0
    for c in order:
        # 1. VALIDATING: ask Docker again
        if c no longer exists:
            record SKIPPED, "already gone"; continue
        if c is now used, protected or changed, or its class changed:
            record SKIPPED, with the reason; continue
        # 2. EXECUTING: only through Docker or BuildKit
        before = disk used
        result = ask Docker to remove c
        tries = 1
        while result is an error that can be retried and tries < policy.max_tries:
            wait, a little longer each time
            result = ask Docker to remove c
            tries = tries + 1
        if result is an error:
            record FAILED, with the error
            if policy.on_error is "abort": stop
            continue
        # 3. VERIFYING
        if Docker still lists c:
            record FAILED, "still there"; continue
        record COMPLETED, recovered = before - disk used
        freed = freed + (before - disk used)
        if required is set and freed >= required:
            stop                      # measured space, not estimated (see strategy 11)
```

Each item moves through these states:

```mermaid
stateDiagram-v2
    [*] --> PENDING
    PENDING --> VALIDATING
    PENDING --> ABORTED: the run was stopped
    VALIDATING --> SKIPPED: changed since the plan
    VALIDATING --> EXECUTING: still garbage
    EXECUTING --> EXECUTING: error that can be retried
    EXECUTING --> FAILED: error
    EXECUTING --> VERIFYING: Docker accepted
    VERIFYING --> COMPLETED: gone, space measured
    VERIFYING --> FAILED: still there
    COMPLETED --> [*]
    SKIPPED --> [*]
    FAILED --> [*]
    ABORTED --> [*]
```

**The SAFE check.** "Still garbage" has an exact meaning, the definition of
`01-developer-guide.md` §4.6, and Orca checks all of it right before every
attempt to delete:

```text
SAFE = not a GC root
       AND not reachable from a GC root
       AND no active references
       AND policy permits deletion
       AND resource type supports safe deletion
       AND pre-delete validation succeeds
```

```text
function safe(c, look, run):          # look: Docker as it is now
    if c's type is not container, image, volume or build cache,
       or c's data is outside Docker:          fail "type supports safe deletion"
    if c is a root (running, in use, protected): fail "not a GC root"
    if a root reaches c:                       fail "not reachable from a GC root"
    if something uses or mounts c, and run has not removed it:
                                               fail "no active references"
    if the current policy skips c:             fail "policy permits deletion"
    if c changed since the plan:               fail "pre-delete validation succeeds"
    return a proof for this attempt            # the removal call needs it
```

A failing clause makes the item SKIPPED, with the clause in the reason. A
REVIEW candidate a person chose can pass: its class decides who chooses it,
not whether deleting it is safe.

**When something fails:**

- There is no "undo": a Docker deletion cannot be reversed.
- Depending on the policy, Orca continues with the next item, or stops at
  the first error.
- It retries only errors that can be retried, a limited number of times,
  with a wait in between.
- A failed deletion is never reported as a success.
- After a crash, `orca recover` compares the saved operation log with
  Docker. It never just continues deleting.

**Only supported ways to delete.** Orca deletes only through Docker's own
operations (remove an image, a container or a volume) and through BuildKit's
prune. It never runs `rm -rf /var/lib/docker/...`.

**The audit log.** Every operation is saved as a JSON record, for example:

```json
{
  "operation": "remove_image",
  "resource": "sha256:...",
  "size": 5520000000,
  "reason": ["unused", "retention_expired", "registry_available"],
  "status": "success",
  "recovered": 5512345678
}
```

**Status: Done**: checking again (the SAFE check, `internal/modules/gc/safe.go`
and `internal/modules/executor/safe.go`), deleting one resource per call and
verifying (`internal/modules/executor`, `internal/drivers/docker/remove.go`),
and the audit log (one `gc-run-<time>.jsonl` per run; `status` is
`COMPLETED`, `SKIPPED`, `FAILED` or `ABORTED`), and the error policy: if a
deletion fails, Orca continues with the rest, except what must wait for it
(`gc.on_error: continue`, the default), or stops (`abort`); the report says
`SUCCESS`, `PARTIAL SUCCESS` or `FAILED`. A transient failure (Docker not
answering, a dropped connection, a busy mount) is retried after a new
check (`gc.retry`). A run that did not finish (a crash) is reconciled with
Docker by `orca recover`, which never deletes; deletion waits until it has.

### 15. Modes and safety levels

This part is a set of settings, not an algorithm. It decides how much a
person is involved, and how much an automatic run may touch.

**Modes:**

| Command | What it does |
|---|---|
| `orca gc --dry-run` | shows the plan and changes nothing |
| `orca gc --interactive` | asks `Delete? [y/N]` for each candidate, then the same typed confirmation for the approved ones |
| `orca gc --plan` | writes a plan file that a person can read (YAML, `gc-plan-<time>.yaml`) |
| `orca gc --execute <plan>` | runs exactly that file, after a warning counting what it deletes by type and a typed confirmation such as `DELETE 54.2GB` |

```mermaid
flowchart LR
  p["orca gc --plan"] --> f[("plan file")]
  f --> h["A person reads it"]
  h --> e["orca gc --execute plan file"]
  e --> c{"WARNING, then<br/>Type: DELETE 54.2GB"}
  c -->|typed correctly| run["Strategy 14:<br/>check, delete, verify"]
  c -->|anything else| nothing["Nothing is deleted"]
```

**Safety levels** for automatic runs:

| Level | What it may delete |
|---|---|
| 0 | nothing: analysis only (`orca daemon` plans and logs) |
| 1 | the safe Docker reclaimables (SAFE candidates). **The default for automatic runs.** |
| 2 | also REVIEW candidates that the deletion policy allows |
| 3 | stronger cleanup (not defined yet: refused) |
| 4 | experimental features (not defined yet: refused) |

At every level, Orca never touches running containers (no version 1 code
does), never deletes bind-mount data, deletes volumes only when a rule
allows it, and never touches `overlay2` directly.

**Status:** the modes are **Done** (`internal/controller/cli/gc.go`).
`orca daemon` (`internal/modules/scheduler`) runs after an explicit
`scheduler.enabled: true`, at `scheduler.level` 0, 1 (default) or 2:
**Done**. Levels 3 and 4 are refused until something defines them
(Sprint 4 and 5).

---

## Part 5: Smarter decisions (Sprint 4)

The plan for this part is in
`dev-staff/orca-developer-guide/07-sprint-4-developer-aware-gc.md`.

### 16. Rules and their priority

**In one sentence.** When several rules apply to the same resource, the
most specific rule wins, in a fixed order.

```mermaid
flowchart TD
  r["Which retention applies<br/>to this resource?"] --> a{"Label<br/>orca.gc.protected?"}
  a -->|yes| keep["Keep it, always"]
  a -->|no| b{"A rule for<br/>its project?"}
  b -->|yes| useb["Use the project rule"]
  b -->|no| c{"A rule for its type?<br/>images, containers..."}
  c -->|yes| usec["Use the type rule"]
  c -->|no| d{"A global rule?"}
  d -->|yes| used["Use the global rule"]
  d -->|no| def["Use the default safety rule"]
```

**Algorithm: which retention applies (sketch)**

- **Input:** one resource, and the config.
- **Output:** the retention time that applies to it, or "keep forever".

```text
function retentionFor(r, config):
    if r has the label orca.gc.protected:
        return "keep forever"
    if config.projects[r.project] has a retention:   value = that retention
    elif config[r.type] has a retention:             value = that retention
    elif config.global has a retention:              value = that retention
    else:                                            value = the default safety retention
    return clamp(value, minimum, maximum)            # a typo cannot make it 1 minute
```

**Example.** The global retention is 30 days. The project `medical-rag` sets
90 days. A `medical-rag` image that has not been used for 45 days is kept.

More image rules are planned: keep the latest N images of each repository,
and keep tagged and production images.

**Status: partly Done.** The first rules already exist as policy roots
(strategy 1): stopped-container retention, protected tags, project retention
(`com.orca.retention`) and build cache retention. The priority order and the
per-type and per-project rules are **Done** too (`gc.<type>`, `projects:`).
The rest is **Sprint 4** (§3).

### 17. The heat model

**In one sentence.** Put each resource in a group, HOT, WARM, COLD or ICE,
based on how recently and how often it is used, and use that in the score.

Two classic cache strategies, in simple words:

| Strategy | Throws away first | Problem |
|---|---|---|
| **LRU**, least recently used | what was used the longest time ago | if you run a very old image just once, it looks "hot" again |
| **LFU**, least frequently used | what is used the fewest times | something used 500 times last year looks important forever, unless the counts fade over time |

Neither of them knows about size or sharing. So Orca does not use pure LRU
or LFU. It mixes recency, frequency (fading over time), size, sharing and
the cost to get it back, in one score.
`dev-staff/docker-gc-knowledge/07-cache-eviction-policies.md` comes to the
same conclusion.

| Group | Meaning | Effect |
|---|---|---|
| HOT | used recently and often | strongly kept |
| WARM | used now and then | kept normally |
| COLD | rarely used | candidate |
| ICE | very old and not used | high priority for deletion |

```mermaid
stateDiagram-v2
    HOT --> WARM: used less often
    WARM --> COLD: rarely used
    COLD --> ICE: very old, not used
    WARM --> HOT: used often again
    COLD --> HOT: used often again
    ICE --> HOT: used often again
```

**Algorithm: heat group (sketch)**

- **Input:** the last use of the resource; how many times it was used
  recently (from the history); `now`.
- **Output:** HOT, WARM, COLD or ICE.

```text
function heat(r, history, now):        # the numbers are only examples
    days = days since r.lastUsed
    uses = number of uses in the last 30 days
    if days <= 1 and uses >= 5:  return HOT
    if days <= 14:               return WARM
    if days <= 90:               return COLD
    return ICE
```

Sprint 4 will choose the real numbers. To make old popularity fade, a common
trick is to divide all the use counts by 2 at regular times.

**It needs history.** Docker only tells Orca when something was last used,
and not for everything. To count uses, Orca must watch Docker's events over
time and save them (an optional SQLite database). Without this history, Orca
still works, but its ranking is less precise.

The heat group changes the ranking only, never the class.

**Status: Sprint 4** (§8 to §10 of its plan).

### 18. Project budgets

**In one sentence.** Each project can have a storage budget. A project that
uses more than its budget gets **its own** candidates cleaned first.

**Algorithm: budget order (sketch)**

- **Input:** the candidates; each project's used space and budget.
- **Output:** the candidates in a new order.

```text
function budgetOrder(candidates, projects):
    for p in projects that have a budget:
        p.ratio = p.used / p.budget            # 2.25 means 225% of the budget
    sort candidates by:
        1. the ratio of their project, if it is over 1, largest first
        2. then the score, best first
    return candidates
```

**Example.**

| Project | Budget | Used | Used / budget |
|---|---|---|---|
| A | 100 GB | 70 GB | 70% |
| B | 20 GB | 45 GB | 225%: cleaned first |
| C | 50 GB | 50 GB | 100% |

B's candidates come before A's, even if A has a bigger candidate. Another
project never "pays" for B. And a budget never makes a PROTECTED resource
SAFE. This starts as a report (`orca projects --budgets`). Applying it
automatically comes later, and only if you turn it on.

Shared layers can be counted in three ways, chosen in the config:

- only what a project owns alone;
- the cost of a shared layer split between the projects that use it;
- a separate "shared" pool.

**Status: Sprint 4** (§1 and §2 of its plan).

### 19. Build cache lifecycle

**In one sentence.** Clean the build cache by type, age and project
activity, but let BuildKit do the deleting.

```mermaid
stateDiagram-v2
    [*] --> Created: docker build
    Created --> Used: a build reuses it
    Used --> Used: reused again
    Used --> Stale: not used for a long time
    Stale --> Used: reused again
    Stale --> Dead: no future build can use it
    Dead --> [*]: BuildKit prune removes it
```

**Algorithm: keep the cache under a maximum size (sketch)**

- **Input:** the build cache records; the maximum total size; the priority
  of each type.
- **Output:** the records to give to BuildKit's prune.

```text
function trimCache(records, maxSize):
    total = sum of the sizes of records
    sort records by (type priority, last used)      # lowest priority first, then oldest
    toPrune = []
    for r in records:
        if total <= maxSize:
            break
        if r is a root (in use, shared, or recent):
            continue
        toPrune.add(r)
        total = total - r.size
    ask BuildKit to prune toPrune
```

The Sprint 4 plan gives example type priorities (`source.local` 1,
`exec.cachemount` 2, `regular` 3, `frontend` 4). It also keeps an active
project's cache longer (7 days) than an inactive project's (2 days).

**Today**, the plan keeps build cache used in the last 7 days. It never
counts cache that is in use or that shares storage with images. The Sprint 2
plan asked for "the last N records of each build". A time window was used
instead, because it is predictable and matches BuildKit's own setting.

**Status: partly Done.** The rest is **Sprint 4** (§5 of its plan).

### 20. Generations

**In one sentence.** Check new things often, and old, stable things rarely.
The idea comes from the "generations" of the Java garbage collector, but
here it only saves checking time.

| Generation | What is in it | Checked |
|---|---|---|
| 0 | new build cache, recent containers, recent dangling images | often |
| 1 | unused images, older cache, unused named volumes | sometimes |
| 2 | base images, production and protected resources | rarely |

```mermaid
flowchart LR
  g0["Generation 0<br/>new things"] -->|"checked every cycle"| chk(("check"))
  g1["Generation 1<br/>older things"] -->|"checked every few cycles"| chk
  g2["Generation 2<br/>stable things"] -->|"checked rarely"| chk
```

**Algorithm: what to check in this cycle (sketch)**

- **Input:** the cycle number `k`.
- **Output:** the generations to check now.

```text
function generationsToCheck(k):     # the numbers are only examples
    result = [0]
    if k % 4 == 0:  result.add(1)
    if k % 24 == 0: result.add(2)
    return result
```

A generation only changes **how often** Orca checks. It never changes a
class or a protection.

**Status: Sprint 4** (§8.1 of its plan).

### 21. Limits for automatic runs

**In one sentence.** An automatic run (`orca daemon`) can only do a small
amount of harm.

**Algorithm: when to stop an automatic run (sketch)**

- **Input:** what the run has done so far; the limits in the config.
- **Output:** "continue" or "stop".

```text
function mustStop(run, limits):
    if another GC is already running:              return true    # one GC at a time (a lock)
    if run.bytesDeleted >= limits.max_delete_per_run:  return true    # for example 20 GB
    if run.objectsDeleted >= limits.max_objects_per_run: return true  # for example 20 images
    if run.timeSpent >= limits.max_run_time:       return true
    if run.hadError:                               return true    # no person is there to ask
    return false
```

Automatic runs use Safety Level 1 only, unless the config says otherwise.

**Why.** If something goes wrong in an automatic run, the damage is limited
to one small batch.

**Status:** partly **Done** with `orca daemon`: one GC at a time (the
`gc.lock` run lock), stop at the first error (`on_error: abort` forced),
Level 1 by default (`scheduler.level`), `gc.max_deletion` as the per-run
byte cap, and since Sprint 4 `scheduler.max_objects` (default 100) and
`scheduler.max_run_time` (default 30m) per daemon cycle.

---

## Part 6: Research (Experimental, Sprint 5)

The plan for this part is in
`dev-staff/orca-developer-guide/08-sprint-5-experimental.md`. It only works
with `--experimental` **and** an explicit setting in the config.

### 22. Removing single layers

**In one sentence.** Instead of deleting a whole image, remove only those of
its layers that can be downloaded again from a registry, and download them
back when they are needed. This is called *eviction* and *rehydration*.

```mermaid
flowchart TD
  img["An image"] --> base["base layer<br/>KEEP: many images use it"]
  img --> rt["runtime layer<br/>EVICT: the registry has it, checked"]
  img --> dep["dependencies layer<br/>EVICT: the registry has it, checked"]
  img --> app["application layer<br/>KEEP: built here, no other copy"]
  class base,app kept
  class rt,dep cand
  classDef kept fill:#d1e7dd,stroke:#198754,color:#0b3d22
  classDef cand fill:#ffe5d0,stroke:#fd7e14,color:#4a2400
```

**Algorithm: may this layer be evicted? (sketch)**

- **Input:** one layer.
- **Output:** "yes" or "no".

```text
function mayEvict(layer):
    if a running container needs layer:                         return no
    if a protected image needs layer:                           return no
    if repository, image digest and layer digest are not saved: return no
    if the registry does not answer 200 to HEAD for the digest: return no   # timeouts count as no
    if a containerd lease holds layer:                          return no
    return yes                    # and it is done through containerd, never in overlay2
```

Orca saves digests, never tags, because a tag like `latest` can change.

**Getting a layer back:**

```mermaid
sequenceDiagram
    actor U as User
    participant O as Orca
    participant C as Catalog
    participant R as Registry
    U->>O: start an image with an evicted layer
    O->>C: where does this layer come from?
    C-->>O: repository and digest
    O->>R: HEAD the blob with this digest
    alt the registry has it
        R-->>O: 200
        O->>R: download the whole layer
        O->>O: check the digest, restore it through containerd
        O-->>U: ready
    else missing or error
        R-->>O: 404, timeout or authentication error
        O-->>U: fail safely and explain why
    end
```

**Strategies to compare.** A simulator will replay real usage with each one:

| Strategy | Keeps | Evicts |
|---|---|---|
| A: keep the common layers | base OS, common dependencies | application layers |
| B: keep the application layers | code, language runtime | common and base layers |
| C: size-aware | often used layers | large, rarely used layers |
| D: frequency-aware | often used layers | rarely used layers |

The decision uses an **eviction cost**, not just the size: how popular and
reused the layer is, its size, the cost to download or rebuild it, and how
many things depend on it.

**The hard limit.** OCI registries cannot send *part* of a layer. Getting a
layer back always downloads the **whole** layer. So evicting a layer that is
needed again soon costs a full download.

**Status: Experimental.** After measuring, each feature gets a written
decision: make it a normal feature, keep it experimental, or drop it.

---

## Ideas Orca rejects

Orca does not do these, on purpose:

| Idea | Why not |
|---|---|
| deleting whole categories, as `docker system prune` does | no protection, no explanation, no true sizes. This is what Orca replaces. |
| deleting files under `/var/lib/docker` | Docker's records would no longer match the disk, and the daemon would break. Orca only uses Docker's own operations. |
| compacting GC (moving data to pack it together) | layers are shared and named by their content, so moving them is very complex, for no clear gain |
| machine learning to predict what to delete | it cannot explain its decisions, there is no training data, and it is hard to test. Orca uses simple rules that it can explain. |
| moving data automatically (from a writable layer to a volume) | that changes application data. Orca only recommends it. |
| removing running containers, even in an emergency | not in version 1 |

## The ten safety rules

Every strategy obeys these rules (from
`dev-staff/orca-developer-guide/01-developer-guide.md` §6):

1. Never delete what a running container depends on.
2. Never automatically delete bind-mounted host data.
3. Never delete files from `/var/lib/docker` directly.
4. Never delete a shared layer without recomputing who uses it.
5. Never assume that the total size is the reclaimable size.
6. Never assume that an evicted layer can be recovered: check the registry.
7. Never touch containerd content without understanding leases.
8. Always offer a dry run.
9. Every deletion has an explanation.
10. Every operation is written in the audit log.

## Open questions for the team

These points must be decided before Sprint 3 starts:

1. **Selection and dependencies** (strategy 11). Should a candidate and its
   `remove_first` items be selected together, as one unit? Should shared
   layers be counted for groups? Should the run stop on the measured free
   space? These are suggestions; the sprint plan does not cover them yet.
2. **Pressure levels** (strategy 12). The Sprint 3 plan says PRESSURE at
   80/85/95%. The code says CRITICAL at 70/85/95%. One of them must change.
3. **The examples in this guide** are worked out by hand with the real
   formulas. They are illustrations, not output from `orca`.

## Questions for students

Use the example host to answer.

1. Why is `L1` never freed, even if both `job:0.9` and `test:dev` are
   deleted?
2. A container stopped 3 days ago. Is it a candidate?
3. What would the SAFE total be if `test:dev` were SAFE instead of REVIEW?
4. `pgdata` has the best score. Why is it not deleted first?
5. Container `c` uses image `child`, which is built on image `parent`. In
   which order must they be deleted?
6. In the greedy example (A to D, 25 GB needed), which group frees enough
   space with the fewest deletions?
7. Why does Orca check each resource again just before deleting it?
8. Why does Orca say "at least" instead of giving its best guess?
9. Why does the search walk from absolute roots before policy roots?
10. May Orca delete a folder in `/var/lib/docker/overlay2` directly to save
    time?

<details>
<summary>Answers</summary>

1. `api:2.1` contains `L1`, and `api:2.1` is kept because the running
   container `api` uses it (strategies 2 and 3).
2. No. With the default 7-day retention, it is a policy root, so it is
   PROTECTED (strategies 1 and 5).
3. 0.1 + 0.5 + 0.2 + 2.0 = 2.8 GB, plus `L5` (0.4 GB), which is now shared
   only by SAFE images: 3.2 GB (strategy 7).
4. The score only orders candidates; it never changes a class. `pgdata` is
   REVIEW, so a person must decide. Also, volumes need an explicit rule
   (strategies 8 and 10).
5. First `c`, then `child`, then `parent` (strategies 6 and 13).
6. C with A (30 GB) or C with B (28 GB): 2 deletions instead of 3
   (strategy 11).
7. Because Docker may have changed since the plan was made, for example a
   developer started a container from that image (strategy 14).
8. Because a guess could be too high. Orca never promises more space than
   it can prove (strategy 7).
9. So that when a resource is kept for two reasons, Orca explains it with
   the stronger one (strategy 2).
10. No. Docker's records would no longer match the disk. Orca only deletes
    through Docker's own operations (safety rule 3).

</details>

## Glossary

| Word | Meaning |
|---|---|
| absolute root | a root that the config cannot turn off, such as a running container |
| audit log | the saved record of every operation Orca did |
| bind mount | a folder of the host computer, shown inside a container |
| build cache | saved steps of `docker build` |
| candidate | a resource that no root reaches, so it might be deleted |
| ChainID | the ID of a layer, computed from the layer and all the layers under it |
| class | SAFE, REVIEW, PROTECTED or EXTERNAL |
| digest | a fixed ID computed from content (`sha256:...`); unlike a tag, it never changes |
| dry run | showing what would happen, without doing it |
| efficiency | space freed for each unit of risk |
| eviction | removing a layer that can be downloaded again later |
| greedy algorithm | an algorithm that always takes the best choice left, without looking ahead |
| inventory | the list of everything Docker has, collected at one moment |
| kept | reached from a root: in use, so not a candidate |
| layer | a read-only slice of an image's files |
| mark | to flag a resource as "reached from a root" |
| policy | the rules in the `gc:` section of the config |
| policy root | a root that comes from a rule and can be turned off |
| reclaimable size | the disk space that really comes back if you delete only this resource, now |
| registry | a server that stores images, such as Docker Hub |
| rehydration | downloading an evicted layer again |
| risk | how bad it would be if a deletion was a mistake |
| root | something Orca must keep for sure; the search starts there |
| score | a number that orders candidates; it never changes a class |
| snapshot | a hash of the Docker state, saved in the plan |
| sweep | collecting everything that was not marked |
| TOCTOU | time-of-check to time-of-use: something changes between checking and acting |
| topological sort | an order that respects every "must go before" rule |
| volume | a folder that Docker manages to keep data |
| writable layer | the files a container wrote |
