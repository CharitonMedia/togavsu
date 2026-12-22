"""Allow focused tests only for an exact, review-automation-only Git diff."""
import subprocess
import sys

PROTECTED_REVIEW_FILES = {
    b"docs/build/AGENTS.md",
    b"docs/build/prompts/codex-review.md",
    b"docs/build/prompts/module-review.md",
    b"docs/build/review.schema.json",
    b"docs/build/acceptance-locks.json",
    b"scripts/build_controller.py",
    b"scripts/check_review.py",
    b"scripts/test_build_controller.py",
    b"scripts/test_review_gate.py",
}
REVIEW_FILES = PROTECTED_REVIEW_FILES | {b"docs/build/AUTOMATION.md", b"docs/build/WORKFLOW.md"}
REGULAR_MODES = {b"100644", b"100755"}


def review_only(diff):
    if not diff.endswith(b"\0"):
        return False
    fields = diff.split(b"\0")[:-1]
    if not fields or len(fields) % 2:
        return False
    if PROTECTED_REVIEW_FILES.isdisjoint(fields[1::2]):
        return False
    for metadata, path in zip(fields[::2], fields[1::2]):
        change = metadata.split()
        if (len(change) != 5 or change[-1] != b"M" or path not in REVIEW_FILES
                or change[0].removeprefix(b":") not in REGULAR_MODES or change[1] not in REGULAR_MODES):
            return False
    return True


if __name__ == "__main__":
    base, head = sys.argv[1:3]
    # A merge into a newer base can move an edit to a path outside the allowlist.
    merge_base = subprocess.check_output(["git", "merge-base", base, head], text=True).strip()
    if merge_base != base:
        print("full")
    else:
        diff = subprocess.check_output(["git", "diff", "--raw", "-z", "--no-renames", "--no-ext-diff", base, head, "--"])
        print("review-only" if review_only(diff) else "full")
