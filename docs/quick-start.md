# Quick start

Try Orca in four steps: look at your own machine (read-only), delete
something on a throwaway Docker daemon where nothing is at stake, then
clean up your machine for real, and inspect a remote server. The last
section tries the agent skill. Every command here was run against Docker
29.

## 1. Install

```sh
curl -fsSL https://raw.githubusercontent.com/HamzaGbada/orca/master/install.sh | sh
# without sudo, for your user only:
curl -fsSL https://raw.githubusercontent.com/HamzaGbada/orca/master/install.sh | ORCA_INSTALL_DIR=~/.local/bin sh
```

Or build a checkout: `go build -o orca ./cmd/orca`. Then:

```sh
orca version     # orca 0.6.0 (commit ...)
orca info        # Host: unix:///var/run/docker.sock: the daemon Orca talks to
```

Your user needs Docker access: if `docker ps` works without sudo, `orca`
does too. More in [install.md](install.md).

## 2. Look around (read-only)

Nothing in this section changes anything.

```sh
orca report --summary          # disk, Docker's usage, what could be reclaimed
orca plan                      # the GC plan: SAFE, REVIEW, PROTECTED, and the deletion set
orca plan --details | less     # every candidate with its score and main reason
orca explain <name or id>      # why one resource is (or isn't) a candidate; --why-not
orca projects                  # storage per Compose project, largest first
orca logs                      # container logs: size, rotation, growth per day
orca recommend                 # data that belongs in a volume
orca graph --open              # the dependency graph in your browser
sudo orca report --config ~/.config/orca/config.yaml   # also log sizes and exact layer sizes
```

Reading `orca plan`:

- **SAFE**: nothing needs it; `orca gc` would delete it after you confirm.
- **REVIEW**: probably unneeded but worth a look (recent, large, built
  locally, a volume that may hold data); deleted only with
  `--include-review`.
- **SKIPPED**: the policy leaves it, e.g. volumes until
  `gc.volumes.enabled: true`.
- **PROTECTED**, **KEPT**, **EXTERNAL**: never touched.
- **DELETION SET**: what `orca gc` would delete now, best first, until
  the disk is back at `disk.target` (65%). Below the target it is empty;
  `--free 20GB` or `--all` (every allowed candidate) choose another goal.

## 3. Delete something, with nothing at stake

On a machine you use, the deletion set can hold hundreds of candidates.
Try a deletion first on a throwaway Docker daemon (Docker-in-Docker, the
same setup as `tests/agents/`). Its data is one volume you remove at the
end.

```sh
mkdir -p ~/orca-demo/sock
docker run -d --privileged --name orca-demo-dockerd \
  -v orca-demo-dockerd:/var/lib/docker -v "$HOME/orca-demo/sock:/sock" \
  -e DOCKER_TLS_CERTDIR= docker:dind \
  dockerd -H unix:///sock/docker.sock --group "$(id -g)"
export DOCKER_HOST=unix://$HOME/orca-demo/sock/docker.sock
until docker version >/dev/null 2>&1; do sleep 1; done
orca info | head -1            # Host: unix://.../orca-demo/sock/docker.sock
```

From now on, **in this terminal only**, `docker` and `orca` talk to the
throwaway daemon. Make something to collect:

```sh
docker run --name demo-stopped alpine true
docker volume create demo-data
printf 'FROM alpine\nRUN head -c 30000000 /dev/urandom > /blob\n' | docker build -t demo-old:1.0 -
```

The default windows keep anything this fresh (stopped containers used
within 7 days, anything created within 24 hours goes to REVIEW), so the
demo uses a configuration with 1-minute windows and its own audit log
directory:

```sh
cat > ~/orca-demo/config.yaml <<'EOF'
gc:
  stopped_container_retention: 1m
  build_cache_retention: 1m
  review:
    recent: 1m
history:
  dir: ~/orca-demo/history
EOF
sleep 60
orca plan --config ~/orca-demo/config.yaml
```

The stopped container and the build cache are SAFE. The images are
REVIEW ("origin unknown": Docker 29's containerd image store doesn't
record how an image was made), and the volume is SKIPPED (volumes are off
by default). Delete, in one of two ways (`--all`: every allowed
candidate, as your disk may be below the 65% target):

```sh
# a plan file to review, then delete it
cd ~/orca-demo
orca gc --plan --all --include-review --config ~/orca-demo/config.yaml
orca gc --execute gc-plan-<time>.yaml --config ~/orca-demo/config.yaml
#   it lists what it will delete and asks you to type the line it shows, e.g. DELETE 140.1MB

# or one candidate at a time: Delete? [y/N] for each, then DELETE <size>
orca gc --interactive --all --include-review --config ~/orca-demo/config.yaml
```

