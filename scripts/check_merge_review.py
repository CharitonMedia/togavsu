"""Run before any merge made outside the build controller.

The Codex checkpoint check stays green on a commit until a new run replaces
it, and renaming a repository label changes a PR's task without a PR event.
This confirms the passing review still covers the PR as it is now: its head,
main, its task label, its title and its description.

Usage: python3 scripts/check_merge_review.py <pr number>
"""
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from build_controller import Remote, ReviewPending, ReviewSuperseded, validate_review  # noqa: E402
from check_review import validate  # noqa: E402


def live_task(pr):
    labels = [x["name"].split(":", 1)[1] for x in pr.get("labels", []) if x["name"].startswith("togavsu-task:")]
    if len(labels) > 1 or "unassigned" in labels:
        raise ValueError("The PR needs at most one togavsu-task label, and not the reserved unassigned name")
    return labels[0] if labels else "unassigned"


def check(remote, number):
    pr = remote.gh("pulls/" + str(int(number)))
    if pr.get("state") != "open" or pr["base"]["ref"] != "main":
        raise ValueError("The PR is not open against main")
    main = remote.gh("branches/main")["commit"]["sha"]
    task = live_task(pr)
    review = remote.checks(pr["head"]["sha"]).get("Codex checkpoint")
    if review is None or review.get("conclusion") != "success":
        raise ValueError("No passing Codex checkpoint at the PR's head")
    try:
        report, context = remote.review(review)
        validate_review(report, context, pr, main, None if task == "unassigned" else task)
    except (ReviewPending, ReviewSuperseded) as exc:
        raise ValueError(str(exc)) from exc
    if context.get("task_id") != task or report.get("task_id") != task:
        raise ValueError("The passing review covers a different task than the PR's label names now")
    if (context.get("title") or "") != (pr.get("title") or ""):
        raise ValueError("The PR title changed after the review")
    validate(report, main, pr["head"]["sha"], task)
    return task


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    try:
        task = check(Remote(), sys.argv[1])
    except (ValueError, KeyError, TypeError) as exc:
        sys.exit("Do not merge: " + str(exc))
    print("PASS: the passing Codex review covers this PR as it is now (task " + task + ")")
