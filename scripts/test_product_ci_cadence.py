"""Pin product-test cadence, required check names, and release coverage."""
import importlib.util
from pathlib import Path
import re
import tempfile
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
        for name, condition in (('core', "always() && needs.scope.outputs.draft != 'true' }}"), ('supervisor', "always() && (needs.scope.outputs.full == 'true' ||")):
            block = re.split(r'(?m)^  [a-z][a-z-]*:\n', self.workflow.split('\n  '+name+':\n',1)[1],1)[0]
            self.assertIn('if: ${{ ' + condition, block)
            self.assertIn('sh scripts/ci/needs-gate.sh', block)

    def test_main_smoke_remains_and_product_ci_has_no_certification_job(self):
        self.assertNotIn("  full-acceptance:", self.workflow)
        self.assertIn("  push:\n    branches: [main]\n", (ROOT / ".github/workflows/qa-bootstrap.yml").read_text())
        for name in ('setup-checks', 'core-settings', 'release-checks'):
            trigger = (ROOT / ('.github/workflows/'+name+'.yml')).read_text().split('on:\n',1)[1].split('\npermissions:',1)[0]
            self.assertRegex(trigger, r'(?m)^  push:\n    branches: \[(?:main, batch2|batch2, main)\]$')


def job_conditions(workflow):
    """{job id: its job-level `if`} for every job but the routing job."""
    blocks = re.split(r'(?m)^  ([a-z][a-z-]*):\n', workflow.split('\njobs:\n', 1)[1])[1:]
    conditions = {}
    for name, block in zip(blocks[::2], blocks[1::2]):
        if name != 'scope':
            found = re.search(r'(?m)^    if: \$\{\{ (.*) \}\}$', block)
            conditions[name] = found.group(1) if found else 'always()'
    return conditions


def selected(condition, **outputs):
    """Whether a job-level `if` selects the job, given the routing job's outputs."""
    text = re.sub(r'needs\.scope\.outputs\.(\w+)', lambda m: repr(outputs.get(m.group(1), '')), condition)
    text = text.replace("needs.core-tools.result == 'success'", 'True')
    text = text.replace('!cancelled()', 'True').replace('always()', 'True')
    return bool(eval(text.replace('&&', ' and ').replace('||', ' or '), {}))


