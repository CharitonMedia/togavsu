"""The module proxy port is a fixed container protocol, absent from admin settings."""
import unittest

from contract.build import build_spec
from contract.settings import SETTINGS


class ModuleProxySettingTest(unittest.TestCase):
    def test_proxy_address_is_not_advertised_as_an_admin_setting(self):
        spec = build_spec()
        key = "modules.egress_listen"
        self.assertNotIn(key, {row["key"] for row in SETTINGS})
        self.assertNotIn(key, {row["key"] for row in spec["x-togavsu-settings"]})
        self.assertNotIn(key, spec["components"]["schemas"]["SettingKey"]["enum"])
