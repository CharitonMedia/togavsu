import unittest
from jsonschema import Draft202012Validator
from contract.build import build_spec


class MailNetworkContractTest(unittest.TestCase):
    def test_destination_alternatives_and_mail_ports(self):
        schema = build_spec()["components"]["schemas"]["ManifestNetworkEntry"]
        validator = Draft202012Validator(schema)
        for port in (25, 465, 587, 143, 993, 443):
            self.assertTrue(validator.is_valid(dict(host_setting="mail_host", port=port, reason="Read mail.")))
        for entry in (
            dict(host="mail.example.com", host_setting="mail_host", port=993, reason="Read."),
            dict(port=993, reason="Read."),
            dict(host_setting="mail_host", reason="Read."),
            dict(host_setting="mail_host", port=80, reason="Read."),
        ):
            self.assertFalse(validator.is_valid(entry), entry)
        self.assertTrue(validator.is_valid(dict(host="api.example.com", reason="Sync.")))
