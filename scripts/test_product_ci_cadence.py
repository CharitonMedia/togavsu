"""Pin product-test cadence, required check names, and release coverage."""
import importlib.util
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
        for name, condition in (('core', 'always() }}'), ('supervisor', "always() && (needs.scope.outputs.full == 'true' ||")):
            block = re.split(r'(?m)^  [a-z][a-z-]*:\n', self.workflow.split('\n  '+name+':\n',1)[1],1)[0]
            self.assertIn('if: ${{ ' + condition, block)
            self.assertIn('sh scripts/ci/needs-gate.sh', block)

    def test_main_smoke_remains_and_product_ci_has_no_certification_job(self):
        self.assertNotIn("  full-acceptance:", self.workflow)
        self.assertIn("  push:\n    branches: [main]\n", (ROOT / ".github/workflows/qa-bootstrap.yml").read_text())
        for name in ('setup-checks', 'core-settings', 'release-checks'):
            trigger = (ROOT / ('.github/workflows/'+name+'.yml')).read_text().split('on:\n',1)[1].split('\npermissions:',1)[0]
            self.assertRegex(trigger, r'(?m)^  push:\n    branches: \[(?:main, batch2|batch2, main)\]$')


def load(name):
    spec = importlib.util.spec_from_file_location(name.replace('-', '_'), ROOT / 'scripts/ci' / (name + '.py'))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class PullRequestRouting(unittest.TestCase):
    def test_jobs_follow_the_changed_files(self):
        plan = load('product-test-plan').plan
        for paths, expected in (
            (['README.md', 'internal/billing/NOTES.md'], set()),
            (['internal/billing/invoice.go'], {'go', 'api'}),
            (['internal/billing/invoice_test.go'], {'go'}),
            (['internal/storage/store.go'], {'go', 'api', 'backup'}),
            (['internal/supervisor/update.go'], {'go', 'api', 'backup', 'supervisor'}),
            (['web/static/app.js'], {'go', 'ui'}),
            (['deploy/core.Dockerfile'], {'go', 'image'}),
            (['go.mod'], {'go', 'api'}),
            (['tests/test_corpus.py'], {'qa'}),
            (['.github/workflows/product-ci.yml'], {'go', 'api', 'backup', 'qa'}),
        ):
            with self.subTest(paths=paths):
                self.assertEqual({k for k, v in plan(paths).items() if v}, expected)

    def test_affected_packages_include_indirect_and_test_only_importers(self):
        affected = load('affected-go-packages').affected
        packages = {
            'internal/a': {'ImportPath': 'm/a'},
            'internal/b': {'ImportPath': 'm/b', 'Deps': ['m/a']},
            'internal/c': {'ImportPath': 'm/c', 'TestImports': ['m/b']},
            'internal/d': {'ImportPath': 'm/d'},
        }
        self.assertEqual(affected(['internal/a/x.go'], packages), {'m/a', 'm/b', 'm/c'})
        self.assertEqual(affected(['internal/a/x_test.go'], packages), {'m/a'})
        self.assertEqual(affected(['internal/a/templates/x.html'], packages), {'m/a', 'm/b', 'm/c'})
        self.assertEqual(affected(['go.mod'], packages), {'m/a', 'm/b', 'm/c', 'm/d'})
        self.assertEqual(affected(['docs/x.md', 'tests/x.py'], packages), set())


if __name__ == '__main__':
    unittest.main()
