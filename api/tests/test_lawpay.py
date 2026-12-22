import unittest
from contract.build import build_spec, render_mcp


class LawPayContractTest(unittest.TestCase):
    def test_pms_endpoints_have_mcp_parity(self):
        spec = build_spec()
        tools = {tool['name'] for tool in render_mcp(spec)['tools']}
        for name in ('initPortalPay', 'chargePortalPay', 'logPaymentClientError', 'chargeOperatingFee',
                     'getPaymentHostedFields', 'getInvoicePayability', 'getMatterPayability', 'receiveLawPayWebhook',
                     'listConflictAuditRecords', 'getOperatingIntakePayment', 'reportOperatingIntakeWriteFailure'):
            self.assertIn(name, tools)
        for name in ('reconcilePayments', 'getPaymentTransactions', 'listPaymentExceptions', 'resolvePaymentException',
                     'recordUnknownPayment', 'postExternalProcessorRefund', 'issueProposedProcessorRefund', 'reopenOnlinePayment'):
            self.assertNotIn(name, tools)
        hook = spec['paths']['/hooks/lawpay']['post']
        self.assertEqual(hook['security'], [])
        self.assertIn('raw payload first', hook['description'])
        self.assertIn('Never writes the trust ledger', hook['description'])
        diagnostic = spec['paths']['/api/v1/portal/pay/client-error']['post']
        self.assertNotEqual(diagnostic['security'], [])
        self.assertEqual(diagnostic['x-togavsu-access']['scopes'], ['payments:write'])
        self.assertIn('client or staff payment error', diagnostic['summary'])
        self.assertEqual(diagnostic['x-togavsu-access']['roles'], ['admin', 'attorney', 'staff', 'client'])
        diagnostics_tool = next(tool for tool in render_mcp(spec)['tools'] if tool['name'] == 'logPaymentClientError')
        self.assertEqual(diagnostics_tool['roles'], diagnostic['x-togavsu-access']['roles'])
        self.assertIn('204', diagnostic['responses'])
        self.assertEqual(spec['paths']['/api/v1/payments/processor-initializations']['post']['x-togavsu-access']['client'], 'own_matter')
        self.assertEqual(spec['paths']['/api/v1/conflict-checks/{conflict_check_id}/decisions']['post']['x-togavsu-access']['roles'], ['admin', 'attorney', 'staff'])

        for path,method,scopes in [
            ('/api/v1/portal/pay/init','post',['payments:write','trust:write']),
            ('/api/v1/portal/pay','post',['payments:write','trust:write']),
            ('/api/v1/portal/pay/client-error','post',['payments:write']),
            ('/api/v1/operating/pay','post',['payments:write']),
            ('/api/v1/payments/hosted-fields','get',['payments:read']),
        ]:
            operation = spec['paths'][path][method]
            self.assertEqual(operation['x-togavsu-access']['scopes'], scopes)
            self.assertEqual(operation['x-togavsu-access']['client'], 'own')
            self.assertEqual(operation['x-togavsu-access']['module_delegation'], 'delegated_viewer_or_service_principal' if path in {'/api/v1/operating/pay', '/api/v1/payments/hosted-fields'} else 'delegated_viewer')
            self.assertNotEqual(operation['security'], [])


    def test_secrets_and_deposit_and_fee_contract(self):
        spec = build_spec()
        settings = {s['key']: s for s in spec['x-togavsu-settings']}
        for key in ('secret_key', 'public_key', 'operating_account', 'trust_account', 'webhook_token'):
            self.assertTrue(settings['lawpay.' + key]['secret'])
            self.assertEqual(settings['lawpay.' + key]['default'], '')
        self.assertEqual(settings['payments.processor']['default'], 'lawpay')
        self.assertNotIn('lawpay.request_timeout_seconds', settings)
        schema = spec['paths']['/api/v1/portal/pay']['post']['requestBody']['content']['application/json']['schema']
        self.assertIn('Admin > Payments', schema['properties']['amount_cents']['description'])
        self.assertNotIn('maximum', schema['properties']['amount_cents'])
        operating = spec['components']['schemas']['OperatingChargeWrite']
        self.assertIn('Ignored', operating['properties']['amount_cents']['description'])
        self.assertNotIn('token_id', operating['required'])
        self.assertIn('built-in LawPay', operating['properties']['token_id']['description'])
        self.assertNotIn('card_number', schema['properties'])
        self.assertIn('intake_reference', operating['properties'])
        audit = spec['paths']['/api/v1/matters/{matter_id}/conflict-audit-records']['get']
        self.assertEqual(audit['x-togavsu-access']['scopes'], ['conflicts:read', 'matters:read'])
        self.assertEqual(audit['x-togavsu-access']['access_inherits'], 'matter')
        self.assertIn('[redacted]', audit['description'])
        for method, suffix, scope in [('get', '', 'payments:read'), ('post', '/write-failure', 'payments:write')]:
            receipt = spec['paths']['/api/v1/operating/payments/{payment_id}' + suffix][method]
            self.assertEqual(receipt['x-togavsu-access']['scopes'], [scope])
            self.assertIn('originating module', receipt['description'])
            self.assertNotEqual(receipt['security'], [])

    def test_webhook_gate_and_settings_contract(self):
        spec = build_spec()
        hook = spec['paths']['/hooks/lawpay']['post']
        for code in ('401', '413', '415', '200'):
            self.assertIn(code, hook['responses'])
        token = next(p for p in hook['parameters'] if p.get('name') == 'token')
        self.assertEqual(token['in'], 'query')
        self.assertTrue(token['required'])
        self.assertIn('Completed, failed and reversed payments remain untouched', hook['description'])
        settings = {s['key']: s for s in spec['x-togavsu-settings']}
        for key, default in {'consult_fee_enabled': True, 'consult_fee_cents': 17500, 'emergency_fee_cents': 50000, 'min_deposit_cents': 100, 'max_deposit_cents': 5000000, 'pay_session_minutes': 30, 'missed_charge_email_extra': ''}.items():
            self.assertEqual(settings['lawpay.' + key]['default'], default)

    def test_intake_fee_read_and_attach_contract(self):
        spec = build_spec()
        read = spec['paths']['/api/v1/payments/consult-fees']['get']
        self.assertEqual(read['x-togavsu-access']['scopes'], ['settings:read'])
        self.assertEqual(read['x-togavsu-access']['roles'], ['admin', 'attorney', 'staff', 'accountant'])
        self.assertEqual(read['x-togavsu-access']['module_delegation'], 'delegated_viewer_or_service_principal')
        fields = read['responses']['200']['content']['application/json']['schema']['properties']
        self.assertEqual(fields['standard_cents']['type'], ['integer', 'null'])
        attach = spec['paths']['/api/v1/operating/payments/{payment_id}/attach']['post']
        self.assertEqual(attach['x-togavsu-access']['scopes'], ['payments:write'])
        self.assertTrue(next(p for p in attach['parameters'] if p.get('name') == 'Idempotency-Key')['required'])
        self.assertEqual(attach['requestBody']['content']['application/json']['schema']['required'], ['matter_id', 'contact_id'])

    def test_operating_price_confirmation_contract(self):
        spec = build_spec()
        operation = spec['paths']['/api/v1/operating/pay']['post']
        body = spec['components']['schemas']['OperatingChargeWrite']
        self.assertEqual(body['properties']['expected_amount_cents']['type'], 'integer')
        self.assertNotIn('expected_amount_cents', body['required'])
        self.assertIn('consult_standard', body['properties']['fee_type']['enum'])
        self.assertIn('consult_emergency', body['properties']['fee_type']['enum'])
        refused = spec['components']['schemas']['ConsultFeeChanged']
        self.assertEqual(refused['properties']['code']['const'], 'consult_fee_changed')
        details = refused['properties']['details']
        self.assertEqual(set(details['required']), {'amount_cents', 'enabled'})
        self.assertEqual(details['properties']['amount_cents']['type'], 'integer')
        self.assertEqual(details['properties']['enabled']['type'], 'boolean')
        self.assertIn({'$ref': '#/components/schemas/ConsultFeeChanged'}, operation['responses']['409']['content']['application/json']['schema']['oneOf'])
        self.assertIn('original stored result', operation['description'])
        tool = next(tool for tool in render_mcp(spec)['tools'] if tool['name'] == 'chargeOperatingFee')
        self.assertIn('expected_amount_cents', tool['description'])
        self.assertIn('consult_fee_changed', tool['description'])
        self.assertEqual(tool['path'], '/api/v1/operating/pay')
