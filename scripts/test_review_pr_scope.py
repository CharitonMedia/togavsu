import importlib.util
from pathlib import Path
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

    def test_exact_scope_merges_applicable_suites(self):
        diff = change(b"internal/files/import.go") + change(b"web/templates/import.html")
        self.assertEqual(scope.optional_suites(diff), {"backup", "ui", "race"})
        self.assertEqual(scope.optional_suites(change(b"internal/core/portable_http.go")),
                         {"backup", "api", "ui", "race"})
        self.assertEqual(scope.optional_suites(change(b"api/openapi/v1/openapi.json")), {"api"})

    def test_specialized_paths_select_their_actual_consumers(self):
        for path, suite in ((b"tests/ui/run.sh", "ui"), (b"tests/e2e/first_run.py", "extended"),
                            (b"docs/release/INSTALL.md", "qa"), (b"internal/editor/pages.go", "image"),
                            (b"web/editor/app.js", "image"), (b"internal/core/documents_pg_test.go", "image"),
                            (b"internal/core/module_card.go", "image"), (b"web/templates/editor/edit.js", "image"),
                            (b"web/templates/editor/edit.html", "image"), (b"web/templates/files/matter_files.html", "image"),
                            (b"internal/calsync/pages.go", "ui"),
                            (b"internal/ledgerseal/restore.go", "supervisor"),
                            (b"internal/modules/pkg.go", "release")):
            with self.subTest(path=path):
                self.assertIn(suite, scope.optional_suites(change(path)))

    def test_uncertain_changes_have_full_coverage(self):
        for diff in (b"", b"incomplete", change(b"internal/newpackage/api.go"),
                     change(b"internal/settings/settings.go"), change(b"go.mod"),
                     change(b".github/workflows/product-ci.yml"),
                     change(b"internal/files/link.go", new_mode=b"120000")):
            with self.subTest(diff=diff):
                self.assertEqual(scope.optional_suites(diff), scope.OPTIONAL)

    def test_routing_uses_verified_base_policy_on_any_pr_base(self):
        workflow = (ROOT / ".github/workflows/review-change-scope.yml").read_text()
        self.assertNotIn("github.base_ref ==", workflow)
        self.assertIn('git rev-parse HEAD^1', workflow)
        self.assertIn('git rev-parse HEAD^2', workflow)
        self.assertIn('git show "$BASE_SHA:scripts/ci/review-pr-scope.py"', workflow)
        self.assertIn("!startsWith(github.head_ref, 'claude/togavsu-release-')", workflow)
        self.assertIn(".report_path == null", workflow)

    def test_product_and_release_use_the_same_routing(self):
        for name in ("product-ci", "release-checks"):
            workflow = (ROOT / f".github/workflows/{name}.yml").read_text()
            self.assertIn("  pull_request:\n    types: [opened, synchronize, reopened, edited, labeled, unlabeled]", workflow)
            self.assertRegex(workflow, r"uses: CharitonMedia/togavsu/\.github/workflows/review-change-scope\.yml@[0-9a-f]{40}")
        release = (ROOT / ".github/workflows/release-checks.yml").read_text()
        self.assertIn("contains(needs.scope.outputs.skip, ',release,')", release)
        self.assertIn("sh scripts/ci/test-sign-release.sh", release)
