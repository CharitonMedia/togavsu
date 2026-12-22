import subprocess
import tempfile
import unittest
from pathlib import Path

import module_review_docs as mrd

SCRIPT = Path(__file__).with_name("module_review_docs.py")


def run(*args, cwd):
    subprocess.run(args, cwd=cwd, check=True, capture_output=True)


class ModuleReviewDocsTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.repo = self.root / "candidate"
        self.out = self.root / "out"
        self.out.mkdir()
        run("git", "init", "-q", str(self.repo), cwd=self.root)

    def tearDown(self):
        self.tmp.cleanup()

    def commit(self, files):
        for name, text in files.items():
            p = self.repo / name
            if text is None:
                p.unlink()
                continue
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(text)
        run("git", "add", "-A", cwd=self.repo)
        run("git", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "c", cwd=self.repo)
        return subprocess.check_output(["git", "-C", str(self.repo), "rev-parse", "HEAD"]).decode().strip()

    def prep(self, base, head, prd="docs/PRD-2.md"):
        return subprocess.run(["python3", str(SCRIPT), str(self.repo), base, head, prd, str(self.out)], capture_output=True, text=True)

    def read(self, name):
        return (self.out / name).read_text()

    def test_base_documents_win_over_candidate_edits(self):
        base = self.commit({"docs/PRD-2.md": "approved prd\n", "docs/SPEC.md": "approved spec\n"})
        head = self.commit({"docs/PRD-2.md": "weakened prd\n", "docs/SPEC.md": "weakened spec\n"})
        r = self.prep(base, head)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self.read("approved-module-prd.md"), "approved prd\n")
        self.assertEqual(self.read("approved-module-spec.md"), "approved spec\n")

    def test_a_document_the_base_removed_after_branching_is_not_new(self):
        root = self.commit({"docs/PRD-2.md": "old prd\n", "docs/SPEC.md": "approved spec\n"})
        head = self.commit({"notes.txt": "candidate work\n"})
        run("git", "checkout", "-q", root, cwd=self.repo)
        base = self.commit({"docs/PRD-2.md": None})
        r = self.prep(base, head)
        self.assertEqual(r.returncode, 1)
        self.assertIn("removed on the base", r.stderr)
        self.assertFalse((self.out / "approved-module-prd.md").exists())

    def test_a_document_this_change_adds_is_marked_new(self):
        base = self.commit({"docs/SPEC.md": "approved spec\n"})
        head = self.commit({"docs/PRD-2.md": "new prd\n"})
        r = self.prep(base, head)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertTrue(self.read("approved-module-prd.md").startswith("NEW IN THIS CHANGE: docs/PRD-2.md"))
        self.assertEqual(self.read("approved-module-spec.md"), "approved spec\n")

    def test_a_document_missing_at_base_and_head_stops(self):
        base = self.commit({"docs/SPEC.md": "approved spec\n"})
        head = self.commit({"README.md": "x\n"})
        r = self.prep(base, head)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("missing at the base", r.stderr)
        self.assertFalse((self.out / "approved-module-prd.md").exists())

    def test_a_document_deleted_by_the_change_still_uses_the_base(self):
        base = self.commit({"docs/PRD-2.md": "approved prd\n", "docs/SPEC.md": "approved spec\n"})
        head = self.commit({"docs/PRD-2.md": None})
        r = self.prep(base, head)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self.read("approved-module-prd.md"), "approved prd\n")

    def test_an_unknown_base_stops_instead_of_reading_as_absent(self):
        self.commit({"docs/SPEC.md": "approved spec\n"})
        head = self.commit({"docs/PRD-2.md": "new prd\n"})
        r = self.prep("0" * 40, head)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("tree lookup failed", r.stderr)

    def test_an_unreadable_object_stops(self):
        base = self.commit({"docs/PRD-2.md": "approved prd\n", "docs/SPEC.md": "approved spec\n"})
        head = self.commit({"docs/PRD-2.md": "edited\n"})
        blob = mrd.entry(self.repo, base, "docs/PRD-2.md")
        obj = self.repo / ".git" / "objects" / blob[:2] / blob[2:]
        obj.chmod(0o644)
        obj.write_bytes(b"corrupt")
        r = self.prep(base, head)
        self.assertNotEqual(r.returncode, 0)

    def test_an_empty_base_document_stops(self):
        base = self.commit({"docs/PRD-2.md": "\n", "docs/SPEC.md": "approved spec\n"})
        head = self.commit({"docs/PRD-2.md": "filled\n"})
        r = self.prep(base, head)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("empty", r.stderr)

    def test_a_symbolic_link_stops(self):
        (self.repo / "docs").mkdir()
        (self.repo / "docs" / "real.md").write_text("other text\n")
        (self.repo / "docs" / "PRD-2.md").symlink_to("real.md")
        base = self.commit({"docs/SPEC.md": "approved spec\n"})
        head = self.commit({"docs/PRD-2.md": None})
        r = self.prep(base, head)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("not a regular file", r.stderr)

    def test_bad_arguments_stop(self):
        base = self.commit({"docs/SPEC.md": "s\n"})
        for prd in ("../x.md", "README.md", "docs/a.txt"):
            self.assertNotEqual(self.prep(base, base, prd).returncode, 0, prd)
        self.assertNotEqual(self.prep("main", base).returncode, 0)

    def test_the_workflow_runs_this_script(self):
        wf = (Path(__file__).parents[1] / ".github/workflows/module-checkpoint.yml").read_text()
        self.assertIn("python3 scripts/module_review_docs.py candidate", wf)
        self.assertNotIn("diff --name-only --diff-filter=A", wf)


if __name__ == "__main__":
    unittest.main()