class DraftsAndFullRuns(unittest.TestCase):
    def setUp(self):
        self.workflow = WORKFLOW.read_text()
        self.conditions = job_conditions(self.workflow)

    def test_a_draft_pull_request_runs_no_job_but_routing(self):
        self.assertIn('  pull_request:\n    types: [opened, synchronize, reopened, ready_for_review]\n', self.workflow)
        self.assertIn("draft: ${{ github.event_name == 'pull_request' && github.event.pull_request.draft }}", self.workflow)
        plan = self.workflow.split('      - name: Jobs the changed files call for\n', 1)[1].split('\n\n', 1)[0]
        self.assertIn("if: github.event_name == 'pull_request' && !github.event.pull_request.draft\n", plan)
        self.assertGreater(len(self.conditions), 15)
        # The plan step is skipped for a draft, so the routing job's plan outputs are empty.
        for name, condition in self.conditions.items():
            with self.subTest(job=name):
                self.assertFalse(selected(condition, full='false', draft='true'))

    def test_nightly_manual_tag_and_batch2_runs_keep_every_job(self):
        self.assertIn("full: ${{ github.event_name != 'pull_request' }}", self.workflow)
        for name, condition in self.conditions.items():
            with self.subTest(job=name):
                self.assertTrue(selected(condition, full='true', draft='false'))
        self.assertIn("total: ${{ fromJSON(needs.scope.outputs.full == 'true' && '[6]' ||", self.workflow)
        self.assertIn("shard: ${{ fromJSON(needs.scope.outputs.full == 'true' && '[1,2,3,4,5,6]' ||", self.workflow)
        self.assertIn("run: sh scripts/ci/test-core.sh ${{ needs.scope.outputs.full == 'true' && 'go' ||", self.workflow)

    def test_a_ready_pull_request_runs_what_its_plan_selects(self):
        def jobs(**outputs):
            return {name for name, condition in self.conditions.items()
                    if selected(condition, full='false', draft='false', **outputs)}

        always = {'core-lint', 'core'}
        images = {'image', 'core-image', 'core-image-cases', 'core-first-run'}
        self.assertEqual(jobs(), always)
        self.assertEqual(jobs(image='true'), always | images | {'supervisor-checks', 'supervisor'})
        self.assertEqual(jobs(image='true', go_only='./cmd/supervisor/:^(TestX)$'),
                         always | images | {'supervisor-checks', 'supervisor', 'core-tools', 'core-go'})
        self.assertEqual(jobs(go='true'), always | {'core-tools', 'core-go'})
        # The Postgres image job is an image job of its own, not a Go test shard.
        self.assertEqual(jobs(postgres='true'), always | {'postgres-image'})
        self.assertEqual(jobs(image='true', postgres='true'),
                         always | images | {'supervisor-checks', 'supervisor', 'postgres-image'})
        self.assertEqual(jobs(supervisor='true'), always | {'supervisor-checks', 'supervisor'})
        self.assertEqual(jobs(supervisor='true', suite='true'),
                         always | {'supervisor-suite-shard', 'supervisor-suite', 'supervisor-checks', 'supervisor'})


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
            (['internal/supervisor/update.go'], {'go', 'api', 'backup', 'supervisor', 'suite'}),
            (['scripts/ci/test-supervisor.sh'], {'go', 'api', 'backup', 'qa', 'supervisor', 'suite'}),
            (['web/static/app.js'], {'go', 'ui'}),
            # Dockerfiles and deploy/ files alone: the image jobs they selected before, no Go test shard.
            (['deploy/core.Dockerfile'], {'image'}),
            (['Dockerfile', 'marketplace/scanner.Dockerfile', 'examples/matter-clock/Dockerfile'], {'image'}),
            (['deploy/caddy/Caddyfile', 'deploy/laya/server.py'], {'image'}),
            # The Postgres image job: its Dockerfile and entrypoint beside the other image jobs, its test alone.
            (['deploy/postgres/Dockerfile'], {'image', 'postgres'}),
            (['deploy/postgres/docker-entrypoint.sh'], {'image', 'postgres'}),
            (['scripts/ci/test-postgres-image.sh'], {'postgres'}),
            (['scripts/ci/test-postgres-image.sh', 'internal/billing/invoice.go'], {'go', 'api', 'postgres'}),
            (['deploy/upgrade/recompose-core.sh'], {'image', 'backup', 'supervisor'}),
            (['scripts/ci/supervisor-test-image/Dockerfile'], {'api', 'backup', 'qa', 'supervisor'}),
            # With Go code beside them, the Go shards as before.
            (['deploy/core.Dockerfile', 'internal/billing/invoice.go'], {'go', 'api', 'image'}),
            (['Dockerfile', 'internal/supervisor/update.go'], {'go', 'api', 'backup', 'supervisor', 'suite', 'image'}),
            (['go.mod'], {'go', 'api'}),
            (['tests/test_corpus.py'], {'qa'}),
            (['.github/workflows/product-ci.yml'], {'go', 'api', 'backup', 'qa'}),
        ):
            with self.subTest(paths=paths):
                self.assertEqual({k for k, v in plan(paths).items() if v}, expected)

    def test_only_the_tests_that_read_a_changed_dockerfile_or_deploy_file(self):
        module = load('product-test-plan')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name, text in (
                ('internal/a/a_test.go',
                 'package a\n\nfunc TestReads(t *testing.T) {\n\tos.ReadFile("../../deploy/caddy/Caddyfile")\n}\n\n'
                 'func TestOther(t *testing.T) {\n\tos.ReadFile("../../compose.yaml")\n}\n'),
                ('internal/a/helper_test.go',
                 'package a\n\nfunc script(t *testing.T) string {\n'
                 '\treturn filepath.Join("..", "..", "deploy", "caddy", "entrypoint.sh")\n}\n\n'
                 'func config(t *testing.T) string {\n\treturn script(t)\n}\n\n'
                 'func TestThroughHelpers(t *testing.T) {\n\tconfig(t)\n}\n'),
                ('cmd/b/b_test.go',
                 'package main\n\nfunc TestImage(t *testing.T) {\n\tos.ReadFile("../../Dockerfile")\n}\n\n'
                 'func TestWholeFolder(t *testing.T) {\n\tos.ReadDir(filepath.Join(root, "deploy", "caddy"))\n}\n'),
                ('cmd/b/b.go', 'package main\n\nfunc TestNotATestFile() {\n\tos.ReadFile("../../Dockerfile")\n}\n'),
            ):
                (root / name).parent.mkdir(parents=True, exist_ok=True)
                (root / name).write_text(text)
            for paths, expected in (
                (['deploy/caddy/Caddyfile'], {'internal/a': ['TestReads'], 'cmd/b': ['TestWholeFolder']}),
                (['deploy/caddy/entrypoint.sh'], {'internal/a': ['TestThroughHelpers'], 'cmd/b': ['TestWholeFolder']}),
                (['Dockerfile'], {'cmd/b': ['TestImage']}),
                (['deploy/core.Dockerfile', 'deploy/caddy/NOTES.md', 'compose.yaml', 'internal/a/a.go'], {}),
            ):
                with self.subTest(paths=paths):
                    self.assertEqual(module.readers(paths, root), expected)
        # The tests in this repository that read one today.
        for path, package, test in (
            ('Dockerfile', 'cmd/supervisor', 'TestDockerfileCopiesEverySupervisorPackage'),
            ('marketplace/scanner.Dockerfile', 'marketplace/scanner', 'TestDockerfileArchitectureSelection'),
            ('marketplace/scanner.Dockerfile', 'marketplace/scanner', 'TestDockerfilesUseUbuntuBase'),
            ('marketplace/Dockerfile', 'marketplace/scanner', 'TestDockerfileArchitectureSelection'),
            ('marketplace/Dockerfile', 'marketplace/scanner', 'TestDockerfilesUseUbuntuBase'),
            ('deploy/release/module-key.pub', 'internal/marketplace', 'TestBuiltInKeyMatchesRelease'),
            ('deploy/marketplace/config.json', 'marketplace', 'TestDeploymentSafetyConfig'),
            ('deploy/caddy/Caddyfile', 'internal/supervisor', 'TestSwitchPreservesCaddyfilePolicy'),
            ('deploy/caddy/entrypoint.sh', 'internal/supervisor', 'TestAcceptedLoadIsDurableBeforeThePreviousCoreIsRetired'),
        ):
            with self.subTest(path=path):
                found = module.readers([path], ROOT)
                self.assertEqual(list(found), [package])
                self.assertIn(test, found[package])
        self.assertEqual(module.readers(['deploy/core.Dockerfile', 'deploy/laya/Dockerfile'], ROOT), {})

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
