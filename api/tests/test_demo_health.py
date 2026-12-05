"""The health contract identifies the compile-time public-demo variant."""
import unittest

from jsonschema import Draft202012Validator
from contract.build import build_spec


class DemoHealthContractTests(unittest.TestCase):
    def test_health_requires_boolean_demo_marker(self):
        schema = build_spec()["components"]["schemas"]["Health"]
        validate = Draft202012Validator(schema)
        for demo in (False, True):
            validate.validate({"status": "ok", "version": "synthetic", "demo": demo})
        for body in ({"status": "ok", "version": "synthetic"},
                     {"status": "ok", "version": "synthetic", "demo": "false"}):
            self.assertTrue(list(validate.iter_errors(body)))
