"""Contract tests for IMPORT-05 (historical note provenance) and IMPORT-06 (staged file import metadata)."""

from __future__ import annotations

import copy
import unittest

from jsonschema import Draft202012Validator, ValidationError

from contract.build import build_spec


def _validator(spec: dict, schema_name: str) -> Draft202012Validator:
    schema = copy.deepcopy(spec["components"]["schemas"][schema_name])
    schema["components"] = copy.deepcopy(spec["components"])
    return Draft202012Validator(schema)


class ImportProvenanceContractTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.spec = build_spec()

    def test_note_provenance_schemas(self):
        note_write = _validator(self.spec, "NoteWrite")
        note_read = _validator(self.spec, "Note")
        uid = "018f1a00-7b3c-7d4e-8a11-111111111111"
        actor = "018f1a00-7b3c-7d4e-8a11-222222222222"
        matter = "018f1a00-7b3c-7d4e-8a11-333333333333"
        now = "2026-12-23T18:00:00Z"

        # Normal note write and read remain valid without provenance fields.
        note_write.validate({"matter_id": matter, "title": "Normal", "body": "Body"})
        note_read.validate({
            "id": uid,
            "created_at": now,
            "updated_at": now,
            "created_by": actor,
            "matter_id": matter,
            "contact_id": None,
            "author_id": actor,
            "title": "Normal",
            "body": "Body",
            "pinned": False,
            "tags": [],
            "status": "active",
            "rich_text": False,
        })

        # Imported note with original date + original author identity + source author text.
        note_write.validate({
            "matter_id": matter,
            "title": "Historical note",
            "body": "Imported body",
            "imported": True,
            "original_date": "2021-05-14",
            "original_author_id": uid,
            "source_author": "Former Atty",
        })
        note_read.validate({
            "id": uid,
            "created_at": now,
            "updated_at": now,
            "created_by": actor,
            "matter_id": matter,
            "contact_id": None,
            "author_id": uid,
            "title": "Historical note",
            "body": "Imported body",
            "pinned": False,
            "tags": [],
            "status": "active",
            "rich_text": False,
            "imported": True,
            "original_date": None,
            "original_author_id": None,
            "source_author": None,
            "missing_original_fields": ["original_date", "original_author"],
        })

        # NoteWritePatch omits create-only provenance fields.
        note_patch = self.spec["components"]["schemas"]["NoteWritePatch"]
        for field in ("imported", "original_date", "original_author_id", "source_author"):
            self.assertNotIn(field, note_patch["properties"])

        # Unknown missing field name is rejected.
        with self.assertRaises(ValidationError):
            note_read.validate({
                "id": uid,
                "created_at": now,
                "updated_at": now,
                "created_by": actor,
                "matter_id": matter,
                "contact_id": None,
                "author_id": actor,
                "title": "Bad missing enum",
                "body": "Body",
                "pinned": False,
                "tags": [],
                "status": "active",
                "rich_text": False,
                "imported": True,
                "missing_original_fields": ["bogus_field"],
            })

    def test_file_import_metadata_schemas_and_upload_limit(self):
        bulk_item = _validator(self.spec, "FileBulkItem")
        file_read = _validator(self.spec, "File")
        uid = "018f1a00-7b3c-7d4e-8a11-444444444444"
        actor = "018f1a00-7b3c-7d4e-8a11-555555555555"
        matter = "018f1a00-7b3c-7d4e-8a11-666666666666"
        now = "2026-12-23T18:00:00Z"

        # Publish / bulk item with full metadata and with unavailable source.
        bulk_item.validate({
            "upload_id": uid,
            "matter_id": matter,
            "category_id": "discovery",
            "imported": True,
            "source_date": "2021-08-19",
            "document_type": "Deposition Transcript",
            "summary": "Synthetic summary",
            "source_status": "available",
        })
        bulk_item.validate({
            "upload_id": uid,
            "matter_id": matter,
            "imported": True,
            "source_status": "unavailable",
            "source_unavailable_reason": "legacy DMS offline",
        })
        with self.assertRaises(ValidationError):
            bulk_item.validate({
                "upload_id": uid,
                "imported": True,
                "source_status": "unknown_status",
            })

        # File response with explicit import_metadata and missing_fields.
        file_read.validate({
            "id": uid,
            "created_at": now,
            "updated_at": now,
            "created_by": actor,
            "name": "legacy.pdf",
            "extension": "pdf",
            "matter_id": matter,
            "origin": "firm",
            "attorney_only": False,
            "shared_with_client": False,
            "library": False,
            "record": False,
            "source": "upload",
            "locked_fields": [],
            "warnings": [],
            "import_metadata": {
                "source_date": None,
                "category_id": None,
                "document_type": None,
                "summary": None,
                "source_status": "unavailable",
                "source_unavailable_reason": "legacy DMS offline",
                "missing_fields": ["source_date", "category_id", "document_type", "summary"],
            },
        })

        # addFileVersion uses FileVersionWrite without import metadata fields.
        ver_op = self.spec["paths"]["/api/v1/files/{file_id}/versions"]["post"]
        self.assertEqual(
            ver_op["requestBody"]["content"]["application/json"]["schema"]["$ref"],
            "#/components/schemas/FileVersionWrite",
        )
        ver_write = _validator(self.spec, "FileVersionWrite")
        ver_write.validate({"upload_id": uid})
        with self.assertRaises(ValidationError):
            ver_write.validate({"upload_id": uid, "imported": True, "source_date": "2021-08-19"})

        # Verify files.max_upload_bytes setting exists in the published catalog.
        settings_by_key = {row["key"]: row for row in self.spec["x-togavsu-settings"]}
        self.assertIn("files.max_upload_bytes", settings_by_key)
        self.assertEqual(settings_by_key["files.max_upload_bytes"]["default"], 2 * 1024 * 1024 * 1024)
        self.assertEqual(settings_by_key["files.max_upload_bytes"]["minimum"], 1)
