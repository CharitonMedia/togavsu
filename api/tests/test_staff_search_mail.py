"""Second LawLab staff round: navigation and unset outgoing mail contracts."""
import json
from pathlib import Path
import unittest


class StaffSearchMailContract(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.spec = json.loads((Path(__file__).resolve().parents[1] / 'openapi/v1/openapi.json').read_text())

    def test_unconfigured_invoice_mail_is_a_named_conflict(self):
        op = self.spec['paths']['/api/v1/invoices/{invoice_id}/send']['post']
        self.assertIn('mail_not_configured', op['x-togavsu-error-codes'])
        self.assertIn('mail_not_configured', self.spec['components']['schemas']['Problem']['properties']['code']['enum'])
        self.assertIn('mail_not_configured', op['responses']['409']['description'])
        self.assertIn("Email isn't set up yet. An administrator can set it up under Settings.", op['description'])
        self.assertIn('invoice stays unchanged', op['description'])
        self.assertIn('deliver=file', op['description'])

    def test_search_targets_and_access_are_documented(self):
        desc = self.spec['paths']['/api/v1/search']['get']['description']
        for text in (
            '/billing/invoices/{invoice_id}',
            '/practice/matters/{matter_id}/files?q=',
            'URL query-escaped file name',
            '/api/v1/files/{file_id}/versions/{version_id}/download?disposition=inline',
            'quarantined', 'omitted', 'edit lock',
            'files service', 'staff roles', 'Matter walls', 'attorney-only',
        ):
            self.assertIn(text, desc)
        self.assertNotIn('/files/{file_id}/edit', desc)
