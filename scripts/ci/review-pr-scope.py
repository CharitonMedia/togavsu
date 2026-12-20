"""Select Product CI suites from a verified base-to-merge diff."""
import subprocess
import sys

PROTECTED_REVIEW_FILES = {
    b"docs/build/AGENTS.md",
    b"docs/build/prompts/codex-review.md",
    b"docs/build/prompts/module-review.md",
    b"docs/build/review.schema.json",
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


OPTIONAL = {"supervisor", "ui", "backup", "api", "qa", "release", "extended", "image", "race"}
# Runtime package changes always exercise core with Postgres. List only packages
# whose ownership and dependency boundaries we know; new packages run full CI.
PRODUCT = set(b"""access audit billing calendar calsync core courtcal dashboard db
    doctender editor files frame help identity lawpay ledgerseal marketplace modules
    pagelayout pdffont practice qrcode smtpsend storage testkit trust""".split())
BACKUP = set(b"audit core db doctender files identity ledgerseal modules repository storage trust".split())
API = set(b"access core identity marketplace modules practice".split())
UI = set(b"calsync core dashboard demo frame help pagelayout".split())
RACE = set(b"access audit billing core db doctender files identity ledgerseal modules practice storage trust".split())
SHARED = set(b"bootstrap domain egress fieldkey ledgerseal moduleproxy netpolicy repository settings supervisor".split())


def optional_suites(diff):
    """Return suites beyond the ordinary Core Go/Postgres pass, or everything."""
    fields = diff.split(b"\0")
    if fields[-1] != b"" or len(fields) < 3 or len(fields) % 2 == 0:
        return OPTIONAL.copy()
    if review_only(diff):
        return set()
    selected = set()
    for meta, path in zip(fields[:-1:2], fields[1:-1:2]):
        words = meta.split()
        modes = REGULAR_MODES | {b"000000"}
        if (len(words) != 5 or words[0].removeprefix(b":") not in modes
                or words[1] not in modes or words[-1] not in {b"A", b"D", b"M"}):
            return OPTIONAL.copy()
        parts = path.split(b"/")
        if len(parts) > 2 and parts[0] == b"internal":
            package = parts[1]
            if (package in SHARED or package not in PRODUCT
                    or (package == b"core" and parts[-1].startswith(
                        (b"bootstrap", b"first_run", b"setup", b"supervisor", b"update", b"restore")))):
                return OPTIONAL.copy()
            if package in BACKUP:
                selected.add("backup")
            if package in API:
                selected.add("api")
            if package in UI or path.endswith((b".html", b".css", b".js", b".tmpl", b".gohtml")):
                selected.add("ui")
            if package in {b"editor", b"doctender"} or (
                    package == b"core" and parts[-1].startswith((b"documents", b"editor", b"lawcraft", b"module_card"))):
                selected.add("image")
            if package == b"modules":
                selected.add("release")
            if package in RACE:
                selected.add("race")
        elif path.startswith(b"web/"):
            selected.add("ui")
            if path.startswith((b"web/editor/", b"web/templates/editor/", b"web/templates/files/",
                                b"web/templates/doctender/", b"web/templates/billing/", b"web/templates/shell/")):
                selected.add("image")
        elif path.startswith((b"api/", b"docs/api/")):
            selected.add("api")
        elif path.startswith(b"tests/ui/"):
            selected.add("ui")
        elif path.startswith(b"tests/e2e/"):
            return OPTIONAL.copy()
        elif path.startswith(b"tests/") and not path.startswith((b"tests/update/", b"tests/acceptance/")):
            selected.add("qa")
        elif path.startswith((b"docs/release/", b"skills/togavsu-setup/")):
            return OPTIONAL.copy()
        else:
            # Deployment, workflows, dependencies, shared code, and unknown paths.
            return OPTIONAL.copy()
    return selected


def diff_between(base, head):
    return subprocess.check_output(
        ["git", "diff", "--raw", "-z", "--no-renames", "--no-ext-diff", base, head, "--"]
    )


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "--merged":
        base, merge = sys.argv[2:4]
        skipped = OPTIONAL - optional_suites(diff_between(base, merge))
        print("," + ",".join(sorted(skipped)) + ",")
    else:
        base, head = sys.argv[1:3]
        merge_base = subprocess.check_output(["git", "merge-base", base, head], text=True).strip()
        print("review-only" if merge_base == base and review_only(diff_between(base, head)) else "full")
