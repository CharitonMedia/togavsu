"""Pin product-test cadence, required check names, and release coverage."""
from pathlib import Path
import re
import unittest

ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = ROOT / '.github/workflows/product-ci.yml'


class ProductCICadence(unittest.TestCase):
    def setUp(self):
        self.workflow = WORKFLOW.read_text()
        self.triggers = self.workflow.split('on:\n', 1)[1].split('\npermissions:', 1)[0]

    def test_no_duplicate_main_push_and_nightly_manual_regression(self):
        self.assertRegex(self.triggers, r'(?m)^    branches: \[batch2\]$')
        self.assertRegex(self.triggers, r'(?m)^    tags: \[\'v\*\'\]$')
        self.assertRegex(self.triggers, r'(?m)^  pull_request:$')
        self.assertRegex(self.triggers, r'(?m)^  schedule:\n    - cron: \'17 8 \* \* \*\'')
        self.assertRegex(self.triggers, r'(?m)^  workflow_dispatch:$')
        self.assertNotRegex(self.triggers, r'(?m)^    branches:.*\bmain\b')

    def test_required_product_jobs_and_aggregators_remain(self):
        for job in ('Core tests', 'Supervisor tests', 'API contract tests', 'Backup integration', 'QA harness tests', 'Supervisor image'):
            self.assertIn('    name: ' + job + '\n', self.workflow)
        for name in ('core', 'supervisor'):
            block = re.split(r'(?m)^  [a-z][a-z-]*:\n', self.workflow.split('\n  '+name+':\n',1)[1],1)[0]
            self.assertIn("if: ${{ always() && needs.scope.outputs.review_only != 'true' }}", block)
            self.assertIn('run: sh scripts/ci/needs-gate.sh', block)

    def test_release_scope_and_main_smoke_remain(self):
        self.assertIn('push:*|workflow_dispatch:*|pull_request:claude/togavsu-release-final-*|pull_request:cursor/togavsu-release-final-*)', self.workflow)
        self.assertIn('run: sh scripts/ci/full-acceptance.sh', self.workflow)
        job = self.workflow.split('\n  full-acceptance:\n', 1)[1]
        self.assertRegex(job.split('    runs-on:', 1)[0], r"(?m)^    if: .* && github.event_name != 'schedule' }}$")
        for name in ('setup-checks', 'core-settings', 'qa-bootstrap', 'release-checks'):
            trigger = (ROOT / ('.github/workflows/'+name+'.yml')).read_text().split('on:\n',1)[1].split('\npermissions:',1)[0]
            self.assertRegex(trigger, r'(?m)^  push:\n    branches: \[(?:main, batch2|batch2, main)\]$')


if __name__ == '__main__':
    unittest.main()
