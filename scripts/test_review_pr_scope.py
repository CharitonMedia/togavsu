import importlib.util
from pathlib import Path
import re
import unittest

from build_controller import PROTECTED


ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location("review_pr_scope", ROOT / "scripts/ci/review-pr-scope.py")
scope = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(scope)


def change(path, status=b"M", old_mode=b"100644", new_mode=b"100644"):
    metadata = b":" + b" ".join((old_mode, new_mode, b"aaa0000", b"bbb0000", status))
    return metadata + b"\0" + path + b"\0"


class ReviewScopeTests(unittest.TestCase):
    def test_review_automation_changes_use_focused_checks(self):
        self.assertTrue(scope.review_only(change(b"scripts/check_review.py")
                                          + change(b"docs/build/WORKFLOW.md")))
        self.assertTrue({path.decode() for path in scope.PROTECTED_REVIEW_FILES} <= PROTECTED)

    def test_unknown_mixed_or_nonregular_changes_run_full_checks(self):
        for diff in (
            b"", b"incomplete", change(b"internal/core/main.go"),
            change(b"docs/build/WORKFLOW.md"),
            change(b"scripts/build_controller.py") + change(b"go.mod"),
            change(b".github/workflows/product-ci.yml"),
            change(b".github/workflows/review-change-scope.yml"),
            change(b"scripts/ci/review-pr-scope.py"),
            change(b"scripts/check_review.py", new_mode=b"120000"),
            change(b"scripts/check_review.py", status=b"D", new_mode=b"000000"),
            change(b"scripts/check_review.py", status=b"R100") + b"internal/core/main.go\0",
        ):
            with self.subTest(diff=diff):
                self.assertFalse(scope.review_only(diff))

    def test_default_routing_succeeds_and_release_final_keeps_full_tests(self):
        workflow = (ROOT / ".github/workflows/review-change-scope.yml").read_text()
        job, steps = workflow.split("  classify:\n", 1)[1].split("    steps:\n", 1)
        self.assertNotIn("if:", job)
        default_step = steps.split("      - uses:", 1)[0]
        self.assertIn("Default to full tests", default_step)
        self.assertIn("run: echo", default_step)
        self.assertNotIn("if:", default_step)
        self.assertIn("!startsWith(github.head_ref, 'claude/togavsu-release-final-')", steps)
        self.assertNotIn("labels", workflow)

    def test_product_jobs_use_a_pinned_routing_workflow(self):
        workflow = (ROOT / ".github/workflows/product-ci.yml").read_text()
        jobs = re.split(r"(?m)(?=^  [a-z][a-z0-9-]+:\n)", workflow.split("jobs:\n", 1)[1])
        scope_job, *test_jobs = filter(None, jobs)
        self.assertRegex(scope_job, r"(?m)^    uses: CharitonMedia/togavsu/\.github/workflows/review-change-scope\.yml@[a-f0-9]{40}$")
        self.assertTrue(test_jobs)
        for job in test_jobs:
            self.assertIn("needs.scope.outputs.review_only != 'true'", job)
            self.assertRegex(job, r"(?m)^    needs: (scope|\[scope, )")

    def test_release_checks_still_run_for_every_pull_request(self):
        workflow = (ROOT / ".github/workflows/release-checks.yml").read_text()
        self.assertIn("  pull_request:\n    branches: [batch2, main]", workflow)
        job = workflow.split("  release-checks:\n", 1)[1].split("    steps:\n", 1)[0]
        self.assertNotRegex(job, r"(?m)^    (if|needs):")
