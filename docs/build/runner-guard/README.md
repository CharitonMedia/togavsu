# Checkpoint runner guards

## LawLab integration checkpoint

Use the `LawLab integration checkpoint` workflow from `main` for open, same-repository PRs targeting `integration/data-migration` that have no `togavsu-task:` label. From trusted `main`, sign in as the repository owner with GitHub CLI and dispatch through the command below. It records the owner request before asking GitHub to queue the workflow, so an earlier pass stays superseded even if the new run never starts. The workflow uses a dedicated `codex-lawlab` runner and the `togavsu-review` account's own ChatGPT sign-in. The build runners keep their separate label and do not receive review jobs.

```bash
PR_NUMBER=222 python3 -I docs/build/runner-guard/lawlab-checkpoint.py dispatch
```

Before bringing the review runner online, register it in the organization runner group `togavsu-lawlab-review`. Restrict repository access to `CharitonMedia/togavsu` and workflow access to `CharitonMedia/togavsu/.github/workflows/lawlab-checkpoint.yml@refs/heads/main`. GitHub must enforce that restriction before assigning a job. The host guard checks the event and trusted revision independently. Verify admission with a separate credential-free runner in the restricted group before enabling the review service.

LawLab host check on December 14, 2026 UTC. The installed guard killed a disposable worker running without review credentials when it presented a `push` event. The worker exited with `SIGKILL` before creating its post-hook marker. With the runner group restricted to this workflow on `refs/heads/main`, the [main canary](https://github.com/CharitonMedia/togavsu/actions/runs/49220415264) ran on the disposable LawLab runner and published its synthetic status. The [branch canary](https://github.com/CharitonMedia/togavsu/actions/runs/49220412301) stayed unassigned while the disposable runner accepted the main job, then was canceled. The credentialed service was brought online after those checks. The canary verified assignment and synthetic status publication. A full integration verdict still requires a run of the production workflow.

Install `lawlab-job-started.sh` as `/opt/togavsu-lawlab-guard/job-started.sh`, owned by root, and point the dedicated runner's root-owned `.env` at it with `ACTIONS_RUNNER_HOOK_JOB_STARTED`. Keep the runner install and credentials under `/opt`, which the review sandbox hides. Put its workspace under `/var/lib/togavsu-checkpoint`. Install Git 2.41 or newer and the same pinned Codex profile as on Render-1. On an AppArmor host, scope any user namespace permission to the dedicated review account's Codex executables.

The guard accepts only fresh owner dispatches whose workflow revision matches current `main`. Update the PR branch from its integration base first so the reviewed patch starts at that exact base. The dispatch command marks the new request pending on the PR head. The dispatch command saves the run ID returned by GitHub in a second owner-authored status. The hosted admission job must see that binding before it can assign a review runner. The earliest owner-authored binding for the request is authoritative. A missing binding, a failed or deleted run, or a dispatch that could not record the binding requires a fresh request. The reviewer has read-only GitHub permissions and uses `main` for the trusted review scripts. The GitHub-hosted publish job checks the live PR again and posts the verdict to the same request-specific status.

Before relying on the artifact, the integration lead must verify it against the live PR from a clean checkout of the upstream repository's trusted `main` branch. Run the command from that checkout's root so the verifier, its validation script, and its schema all come from `main`. With GitHub CLI signed in, set `PR_NUMBER` to the PR under review and supply the workflow run ID.

```bash
PR_NUMBER=222 python3 -I docs/build/runner-guard/lawlab-checkpoint.py verify "$run_id"
```

The verifier resolves the latest durable owner request before accepting a run or its status. It verifies the owner's binding to that run ID and compares the evidence with the current PR, including the full base and head SHAs, title, and description. A green status for an earlier request is historical. Replaying a request cannot displace the run that already claimed it.

The verifier supplies review evidence for the integration lead. An integration merge requires a protected mechanism that enforces the full reviewed PR context at merge time, including the exact base and head, target branch, title, description, and task assignment. It must also require the latest authorized admission and all applicable CI. Keep the PR open until that mechanism is in place.

## Render-1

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
