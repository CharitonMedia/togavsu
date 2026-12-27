"""Regression checks for PR scope and the matching Actions matrix."""
from pathlib import Path
import json
import os
import re
import runpy
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
CI = ROOT / 'scripts' / 'ci'
scope = runpy.run_path(str(CI / 'repair_scope.py'))
affected = runpy.run_path(str(CI / 'affected-go-packages.py'))['affected']
plan = runpy.run_path(str(CI / 'product-test-plan.py'))['plan']


class RepairScope(unittest.TestCase):
    def setUp(self):
        env = patch.dict(os.environ, {"GITHUB_REF": "refs/pull/999/merge"})
        env.start()
        self.addCleanup(env.stop)
        self.pkgs = {
            'internal/a': dict(ImportPath='a', Imports=[]),
            'internal/b': dict(ImportPath='b', Imports=['a'], Deps=['a']),
            'internal/c': dict(ImportPath='c', Imports=['b'], Deps=['a', 'b']),
            'internal/d': dict(ImportPath='d', Imports=[], TestImports=['a']),
            'internal/e': dict(ImportPath='e', Imports=[], XTestImports=['b']),
        }

    def test_critical_repair_ids(self):
        for number in [*range(455, 463), 464, 477]:
            with patch.dict(os.environ, {"GITHUB_REF": f"refs/pull/{number}/merge"}):
                self.assertTrue(scope["recursive"](["internal/core/page.go"]))

    def test_direct_plus_direct_test_imports(self):
        self.assertEqual(affected(['internal/a/x.go'], self.pkgs, recursive=False), {'a', 'b', 'd'})
        self.assertEqual(affected(['internal/a/x_test.go'], self.pkgs, recursive=False), {'a'})
        self.assertEqual(affected(['internal/a/x.go'], self.pkgs, recursive=True), set('abcde'))
        self.assertEqual(affected(['go.sum'], self.pkgs, recursive=False), set('abcde'))

    def test_mixed_critical_changes_never_narrow(self):
        for path in ('internal/trust/post.go', 'internal/billing/invoice.go',
                     'internal/core/migrations/1.sql', 'internal/identity/password.go',
                     'internal/access/gate.go', 'internal/core/client_access.go',
                     'internal/modules/permissions.go', 'internal/core/pasu_chat_store.go',
                     'internal/files/backup.go', 'internal/supervisor/restore.go',
                     'internal/db/db.go', 'internal/audit/a.go', 'internal/settings/a.go'):
            with self.subTest(path=path):
                self.assertTrue(scope['recursive'](['internal/a/x.go', path]))

    def test_migrations_and_backup_trigger_integration(self):
        for path in ('internal/core/migrations/004.sql', 'internal/core/backup_upload.go'):
            self.assertTrue(plan([path])['backup'])
            self.assertTrue(plan([path])['go'])

    def test_added_or_removed_policy_in_generic_handler(self):
        with patch('subprocess.check_output') as diff:
            for line in (b'- if checkPermission(actor) {', b'+ identity.RequireRole(x)', b'- user.IsAdmin'):
                diff.return_value = line
                self.assertTrue(scope['recursive'](['internal/core/page.go']))
            diff.return_value = b'+ title = "Calendar"'
            self.assertFalse(scope['recursive'](['internal/calendar/event.go']))
            diff.side_effect = OSError
            with self.assertRaises(OSError):
                scope['recursive'](['internal/core/page.go'])

    def test_module_schema_migration_files_are_critical_and_backup(self):
        with patch('subprocess.check_output', return_value=b'+ // comment'):
            for path in ('internal/modules/schema.go', 'internal/modules/twophase.go'):
                with self.subTest(path=path):
                    self.assertTrue(scope['recursive']([path]))
                    selected = plan([path])
                    self.assertTrue(selected['backup'])
                    self.assertTrue(selected['go'])
        self.assertFalse(plan(['internal/billing/invoice.go'])['backup'])
        self.assertFalse(plan(['api/contract/schemas.py'])['backup'])

    def test_generic_file_migration_logic_is_recursive(self):
        with patch('subprocess.check_output') as diff:
            for line in (b'+ INSERT INTO schema_migrations', b'+ func Migrate(ctx context.Context)',
                         b'+ if err := s.TwoPhaseReady(ctx); err != nil {'):
                diff.return_value = line
                self.assertTrue(scope['recursive'](['internal/core/page.go']))

    def test_omitted_go_list_imports_do_not_select_transitive_test_importers(self):
        pkgs = {
            'internal/a': dict(ImportPath='a'),
            'internal/b': dict(ImportPath='b', Imports=['a'], Deps=['a']),
            'internal/c': dict(ImportPath='c', XTestImports=['b']),
        }
        self.assertEqual(affected(['internal/a/x.go'], pkgs, recursive=False), {'a', 'b'})
        self.assertEqual(affected(['internal/a/x.go'], pkgs, recursive=True), {'a', 'b', 'c'})

    def test_aria_role_attributes_are_not_authorization_checks(self):
        with patch('subprocess.check_output') as diff:
            for line in (b'+ <div role="status">Saved</div>', b'- <p role="alert">Invalid date</p>',
                         b'+ <div role="dialog">Edit</div>', b'+ <button role="button">Save</button>'):
                diff.return_value = line
                self.assertFalse(scope['recursive'](['internal/calendar/event.go']))
                self.assertFalse(scope['recursive'](['web/templates/calendar.html']))
            for line in (b'+ if actor.Role == "client" {', b'- if role == "admin" {', b'+ role := userRole',
                         b'+ if user.Role != "" {', b'+ role = "admin"', b'+ {{.Role}}',
                         b'+ user_role = actor_role', b'+ role_id := 1'):
                diff.return_value = line
                self.assertTrue(scope['recursive'](['internal/calendar/event.go']))

    def test_html_role_attributes_ignore_spacing_and_quoting(self):
        with patch('subprocess.check_output') as diff:
            for line in (b'+ <div role="status">Saved</div>',
                         b'+ <div role = "status">Saved</div>',
                         b'+ <div role=status>Saved</div>',
                         b"+ <p role = 'alert'>Invalid date</p>",
                         b"+ <nav class=\"x\" role = 'navigation'>Menu</nav>",
                         b'+   role = "status"',
                         b'+   role="alert">'):
                diff.return_value = line
                self.assertFalse(scope['recursive'](['internal/calendar/event.go']), line)
                self.assertFalse(scope['recursive'](['web/templates/calendar.html']), line)

    def test_authorization_role_predicates_ignore_spacing(self):
        with patch('subprocess.check_output') as diff:
            for line in (b"- WHERE role='staff'\n+ WHERE role='admin'",
                         b"+ WHERE role = 'admin'",
                         b"+ AND u.role='staff'",
                         b"+ role=='client'",
                         b"+ role!='admin'",
                         b'+ if actor.Role == "client" {',
                         b'+ role:="staff"',
                         b'+ role=="admin"',
                         b'+ {{if eq .Role "admin"}}',
                         b'+ RequireRole(actor)',
                         b'+ HasRole(user)',
                         b'+ user_role = actor_role',
                         b'+ role_id := 1'):
                diff.return_value = line
                self.assertTrue(scope['recursive'](['internal/core/page.go']), line)
            diff.return_value = b'+ <div role="status">{{if eq .Role "admin"}}Admin{{end}}</div>'
            self.assertTrue(scope['recursive'](['web/templates/calendar.html']))
            self.assertTrue(scope['recursive'](['internal/calendar/event.go']))

    def test_sql_less_than_does_not_strip_authorization_role(self):
        with patch('subprocess.check_output') as diff:
            diff.return_value = b"- WHERE retry_count < 3 AND role='staff'\n+ WHERE retry_count < 3 AND role='admin'"
            self.assertTrue(scope['recursive'](['internal/core/page.go']))
            self.assertTrue(scope['recursive'](['internal/calendar/event.go']))

    def test_template_role_attribute_is_authorization_not_aria(self):
        with patch('subprocess.check_output') as diff:
            diff.return_value = (
                b"- <div role='{{if eq .Role \"staff\"}}status{{else}}alert{{end}}'>Notice</div>\n"
                b"+ <div role='{{if eq .Role \"admin\"}}status{{else}}alert{{end}}'>Notice</div>"
            )
            self.assertTrue(scope['recursive'](['web/templates/calendar.html']))
            self.assertTrue(scope['recursive'](['internal/calendar/event.go']))

    def test_multiline_html_role_continuation_ignores_neighbor_attributes(self):
        with patch('subprocess.check_output') as diff:
            hunks = (
                b"-   role=\"status\" aria-live=\"polite\"\n+   role = \"status\" aria-live=\"polite\"",
                b"-   id=\"msg\" role=\"status\" aria-live=\"polite\"\n+   id=\"msg\" role = \"status\" aria-live=\"polite\"",
                b"-   class=\"x\" role=\"status\" aria-live=\"polite\">\n+   class=\"x\" role = \"status\" aria-live=\"polite\">",
                b"+++ b/web/templates/calendar.html\n"
                b"-   role=\"status\" aria-live=\"polite\"\n"
                b"+   role = \"status\" aria-live=\"polite\"",
                b"+++ b/web/templates/calendar.html\n"
                b"-   id=\"msg\" role=\"status\" aria-live=\"polite\"\n"
                b"+   id=\"msg\" role = \"status\" aria-live=\"polite\"",
            )
            for hunk in hunks:
                diff.return_value = hunk
                self.assertFalse(scope['recursive'](['web/templates/calendar.html']), hunk)
                self.assertFalse(scope['recursive'](['internal/calendar/event.go']), hunk)

    def test_matrix_shard_numbers_match_total(self):
        text = (ROOT / '.github/workflows/product-ci.yml').read_text()
        block = text.split('\n  core-go:', 1)[1].split('\n    services:', 1)[0]
        for full, go, recursive, count in [('true', '', '', 6), ('false', 'true', 'true', 12),
                                            ('false', 'true', 'false', 6), ('false', 'true', '', 12),
                                            ('false', 'false', 'false', 1)]:
            values = dict(full=full, go=go, recursive=recursive)
            result = {}
            for key, expr in re.findall(r' +([a-z]+): .*?fromJSON\((.+)\) }}', block):
                expr = re.sub(r'needs.scope.outputs.(\w+)', lambda m: repr(values[m[1]]), expr)
                result[key] = json.loads(eval(expr.replace('&&', ' and ').replace('||', ' or '),
                                              {'__builtins__': {}}))
            self.assertEqual(result, dict(total=[count], shard=list(range(1, count+1))))


