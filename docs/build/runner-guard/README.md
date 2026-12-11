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
