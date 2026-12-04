import unittest
from contract.build import build_spec, render_mcp


class LawPayContractTest(unittest.TestCase):
    def test_pms_endpoints_have_mcp_parity(self):
        spec = build_spec()
        tools = {tool['name'] for tool in render_mcp(spec)['tools']}
        for name in ('initPortalPay', 'chargePortalPay', 'logPaymentClientError', 'chargeOperatingFee',
                     'getPaymentHostedFields', 'getInvoicePayability', 'getMatterPayability', 'receiveLawPayWebhook'):
            self.assertIn(name, tools)
        for name in ('reconcilePayments', 'getPaymentTransactions', 'listPaymentExceptions', 'resolvePaymentException',
                     'recordUnknownPayment', 'postExternalProcessorRefund', 'issueProposedProcessorRefund', 'reopenOnlinePayment'):
            self.assertNotIn(name, tools)
        hook = spec['paths']['/hooks/lawpay']['post']
        self.assertEqual(hook['security'], [])
        self.assertIn('raw payload first', hook['description'])
        self.assertIn('Never writes the trust ledger', hook['description'])
        diagnostic = spec['paths']['/api/v1/portal/pay/client-error']['post']
        self.assertEqual(diagnostic['security'], [])
        self.assertIn('without a portal client session', diagnostic['summary'])
        self.assertIn('204', diagnostic['responses'])

    def test_secrets_and_deposit_and_fee_contract(self):
        spec = build_spec()
        settings = {s['key']: s for s in spec['x-togavsu-settings']}
        for key in ('secret_key', 'public_key', 'operating_account', 'trust_account'):
            self.assertTrue(settings['lawpay.' + key]['secret'])
            self.assertEqual(settings['lawpay.' + key]['default'], '')
        self.assertEqual(settings['payments.processor']['default'], 'lawpay')
        self.assertNotIn('lawpay.request_timeout_seconds', settings)
        schema = spec['paths']['/api/v1/portal/pay']['post']['requestBody']['content']['application/json']['schema']
        self.assertEqual(schema['properties']['amount_cents']['minimum'], 100)
        self.assertEqual(schema['properties']['amount_cents']['maximum'], 5000000)
        operating = spec['paths']['/api/v1/operating/pay']['post']['requestBody']['content']['application/json']['schema']
        self.assertNotIn('amount_cents', operating['properties'])
        self.assertNotIn('card_number', schema['properties'])
