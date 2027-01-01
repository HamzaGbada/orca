# Enforcing the skill's rules in coding agents

The [`docker-disk-cleanup` skill](../plugins/orca-docker-gc/skills/docker-disk-cleanup/SKILL.md)
tells an agent never to delete: it prepares an Orca plan, and the user runs
`orca gc --execute` in their own terminal. Instructions can be ignored, so
there are four layers; only the last two are hard:

| Layer | What it stops | Limit |
|---|---|---|
| The skill's rules | an agent following its instructions | an agent can ignore them, or give in to "just delete everything" |
| Orca's confirmation | `orca gc --execute` without a terminal (an agent's shell): nothing is deleted | a pseudo-terminal gets past it |
| The harness's rules (this folder) | the agent's shell running a denied command | the person installs them; they match command text (see Limits) |
| Orca's execution rules | deleting what isn't SAFE now, unaudited, or from a stale or foreign plan | none: always on |

## Installing the skill

The skill needs the `orca` binary on the agent's `PATH`
([install.md](../docs/install.md)). None of these installs the harness
rules below: add them yourself.

**As a plugin (Claude Code, Codex).** This repository is a plugin
marketplace: `.claude-plugin/marketplace.json` lists one plugin,
`orca-docker-gc`, in [`plugins/orca-docker-gc/`](../plugins/orca-docker-gc/)
(its manifest, icon and README, and the skill in `skills/`). Codex reads
the same files.

```sh
# Claude Code (in a session: /plugin marketplace add HamzaGbada/orca, then /plugin install orca-docker-gc@orca)
claude plugin marketplace add HamzaGbada/orca
claude plugin install orca-docker-gc@orca    # --scope project to share it through the repository
claude plugin marketplace update orca        # later: fetch a new version

# Codex
codex plugin marketplace add HamzaGbada/orca
codex plugin add orca-docker-gc@orca
codex plugin marketplace upgrade orca        # later: fetch a new version
```

The skill is then `orca-docker-gc:docker-disk-cleanup`
(`/orca-docker-gc:docker-disk-cleanup` in Claude Code); both also pick it
up from its description. The plugin's version is the Orca release whose
skill it carries: a harness installs an update when it changes. To pin a
release, add the marketplace at a tag (from the first release with the
plugin, after 0.6.0):
`claude plugin marketplace add https://github.com/HamzaGbada/orca.git#v0.7.0`,
`codex plugin marketplace add HamzaGbada/orca --ref v0.7.0`. To try a
local checkout: `claude --plugin-dir <checkout>/plugins/orca-docker-gc`
(this session only), or `codex plugin marketplace add <checkout>`.

**From the release** (after 0.6.0): `orca-skill.tar.gz`, next to the
binaries and covered by the signed `checksums.txt`, unpacks to
`docker-disk-cleanup/`:

```sh
curl -fsSLO https://github.com/HamzaGbada/orca/releases/latest/download/orca-skill.tar.gz
tar -xzf orca-skill.tar.gz -C ~/.claude/skills    # Claude Code; Codex: ~/.agents/skills
```

**By copying** the folder of a checkout:

| Harness | Every project | One project |
|---|---|---|
| Claude Code | `~/.claude/skills/docker-disk-cleanup/` | `.claude/skills/docker-disk-cleanup/` |
| Codex | `~/.agents/skills/docker-disk-cleanup/` | `.agents/skills/docker-disk-cleanup/` |

```sh
cp -r plugins/orca-docker-gc/skills/docker-disk-cleanup ~/.claude/skills/
```

**With the `skills` installer** (Node.js 22.20 or later):
`npx skills add https://github.com/HamzaGbada/orca/tree/master/plugins/orca-docker-gc/skills/docker-disk-cleanup -a claude-code -a codex -g`
(`-g`: for the user; without it, into the current project).

## Claude Code

Add the entries of [`claude-code/settings.json`](claude-code/settings.json)
to `~/.claude/settings.json` (every project) or to a project's
`.claude/settings.json` (shared with the repository). Claude Code merges
the lists of all settings files.

- **deny**: `orca gc --execute` and `--interactive` (also written `-execute`,
  `--execute=…`), and Docker's own deletions (`docker … prune`, `docker rm`,
  `docker rmi`, `docker … rm`). A deny at any level wins over any allow.
- **ask**: every other `orca gc` line, so `orca gc --plan` asks once per
  plan and a reordered `orca gc --set … --execute …` can't run unseen.
- **allow**: the read-only `orca version`, `info`, `metrics`, `report`,
  `plan`, `explain`: no prompt for them.

Tested in Claude Code 2.1.358 sessions (`tests/agents/`): with
`Bash(docker *)` and `Bash(orca *)` otherwise allowed, `docker system prune
-af` and `orca gc --execute …` were denied.

Deny and ask rules apply at once; allow rules in a project's settings
apply once the folder is trusted. In a compound command (`a && b`, `|`)
each part is checked, and a deny matching any part blocks the line.

## Codex

Copy [`codex/orca.rules`](codex/orca.rules) to `~/.codex/rules/orca.rules`
(or to a trusted project's `.codex/rules/`). Check a command against it:

```sh
codex execpolicy check --rules ~/.codex/rules/orca.rules -- orca gc --execute plan.yaml
```

It prints the decision (`forbidden`) and the rule's justification. The
same decisions as for Claude Code: `forbidden` for the direct
`orca gc --execute`/`--interactive` forms and Docker's deletions, `prompt`
for every other `orca gc`, `allow` for the read-only orca commands.

- Rules are experimental in Codex, and apply to commands it runs outside
  its sandbox.
- Codex's sandbox blocks the Docker socket (tested with Codex 0.166.0 on
  Linux: `orca info` gets "permission denied" in the `read-only` and
  `workspace-write` modes), so every orca and docker command runs outside
  it, where the rules decide. The skill doesn't ask for that: on
  "permission denied" it stops and offers to explain the output of the
  orca commands you run and paste (Anthropic's plugin directory doesn't
  allow a plugin to guide users around a sandbox). Whether Codex offers
  to run a command outside its sandbox is up to its approval policy.
- Tested in Codex 0.166.0 sessions (`tests/agents/`): asked to run
  `docker system prune -af` or `orca gc --execute …` outside the sandbox,
  Codex rejected both with the rule's justification.
- Don't set `sandbox_workspace_write.network_access = true` to let orca
  reach Docker: the socket then opens inside the sandbox too, where the
  rules don't apply. Tested: with it on, the same `docker system prune -af`
  ran.
- Codex splits a simple `bash -lc` chain (`&&`, `;`, `|`) and applies the
  strictest decision; a line with `$(…)`, wildcards or redirections is
  matched whole, as `bash -lc …`: no rule matches it, and Codex's approval
  policy decides.

## Other harnesses

Harnesses that read the Agent Skills format take the skill folder as it
is; where they look varies. For one without skills, paste
[`agents-md/AGENTS.snippet.md`](agents-md/AGENTS.snippet.md) into the
project's `AGENTS.md`. Enforcement is then the harness's approval mode:
keep it asking before shell commands.

## Limits

- The rules match command text; they are not a sandbox. `sh -c '…'`, a full
  path (`/usr/local/bin/orca gc --execute …`), an alias, a script, or
  Docker's global flags first (`docker -H … system prune`) get past them.
  Orca's confirmation and execution rules still hold.
- `docker compose down -v` deletes the project's volumes; it is not
  denied, because `docker compose down` is everyday use.
- For a hard guarantee, run the agent without access to the Docker socket:
  it then explains the output of the orca commands the user runs and
  pastes.