class RoutingHotfix(unittest.TestCase):
    def test_471_diff_finishes_in_bounded_time(self):
        # Real Go lines from #471. Use a separate process so a regression
        # fails promptly instead of wedging the test runner.
        import subprocess
        import sys
        sample = (
            b"+    assertProposeFormHasSingleMatter(t, failedOffice.body, matterB)\n"
            b"-    assertDraftProposal(t, reloaded, d07ListObjective)\n"
            b"+    Kind:         SchedulingProposal,\n"
        )
        fixture = sample * 500 + b'+ role="status" ' + b'a' * 8192 + b'(x)\n'
        result = subprocess.run(
            [sys.executable, "-c",
             "import runpy,sys; f=runpy.run_path(sys.argv[1]); "
             "sys.stdout.buffer.write(f['_strip_html_role_attrs'](sys.stdin.buffer.read()))",
             str(CI / 'repair_scope.py')],
            input=fixture, stdout=subprocess.PIPE, timeout=5, check=True)
        self.assertEqual(result.stdout, fixture)

    def test_neighbor_attributes_and_ambiguous_tokens(self):
        strip = scope['_strip_html_role_attrs']
        self.assertNotIn(b'RoLe', strip(b'+ disabled id=x RoLe="status" data-label="a b"/>'))
        for payload in (b'role="status"bad', b'role="status" foo=', b'role="status" func(x)',
                        b'role="status" id="unfinished', b'role="status" id=x + value'):
            self.assertIn(b'role', strip(b'- ' + payload))
        self.assertTrue(scope['POLICY'].search(strip(b'+ <p role="status">x</p> RequireRole(a)')))

    def test_shards_reuse_planner_and_standalone_recomputes(self):
        choose = runpy.run_path(str(CI / 'affected-go-packages.py'))['recursive_scope']
        workflow = (ROOT / '.github/workflows/product-ci.yml').read_text()
        self.assertIn('TOGAVSU_PR_RECURSIVE: ${{ needs.scope.outputs.recursive }}', workflow)
        for value, expected in [('true', True), ('false', False)]:
            with patch.dict(os.environ, {'TOGAVSU_PR_RECURSIVE': value}), \
                    patch('runpy.run_path', side_effect=AssertionError('repeated policy scan')):
                self.assertIs(choose(['internal/calendar/event.go']), expected)
        for value in ('', 'unknown'):
            with patch.dict(os.environ, {'TOGAVSU_PR_RECURSIVE': value}):
                self.assertTrue(choose(['internal/trust/post.go']))
