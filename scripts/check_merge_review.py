"""Run before any merge made outside the build controller.

The Codex checkpoint check stays green on a commit until a new run replaces
it, and renaming a repository label changes a PR's task without a PR event.
This confirms the passing review still covers the PR as it is now: its head,
main, its task label, its title and its description. It reads the PR and main
again after checking the review, and prints the head it checked: merge with
that exact head (the merge API's sha field), so a push after the check fails
the merge.

Run it from a clean checkout of main, never from the PR's checkout: the
script and the code it imports must be main's, not the candidate's. Confirm
that from outside the checkout before starting it, since a candidate's copy
of this script could skip its own checks (docs/build/WORKFLOW.md gives the
command). Run it with python3 -I so neither the working folder nor this
folder can stand in for a standard module; it refuses otherwise, and it checks
the checkout again before it loads any other repository code.

Usage: python3 -I scripts/check_merge_review.py <pr number>
"""
import subprocess
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent


def live_task(pr):
    labels = [x["name"].split(":", 1)[1] for x in pr.get("labels", []) if x["name"].startswith("togavsu-task:")]
    if len(labels) > 1 or "unassigned" in labels:
        raise ValueError("The PR needs at most one togavsu-task label, and not the reserved unassigned name")
    return labels[0] if labels else "unassigned"


def trusted_checkout(main):
    """The script and its imports come from this checkout, so it must be main's tip, unmodified."""
    git = lambda *a: subprocess.run(["git", "-C", str(HERE), *a], check=True, capture_output=True, text=True).stdout
    if git("rev-parse", "HEAD").strip() != main or git("status", "--porcelain", "--untracked-files=all").strip():
        raise ValueError("Run this from a clean checkout of main's current tip, not the PR's checkout")


def snapshot(pr, main):
    return (pr.get("state"), pr["base"]["ref"], pr["base"]["sha"], pr["head"]["sha"], live_task(pr),
            pr.get("title") or "", pr.get("body") or "", main)


def load():
    """Repository code loads only after the checkout is known to be main's."""
    if str(HERE) not in sys.path:
        sys.path.insert(0, str(HERE))
    import build_controller
    import check_review
    return build_controller, check_review


def check(remote, number, verify_checkout=trusted_checkout):
    controller, check_review = load()
    ReviewPending, ReviewSuperseded = controller.ReviewPending, controller.ReviewSuperseded
    validate_review, validate = controller.validate_review, check_review.validate
    pr = remote.gh("pulls/" + str(int(number)))
    if pr.get("state") != "open" or pr["base"]["ref"] != "main":
        raise ValueError("The PR is not open against main")
    main = remote.gh("branches/main")["commit"]["sha"]
    verify_checkout(main)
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
    # The PR, main or the checkpoint itself (a rerun replaces it) can change while
    # the review is fetched; read all three again.
    now = remote.gh("pulls/" + str(int(number)))
    if snapshot(now, remote.gh("branches/main")["commit"]["sha"]) != snapshot(pr, main):
        raise ValueError("The PR or main changed while the review was checked")
    latest = remote.checks(pr["head"]["sha"]).get("Codex checkpoint") or {}
    if any(latest.get(k) != review.get(k) for k in ("id", "details_url", "status", "conclusion")):
        raise ValueError("A newer Codex checkpoint run replaced the one checked")
    return task, pr["head"]["sha"]


def main_tip():
    out = subprocess.run(["gh", "api", "repos/CharitonMedia/togavsu/branches/main", "--jq", ".commit.sha"],
                         check=True, capture_output=True, text=True).stdout
    return out.strip()


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    if not sys.flags.isolated:
        sys.exit("Do not merge: run this with python3 -I")
    try:
        trusted_checkout(main_tip())
        task, head = check(load()[0].Remote(), sys.argv[1])
    except (ValueError, KeyError, TypeError) as exc:
        sys.exit("Do not merge: " + str(exc))
    print("PASS: the passing Codex review covers this PR as it is now (task " + task + ")."
          " Merge only head " + head + ", passing it as the merge's sha.")
