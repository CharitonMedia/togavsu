import unittest
from contract.build import build_spec, render_mcp


class LawPayContractTest(unittest.TestCase):
    def test_core_operations_keep_mcp_parity_and_secret_boundaries(self):
        spec = build_spec()
        tools = {tool['name'] for tool in render_mcp(spec)['tools']}
        for name in ('createPayIntent', 'getPayIntent', 'submitPayIntent', 'createPaymentRefund',
                     'getInvoicePayability', 'getMatterPayability', 'getPaymentTransactions',
                     'listPaymentExceptions', 'resolvePaymentException', 'reopenOnlinePayment',
                     'reconcilePayments', 'receiveLawPayWebhook'):
            self.assertIn(name, tools)
        hook = spec['paths']['/hooks/lawpay/{token}']['post']
        self.assertEqual(hook['security'], [])
        token = next(p for p in hook['parameters'] if p.get('name') == 'token')
        self.assertEqual(token['schema']['minLength'], 32)
        self.assertIn('before any write', hook['description'])
        settings = {s['key']: s for s in spec['x-togavsu-settings']}
        for key in ('secret_key', 'public_key', 'operating_account', 'trust_account', 'webhook_token'):
            item = settings['lawpay.' + key]
            self.assertTrue(item['secret'])
            self.assertEqual(item['default'], '')
        self.assertEqual(settings['payments.processor']['default'], 'lawpay')
        self.assertEqual(settings['lawpay.invoice_pay_destination']['default'], 'trust')
        response = spec['paths']['/api/v1/pay-intents']['post']['responses']['201']['content']['application/json']['schema']
        self.assertEqual(response['properties']['amount_cents']['type'], 'integer')
        for forbidden in ('secret_key', 'public_key', 'operating_account', 'trust_account', 'webhook_token'):
            self.assertNotIn(forbidden, response['properties'])

    def test_pay_intent_replay_contract_and_mcp_header(self):
        spec = build_spec()
        operation = spec['paths']['/api/v1/pay-intents']['post']
        self.assertIn({'$ref': '#/components/parameters/idempotencyKey'}, operation['parameters'])
        self.assertIn('idempotency_conflict (409)', operation['description'])
        self.assertIn('caller', operation['description'])
        tool = next(t for t in render_mcp(spec)['tools'] if t['name'] == 'createPayIntent')
        self.assertIn('idempotency_key', tool['transfer']['arguments'])

    def test_refund_reservations_and_matterless_access_contract(self):
        spec = build_spec()
        refund = spec['paths']['/api/v1/payments/{payment_id}/refunds']['post']
        self.assertIn('durable refund reservation', refund['description'])
        self.assertIn('idempotency_conflict (409)', refund['description'])
        for path, method in (
            ('/api/v1/payment-transactions', 'get'),
            ('/api/v1/payment-exceptions', 'get'),
            ('/api/v1/payment-exceptions/{exception_id}/resolve', 'post'),
            ('/api/v1/payment-exceptions/{exception_id}/record-payment', 'post'),
            ('/api/v1/payment-exceptions/{exception_id}/post-refund', 'post'),
            ('/api/v1/payment-exceptions/{exception_id}/issue-refund', 'post'),
        ):
            self.assertIn('admin-only for reads and actions', spec['paths'][path][method]['description'])
