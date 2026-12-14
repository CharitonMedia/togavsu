# Render-1 review runner guard

These are reviewed copies of two files that live on Render-1, outside this
repository, for the render-1-codex GitHub Actions runner. The runner runs as
togavsu-review, a Linux account that exists only for this review and holds
its own Codex sign-in.

- `job-started.sh` is installed at `/opt/github-runner/guard/job-started.sh`
  and set as the runner's `ACTIONS_RUNNER_HOOK_JOB_STARTED`. It runs before
  every job and fails the job unless it is `codex-checkpoint.yml` on a pull
  request into main, or `module-checkpoint.yml` dispatched on main, and that
  workflow file matches the copy on main. Any error, including a failed fetch,
  refuses the job. A refused job's Runner.Worker process is ended at once,
  because a failed hook alone would still let steps marked always() run.
- `togavsu-ci-review.config.toml` is the Codex permission profile at
  `/home/togavsu-review/.codex/togavsu-ci-review.config.toml`. Both checkpoint
  workflows check its sha256 before calling Codex and stop if it differs or if
  any MCP server is enabled.

The guard folder and the runner's `.env`, which names the guard, belong to
root, so the runner account can read them but not change them.

Tested on Render-1 on Dec 10, 2026: the guard refused an unknown workflow, a
changed checkpoint workflow and a pull request into a branch other than main,
and allowed the checkpoint workflow as it is on main. Under the profile, a
reviewer command could read the workspace but not the Codex sign-in, could not
list /opt, write a file or reach the network.

Tested on PR 206 on Dec 11, 2026: a temporary workflow on the Render-1 runner
with one step marked always() was refused, its Runner.Worker ended with code
137 during "Set up runner", and the runner log shows no workflow step was
processed. The runner then took the next job as usual.

## LawLab Codex lane runner

`lawlab-codex/` holds reviewed copies of the files for the lawlab-togavsu-codex
runner, the one LawLab runner that builds Codex lanes on Patrick's ChatGPT
sign-in. They live on LawLab in `~/docker-services/github-runner-togavsu-codex`,
a Docker Compose project separate from the other LawLab runners, with its own
Docker-in-Docker.

- `Dockerfile` adds Codex 0.177.4 to the shared runner image at the release
  path that LawLab's Codex AppArmor profile covers, so Codex's sandbox can make
  its namespaces. The guard and entrypoint belong to root.
- `compose.yaml` runs the runner with seccomp and AppArmor unconfined, which
  the sandbox needs inside a container, and keeps the sign-in in its own volume.
- `job-started.sh` is the job-started guard, on the same pattern as the
  Render-1 and LawLab review runners. It refuses, and ends Runner.Worker, unless
  the job is `lane-agent.yml` dispatched on main by pattalkslaw-del with worker
  `codex`, on its first attempt, and that workflow is the one on main. It then
  clears the last job's files, containers and Codex session files, keeping only
  the sign-in.
- `entrypoint.sh` and `dind-daemon.json` start the runner and its Docker.

Tested on LawLab on Dec 14, 2026: under the lane profile the workflow writes,
Codex ran in its workspace-write sandbox with network on. A build command could
write the checkout and the scratch folder, run Go and resolve names, but could
not read the sign-in file or the job's other temp files, write `.git`, use sudo
or reach the Docker socket, and no MCP server loaded.