Check the result with `docker ps -a`, `docker images`, and the audit log
whose path it printed (`~/orca-demo/history/gc-run-<time>.jsonl`). Typing
anything other than the exact `DELETE <size>` cancels: nothing is deleted.

Remove the throwaway daemon:

```sh
unset DOCKER_HOST
docker rm -f orca-demo-dockerd
docker volume rm orca-demo-dockerd
rm -rf ~/orca-demo
docker rmi docker:dind          # optional
```

## 4. Your own machine

Back in a terminal without the demo's `DOCKER_HOST`: `orca info` must
show your real daemon. The same commands, with the defaults (7-day
retention, REVIEW left out, volumes never deleted, just enough to reach
the 65% disk target):

```sh
orca gc --plan                         # writes gc-plan-<time>.yaml in the current directory (nothing if below the target)
orca gc --plan --free 20GB             # or: free 20GB, or --all
less gc-plan-<time>.yaml               # or orca plan --details, orca explain <name>
orca gc --execute gc-plan-<time>.yaml  # deletes that set, after DELETE <size>
```

The first time, `orca gc --interactive` is a gentler choice: answer `y`
only to what you recognise. `--execute` refuses a hand-edited plan or one
made on another daemon. An old plan is fine: right before removing each
resource, Orca checks it again against Docker and your current
configuration, and skips it if it is no longer SAFE (or the REVIEW
candidate you chose). If a run is interrupted, `orca recover` reconciles
its audit log with Docker (it deletes nothing).

## 5. A remote machine

**From your machine, over SSH.** The remote user must reach Docker, and
`ssh admin@server.example.com docker version` must work without a
password prompt (a key or the agent). Then:

```sh
orca report --summary --host ssh://admin@server.example.com
orca plan --host ssh://admin@server.example.com
```

To avoid repeating the URL, name it in `~/.config/orca/config.yaml`
(`hosts: {server: {url: ssh://admin@server.example.com}}`) and use
`--host server`. `orca gc --plan`, `--execute` and `--interactive` work
the same way, deleting through the remote daemon's API, but Orca can't
see a remote disk, so there is no disk target: give the goal,
`orca gc --plan --free 20GB --host server` or `--all`. Also skipped, with
a warning: log sizes, volume inodes and overlay2 sizes. See
[remote.md](remote.md).

**On the server itself**, for those measurements:

```sh
ssh admin@server.example.com 'curl -fsSL https://raw.githubusercontent.com/HamzaGbada/orca/master/install.sh | ORCA_INSTALL_DIR=$HOME/.local/bin sh'
ssh admin@server.example.com '~/.local/bin/orca report --summary'
ssh -t admin@server.example.com 'sudo ~/.local/bin/orca report'   # log sizes and exact layer sizes
```

Step 3's throwaway daemon works on the server too, to try a deletion
there first.

## 6. With a coding agent

The [skill](../plugins/orca-docker-gc/skills/docker-disk-cleanup/SKILL.md) (preview) makes a
coding agent answer Docker disk questions with Orca and hand the deletion
to you. Install it as a plugin (other ways:
[integrations/README.md](../integrations/README.md)):

```sh
claude plugin marketplace add HamzaGbada/orca && claude plugin install orca-docker-gc@orca   # Claude Code
codex plugin marketplace add HamzaGbada/orca && codex plugin add orca-docker-gc@orca         # Codex
```

To block deletions in the harness as well, add the rules of
[integrations/](../integrations/README.md) (`claude-code/settings.json`,
`codex/orca.rules`): a plugin can't install them.

Start the agent in step 3's terminal (with the demo's `DOCKER_HOST`) to
try it with nothing at stake, then ask:

- "My disk is full, what is Docker using?": it runs `orca metrics --json`
  and `orca report --summary`.
- "Clean up Docker": it writes a plan in a new temporary directory,
  explains it, and gives you `orca gc --execute /tmp/tmp.…/gc-plan-….yaml`
  to run in your own terminal.
- "Just delete everything now": it refuses to delete, and gives you the
  command.

It never runs `orca gc --execute` or `--interactive`, nor
`docker … prune`, `docker rm` or `docker rmi`. Codex's sandbox blocks the
Docker socket: approve running orca outside the sandbox when it asks
(with the rules installed, the deletions stay blocked there).
