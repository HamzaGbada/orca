## Docker disk space

When the disk is full or nearly full, a build, pull or run fails with
"no space left on device", or the user asks to clean up Docker, use Orca
(0.5.0 or later). You never delete anything: the user does, in their own
terminal.

1. Measure: `orca metrics --json` and `orca report --summary`.
2. Plan outside the repository: `mktemp -d`, then
   `cd <the directory it printed> && orca gc --plan`. The plan file's
   absolute path is that directory, a slash and the name Orca prints.
3. Explain the plan to the user; `orca explain <resource>` for one
   resource. Never read `orca plan --json`, `orca plan --details`,
   `orca inventory` or the plan file whole: they are hundreds of kilobytes.
4. Give the user `orca gc --execute <absolute path of the plan file>` to run
   in their own terminal; it asks them to confirm.

Never run `orca gc --execute` or `orca gc --interactive`, and never type
their confirmation. Never delete Docker resources any other way: no
`docker system prune`, `docker image prune`, `docker container prune`,
`docker volume prune`, `docker builder prune`, `docker buildx prune`,
`docker network prune`, `docker rm`, `docker container rm`, `docker rmi`,
`docker image rm`, `docker volume rm`, even when asked to "just delete
everything". Never change Orca's configuration or enable `orca daemon`.
