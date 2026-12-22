import importlib.util
from pathlib import Path
import re
import subprocess
import sys
import tempfile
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
        self.assertTrue(scope.review_only(change(b"docs/build/acceptance-locks.json")))
        self.assertFalse(scope.review_only(change(b"docs/build/acceptance-locks.json") + change(b"internal/core/main.go")))

    def test_main_rename_disqualifies_review_only_branch_based_on_old_path(self):
        with tempfile.TemporaryDirectory() as repo:
            def git(*args):
                command = ["git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid"]
                return subprocess.check_output(command + list(args), cwd=repo, text=True).strip()

            def route(base, head):
                command = [sys.executable, str(SPEC.origin), base, head]
                return subprocess.check_output(command, cwd=repo, text=True).strip()

            git("init", "-qb", "main")
            review_file = Path(repo) / "scripts/check_review.py"
            review_file.parent.mkdir()
            review_file.write_text("# review helper\n" * 20)
            git("add", "scripts/check_review.py")
            git("commit", "-qm", "Add review helper")
            base = git("rev-parse", "HEAD")

            git("switch", "-qc", "review")
            with review_file.open("a") as change:
                change.write("# review change\n")
            git("commit", "-qam", "Edit review helper")
            head = git("rev-parse", "HEAD")
            self.assertEqual(route(base, head), "review-only")

            git("switch", "-q", "main")
            git("mv", "scripts/check_review.py", "scripts/product.py")
            git("commit", "-qm", "Move file outside review scope")
            self.assertEqual(route(git("rev-parse", "HEAD"), head), "full")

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

    def test_product_jobs_use_trusted_base_routing(self):
        workflow = (ROOT / ".github/workflows/product-ci.yml").read_text()
        jobs = re.split(r"(?m)(?=^  [a-z][a-z0-9-]+:\n)", workflow.split("jobs:\n", 1)[1])
        scope_job, *test_jobs = filter(None, jobs)
        self.assertIn("ref: ${{ github.event.pull_request.base.sha }}", scope_job)
        self.assertIn('git rev-parse FETCH_HEAD', scope_job)
        self.assertIn('scripts/ci/product-test-plan.py', scope_job)
        self.assertIn("github.event.pull_request.head.repo.full_name == github.repository", scope_job)
        self.assertTrue(test_jobs)
        for job in test_jobs:
            self.assertIn("needs.scope.outputs.review_only != 'true'", job)
            self.assertRegex(job, r"(?m)^    needs: (scope|\[scope, )")

    def test_focused_product_routing_and_safe_fallback(self):
        spec = importlib.util.spec_from_file_location("product_plan", ROOT / "scripts/ci/product-test-plan.py")
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        for path, expected in (
            (b"internal/calendar/events.go", "focused false false"),
            (b"internal/core/calendarpages.go", "full"),
            (b"internal/core/http.go", "full"),
            (b"internal/core/sample_firm.go", "full"),
            (b"internal/core/test_install.go", "full"),
            (b"internal/identity/demo.go", "full"),
            (b"internal/calsync/pages.go", "full"),
            (b"internal/core/calsync_save_browser_pg_test.go", "full"),
            (b"internal/storage/files.go", "focused false true"),
            (b"internal/db/schema.go", "full"),
            (b"internal/core/documents.go", "full"),
            (b"internal/supervisor/service.go", "full"),
            (b"go.mod", "full"),
            (b".github/workflows/product-ci.yml", "full"),
        ):
            self.assertEqual(module.plan(change(path)), expected)
        self.assertEqual(module.plan(change(b"internal/calendar/events.go", status=b"D", new_mode=b"000000")), "full")
        self.assertEqual(module.plan(change(b"internal/calendar/events.go") + change(b"go.mod")), "full")
        self.assertEqual(module.plan(change(b"internal/calendar/events.go") + change(b"internal/billing/billing.go")), "full")
        self.assertEqual(module.plan(change(b"internal/calendar/events.go") + change(b"internal/calendar/events_test.go")), "focused false false")
        # Exercise both sides of a tagged change at exact Git revisions.
        from unittest.mock import patch
        raw = change(b"internal/calendar/events.go")
        with patch.object(module.subprocess, "check_output", side_effect=["base", raw,
                b"//go:build demo\npackage calendar", b"package calendar"]):
            self.assertEqual(module.revision_plan("base", "head"), "full")
        workflow = (ROOT / ".github/workflows/product-ci.yml").read_text()
        for convention in ("github.head_ref == 'batch2'", "'/togavsu-integrate-'", "'-integration'", "'/togavsu-release'", "'-release-'"):
            self.assertIn(convention, workflow)

    def test_release_checks_still_run_for_every_pull_request(self):
        workflow = (ROOT / ".github/workflows/release-checks.yml").read_text()
        self.assertIn("  pull_request:\n    branches: [batch2, main]", workflow)
        job = workflow.split("  release-checks:\n", 1)[1].split("    steps:\n", 1)[0]
        self.assertNotRegex(job, r"(?m)^    (if|needs):")
