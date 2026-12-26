"""Check that the Supervisor suite's shards run every test and every part of the suite once.

Product CI runs the suite as 4 jobs, `scripts/ci/test-supervisor.sh SHARD 4`. Each job asks
scripts/ci/go-test-shard.py for its tests and takes its share of the script's other parts.
This check needs no Go: it reads the test names from the source, so a test added later is
covered with no list to edit. Run it with `python3 -m unittest discover -s scripts -p 'test_*.py'`
(Setup checks does). Each shard also checks the plan itself when it runs, from `go test -list`.
"""
import importlib.util
from pathlib import Path
import random
import re
import shutil
import subprocess
import unittest

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / 'scripts/ci/test-supervisor.sh'
MODULE = 'github.com/CharitonMedia/togavsu/'
PACKAGES = ('internal/supervisor', 'cmd/supervisor')
SHARDS = 4


def shard_planner():
    spec = importlib.util.spec_from_file_location('go_test_shard', ROOT / 'scripts/ci/go-test-shard.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def source_tests():
    """{import path: test names}, as `go test -list .` gives them, read from the test files."""
    tests = {}
    for package in PACKAGES:
        names = set()
        for path in (ROOT / package).glob('*_test.go'):
            names.update(re.findall(r'(?m)^func ((?:Test|Example|Fuzz)\w*)\(', path.read_text(encoding='utf-8')))
        tests[MODULE + package] = sorted(names)
    return tests


class SupervisorShards(unittest.TestCase):
    def test_the_workflow_and_the_script_agree_on_the_shards(self):
        workflow = (ROOT / '.github/workflows/product-ci.yml').read_text()
        job = workflow.split('\n  supervisor-suite-shard:\n', 1)[1].split('\n  supervisor-suite:\n', 1)[0]
        self.assertIn('        shard: [%s]\n' % ', '.join(map(str, range(1, SHARDS + 1))), job)
        self.assertIn('      - run: sh scripts/ci/test-supervisor-container.sh ${{ matrix.shard }} %d\n' % SHARDS, job)
        gate = workflow.split('\n  supervisor-suite:\n', 1)[1].split('\n  supervisor-checks:\n', 1)[0]
        self.assertIn('    name: Supervisor suite\n', gate)
        self.assertIn('    needs: [scope, supervisor-suite-shard]\n', gate)
        self.assertIn('          SHARDS: ${{ needs.supervisor-suite-shard.result }}\n', gate)
        self.assertIn('        run: test "$SHARDS" = success\n', gate)
        script = SCRIPT.read_text()
        for flags in ('--suite supervisor --split', '--suite supervisor-race --split'):
            self.assertIn('go-test-shard.py" %s --shard "$shard" --total "$total"' % flags, script)
        self.assertEqual(script.count('-- ./internal/supervisor/ ./cmd/supervisor/\n'), 2)

    def test_every_test_is_in_exactly_one_shard(self):
        planner = shard_planner()
        tests = source_tests()
        self.assertGreater(len(tests[MODULE + 'internal/supervisor']), 500)
        self.assertGreater(len(tests[MODULE + 'cmd/supervisor']), 0)
        everything = {(package, name) for package, names in tests.items() for name in names}
        shards, _ = planner.plan(tests, {}, SHARDS, split=True)
        self.assertEqual(len(shards), SHARDS)
        planned = [unit for shard in shards for unit in shard]
        self.assertEqual(len(planned), len(set(planned)), 'a test is in two shards')
        self.assertEqual(set(planned), everything, 'a test is in no shard')
        sizes = [len(shard) for shard in shards]
        self.assertLessEqual(max(sizes) - min(sizes), 1)
        # What each shard really runs: one `go test -run` per package, under the 30 minute limit.
        ran = []
        for shard in shards:
            for command in planner.commands(shard, ['-race']):
                self.assertEqual(command[:6], ['go', 'test', '-count=1', '-timeout', '30m', '-race'])
                self.assertEqual(command[6], '-run')
                pattern = re.fullmatch(r'\^\((.*)\)\$', command[7])
                ran.extend((command[8], name) for name in pattern.group(1).split('|'))
                self.assertEqual(len(command), 9)
        self.assertEqual(len(ran), len(set(ran)))
        self.assertEqual(set(ran), everything)
        # The same split whatever order the tests are listed in, and with the recorded durations.
        shuffled = {package: random.Random(7).sample(names, len(names)) for package, names in reversed(list(tests.items()))}
        self.assertEqual(planner.plan(shuffled, {}, SHARDS, split=True)[0], shards)
        recorded = planner.json.loads(planner.DURATIONS.read_text())['go']
        again, _ = planner.plan(tests, recorded, SHARDS, split=True)
        self.assertEqual(sorted(unit for shard in again for unit in shard), sorted(everything))

    def test_a_new_test_lands_in_one_shard(self):
        planner = shard_planner()
        tests = source_tests()
        tests[MODULE + 'internal/supervisor'].append('TestAddedLater')
        tests[MODULE + 'internal/newpackage'] = ['TestInANewPackage']
        shards, _ = planner.plan(tests, {}, SHARDS, split=True)
        for unit in ((MODULE + 'internal/supervisor', 'TestAddedLater'), (MODULE + 'internal/newpackage', 'TestInANewPackage')):
            self.assertEqual(sum(shard.count(unit) for shard in shards), 1)

    @unittest.skipUnless(shutil.which('sh'), 'needs sh')
    def test_every_other_part_of_the_suite_is_in_exactly_one_shard(self):
        script = SCRIPT.read_text()
        parts = re.search(r'(?m)^PARTS="([^"]+)"$', script).group(1).split()
        self.assertEqual(parts, ['path_tests', 'build_supervisor', 'compile_arm64_supervisor', 'module_container'])
        for part in parts:
            self.assertRegex(script, r'(?m)^%s\(\) \{$' % part)
        for total in (1, 2, 3, SHARDS, 5):
            listed = []
            for shard in range(1, total + 1):
                out = subprocess.run(['sh', 'scripts/ci/test-supervisor.sh', str(shard), str(total), 'parts'],
                                     cwd=ROOT, capture_output=True, text=True, check=True).stdout
                listed.extend(out.split())
            self.assertEqual(sorted(listed), sorted(parts), 'total %d' % total)
        for bad in (['0', '4'], ['5', '4'], ['1'], ['x', '4']):
            self.assertEqual(subprocess.run(['sh', 'scripts/ci/test-supervisor.sh', *bad, 'parts'][:4], cwd=ROOT,
                                            capture_output=True).returncode, 2, bad)


if __name__ == '__main__':
    unittest.main()
