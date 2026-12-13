"""Exercise operator holds through the manual recovery launcher."""
import contextlib
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import cursor_agents


CERTIFICATION = {"id": "release-certification", "wave": "release", "depends_on": ["release-final"]}


class RecoveryLaunchTest(unittest.TestCase):
    def setUp(self):
        directory = self.enterContext(tempfile.TemporaryDirectory())
        root = Path(directory)
        self.state = root / ".build-state"
        self.build = root / "docs" / "build"
        self.build.mkdir(parents=True)
        self.enterContext(contextlib.redirect_stdout(io.StringIO()))
        self.enterContext(patch.object(cursor_agents, "ROOT", root))
        self.enterContext(patch.object(cursor_agents, "STATE", self.state))
        self.enterContext(patch("sys.argv", ["cursor_agents.py", "launch", "release"]))
        self.enterContext(patch.object(
            cursor_agents.subprocess, "check_output", side_effect=["", "a" * 40, "a" * 40 + " refs/heads/main"],
        ))
        self.dependencies = self.enterContext(patch.object(cursor_agents, "dependencies_pass"))
        self.api = self.enterContext(patch.object(
            cursor_agents, "api", return_value={"agent": {"url": "https://example.invalid/agent"}},
        ))

    def write_plan(self, *tasks):
        plan = {"max_implementation_agents": 4, "tasks": tasks}
        (self.build / "tasks.json").write_text(json.dumps(plan))
        (self.build / "controller-plan.json").write_text(json.dumps({
            **plan, "held_tasks": ["release-certification"],
        }))

    def test_recovery_launch_skips_certification_in_mixed_wave(self):
        integration = {
            "id": "release-final", "wave": "release", "depends_on": [], "owned_paths": ["scripts/release/"],
            "prd_sections": ["12"], "acceptance_ids": ["REL-11"], "prompt": "Integrate release tooling.",
        }
        self.write_plan(integration, CERTIFICATION)
        cursor_agents.main()
        self.dependencies.assert_called_once_with(integration, {})
        self.api.assert_called_once()
        method, endpoint, payload = self.api.call_args.args
        self.assertEqual((method, endpoint, payload["name"]), ("POST", "/agents", "Togavsu release-final"))
        self.assertEqual(set(cursor_agents.load(self.state / "agents.json")), {"release-final"})

    def test_recovery_launch_refuses_wave_with_only_held_work(self):
        self.write_plan(CERTIFICATION)
        with self.assertRaisesRegex(RuntimeError, "All assignments in wave release are held"):
            cursor_agents.main()
        self.dependencies.assert_not_called()
        self.api.assert_not_called()
        self.assertFalse((self.state / "agents.json").exists())


if __name__ == "__main__":
    unittest.main()
