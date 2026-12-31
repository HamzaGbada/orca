# Sprint 4.1: Agentic Skill

Plan: internal sprint document `07-a-sprint-4.1-agentic-skill.md` (not
published). Built in parts; each part is recorded here. Released version
when it started: v0.5.0 (steps 101 to 108 of Sprint 4 under
`[Unreleased]`).

---

## Part 1: the harness-neutral skill (step 108.1) (2026-12-31)

### Decisions (asked before implementing)

- **Minimum Orca version 0.5.0, core commands only**: `metrics --json`,
  `report --summary`, `gc --plan`, `explain`, `recover`. Newer commands
  (`orca projects`, ...) wait until they are released; the minimum version
  is raised then.
- **Shorter retentions only when the user asks** to free more, with the
  same `--set` values in the command handed over.

### What was checked first

- The Agent Skills specification (agentskills.io): `name` 1-64 lowercase
  letters, digits and single hyphens, the folder's name; `description`
  1-1024 characters; optional `license`, `compatibility` (at most 500),
  `metadata` (string map), `allowed-tools`; references one level deep;
  body under 500 lines.
- Orca's behaviour, on v0.5.0's code and a read-only run: `orca gc --plan`
  prints the plan (about 2.4 KB here) and writes `gc-plan-<time>.yaml`
  into the current directory, naming it *relatively* in its hint; no file
  when the deletion set is empty; `--execute` and `--interactive` refuse
  without a terminal; `--all`/`--include-review` belong to `--plan`, while
  `--set` values must be repeated on `--execute` (it checks the current
  configuration); `orca version` prints `orca <version> (commit <commit>)`,
  `orca dev` from source; pressure levels NORMAL, WARNING, CRITICAL,
  EMERGENCY; `explain` takes a name, an ID or its start, or
  `type:<full id>`.

### What was implemented

- `skills/docker-disk-cleanup/SKILL.md`: check (version, missing orca:
  ask), measure, plan in `mktemp -d` printing the plan file's absolute
  path, explain,
  hand over `orca gc --execute <absolute path>`, report, and the rules
  (never execute, never type the confirmation, no docker or rm deletion
  even under pressure, nothing under `/var/lib/docker`, no daemon or
  config changes, the user's configuration as it is, no large outputs read
  whole). `metadata.orca-min-version: "0.5.0"`.
- `references/commands.md`: the commands to use and their output sizes,
  the ones never to read whole or to run, and the options to free more.
- `references/reading-a-plan.md`: classes, REVIEW reasons, the deletion
  policy, the plan's numbers, why a run can free less than planned.
- `tests/skill_test.go`: `TestSkillIsAValidAgentSkill` (the specification's
  rules, unknown frontmatter fields refused, the minimum version checked
  in the body and named in `compatibility`, links resolve, every
  reference linked), `TestSkillCommandsExist` (every `orca` command line
  in the files: the command exists, is in the minimum version's command
  list, its flags exist (`orca <cmd> -h`, no Docker), its `--set` values
  load), `TestSkillSettingsAreValid` (every `--set` anywhere).

### Found while writing

- The guide's draft handed over the plan file's name as Orca prints it,
  relative to the temporary directory: the person's terminal is elsewhere.
  The skill prints and hands over the absolute path.
- Three errors of the first version, caught by checking every claim
  against the binary and v0.5.0's code: a HIGH pressure level (there is
  none; EMERGENCY exists), a short `type:id` form `explain` doesn't
  accept, and `orca info` showing the configuration file (it doesn't).
- `orca metrics --json` is 4.6 KB on this host, not the guide's 1.4 KB:
  the per-project entries of step 107 grow with the projects (26 here).
  For step 108.2's budget; v0.5.0, the skill's minimum, has none.

### Tests

- Planted drift, 13 cases, all caught: name not the folder's, malformed
  name, description too long, unknown field, minimum version unchecked,
  broken link, unlinked reference, flag typo, command typo, a command
  newer than the minimum version, bad `--set` key, bad `--set` value, bad
  `--set` inside a command.
- The plan step run as written (zsh, scratch configuration): prints the
  absolute path; nothing written to the repository.
- gofmt, `go mod tidy -diff`, vet (also `-tags integration`),
  `go test -race ./...`. No production code changed: the integration suite
  was not rerun (it passed at step 108).

### Next

- Step 108.2: measure the output budget and fix the command set.
