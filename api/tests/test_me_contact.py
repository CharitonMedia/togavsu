"""Phone self-edit schema agrees with the HTTP handler's patch semantics."""

import unittest

from jsonschema import Draft202012Validator

from contract.build import build_spec, render_mcp


class MeContactTest(unittest.TestCase):
    def test_phone_patch_values(self):
        spec = build_spec()
        schema = spec["components"]["schemas"]["MeContactWrite"]["properties"]["phone"]
        validator = Draft202012Validator(schema)
        for value in ("", " \t\n ", None, "+15555550199"):
            with self.subTest(value=value):
                self.assertTrue(validator.is_valid(value))
        for value in ("invalid", "5555550199", "+0123", 123):
            with self.subTest(value=value):
                self.assertFalse(validator.is_valid(value))
        operation = spec["paths"]["/api/v1/me/contact"]["patch"]
        self.assertIn("empty string removes", operation["description"])
        tool = next(tool for tool in render_mcp(spec)["tools"] if tool["name"] == "updateMeContact")
        self.assertEqual("/api/v1/me/contact", tool["path"])
        self.assertEqual("PATCH", tool["method"])
        self.assertEqual(["client"], tool["roles"])
