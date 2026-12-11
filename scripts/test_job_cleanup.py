"""Verify the job-end cleanup targets only the runner's own disposable daemon."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parent / 'ci' / 'job-cleanup.sh'

class JobCleanupTests(unittest.TestCase):
    def run_cleanup(self, **changes):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            log = root / 'commands'
            docker = root / 'docker'
            docker.write_text('''#!/bin/bash
printf '%s\\n' "$*" >> "$COMMAND_LOG"
[[ $1 == --host && $2 == unix:///run/dind/docker.sock ]] || exit 99
shift 2
if [[ $1 == info ]]; then
    [[ ${FAIL_INFO:-0} == 0 ]] || exit 1
    printf '%s\\n' "$DAEMON_NAME"
    exit 0
fi
[[ ${FAIL_PRUNE:-0} == 0 ]] || exit 1
printf 'Total reclaimed space: 1MB\\n'
''')
            docker.chmod(0o755)
            env = dict(os.environ, PATH=f'{root}:{os.environ["PATH"]}',
                       COMMAND_LOG=str(log), RUNNER_ENVIRONMENT='self-hosted',
                       RUNNER_NAME='lawlab-togavsu-12',
                       DOCKER_HOST='unix:///run/dind/docker.sock', DOCKER_CONTEXT='',
                       DAEMON_NAME='lawlab-togavsu-12', FAIL_INFO='0', FAIL_PRUNE='0')
            env.update(changes)
            result = subprocess.run(['bash', str(SCRIPT)], env=env, text=True,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=10)
            self.assertEqual(result.returncode, 0, result.stderr)
            calls = log.read_text().splitlines() if log.exists() else []
            return result.stdout, calls

    def test_prunes_only_expected_resources(self):
        output, calls = self.run_cleanup()
        host = '--host unix:///run/dind/docker.sock '
        self.assertEqual(calls, [host + x for x in (
            "info --format {{.Name}}", 'container prune -f', 'volume prune -f',
            'network prune -f', 'image prune -f')])
        self.assertEqual(output.count('Total reclaimed space:'), 4)

    def test_skips_wrong_runner_or_endpoint(self):
        for changes in ({'RUNNER_ENVIRONMENT':'github-hosted'}, {'RUNNER_NAME':'render-1-codex'},
                        {'RUNNER_NAME':'lawlab-togavsu-12-extra'}, {'RUNNER_NAME':''},
                        {'DOCKER_HOST':'unix:///var/run/docker.sock'}, {'DOCKER_HOST':''},
                        {'DOCKER_CONTEXT':'remote'}):
            with self.subTest(changes=changes):
                output, calls = self.run_cleanup(**changes)
                self.assertEqual(calls, [])
                self.assertIn('Skipping cleanup', output)

    def test_skips_mismatched_or_unreachable_daemon(self):
        for changes in ({'DAEMON_NAME':'lawlab-togavsu-11'}, {'FAIL_INFO':'1'}):
            with self.subTest(changes=changes):
                output, calls = self.run_cleanup(**changes)
                self.assertEqual(len(calls), 1)
                self.assertIn('info --format', calls[0])
                self.assertIn('Skipping cleanup', output)

    def test_cleanup_errors_warn_and_do_not_mask_job_result(self):
        output, calls = self.run_cleanup(FAIL_PRUNE='1')
        self.assertEqual(len(calls), 5)
        self.assertEqual(output.count('::warning'), 4)

if __name__ == '__main__':
    unittest.main()
