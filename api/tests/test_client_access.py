"""Portal invite contract checks. Runtime evidence is in the Go Postgres suite."""
import unittest
from contract.build import build_spec, render_mcp


class ClientAccessContractTests(unittest.TestCase):
    def test_only_grant_allows_service_calls(self):
        spec = build_spec()
        ops = {op['operationId']: op for item in spec['paths'].values()
               for op in item.values() if isinstance(op, dict) and 'operationId' in op}
        grant = ops['grantClientAccess']
        self.assertEqual(grant['x-togavsu-access']['module_delegation'],
                         'delegated_viewer_or_service_principal')
        for name in ['getClientAccess', 'resetClientAccessPassword',
                     'deactivateClientAccess', 'reactivateClientAccess']:
            self.assertEqual(ops[name]['x-togavsu-access']['module_delegation'], 'delegated_viewer')
        self.assertIn('validation', str(grant))
        self.assertNotIn('validation_failed', str(grant))
        self.assertIn('client_access:write', str(grant))
        self.assertIn('public_operations', grant['description'])
        result = spec['components']['schemas']['ClientAccessGrantResult']
        self.assertEqual(set(result['properties']), {'user_id', 'created', 'email', 'mail_status', 'choose_password_path'})
        self.assertEqual(result['properties']['mail_status']['enum'], ['sent', 'failed', 'skipped'])
        tools = {t['name']: t for t in render_mcp(spec)['tools']}
        self.assertIn('delegated_viewer_or_service_principal', str(tools['grantClientAccess']))
