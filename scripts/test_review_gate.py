import http.server
import json
import os
import subprocess
import sys
import tempfile
import textwrap
import threading
import unittest
from pathlib import Path

from check_review import validate


class ReviewGateTests(unittest.TestCase):
    def setUp(self):
        self.base, self.head = "a"*40, "b"*40
        self.report = dict(reviewed_base=self.base, reviewed_head=self.head, verdict="pass", summary="Reviewed bounded scope", findings=[])

    def test_accepts_current_clean_review(self):
        validate(self.report, self.base, self.head)

    def test_rejects_stale_head_or_base(self):
        for field in ["reviewed_head", "reviewed_base"]:
            report = dict(self.report, **{field:"c"*40})
            with self.assertRaises(ValueError):
                validate(report,self.base,self.head)

    def test_rejects_fail_unresolved_and_missing_output(self):
        for change in [dict(verdict="fail"),dict(findings=[{"detail":"defect"}]),dict(summary=""),dict(verdict=None)]:
            with self.assertRaises(ValueError):
                validate(dict(self.report,**change),self.base,self.head)

    def test_rejects_missing_report(self):
        with self.assertRaises(ValueError):
            validate({},self.base,self.head)


ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = (ROOT / ".github/workflows/codex-checkpoint.yml").read_text()


def step_script(name):
    """The inline Python of a workflow step, exactly as the workflow runs it."""
    step = WORKFLOW.split("- name: " + name + "\n", 1)[1]
    body = step.split("python3 - <<'PY'\n", 1)[1].split("\n          PY\n", 1)[0]
    return textwrap.dedent(body)


def labels(*names):
    return [{"name": n} for n in names]


class ReviewContextTests(unittest.TestCase):
    """Label handling in the workflow's context and live-label steps."""

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.cwd = Path(self.dir.name)

    def context(self, *names):
        event = self.cwd / "event.json"
        event.write_text(json.dumps({"pull_request": {"number": 7, "title": "T", "body": "B", "labels": labels(*names)}}))
        env = dict(os.environ, GITHUB_EVENT_PATH=str(event), BASE_SHA="a" * 40, HEAD_SHA="b" * 40)
        run = subprocess.run([sys.executable, "-c", step_script("Prepare exact revision context")],
                             cwd=self.cwd, env=env, capture_output=True, text=True)
        if run.returncode:
            return None
        return json.loads((self.cwd / "review-context.json").read_text())

    def test_task_id_from_labels(self):
        self.assertEqual(self.context()["task_id"], "unassigned")
        self.assertEqual(self.context("bug", "togavsu-task:control")["task_id"], "control")
        self.assertEqual(self.context()["title"], "T")

    def test_two_task_labels_or_the_reserved_name_fail_closed(self):
        self.assertIsNone(self.context("togavsu-task:a", "togavsu-task:b"))
        self.assertIsNone(self.context("togavsu-task:unassigned"))

    def live(self, task_id, head, *names):
        body = json.dumps({"head": {"sha": head}, "labels": labels(*names)}).encode()

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *args):
                pass

        server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.shutdown)
        (self.cwd / "review-context.json").write_text(json.dumps({"pr": 7, "task_id": task_id}))
        env = dict(os.environ, API_URL=f"http://127.0.0.1:{server.server_port}", REPO="o/r",
                   GH_TOKEN="t", HEAD_SHA="b" * 40)
        env.pop("HTTP_PROXY", None); env.pop("http_proxy", None)
        env["NO_PROXY"] = env["no_proxy"] = "127.0.0.1"
        return subprocess.run([sys.executable, "-c", step_script("Validate independent verdict")],
                              cwd=self.cwd, env=env, capture_output=True, text=True).returncode

    def test_live_labels_must_still_match_the_reviewed_task(self):
        self.assertEqual(self.live("unassigned", "b" * 40), 0)
        self.assertEqual(self.live("control", "b" * 40, "togavsu-task:control"), 0)
        self.assertNotEqual(self.live("unassigned", "b" * 40, "togavsu-task:control"), 0)
        self.assertNotEqual(self.live("control", "b" * 40), 0)
        self.assertNotEqual(self.live("unassigned", "b" * 40, "togavsu-task:a", "togavsu-task:b"), 0)
        self.assertNotEqual(self.live("unassigned", "b" * 40, "togavsu-task:unassigned"), 0)

    def test_live_head_must_be_the_reviewed_head(self):
        self.assertNotEqual(self.live("unassigned", "c" * 40), 0)


if __name__ == "__main__":
    unittest.main()
