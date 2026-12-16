import unittest
from jsonschema import Draft202012Validator
from contract.build import build_spec


class ManifestDataDirTest(unittest.TestCase):
    def test_data_dir_requires_quiesce(self):
        schema = build_spec()["components"]["schemas"]["ManifestContainer"]
        validator = Draft202012Validator(schema)
        base = {"image": "synthetic", "digest": "sha256:" + "a" * 64, "port": 8080}
        self.assertTrue(validator.is_valid(base))
        self.assertFalse(validator.is_valid(dict(base, data_dir="/data")))
        self.assertTrue(validator.is_valid(dict(base, data_dir="/data", quiesce="/pause")))
