# Orca plugin for coding agents

The `docker-disk-cleanup` skill teaches a coding agent (Claude Code, Codex,
or any harness reading [Agent Skills](https://agentskills.io)) to answer
"my disk is full" or "clean up Docker" with
[Orca](https://github.com/HamzaGbada/orca), a policy-driven Docker garbage
collector. The agent measures Docker's disk use, writes a garbage-collection
plan in a temporary directory, explains what it would reclaim and why, and
gives you the `orca gc --execute` command to run in your own terminal.

It never deletes anything itself: it never runs `orca gc --execute` or
`--interactive`, `docker … prune`, `docker rm` or `docker rmi`, and it
sends nothing anywhere. It runs only local commands that change nothing in
Docker: Orca's read-only commands, `orca gc --plan` (which writes a plan
file in a new temporary directory from `mktemp -d`), and `grep` to keep
long outputs short.

## Requirements

The `orca` binary on the agent's `PATH`, and access to Docker. Install it
first: a signed release binary for Linux and macOS, or from source with Go,
as described in
[docs/install.md](https://github.com/HamzaGbada/orca/blob/master/docs/install.md).
The plugin installs no software and runs no installer.

## Use

Ask your agent "what is using my Docker disk?" or "clean up Docker".
Other harnesses, and optional permission rules that also block deletions
in the harness:
[integrations/README.md](https://github.com/HamzaGbada/orca/blob/master/integrations/README.md).

## License

Apache License 2.0.
