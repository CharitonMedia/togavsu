"""Component schemas for the Togavsu core OpenAPI 3.1 document."""

from __future__ import annotations

import copy

from contract.metadata import CORE_EXTENSION_TARGETS, MODULE_ID_PATTERN, MODULE_SENDER_DESCRIPTION, TRUSTED_KEY_DESCRIPTION
from contract.settings import SETTINGS, setting_keys

PROBLEM_CODES = [
    "validation",
    "too_large",
    "validation_failed",
    "unauthenticated",
    "csrf_required",
    "ambiguous_auth",
    "forbidden",
    "not_found",
    "conflict",
    "mail_not_configured",
    "idempotency_conflict",
    "append_only",
    "layout_limit",
    "batch_rejected",
    "rate_limited",
    "locked_out",
    "payload_too_large",
    "edit_lock_held",
    "status_token_refused",
    "local_endpoint_refused",
    "command_refused",
    "confirm_name_mismatch",
    "unsigned_module",
    "tampered_module",
    "permission_declined",
    "migration_refused",
    "marketplace_unconfigured",
    "under_review",
    "duplicate_active",
    "quarantine_confirmation_required",
    "setup_required",
    "setup_code_invalid",
    "already_set_up",
    "use_provider_endpoint",
    "setting_locked",
    "scope_denied",
    "field_locked",
    "matter_mismatch",
    "duplicate_email",
    "password_change_required",
    "carryover_not_ready",
    "operation_in_progress",
    "recovery_required",
    "refund_exceeds_payment",
    "contract_unlinked",
    "ai_unavailable",
    "supervisor_error",
    "supervisor_unavailable",
    "restore_in_progress",
    "restore_outcome_unknown",
    "not_configured",
    "internal",
    "merge_in_progress",
    "request_in_progress",
    "gone",
    "module_unavailable",
    "unavailable",
]


def _trust_reversal_schema() -> dict:
    """Read response only. A client can't post this shape through TrustEntryWrite."""
    return _obj(
        {
            "id": _uuid(),
            "created_at": _dt(),
            "created_by": _uuid("User who posted the reversal, or the nil id when the system posted it."),
            "trust_account_id": _uuid(),
            "client_id": _uuid(),
            "matter_id": _uuid(),
            "entry_type": {"const": "reversal"},
            "amount_cents": {
                "type": "integer",
                "not": {"const": 0},
                "description": "Signed cents. The sign matches direction: negative with debit, positive with credit.",
            },
            "direction": _enum(["credit", "debit"], "debit undoes a deposit; credit undoes a withdrawal, transfer, or refund."),
            "method": _PAY_METHOD,
            "description": {"type": "string"},
            "reverses_entry_id": _uuid("The ledger row this reverses. That row is never edited."),
            **_trust_check_details(read=True),
            "included": _ref("Included"),
        },
        [
            "id",
            "created_at",
            "created_by",
            "trust_account_id",
            "client_id",
            "matter_id",
            "entry_type",
            "amount_cents",
            "direction",
            "method",
            "description",
            "reverses_entry_id",
        ],
        "Read-only reversal. reversePayment and reverseTrustEntry append it. The write schema rejects entry_type reversal.",
    )


def _trust_check_details(*, read: bool) -> dict:
    """Check number, effective date, and optional invoice link from trust_ledger_details (batch 3 PRD 7.3, TRC-01, IMPORT-04)."""
    if read:
        return {
            "check_number": {
                "type": "string",
                "description": "The check's number. Absent when the entry has none.",
            },
            "effective_on": {
                "type": "string",
                "format": "date",
                "description": "The date on the check or deposit slip. Absent on entries made before check details were recorded.",
            },
            "invoice_id": _uuid("Invoice linked to this transfer_to_operating entry or its reversal. Absent when none."),
        }
    return {
        "check_number": {
            "type": "string",
            "description": (
                "The check's number. Required on a withdrawal or refund paid by check, allowed on other entries paid by check, "
                "and refused when method isn't check."
            ),
        },
        "effective_on": {
            "type": "string",
            "format": "date",
            "description": "The date on the check or deposit slip. Defaults to today in the firm's time zone. A date after today is refused: Togavsu does not schedule trust entries.",
        },
    }


def _trust_entry_schema(*, read: bool, adjustment: bool) -> dict:
    non_adjust = ["deposit", "withdrawal", "transfer_to_operating", "refund"]
    properties = {
        "trust_account_id": _uuid(),
        "client_id": _uuid(),
        "matter_id": _uuid(),
        "method": _PAY_METHOD,
        "description": {"type": "string", "minLength": 1} if not read else {"type": "string"},
        "reverses_entry_id": _null(_uuid()),
        **_trust_check_details(read=read),
    }
    required = ["trust_account_id", "client_id", "matter_id", "entry_type", "amount_cents", "method", "description"]
    if adjustment:
        properties["entry_type"] = {"const": "adjustment"}
        properties["amount_cents"] = {
            "type": "integer",
            "not": {"const": 0},
            "description": "Signed cents. Positive credits the client; negative debits.",
        }
        properties["adjustment_direction"] = _enum(
            ["credit", "debit"],
            "Must match the sign of amount_cents: credit for positive, debit for negative.",
        )
        required.append("adjustment_direction")
    else:
        properties["entry_type"] = _enum(non_adjust)
        properties["amount_cents"] = _cents("Zero or greater. entry_type sets the direction.")
        if not read:
            properties["invoice_id"] = _null(_uuid("Optional valid non-draft invoice on the same matter. Allowed only on transfer_to_operating entries."))
    if read:
        properties = {
            "id": _uuid(),
            "created_at": _dt(),
            "created_by": _uuid("User who posted the row."),
            **properties,
        }
        required = ["id", "created_at", "created_by", *required]
        properties["included"] = _ref("Included")
    return _obj(properties, required)


def _obj(properties: dict, required: list[str] | None = None, description: str = "") -> dict:
    schema: dict = {"type": "object", "additionalProperties": False, "properties": properties}
    if required:
        schema["required"] = required
    if description:
        schema["description"] = description
    return schema


def _uuid(description: str = "UUIDv7.") -> dict:
    return {"type": "string", "format": "uuid", "description": description}


def _dt(description: str = "UTC timestamp.") -> dict:
    return {"type": "string", "format": "date-time", "description": description}


def _date(description: str = "Calendar date, YYYY-MM-DD.") -> dict:
    return {"type": "string", "format": "date", "description": description}


def _cents(description: str = "Integer cents, zero or greater.") -> dict:
    return {"type": "integer", "minimum": 0, "description": description}


def _signed_cents(description: str = "Integer cents. A balance or an adjustment can be negative.") -> dict:
    return {"type": "integer", "description": description}


def _null(schema: dict) -> dict:
    return {"anyOf": [schema, {"type": "null"}]}


def _ref(name: str) -> dict:
    return {"$ref": f"#/components/schemas/{name}"}


def _enum(values: list[str], description: str = "") -> dict:
    schema: dict = {"type": "string", "enum": values}
    if description:
        schema["description"] = description
    return schema


def _readable_text(description: str = "") -> dict:
    """Plain string or the shared attorney-only marker. Write schemas stay plain strings."""
    return {
        "description": description or 'Plain text, or {"redacted": true} when the caller can\'t read an attorney-only value.',
        "anyOf": [{"type": "string"}, _ref("RedactedText")],
    }


def _module_id(description: str | None = None) -> dict:
    """The same slug as the {module_id} path parameter."""
    schema = {"type": "string", "minLength": 1, "pattern": MODULE_ID_PATTERN}
    if description:
        schema["description"] = description
    return schema


def _module_local_path(description: str) -> dict:
    return {
        "type": "string",
        "minLength": 1,
        "maxLength": 128,
        "pattern": "^[a-z0-9][a-z0-9-]{0,63}(/[a-z0-9][a-z0-9-]{0,63})*$",
        "description": description,
    }


def _arr(items: dict, description: str = "") -> dict:
    schema: dict = {"type": "array", "items": items}
    if description:
        schema["description"] = description
    return schema


# Backup ids are the supervisor's archive names (docs/platform/backup-format.md), not UUIDs.
_BACKUP_ID = {"type": "string", "pattern": "^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$", "description": "Backup id: UTC time and 16 hex characters."}
_CARRY_ID = {"type": "string", "pattern": "^carry-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$", "description": "Carry-over list id: carry- and the restore id's time and hex."}
_CARRY_JOB_ID = {"type": "string", "pattern": "^job-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$", "description": "Bring-back job id."}
_CARRY_KEY = {"type": "string", "pattern": "^[0-9a-f]{32}$", "description": "Item key, stable within its list."}


def _meta(extra: dict, required: list[str], description: str = "", mutable: bool = True) -> dict:
    properties = {
        "id": _uuid(),
        "created_at": _dt(),
        "created_by": _uuid("User who created the row, or the nil id when the system created it."),
    }
    base_required = ["id", "created_at", "created_by"]
    if mutable:
        properties["updated_at"] = _dt()
        base_required.append("updated_at")
    properties.update(extra)
    return _obj(properties, base_required + required, description)


def _redacted(value_schema: dict, description: str) -> dict:
    hidden = _obj({"redacted": {"const": True}}, ["redacted"])
    shown = _obj({"redacted": {"const": False}, "value": value_schema}, ["redacted", "value"])
    return {"description": description, "anyOf": [hidden, shown]}


def _register(schemas: dict[str, dict]) -> dict[str, dict]:
    generated: dict[str, dict] = {}
    for name, schema in schemas.items():
        if name == "MatterWrite":
            patch = copy.deepcopy(schema)
            patch.pop("required", None)
            for field in ("number", "closed_on", "imported", "default_number"):
                patch["properties"].pop(field, None)
            patch["properties"]["status"] = _enum(
                ["prospect", "open", "on_hold"],
                "PATCH moves a matter among prospect, open, and on_hold. Use closeMatter to close one. A closed matter can't be patched.",
            )
            patch["description"] = (
                "Ordinary matter updates. Omitted fields stay as they are. "
                "status can't be set to closed, and a closed matter can't be changed here. "
                "Use closeMatter to close; reopenMatter restores the status from before the close."
            )
            generated["MatterWritePatch"] = patch
            continue
        if name.endswith("Write"):
            patch = copy.deepcopy(schema)
            patch.pop("required", None)
            note = " Patch: every field is optional."
            patch["description"] = (patch.get("description") or name) + note
            if name == "NoteWrite":
                for field in ("imported", "original_date", "original_author_id", "source_author"):
                    patch["properties"].pop(field, None)
            if name == "CalendarEventWrite":
                patch["properties"]["video"] = _null(_ref("CalendarVideoPatch"))
            generated[name + "Patch"] = patch
    schemas.update(generated)
    return schemas


# Core records a module may extend or add fields to (internal/modules/manifest.go coreRecords).
MODULE_DATA_RECORDS = sorted([
    "matter", "contact", "user", "invoice", "payment", "time_entry", "expense", "file", "note",
    "calendar_event", "deadline", "trust_entry", "practice_area", "fee_agreement", "payment_refund", "trust_account",
])
_ROLE = _enum(["admin", "attorney", "staff", "accountant", "client"], "One role. A user may hold several.")
_KIND = _enum(["person", "organization"])
_MATTER_STATUS = _enum(["prospect", "open", "on_hold", "closed", "conflict_no_go"])
_BILLING = _enum(["flat", "hourly", "mixed", "contingency", "pro_bono"])
_PARTY = _enum(
    [
        "client",
        "opposing_party",
        "opposing_counsel",
        "prosecutor",
        "judge",
        "expert",
        "witness",
        "co_counsel",
        "guardian_ad_litem",
        "referrer",
        "officer",
        "authorized_user",
    ],
    "Seeded party roles. An admin can add more, each with its own key.",
)
_INVOICE_STATUS = _enum(["draft", "sent", "viewed", "paid", "void"])
_PAY_STATUS = _enum(["pending", "completed", "failed", "reversed"])
_PAY_DEST = _enum(["operating", "trust"])
_PAY_METHOD = _enum(["cash", "check", "card", "ach", "internal_transfer", "other"])
_TRUST_TYPE = _enum(["deposit", "withdrawal", "transfer_to_operating", "refund", "adjustment"])
_FILE_STATUS = _enum(["draft", "final", "executed", "filed", "received"])
_SOURCE = _enum(["upload", "client_upload", "editor", "email", "zoom", "drop_folder", "importer", "module"])
_VERSION_HOW = _enum(["upload", "editor", "editor_run", "conversion", "grouping", "module"])
_ACTOR = _enum(["staff", "client", "agent", "module", "system"])
_FONTS = ["Lora", "Merriweather", "Libre Baskerville", "Source Serif", "Inter", "IBM Plex Sans", "Source Sans", "Atkinson Hyperlegible"]

def _trust_flag_schema(scope: str, owners: list[str]) -> dict:
    """One shape per scope. The const scope keeps the matter, client, and account shapes apart."""
    properties = {
        "trust_entry_id": _uuid(),
        "balance_cents": _signed_cents(),
        "scope": {"const": scope},
        "status": _enum(["open", "resolved"]),
        "resolution_note": {"type": "string"},
        "resolved_by": _null(_uuid()),
        "resolved_at": _null(_dt()),
    }
    if "client_id" in owners:
        properties["client_id"] = _uuid()
    if "matter_id" in owners:
        properties["matter_id"] = _uuid()
    if "trust_account_id" in owners:
        properties["trust_account_id"] = _uuid()
    return _meta(properties, ["trust_entry_id", *owners, "balance_cents", "scope", "status"])


SCHEMAS = _register(
    {
        "RedactedText": _obj(
            {"redacted": {"const": True}},
            ["redacted"],
            "Attorney-only text withheld from a client, an accountant or a module reading as itself. File summaries, history rows, and audit values use this same object.",
        ),
        "Uuid": _uuid(),
        "Role": _ROLE,
        "Problem": {
            **_obj(
                {
                    "code": _enum(PROBLEM_CODES),
                    "message": {"type": "string", "minLength": 1},
                    "field": {"type": "string"},
                    "status": {"type": "integer"},
                    "details": {"type": "object", "additionalProperties": True},
                    "type": {"type": "string", "description": "Problem type URI. Optional RFC 9457 field."},
                    "title": {"type": "string"},
                    "detail": {"type": "string"},
                    "request_id": {"type": "string"},
                    "errors": _arr(_ref("FieldError")),
                    "holder": {
                        "type": "object",
                        "additionalProperties": False,
                        "required": ["user_id", "name"],
                        "properties": {"user_id": _uuid(), "name": {"type": "string"}},
                    },
                    "since": {"type": "string"},
                    "renewed_at": {"type": "string"},
                    "items": {"type": "array", "items": {"type": "string"}},
                },
                ["code", "message"],
                "Error body as this document defines it. The running core sends code and message, plus field when one field is at fault. Core-package routes such as sign-in, settings, backups, and /mcp also send status. RFC 9457 type, title, status, and detail are accepted when a route sends them. Doc Tender routes wrap code and message as {\"error\": {...}}; a LawPay payment error sends error, code, and lawpay_transaction_id.",
            ),
            "additionalProperties": True,
        },
        "FieldError": _obj(
            {
                "path": {"type": "string", "description": "JSON pointer or item index path, such as /items/0/amount_cents."},
                "code": {"type": "string"},
                "detail": {"type": "string"},
            },
            ["path", "code", "detail"],
        ),
        "Page": _obj(
            {
                "limit": {"type": "integer", "minimum": 1},
                "next_cursor": _null({"type": "string", "description": "Opaque cursor. Null means this is the last page."}),
            },
            ["limit", "next_cursor"],
            "Cursor page. Send next_cursor back as the cursor parameter to get the next page.",
        ),
        "Included": _obj(
            {},
            description="Module extension rows keyed by module-id.view. A module table that isn't keyed to this core record can't be included.",
        ),
        "Contact": _meta(
            {
                "kind": _KIND,
                "prefix": {"type": "string"},
                "given_name": {"type": "string"},
                "middle_name": {"type": "string"},
                "family_name": {"type": "string"},
                "suffix": {"type": "string"},
                "organization_name": {"type": "string"},
                "full_name": {"type": "string", "description": "Server-built display name."},
                "preferred_name": {"type": "string"},
                "also_known_as": _arr({"type": "string"}),
                "date_of_birth": _null(_date()),
                "date_of_death": _null(_date()),
                "identifier": _null({"type": "string", "description": "SSN or EIN. For attorneys, staff and admins, getContact returns the full number and writes a view to the contact's history; lists and write responses show it masked to its last four digits. Null when none is on file, and for clients, accountants and a module reading as itself."}),
                "identifier_kind": _null(_enum(["ssn", "ein"])),
                "entity_type": {"type": "string"},
                "formation_state": {"type": "string"},
                "formation_date": _null(_date()),
                "archived": {"type": "boolean"},
                "source": {"type": "string"},
                "tags": _arr({"type": "string"}),
                "custom_fields": _arr(_ref("CustomFieldValue")),
                "included": _ref("Included"),
            },
            ["kind", "full_name", "archived", "also_known_as", "tags", "custom_fields"],
            "A person or organization.",
        ),
        "ContactWrite": _obj(
            {
                "kind": _KIND,
                "prefix": {"type": "string"},
                "given_name": {"type": "string"},
                "middle_name": {"type": "string"},
                "family_name": {"type": "string"},
                "suffix": {"type": "string"},
                "organization_name": {"type": "string"},
                "preferred_name": {"type": "string"},
                "also_known_as": _arr({"type": "string"}),
                "date_of_birth": _null(_date()),
                "date_of_death": _null(_date()),
                "identifier": {"type": "string", "description": "SSN or EIN. Stored encrypted. Attorneys, staff and admins read it in the clear; clients, accountants and a module reading as itself never do."},
                "identifier_kind": _null(_enum(["ssn", "ein"])),
                "entity_type": {"type": "string"},
                "formation_state": {"type": "string"},
                "formation_date": _null(_date()),
                "source": {"type": "string"},
                "custom_fields": _arr(_ref("CustomFieldInput")),
            },
            ["kind"],
            "Writable contact fields. The server builds full_name. custom_fields are written in the same transaction as the contact, and every required definition that applies must be present.",
        ),
        "ContactAddress": _meta(
            {
                "contact_id": _uuid(),
                "label": {"type": "string"},
                "primary": {"type": "boolean"},
                "line1": {"type": "string"},
                "line2": {"type": "string"},
                "city": {"type": "string"},
                "region": {"type": "string"},
                "postal_code": {"type": "string"},
                "country": {"type": "string"},
                "effective_from": _null(_date()),
                "effective_to": _null(_date()),
            },
            ["contact_id", "label", "primary", "line1", "city", "region", "postal_code", "country"],
            "Postal address. A change adds a row; the old row keeps its effective dates.",
        ),
        "ContactAddressWrite": _obj(
            {
                "contact_id": _uuid(),
                "label": {"type": "string"},
                "primary": {"type": "boolean"},
                "line1": {"type": "string"},
                "line2": {"type": "string"},
                "city": {"type": "string"},
                "region": {"type": "string"},
                "postal_code": {"type": "string"},
                "country": {"type": "string"},
                "effective_from": _null(_date()),
                "effective_to": _null(_date()),
            },
            ["contact_id", "label", "line1"],
        ),
        "ContactEmail": _meta(
            {
                "contact_id": _uuid(),
                "label": {"type": "string"},
                "primary": {"type": "boolean"},
                "email": {"type": "string", "format": "email"},
                "effective_from": _null(_date()),
                "effective_to": _null(_date()),
            },
            ["contact_id", "label", "primary", "email"],
            "Email address kept with its effective dates.",
        ),
        "ContactEmailWrite": _obj(
            {
                "contact_id": _uuid(),
                "label": {"type": "string"},
                "primary": {"type": "boolean"},
                "email": {"type": "string", "format": "email"},
                "effective_from": _null(_date()),
                "effective_to": _null(_date()),
            },
            ["contact_id", "email"],
        ),
        "ContactPhone": _meta(
            {
                "contact_id": _uuid(),
                "label": {"type": "string"},
                "primary": {"type": "boolean"},
                "e164": {"type": "string", "pattern": "^\\+[1-9]\\d{1,14}$", "description": "E.164 phone."},
                "effective_from": _null(_date()),
                "effective_to": _null(_date()),
            },
            ["contact_id", "label", "primary", "e164"],
            "Phone number stored in E.164.",
        ),
        "ContactPhoneWrite": _obj(
            {
                "contact_id": _uuid(),
                "label": {"type": "string"},
                "primary": {"type": "boolean"},
                "e164": {"type": "string", "pattern": "^\\+[1-9]\\d{1,14}$"},
                "effective_from": _null(_date()),
                "effective_to": _null(_date()),
            },
            ["contact_id", "e164"],
        ),
        "PhoneLookupMatter": _obj(
            {
                "id": _uuid(),
                "number": {"type": "string"},
                "name": {"type": "string"},
                "status": {"type": "string", "enum": ["open", "on_hold"]},
            },
            ["id", "number", "name", "status"],
            "An open or on-hold matter the caller may read.",
        ),
        "PhoneLookupContact": _obj(
            {
                "contact_id": _uuid(),
                "name": {"type": "string", "description": "The contact's display name."},
                "phone_id": _uuid(),
                "matters": {"type": "array", "items": _ref("PhoneLookupMatter")},
            },
            ["contact_id", "name", "phone_id", "matters"],
            "A contact whose current phone number is the looked-up number, with the open and on-hold matters it is on.",
        ),
        "MatterLookupHit": _obj(
            {
                "matter_id": _uuid(),
                "number": {"type": "string"},
                "name": {"type": "string"},
                "client": {"type": "string", "description": "The primary client's name, or, when none is primary, the name of the client added first. Empty when the matter has no client."},
                "status": _MATTER_STATUS,
                "label": {"type": "string", "description": "The matter pickers' label: the number and name."},
            },
            ["matter_id", "number", "name", "client", "status", "label"],
            "A matter the caller may pick.",
        ),
        "MatterLookupResult": _obj(
            {
                "data": {"type": "array", "items": _ref("MatterLookupHit")},
                "more": {"type": "boolean", "description": "True when more matters match than api.max_page_size lets through."},
            },
            ["data", "more"],
            "Matching matters: an exact number or matter_id match first, then matter list order, where every status but closed comes before closed and each group runs newest opened first.",
        ),
        "PhoneLookupResult": _obj(
            {"data": {"type": "array", "items": _ref("PhoneLookupContact")}},
            ["data"],
            "Every contact holding the number, by name.",
        ),
        "ContactTag": _meta(
            {"contact_id": _uuid(), "tag": {"type": "string", "minLength": 1}},
            ["contact_id", "tag"],
            "Free tag on a contact.",
        ),
        "ContactTagWrite": _obj({"contact_id": _uuid(), "tag": {"type": "string", "minLength": 1}}, ["contact_id", "tag"]),
        "Matter": _meta(
            {
                "number": {"type": "string", "description": "Matter number from the firm format, assigned by the server."},
                "name": {"type": "string"},
                "practice_area_id": _uuid(),
                "status": _MATTER_STATUS,
                "intake_dob": _null(_date("Date of birth taken at intake. A core field, separate from custom fields.")),
                "opposing_party": _null({"type": "string"}),
                "situation_brief": _null({"type": "string"}),
                "intake_flags": _arr({"type": "string"}),
                "intake_conflicts_result": {"type":"string", "readOnly":True, "description":"The core sets no_go once the No-Go transaction and its audit seal succeed."},
                "stage": {"type": "string"},
                "case_number": {"type": "string"},
                "state_case_number": {"type": "string", "maxLength": 200, "description": "The state court's number for the case, one line of plain text. Kept apart from case_number."},
                "court": {"type": "string"},
                "county_id": _null(_uuid()),
                "client_position": {"type": "string"},
                "opened_on": _date(),
                "closed_on": _null(_date("Last close date. Reopen doesn't clear it.")),
                "close_reason": {"type": "string"},
                "status_before_close": _null(_MATTER_STATUS),
                "statute_of_limitations_on": _null(_date()),
                "billing_type": _BILLING,
                "flat_fee_cents": _null(_cents()),
                "matter_rate_cents": _null(_cents()),
                "responsible_attorney_user_id": _null(_uuid()),
                "assigned_staff_user_ids": _arr(_uuid(), "Everyone assigned to the matter, in the order they were named."),
                "referral_source_id": _null(_uuid()),
                "evergreen_minimum_cents": _null(_cents("The matter's own evergreen minimum in trust. 0 means none for this matter; null means the firm default applies.")),
                "pro_bono": {"type": "boolean"},
                "zero_fee": {"type": "boolean", "description": "A zero-fee matter is a separate flag from pro_bono. Zero-fee matters drop out of AR aging and collections."},
                "also_asked_about_practice_area_id": _null(_uuid("The practice area of the matter's newest Also asked about marker. null means none.")),
                "unchecked_conflicts": {"type": "boolean", "description": "True until every party has a conflict check."},
                "archived": {"type": "boolean", "description": "Set by archiveMatter. Archived and closed are separate states."},
                "custom_fields": _arr(_ref("CustomFieldValue")),
                "glance": _ref("MatterGlance"),
                "included": _ref("Included"),
            },
            ["number", "name", "practice_area_id", "status", "billing_type", "opened_on", "pro_bono", "zero_fee", "unchecked_conflicts", "archived", "custom_fields", "glance"],
            "A matter as firm users see it. A client gets MatterClient instead. Every staff member, attorney and admin sees every matter.",
        ),
        "MatterClient": _obj(
            {
                "id": _uuid(),
                "number": {"type": "string"},
                "name": {"type": "string"},
                "status": _MATTER_STATUS,
                "practice_area_name": {"type": "string"},
                "opened_on": _date(),
                "closed_on": _null(_date()),
                "responsible_attorney_name": {"type": "string"},
            },
            ["id", "number", "name", "status", "practice_area_name", "opened_on", "responsible_attorney_name"],
            "The fields a client gets for a matter in JSON and MCP. No other field is returned.",
        ),
        "MatterWrite": _obj(
            {
                "number": {"type": "string", "minLength": 1, "description": "Optional unique nonblank matter number for import. Omit on ordinary open creates to let the server assign the next number from firm.matter_number_format; imported or closed-status creates require number unless default_number is explicitly true."},
                "imported": {"type": "boolean", "description": "Marks a historical import create. Requires number unless default_number is explicitly true."},
                "default_number": {"type": "boolean", "description": "Explicitly opts into normal auto-numbering when omitting number on an imported or closed-status matter create. Cannot be combined with number."},
                "name": {"type": "string", "minLength": 1},
                "practice_area_id": _uuid(),
                "status": _MATTER_STATUS,
                "intake_dob": _null(_date("Date of birth taken at intake. A core field, separate from custom fields.")),
                "opposing_party": _null({"type": "string"}),
                "situation_brief": _null({"type": "string"}),
                "intake_flags": _arr({"type": "string"}),
                "stage": {"type": "string"},
                "case_number": {"type": "string"},
                "state_case_number": {"type": "string", "maxLength": 200, "description": "The state court's number for the case, one line of plain text. Kept apart from case_number."},
                "court": {"type": "string"},
                "county_id": _null(_uuid()),
                "client_position": {"type": "string"},
                "opened_on": _date(),
                "closed_on": _date("Optional close date, YYYY-MM-DD. Allowed and required only when creating a matter with status closed, on or after opened_on."),
                "statute_of_limitations_on": _null(_date()),
                "billing_type": _BILLING,
                "flat_fee_cents": _null(_cents()),
                "matter_rate_cents": _null(_cents()),
                "responsible_attorney_user_id": _null(_uuid()),
                "assigned_staff_user_ids": _arr(_uuid(), "Everyone assigned to the matter. The whole list is saved in the order sent, without repeats, and an empty list clears it. Someone newly added must be an active firm user, not a client."),
                "referral_source_id": _null(_uuid()),
                "evergreen_minimum_cents": _null(_cents("The matter's own evergreen minimum in trust. 0 means none for this matter; null means the firm default applies.")),
                "pro_bono": {"type": "boolean"},
                "zero_fee": {"type": "boolean"},
                "also_asked_about_practice_area_id": _null(_uuid("The practice area of the matter's newest Also asked about marker. null means none.")),
                "custom_fields": _arr(_ref("CustomFieldInput")),
            },
            ["name", "practice_area_id", "billing_type", "opened_on"],
            "Writable matter fields. The four intake fields are core fields written by intake modules through core. Conflict No-Go is a fixed lifecycle status, independent of admin stages. number is optional for import and assigned when omitted; blank or duplicate values are rejected. Creating a closed matter requires a valid closed_on on or after opened_on; ordinary open creates omit closed_on and close/reopen use their own methods. custom_fields is written in the same transaction. A required field for this practice area must be present.",
        ),
        "MatterGlance": _obj(
            {
                "stage": {"type": "string"},
                "trust_balance_cents": _signed_cents(),
                "time_logged_hours": {"type": "string", "description": "Decimal hours derived from increments."},
                "time_entry_count": {"type": "integer", "minimum": 0},
                "days_open": {"type": "integer", "minimum": 0},
                "invoice_count": {"type": "integer", "minimum": 0},
                "file_count": {"type": "integer", "minimum": 0},
                "open_doc_tender_exceptions": {"type": "integer", "minimum": 0},
            },
            ["stage", "trust_balance_cents", "time_logged_hours", "time_entry_count", "days_open", "invoice_count", "file_count", "open_doc_tender_exceptions"],
            "The matter's At a Glance card figures.",
        ),
        "CloseMatter": _obj(
            {
                "reason": {"type": "string"},
                "acknowledge": {"type": "boolean", "description": "Optional acknowledgement that close warnings were reviewed."},
                "closed_on": _date("Optional close date, YYYY-MM-DD, on or after opened_on. Defaults to today on ordinary closes; imported closes require closed_on unless default_closed_on is explicitly true."),
                "imported": {"type": "boolean", "description": "Marks a historical import close. Requires closed_on unless default_closed_on is explicitly true."},
                "default_closed_on": {"type": "boolean", "description": "Explicitly opts into today's default close date when omitting closed_on on an imported close. Cannot be combined with closed_on."},
            },
            [],
            "Close reason and optional close date. The close is stored even when warnings are present.",
        ),
        "CloseResult": _obj(
            {
                "matter": _ref("Matter"),
                "warnings": _arr(
                    _obj(
                        {
                            "code": _enum(["unpaid_invoice", "nonzero_trust"]),
                            "detail": {"type": "string"},
                        },
                        ["code", "detail"],
                    )
                ),
            },
            ["matter", "warnings"],
            "Close result. Warnings don't stop the close. The preview method returns this shape and writes nothing.",
        ),
        "ReopenMatter": _obj({"reason": {"type": "string", "minLength": 1}}, ["reason"], "Required reason. Reopening restores the status from before the close; the close date and close reason stay on the record."),
        "MergeRequest": _obj({"survivor_id": _uuid("The record that stays.")}, ["survivor_id"]),
        "MergeResult": _obj(
            {
                "survivor_id": _uuid(),
                "archived_id": _uuid(),
                "modules_relinked": _arr(_obj({"module_id": {"type": "string"}, "rows": {"type": "integer", "minimum": 0}}, ["module_id", "rows"])),
            },
            ["survivor_id", "archived_id", "modules_relinked"],
            "Merge moves module foreign keys in the same transaction and archives the other record instead of deleting it.",
        ),
        "MatterParty": _meta(
            {
                "matter_id": _uuid(),
                "contact_id": _uuid(),
                "role": {"type": "string", "description": "A seeded role key or an admin-defined party role key."},
                "primary": {"type": "boolean"},
                "role_attributes": {"type": "object", "additionalProperties": True},
                "service_address_id": _null(_uuid()),
                "notes": {"type": "string"},
                "included": _ref("Included"),
            },
            ["matter_id", "contact_id", "role", "primary"],
            "A contact's role on a matter.",
        ),
        "MatterPartyWrite": _obj(
            {
                "matter_id": _uuid(),
                "contact_id": _uuid(),
                "role": {"type": "string", "minLength": 1},
                "primary": {"type": "boolean"},
                "role_attributes": {"type": "object", "additionalProperties": True},
                "service_address_id": _null(_uuid()),
                "notes": {"type": "string"},
            },
            ["matter_id", "contact_id", "role"],
        ),
        "MatterMarker": _meta(
            {
                "matter_id": _uuid(),
                "marker_id": _uuid(),
                "practice_area_id": _null(_uuid("Set when the marker is the Also asked about marker.")),
            },
            ["matter_id", "marker_id"],
            "A marker pinned to a matter. Pro bono and zero fee are booleans on the matter as well.",
        ),
        "MatterMarkerWrite": _obj(
            {"matter_id": _uuid(), "marker_id": _uuid(), "practice_area_id": _null(_uuid())},
            ["matter_id", "marker_id"],
        ),
        "MarkerDefinition": _meta(
            {
                "label": {
                    "type": "string",
                    "minLength": 1,
                    "maxLength": 40,
                    "pattern": "^[^<>\\r\\n\\t]{1,40}$",
                    "description": "Plain label. Markup and control characters are rejected.",
                },
                "color": {"type": "string", "pattern": "^#[0-9A-Fa-f]{6}$", "description": "Six-digit hex color."},
                "active": {"type": "boolean"},
                "module_id": _null(_module_id("Set when a module owns the marker. Absent on a firm marker.")),
            },
            ["label", "color", "active"],
            "Firm or module marker definition. A module registers its own through markers:write.",
        ),
        "MarkerDefinitionWrite": _obj(
            {
                "label": {"type": "string", "minLength": 1, "maxLength": 40, "pattern": "^[^<>\\r\\n\\t]{1,40}$"},
                "color": {"type": "string", "pattern": "^#[0-9A-Fa-f]{6}$"},
                "active": {"type": "boolean"},
            },
            ["label"],
            "Firm marker. Color is six-digit hex. Modules use ModuleMarkerWrite and markers:write.",
        ),
        "ModuleMarkerWrite": _obj(
            {
                "label": {"type": "string", "minLength": 1, "maxLength": 40, "pattern": "^[^<>\\r\\n\\t]{1,40}$"},
                "color": {"type": "string", "pattern": "^#[0-9A-Fa-f]{6}$"},
                "target": _module_local_path("Optional module-local page. A URL, scheme, or other module's route is rejected."),
            },
            ["label", "color"],
            "A marker in the calling module's own namespace. The module id always comes from the signed token.",
        ),
        "ModuleMarker": _meta(
            {
                "label": {"type": "string", "minLength": 1, "maxLength": 40},
                "color": {"type": "string", "pattern": "^#[0-9A-Fa-f]{6}$"},
                "active": {"type": "boolean"},
                "module_id": _module_id("Signed module that owns this marker."),
                "namespace": _module_id("Same value as module_id. Firm markers aren't stored on this route."),
                "target": _null({"type": "string", "description": "Sanitized display target, or null when the marker is only a header label."}),
                "placement": {"const": "matter-header"},
            },
            ["label", "color", "active", "module_id", "namespace", "placement"],
            "A marker registered by the calling module.",
        ),
        "FeeAgreement": _meta(
            {
                "matter_id": _uuid(),
                "fee_type": _BILLING,
                "amount_cents": _null(_cents()),
                "services_description": {"type": "string"},
                "status": _enum(["draft", "sent", "signed", "void"]),
                "signed_on": _null(_date()),
                "void_reason": {"type": "string"},
                "signed_file_id": _null(_uuid()),
                "signature_module_id": {
                    "type": "string",
                    "description": "Module that moved the agreement to sent. Only that module may move it to signed with a service call.",
                },
                "included": _ref("Included"),
            },
            ["matter_id", "fee_type", "services_description", "status"],
            "One signed agreement is active per matter. A second active agreement returns duplicate_active.",
        ),
        "FeeAgreementWrite": _obj(
            {
                "matter_id": _uuid(),
                "fee_type": _BILLING,
                "amount_cents": _null(_cents()),
                "services_description": {"type": "string"},
                "status": _enum(["draft", "sent", "signed", "void"]),
                "signed_on": _null(_date()),
                "void_reason": {"type": "string"},
                "signed_file_id": _null(_uuid()),
            },
            ["matter_id", "fee_type", "services_description"],
        ),
        "Note": _meta(
            {
                "matter_id": _null(_uuid()),
                "contact_id": _null(_uuid()),
                "author_id": _uuid(),
                "title": {"type": "string"},
                "body": {"type": "string"},
                "pinned": {"type": "boolean"},
                "tags": _arr({"type": "string"}),
                "status": _enum(["active", "archived"]),
                "rich_text": {"type": "boolean", "description": "True when an agent or a module wrote the note. The server sanitizes it before display."},
                "imported": {"type": "boolean", "description": "True when the note was imported with historical provenance. Omitted on ordinary notes."},
                "original_date": _null({"type": "string", "description": "Original historical note date (YYYY-MM-DD or RFC3339 timestamp). Null when missing rather than fabricated."}),
                "original_author_id": _null(_uuid("Original firm user author id when mapped to a known user. Null when unmapped or missing.")),
                "source_author": _null({"type": "string", "description": "Original source author text retained from the source system. Null when absent."}),
                "missing_original_fields": _arr(_enum(["original_date", "original_author"]), "Original historical note fields missing in the import rather than fabricated."),
                "included": _ref("Included"),
            },
            ["author_id", "title", "body", "pinned", "tags", "status", "rich_text"],
            "A note on a matter or a contact. One of matter_id or contact_id is required.",
        ),
        "NoteWrite": _obj(
            {
                "matter_id": _null(_uuid()),
                "contact_id": _null(_uuid()),
                "title": {"type": "string"},
                "body": {"type": "string"},
                "pinned": {"type": "boolean"},
                "tags": _arr({"type": "string"}),
                "status": _enum(["active", "archived"]),
                "imported": {"type": "boolean", "description": "Marks an authorized historical note import on create. Preserves the real importing actor and import timestamp in created_by, created_at, and audit_log."},
                "original_date": _null({"type": "string", "description": "Optional original historical note date (YYYY-MM-DD or RFC3339 timestamp). Omitted values on imported notes are reported missing rather than fabricated."}),
                "original_author_id": _null(_uuid("Optional original firm user author id (active or inactive).")),
                "source_author": _null({"type": "string", "description": "Optional source author text when the original author is unmapped or retained as text."}),
            },
            ["title", "body"],
            "One of matter_id or contact_id is required.",
        ),
        "TimeEntry": _meta(
            {
                "matter_id": _uuid(),
                "user_id": _uuid(),
                "worked_on": _date(),
                "increments": {"type": "integer", "minimum": 0, "description": "Count of the firm's time increment."},
                "description": {"type": "string"},
                "activity_type_id": _uuid(),
                "billable": {"type": "boolean"},
                "rate_cents": _cents(),
                "invoice_id": _null(_uuid()),
                "source": {"type": "string", "description": "manual, timer, api, or a module id."},
                "custom_fields": _arr(_ref("CustomFieldValue")),
                "included": _ref("Included"),
            },
            ["matter_id", "user_id", "worked_on", "increments", "description", "activity_type_id", "billable", "rate_cents", "source", "custom_fields"],
            "A time entry. Increments follow billing.time_increment_minutes.",
        ),
        "TimeEntryWrite": _obj(
            {
                "matter_id": _uuid(),
                "user_id": _uuid(),
                "worked_on": _date(),
                "increments": {"type": "integer", "minimum": 0},
                "description": {"type": "string"},
                "activity_type_id": _uuid(),
                "billable": {"type": "boolean"},
                "rate_cents": _cents(),
                "source": {"type": "string"},
                "custom_fields": _arr(_ref("CustomFieldInput")),
            },
            ["matter_id", "worked_on", "increments", "description", "activity_type_id"],
            "custom_fields are written in the same transaction as the time entry. The matter's practice area decides which definitions apply.",
        ),
        "Timer": _meta(
            {
                "matter_id": _null(_uuid("The timer's matter. Null until one is set; saveTimer and stopTimer need one.")),
                "user_id": _uuid(),
                "started_at": _dt(),
                "accumulated_seconds": {"type": "integer", "minimum": 0, "description": "Seconds counted so far. Pause saves them and resume keeps them."},
                "status": _enum(["running", "paused"]),
                "description": {"type": "string", "description": "What the work is. Saving or stopping the timer copies it to the time entry."},
                "activity_type_id": _null(_uuid("The activity type for the time entry, or null if none is set yet.")),
            },
            ["matter_id", "user_id", "started_at", "accumulated_seconds", "status"],
            "A running or paused timer. List and resume return only active timers; stopTimer returns StoppedTimer. accumulated_seconds carries across pause and resume. One user can have at most billing.timers_active_max active timers (default 3).",
        ),
        "StoppedTimer": _obj(
            {
                "id": _uuid(),
                "matter_id": _uuid(),
                "user_id": _uuid(),
                "started_at": _dt(),
                "stopped_at": _dt(),
                "accumulated_seconds": {"type": "integer", "minimum": 0},
                "status": {"const": "stopped"},
                "time_entry_id": _uuid("The draft time entry created by this stop."),
            },
            ["id", "matter_id", "user_id", "started_at", "stopped_at", "accumulated_seconds", "status", "time_entry_id"],
            "A stopped timer. status is stopped, and list and resume never return it.",
        ),
        "TimerWrite": _obj(
            {"matter_id": _uuid("Optional. Leave it out to start a timer with no matter; set the matter before the timer is saved."), "description": {"type": "string", "description": "Optional. What the work is. On a resumed timer, a non-empty value replaces the old one."}},
            None,
            "Starts a timer for the caller, on a matter or with no matter yet. If the caller has a paused timer on that matter, the server resumes it and keeps accumulated_seconds instead of creating a second timer; a running one there is a 409 conflict. A start with no matter always makes a new timer. Starting a timer past billing.timers_active_max (default 3) is a 409 conflict.",
        ),
        "TimerPatch": _obj(
            {"matter_id": _null(_uuid("The new matter, or null to clear it. The clock doesn't change either way.")), "description": {"type": "string"}, "activity_type_id": _uuid()},
            None,
            "Changes the timer's matter, description, or activity type without touching its clock. Omitted fields stay as they are; matter_id null clears the matter. Moving the timer to a matter where the caller already has an active timer is a 409 conflict, and so is a stopped timer.",
        ),
        "TimerSave": _obj(
            {
                "matter_id": _uuid("Defaults to the timer's matter. Required one way or the other."),
                "user_id": _uuid("Defaults to the caller."),
                "worked_on": _date("Defaults to today."),
                "increments": {"type": "integer", "minimum": 1, "description": "Defaults to the timed seconds rounded up to whole firm increments, at least one."},
                "description": {"type": "string", "description": "Defaults to the timer's description. Required one way or the other."},
                "activity_type_id": _uuid("Defaults to the timer's activity type. Required one way or the other."),
                "billable": {"type": "boolean", "description": "Defaults to true."},
            },
            None,
            "The review saveTimer takes. Every field is optional; each says what it defaults to. The saved entry has needs_review false. stopTimer takes no review and leaves a draft with needs_review true.",
        ),
        "TimerStopResult": _obj(
            {"timer": _ref("StoppedTimer"), "time_entry": _ref("TimeEntry")},
            ["timer", "time_entry"],
            "Stopping a timer creates one draft time entry. timer.status is stopped, and timer.time_entry_id names the new entry.",
        ),
        "Expense": _meta(
            {
                "matter_id": _uuid(),
                "incurred_on": _date(),
                "description": {"type": "string"},
                "amount_cents": _cents(),
                "expense_type_id": _uuid(),
                "billable": {"type": "boolean"},
                "markup_percent": {"type": "integer", "minimum": 0},
                "receipt_file_id": _null(_uuid()),
                "invoice_id": _null(_uuid()),
                "source": {"type": "string"},
                "custom_fields": _arr(_ref("CustomFieldValue")),
                "included": _ref("Included"),
            },
            ["matter_id", "incurred_on", "description", "amount_cents", "expense_type_id", "billable", "markup_percent", "source", "custom_fields"],
            "An expense. The receipt is a core file record.",
        ),
        "ExpenseWrite": _obj(
            {
                "matter_id": _uuid(),
                "incurred_on": _date(),
                "description": {"type": "string"},
                "amount_cents": _cents(),
                "expense_type_id": _uuid(),
                "billable": {"type": "boolean"},
                "markup_percent": {
                    "type": "integer",
                    "minimum": 0,
                    "description": "Left out on create: 0 while billing.expense_markup_enabled is off, otherwise the expense type's markup_percent or else billing.expense_markup_percent. While markup is off, a new nonzero value is refused; an update may send back the markup the expense already has.",
                },
                "receipt_file_id": _null(_uuid()),
                "source": {"type": "string"},
                "custom_fields": _arr(_ref("CustomFieldInput")),
            },
            ["matter_id", "incurred_on", "description", "amount_cents", "expense_type_id"],
            "custom_fields are written in the same transaction as the expense. The matter's practice area decides which definitions apply.",
        ),
        "InvoiceLine": _obj(
            {
                "kind": _enum(["time", "expense", "flat_fee", "adjustment"]),
                "source_id": _null(_uuid()),
                "description": {"type": "string"},
                "amount_cents": _signed_cents(),
                "fee_item_id": _null(_uuid()),
            },
            ["kind", "description", "amount_cents"],
        ),
        "Invoice": _meta(
            {
                "matter_id": _uuid(),
                "number": {"type": "string"},
                "issued_on": _date(),
                "due_on": _date("Payment due date, YYYY-MM-DD."),
                "status": _INVOICE_STATUS,
                "source_status": {"type": "string", "description": "Original external source status preserved when an explicit supported-status mapping was applied on import. Staff only."},
                "lines": _arr(_ref("InvoiceLine")),
                "subtotal_cents": _signed_cents(),
                "adjustment_cents": _signed_cents(),
                "adjustment_reason": {"type": "string"},
                "interest_cents": _cents(),
                "total_cents": _signed_cents(),
                "amount_paid_cents": _cents(),
                "balance_due_cents": _signed_cents(),
                "write_off_cents": _cents(),
                "write_off_reason": {"type": "string"},
                "void_reason": {"type": "string"},
                "dispute_status": {"type": "string"},
                "dispute_notes": {"type": "string"},
                "sent_at": _null(_dt("When the invoice was sent. Null when it has not been sent or sent_at_unknown is true.")),
                "paid_at": _null(_dt("When the invoice was paid in full. Null when it has not been or paid_at_unknown is true.")),
                "sent_at_unknown": {"type": "boolean", "description": "True when the invoice was imported as sent with no known sent date."},
                "paid_at_unknown": {"type": "boolean", "description": "True when the invoice was imported as paid with no known paid date."},
                "client_message": {"type": "string"},
                "internal_notes": {"type": "string", "description": "Staff only. Absent from InvoiceClient."},
                "imported": {"type": "boolean", "description": "True when the invoice came from an opening-balance import."},
                "import_source": {
                    "type": "string",
                    "enum": ["form", "csv", "api"],
                    "description": "How the opening invoice was imported.",
                },
                "external_ref": {"type": "string", "description": "Firm-unique import key; re-runs skip matching rows."},
                "document_of_record_file_id": {
                    "type": "string",
                    "format": "uuid",
                    "description": "The original invoice PDF, shown in place of a rendered one.",
                },
                "document_of_record_version_id": {
                    "type": "string", "format": "uuid", "readOnly": True,
                    "description": "Immutable file version pinned when the invoice was imported.",
                },
                "included": _ref("Included"),
            },
            ["matter_id", "number", "issued_on", "status", "lines", "subtotal_cents", "adjustment_cents", "interest_cents", "total_cents", "amount_paid_cents", "balance_due_cents", "write_off_cents"],
            "An invoice for staff, attorneys, admins, and accountants. A client receives InvoiceClient.",
        ),
        "InvoiceClient": _obj(
            {
                "id": _uuid(),
                "matter_id": _uuid(),
                "number": {"type": "string"},
                "issued_on": _date(),
                "status": _INVOICE_STATUS,
                "lines": _arr(_ref("InvoiceLine")),
                "subtotal_cents": _signed_cents(),
                "adjustment_cents": _signed_cents(),
                "interest_cents": _cents(),
                "total_cents": _signed_cents(),
                "amount_paid_cents": _cents(),
                "balance_due_cents": _signed_cents(),
                "sent_at": _null(_dt()),
                "paid_at": _null(_dt()),
                "client_message": {"type": "string"},
                "imported": {"type": "boolean", "description": "True when the invoice came from an opening-balance import."},
                "document_of_record_file_id": {
                    "type": "string",
                    "format": "uuid",
                    "description": "The original invoice PDF, shown in place of a rendered one.",
                },
                "document_of_record_version_id": {
                    "type": "string", "format": "uuid", "readOnly": True,
                    "description": "Immutable file version pinned when the invoice was imported.",
                },
            },
            ["id", "matter_id", "number", "issued_on", "status", "lines", "subtotal_cents", "adjustment_cents", "interest_cents", "total_cents", "amount_paid_cents", "balance_due_cents"],
            "The fields a client gets for an invoice in JSON, CSV, and MCP. No other field is returned, including one added to the staff invoice later.",
        ),
        "InvoiceClientHistoryEntry": _obj(
            {
                "at": _dt(),
                "actor_kind": _ACTOR,
                "field": _enum(["status", "total_cents", "amount_paid_cents", "balance_due_cents", "sent_at", "paid_at", "client_message", "lines"]),
            },
            ["at", "actor_kind", "field"],
            "Client invoice history. It has no old_value, new_value, or internal_notes.",
        ),
        "InvoicePatch": _obj(
            {
                "number": {
                    "type": "string",
                    "description": "Admin only. A new, unused number for an invoice that has never been sent: a draft, or one voided before it went out. Refused with 409 once the invoice has been sent, and with 400 if the number is taken.",
                },
                "client_message": {"type": "string"},
                "internal_notes": {"type": "string"},
                "dispute_status": {"type": "string"},
                "dispute_notes": {"type": "string"},
                "issued_on": _date(),
            },
            description="Fields that can change after the invoice leaves draft, and the number of an invoice that has never been sent. Draft lines, fee items, and the adjustment use updateInvoiceDraft.",
        ),
        "InvoiceDraftEdit": _obj(
            {
                "lines": _arr(_ref("InvoiceLine")),
                "adjustment_cents": _signed_cents(),
                "adjustment_reason": {"type": "string"},
                "client_message": {"type": "string"},
                "issued_on": _date(),
            },
            ["lines"],
            "Replaces the lines on a draft invoice. A line may set fee_item_id. The description and amount stay editable after the catalog fills them in. adjustment_cents and adjustment_reason are the invoice adjustment.",
        ),
        "BulkInvoiceResult": _obj(
            {"index": {"type": "integer", "minimum": 0},
             "row": {"type": "integer", "minimum": 1},
             "ok": {"type": "boolean"}, "error": {"type": "string"},
             "skipped": {"type": "boolean"}, "external_ref": {"type": "string"},
             "reason": {"type": "string"}},
            ["index", "row", "ok"],
            "One row's result, the same in preview and commit. row counts from 1; index counts from 0. A failed batch writes nothing, rows marked ok included.",
        ),
        "InvoicePaymentImport": _obj(
            {
                "contact_id": _null(_uuid("Optional payer party on the matter. Defaults to the matter's primary client when omitted.")),
                "amount_cents": {"type": "integer", "minimum": 1, "description": "Positive integer cents."},
                "method": _enum(["cash", "check", "card", "ach", "other"], "Operating payment method. Trust transfers use applyTrustToInvoice."),
                "reference_number": {"type": "string"},
                "received_on": _date("Actual historical date the payment was received, YYYY-MM-DD."),
                "source": {"type": "string"},
            },
            ["amount_cents", "method", "received_on"],
            "One historical operating payment replayed exactly once with an imported invoice. The sum of payments on the invoice must equal amount_paid_cents.",
        ),
        "InvoiceWrite": _obj(
            {
                "matter_id": _uuid(),
                "number": {"type": "string", "minLength": 1},
                "issued_on": _date(),
                "due_on": _date("Optional due date on opening and historic imports."),
                "sent_at": {"type": "string", "description": "Optional known sent date (YYYY-MM-DD or RFC3339 timestamp). Refused on draft invoices."},
                "paid_at": {"type": "string", "description": "Optional known paid date (YYYY-MM-DD or RFC3339 timestamp). Allowed only on paid invoices."},
                "status": _INVOICE_STATUS,
                "source_status": {"type": "string", "minLength": 1, "description": "Optional original external source status preserved when mapped explicitly to a supported status."},
                "lines": _arr(_ref("InvoiceLine")),
                "payments": _arr(_ref("InvoicePaymentImport"), "Optional historical operating payments to replay once with actual received_on dates. Their sum must equal amount_paid_cents."),
                "subtotal_cents": _signed_cents(),
                "adjustment_cents": _signed_cents(),
                "adjustment_reason": {"type": "string"},
                "interest_cents": _cents(),
                "total_cents": _signed_cents(),
                "amount_paid_cents": _cents(),
                "balance_due_cents": _signed_cents(),
                "write_off_cents": _cents(),
                "write_off_reason": {"type": "string"},
                "void_reason": {"type": "string"},
                "dispute_status": {"type": "string"},
                "dispute_notes": {"type": "string"},
                "client_message": {"type": "string"},
                "internal_notes": {"type": "string", "description": "Staff invoice only. Omitted from a client projection."},
                "external_ref": {"type": "string", "description": "Firm-unique import key; re-runs skip matching rows."},
                "document_of_record_file_id": {
                    "type": "string",
                    "format": "uuid",
                    "description": "The original invoice PDF, shown in place of a rendered one.",
                },
                "document_of_record_version_id": {
                    "type": "string", "format": "uuid", "readOnly": True,
                    "description": "Immutable file version pinned when the invoice was imported.",
                },
                "source": {
                    "type": "string",
                    "enum": ["form", "csv", "api"],
                    "description": "Opening-import channel. The core sets imported and import_source from it; don't send those response-only fields.",
                },
            },
            [
                "matter_id",
                "number",
                "issued_on",
                "status",
                "lines",
                "subtotal_cents",
                "adjustment_cents",
                "interest_cents",
                "total_cents",
                "amount_paid_cents",
                "balance_due_cents",
                "write_off_cents",
            ],
            "One invoice in a bulk import. Every amount is integer cents. The batch is rejected unless subtotal, adjustment, interest, total, payments, write-off, and balance add up. Opening imports may set source, external_ref, document_of_record_file_id, and due_on.",
        ),
        "InvoiceDraftRequest": {
            "description": (
                "Drafts unbilled time and expenses for one matter, a list of matters, or a date range. "
                "A flat-fee matter bills the fee. Set exactly one selector: matter_id, matter_ids, or from_date with to_date. "
                "A date range needs no matter id and drafts only matters the caller may bill."
            ),
            "oneOf": [
                _obj({"matter_id": _uuid()}, ["matter_id"], "Draft the named matter."),
                _obj(
                    {"matter_ids": {"type": "array", "minItems": 1, "items": _uuid()}},
                    ["matter_ids"],
                    "Draft these matters.",
                ),
                _obj(
                    {"from_date": _date("First day included."), "to_date": _date("Last day included.")},
                    ["from_date", "to_date"],
                    "Draft authorized matters with unbilled work on these dates. matter_id isn't required.",
                ),
            ],
        },
        "InvoiceSend": _obj(
            {"deliver": _enum(["email", "file"])},
            ["deliver"],
            "email sends the PDF by system mail and marks the invoice sent. file marks it sent without mail; the PDF is GET .../pdf.",
        ),
        "Reason": _obj({"reason": {"type": "string", "minLength": 1}}, ["reason"]),
        "PaymentReversalRequest": _obj(
            {
                "reason": {"type": "string", "minLength": 1},
                "effective_on": _date("Optional historical effective date (YYYY-MM-DD) forwarded to the trust reversal when reversing a trust-linked payment."),
            },
            ["reason"],
            "Reversal reason and optional historical effective date.",
        ),
        "TrustReversalRequest": _obj(
            {
                "reason": {"type": "string", "minLength": 1},
                "effective_on": _date("Optional effective date (YYYY-MM-DD) on or after the original entry's effective_on. Omitting it defaults to today in the firm's time zone, or inherits the original entry's future effective date when reversing a leftover future-dated entry. A date after today is refused when the original is not future-dated. A date later than a leftover future original's effective_on is refused."),
            },
            ["reason"],
            "Reversal reason and optional historical effective date.",
        ),
        "ApplyTrust": _obj(
            {
                "client_id": _uuid("The client whose trust is debited. A matter can have more than one client."),
                "trust_account_id": _uuid("The active firm account that holds this client's matter balance. The server doesn't pick another account."),
                "amount_cents": _cents("Explicit amount. The server never substitutes the balance."),
                "effective_on": _date("Optional historical effective date (YYYY-MM-DD) preserved on both the trust transfer entry and the invoice payment."),
                "paid_at": {
                    "type": "string",
                    "description": "Optional historical invoice paid date (YYYY-MM-DD or RFC3339) preserved when applying trust settles the invoice.",
                },
            },
            ["client_id", "trust_account_id", "amount_cents"],
            "Moves trust money from the named account to operating and applies it to the invoice. A flat-fee invoice with other lines can post a fee transfer and payment plus a second transfer and payment for the rest.",
        ),
        "WriteOff": _obj({"amount_cents": _cents(), "reason": {"type": "string", "minLength": 1}}, ["amount_cents", "reason"]),
        "Payment": _meta(
            {
                "contact_id": _uuid(),
                "matter_id": _null(_uuid("Null only for an approved contact-only processor receipt payment.")),
                "amount_cents": _cents(),
                "destination": _PAY_DEST,
                "method": _PAY_METHOD,
                "reference_number": {"type": "string"},
                "status": _PAY_STATUS,
                "invoice_id": _null(_uuid()),
                "trust_account_id": _null(_uuid("Set when destination is trust, and on an apply-trust internal_transfer that drew from the named trust account. Null on an operating payment that did not draw from trust.")),
                "trust_account_label": {"type": "string", "description": "Human-readable name of trust_account_id, including a deactivated historical account. Empty when the payment did not draw from trust."},
                "trust_entry_id": _null(_uuid()),
                "fee_type": {"type":"string"},
                "is_pro_bono": {"type":"boolean"},
                "source": {"type": "string", "description": "manual, api, lawpay, or a module id."},
                "received_on": _null(_date("Calendar date the payment was received, YYYY-MM-DD. Null only when received_on_unknown is true.")),
                "received_on_unknown": {"type": "boolean", "description": "True for an opening invoice import's amount-paid payment when the import gave no paid date."},
                "refunded_cents": _cents("Sum of pending and completed refunds. Read-only."),
                "refund_state": _enum(["none", "partial", "full"], "Read-only aggregate. Payment status stays completed."),
                "replenishment_request_id": _null(_uuid("Optional active replenishment this trust payment satisfies.")),
                "imported": {
                    "type": "boolean",
                    "description": "True for the amount-paid-to-date payment an opening invoice import posts: method other, and no money moved.",
                },
                "included": _ref("Included"),
                "payment_plan_id": _uuid("The payment plan this LawPay charge paid: its down payment, an installment, or a past due installment staff took."),
                "plan_applications": {
                    "type": "array",
                    "description": "An operating plan payment applied to the plan's invoices, oldest first.",
                    "items": _obj({"invoice_id": _uuid(), "amount_cents": _cents()}, ["invoice_id", "amount_cents"]),
                },
                "unapplied_cents": _cents("What an operating plan payment had left after paying the plan's invoices. Staff apply it by hand."),
                "reversed_at": _null({"type": "string", "format": "date-time", "description": "When the payment was reversed. Null when it isn't reversed."}),
                "reverse_reason": _null({"type": "string", "description": "Why the payment was reversed. Null when it isn't reversed."}),
                "reversal_entry_id": _null(_uuid("The trust ledger entry that reversed the payment's trust entry. Null when the payment isn't reversed or had no trust entry.")),
            },
            ["contact_id", "matter_id", "amount_cents", "destination", "method", "status", "source", "received_on", "trust_account_id", "refunded_cents", "refund_state"],
            "A payment. Amount, destination, and trust account don't change after create. A correction is a reversal. Refunds update refunded_cents and refund_state only. Opening-import amount-paid posts set imported true.",
        ),
        "PaymentWrite": {
            "description": "Records a payment. The consult-fees setting sets the standard or emergency operating consultation amount only for a LawPay charge through core and when a processor payment starts. Only firm staff (admin, attorney or staff) may mark a processor initialization is_pro_bono; it keeps the entered amount. Client requests with is_pro_bono are refused. Other consultation charges are refused when fees are off or unset. Manual and bulk entries keep the entered amount. Processor completion keeps the amount authorized at the start. destination trust requires trust_account_id of an active authorized firm account. destination operating omits trust_account_id. internal_transfer is reserved for apply-trust. Optional received_on preserves the supplied YYYY-MM-DD date and defaults to today in the firm's time zone on ordinary creates; imported payments (imported true, source importer, or historical bulk batches) require received_on unless default_received_on is explicitly true.",
            "oneOf": [
                _obj(
                    {
                        "contact_id": _uuid(),
                        "matter_id": _uuid(),
                        "amount_cents": _cents(),
                        "destination": {"const": "operating"},
                        "method": _PAY_METHOD,
                        "reference_number": {"type": "string"},
                        "status": _PAY_STATUS,
                        "invoice_id": _null(_uuid()),
                        "fee_type": {"type":"string"},
                        "is_pro_bono": {"type":"boolean"},
                        "source": {"type": "string"},
                        "received_on": _date("Calendar date the payment was received, YYYY-MM-DD. Defaults to today on ordinary creates; imported payments require received_on unless default_received_on is explicitly true."),
                        "imported": {"type": "boolean", "description": "Marks a historical payment import. Requires received_on unless default_received_on is explicitly true."},
                        "default_received_on": {"type": "boolean", "description": "Explicitly opts into today's default received_on when omitting received_on on an imported payment. Cannot be combined with received_on."},
                        "replenishment_request_id": _null(_uuid()),
                    },
                    ["contact_id", "matter_id", "amount_cents", "destination", "method"],
                ),
                _obj(
                    {
                        "contact_id": _uuid(),
                        "matter_id": _uuid(),
                        "amount_cents": _cents(),
                        "destination": {"const": "trust"},
                        "trust_account_id": _uuid(),
                        "method": _PAY_METHOD,
                        "reference_number": {"type": "string"},
                        "status": _PAY_STATUS,
                        "invoice_id": _null(_uuid()),
                        "fee_type": {"type":"string"},
                        "is_pro_bono": {"type":"boolean"},
                        "source": {"type": "string"},
                        "received_on": _date("Calendar date the payment was received, YYYY-MM-DD. Defaults to today on ordinary creates; imported payments require received_on unless default_received_on is explicitly true."),
                        "imported": {"type": "boolean", "description": "Marks a historical payment import. Requires received_on unless default_received_on is explicitly true."},
                        "default_received_on": {"type": "boolean", "description": "Explicitly opts into today's default received_on when omitting received_on on an imported payment. Cannot be combined with received_on."},
                        "replenishment_request_id": _null(_uuid()),
                    },
                    ["contact_id", "matter_id", "amount_cents", "destination", "trust_account_id", "method"],
                ),
            ],
        },

        "PaymentRefund": _meta(
            {
                "payment_id": _uuid(),
                "amount_cents": _cents(),
                "reason": {"type": "string", "minLength": 1},
                "reference_number": {"type": "string"},
                "status": _enum(["pending", "completed", "failed"]),
                "trust_entry_id": _null(_uuid()),
                "source": {"type": "string", "description": "manual, api, or the payment's source module id."},
                "included": _ref("Included"),
            },
            ["payment_id", "amount_cents", "reason", "status", "source"],
            "A payment refund. Completing a trust refund posts one trust ledger row of entry type refund in the same transaction.",
        ),
        "PaymentRefundWrite": _obj(
            {
                "amount_cents": _cents(),
                "reason": {"type": "string", "minLength": 1},
                "reference_number": {
                    "type": "string",
                    "description": "For a trust payment made by check, the refund check's number. Completing that refund needs it.",
                },
                "status": _enum(["pending", "completed"]),
            },
            ["amount_cents", "reason"],
            "Creates a refund on a completed payment. status defaults to pending. Zero or more than the remaining amount is refund_exceeds_payment.",
        ),
        "PaymentRefundStatusWrite": _obj(
            {
                "status": _enum(["pending", "completed", "failed"]),
                "reference_number": {
                    "type": "string",
                    "description": "Sent only with status completed. For a trust payment made by check, the refund check's number; it replaces the number the refund was created with. Completing that refund needs a number here or on the refund.",
                },
            },
            ["status"],
            "Pending may become completed or failed. The same status is idempotent. A refund_authorization grant may replace the viewer.",
        ),
        "RefundAuthorization": _obj(
            {
                "module_id": {"type": "string", "minLength": 1},
                "refund_id": _uuid(),
                "payment_id": _uuid(),
                "matter_id": _uuid(),
                "amount_cents": _cents(),
                "allowed_operations": _arr({"type": "string"}),
                "expires_at": _dt(),
                "revoked": {"type": "boolean"},
                "issued_by": {"const": "core"},
            },
            ["module_id", "refund_id", "payment_id", "matter_id", "amount_cents", "allowed_operations", "expires_at", "revoked", "issued_by"],
            "Task authorization delivered on payment.refund_authorized to the payment's source module.",
        ),

        "PaymentStatusWrite": _obj(
            {"status": _enum(["pending", "completed", "failed"])},
            ["status"],
            "pending can move to completed or failed. Sending the current status again writes nothing. "
            "completed, failed, and reversed never move through this method; sending failed for a completed payment is refused. "
            "Correct a settled payment with reversePayment, which needs trust:withdraw when the payment posted to trust.",
        ),
        "OperatingChargeWrite": _obj(
            {
                "amount_cents": {"type": "integer", "description": "Ignored. The current consultation fee setting sets the amount."},
                "expected_amount_cents": {"type": "integer", "description": "The price shown to and confirmed by the client, in cents. Optional for every fee type and checked when supplied. Modules taking consultation fees should always send it. Omitting it keeps the existing charge behavior. A mismatch returns 409 consult_fee_changed before any write or LawPay call."},
                "token_id": {"type": "string", "description": "Required for built-in LawPay. Omit when asking operating pay to name the selected processor module."},
                "fee_type": _enum(["standard_consultation", "emergency_consultation", "consult_standard", "consult_emergency"], "consult_standard and consult_emergency are aliases for standard_consultation and emergency_consultation. Only consultation charges are currently supported by this route."),
                "matter_id": {"type": "string"},
                "contact_id": {"type": "string"},
                "intake_reference": {"type": "string"},
            },
            ["fee_type"],
        ),
        "ConsultFeeChanged": _obj(
            {
                "code": {"const": "consult_fee_changed"},
                "message": {"type": "string"},
                "error": {"type": "string"},
                "lawpay_transaction_id": {"type": "string", "const": ""},
                "details": _obj({"amount_cents": {"type": "integer"}, "enabled": {"type": "boolean"}}, ["amount_cents", "enabled"]),
            },
            ["code", "message", "error", "lawpay_transaction_id", "details"],
            "No charge or write occurred. Show the current price and ask the client to confirm before submitting again. Completed idempotent replays return the original result even after fee changes.",
        ),
        "ProcessorInitializationWrite": {
            "description": "Asks the core to authorize one registered processor. destination trust requires trust_account_id. destination operating omits it. Operating consultation payments use the current fee at initialization, unless firm staff (admin, attorney or staff) choose is_pro_bono, which keeps the entered amount. Client requests with is_pro_bono are refused. Off or unset fees refuse other consultation authorizations. The grant is delivered to the module and isn't in this request.",
            "oneOf": [
                _obj(
                    {
                        "processor_module_id": _module_id(),
                        "contact_id": _uuid(),
                        "matter_id": _uuid(),
                        "amount_cents": _cents(),
                        "is_pro_bono": {"type": "boolean"},
                        "destination": {"const": "operating"},
                        "invoice_id": _null(_uuid()),
                        "fee_type": _enum(["standard_consultation", "emergency_consultation"]),
                        "replenishment_request_id": _null(_uuid()),
                    },
                    ["processor_module_id", "contact_id", "matter_id", "amount_cents", "destination"],
                ),
                _obj(
                    {
                        "processor_module_id": _module_id(),
                        "contact_id": _uuid(),
                        "matter_id": _uuid(),
                        "amount_cents": _cents(),
                        "is_pro_bono": {"type": "boolean"},
                        "destination": {"const": "trust"},
                        "trust_account_id": _uuid(),
                        "invoice_id": _null(_uuid()),
                        "replenishment_request_id": _null(_uuid()),
                        "autopay": {"type": "boolean", "description": "The pay page's autopay box (batch 3 PRD 5.7 and 5.8). Only a client in their own portal session can send true, only when pay init returned autopay.offered, and only for a trust deposit. pay init offers it only when the module provides payment.plans.v1 with start_autopay_payment; any other module gets 409 autopay_unavailable and nothing is stored. Togavsu then calls start_autopay_payment and answers with authorization_url; if the module refuses or gives no answer, the answer is 502 module_refused or module_unavailable, nothing is charged and this initialization's grant can't record a payment. Once the module records this payment completed with its own charge id as the reference_number, that charge becomes the autopay source, with this module as the autopay's processor."},
                        "autopay_cap_cents": {"type": "integer", "minimum": 1, "description": "With autopay: the most autopay charges for one invoice, in cents."},
                        "autopay_authorization_text": {"type": "string", "description": "With autopay: the words the client agreed to, exactly as pay init returned them. Different words get 409 autopay_terms_changed and nothing is authorized."},
                    },
                    ["processor_module_id", "contact_id", "matter_id", "amount_cents", "destination", "trust_account_id"],
                ),
            ],
        },
        "ProcessorInitialization": _obj(
            {
                "id": _uuid(),
                "payment_id": _uuid("Reserved at authorization. createPayment must use this id and can't insert a second payment for this initialization."),
                "processor_module_id": _module_id(),
                "contact_id": _uuid(),
                "matter_id": _uuid(),
                "amount_cents": _cents(),
                "is_pro_bono": {"type": "boolean"},
                "destination": _PAY_DEST,
                "trust_account_id": _null(_uuid("Null when destination is operating.")),
                "invoice_id": _null(_uuid()),
                "replenishment_request_id": _null(_uuid()),
                "status": _enum(["authorized", "denied"]),
                "expires_at": _dt(),
                "autopay": {"type": "boolean", "description": "True when the client ticked the autopay box for this payment."},
                "authorization_url": {
                    "type": "string", "format": "uri",
                    "description": "Only in the answer to a client's request with autopay true: the payment module's https page from payment.plans.v1 start_autopay_payment, where the client enters the card or bank account for this payment. Send the browser there at once. Togavsu never stores, logs or audits it. An Idempotency-Key replay returns the same initialization and payment with a fresh page from the module, which ends the earlier one; once the payment is made, or the initialization is denied, the replay is 409 conflict and carries no address.",
                },
            },
            ["id", "payment_id", "processor_module_id", "contact_id", "matter_id", "amount_cents", "destination", "trust_account_id", "status", "expires_at"],
            "Core authorization record. The payment id is reserved here. No payment row is created here. processor_authorization is delivered on moduleEvent.",
        ),
        "ProcessorAuthorization": _obj(
            {
                "module_id": {"type": "string", "minLength": 1},
                "initialization_id": _uuid(),
                "payment_id": _uuid("Reserved at authorization. One initialization binds this payment id exactly once."),
                "matter_id": _uuid(),
                "contact_id": _uuid(),
                "invoice_id": _null(_uuid()),
                "amount_cents": _cents(),
                "is_pro_bono": {"type": "boolean"},
                "destination": _PAY_DEST,
                "trust_account_id": _null(_uuid("Null when destination is operating. Otherwise the authorized account.")),
                "replenishment_request_id": _null(_uuid()),
                "allowed_operations": _arr({"type": "string"}),
                "allowed_fields": _arr({"type": "string"}),
                "expires_at": _dt(),
                "revoked": {"type": "boolean"},
                "issued_by": {"const": "core"},
            },
            [
                "module_id",
                "initialization_id",
                "payment_id",
                "matter_id",
                "contact_id",
                "amount_cents",
                "destination",
                "trust_account_id",
                "allowed_operations",
                "allowed_fields",
                "expires_at",
                "revoked",
                "issued_by",
            ],
            "A processor grant the core issues for one payment. It carries no admin rights and needs no signed-in viewer.",
        ),
        "TrustAccount": _meta(
            {
                "bank": {"type": "string"},
                "name": {"type": "string"},
                "iolta": {"type": "boolean"},
                "last_four": {"type": "string", "pattern": "^\\d{4}$"},
                "active": {"type": "boolean"},
                "included": _ref("Included"),
            },
            ["bank", "name", "iolta", "last_four", "active"],
            "A firm trust bank account. The full account number isn't stored.",
        ),
        "TrustAccountWrite": _obj(
            {
                "bank": {"type": "string", "minLength": 1},
                "name": {"type": "string", "minLength": 1},
                "iolta": {"type": "boolean"},
                "last_four": {"type": "string", "pattern": "^\\d{4}$"},
                "active": {"type": "boolean"},
            },
            ["bank", "name", "last_four"],
        ),
        "TrustEntry": {
            "description": (
                "Append-only ledger row. Deposit, withdrawal, transfer, and refund amounts are zero or greater. "
                "An adjustment amount is signed; a positive amount credits the client. "
                "A reversal is a read-only row that undoes another: amount_cents is signed, direction is debit when the amount is negative, "
                "and reverses_entry_id names the original row. TrustEntryWrite refuses entry_type reversal."
            ),
            "oneOf": [
                _trust_entry_schema(read=True, adjustment=False),
                _trust_entry_schema(read=True, adjustment=True),
                _trust_reversal_schema(),
            ],
        },
        "TrustEntryWrite": {
            "description": "Posts one append-only row. Non-adjustment amounts are nonnegative. An adjustment requires adjustment_direction and a signed amount_cents.",
            "oneOf": [
                _trust_entry_schema(read=False, adjustment=False),
                _trust_entry_schema(read=False, adjustment=True),
            ],
        },
        "TrustPostResult": _obj(
            {
                "entry": _ref("TrustEntry"),
                "balances": _ref("TrustBalances"),
                "flags": _arr(_ref("TrustFlag")),
            },
            ["entry", "balances", "flags"],
            "The posted entry. flags lists each matter, client, or account balance that went below zero.",
        ),
        "TrustBalances": _obj(
            {
                "matter_cents": _signed_cents(),
                "client_cents": _signed_cents(),
                "account_cents": _signed_cents(),
            },
            ["matter_cents", "client_cents", "account_cents"],
            "Snapshot returned with one posted entry. The entry already names the client, matter, and account. The list endpoint uses TrustBalanceRow.",
        ),
        "TrustBalanceRow": {
            "description": "One balance tied to its owner. A matter balance sets client_id and matter_id, a client balance sets client_id, and an account balance sets trust_account_id.",
            "oneOf": [
                _obj(
                    {
                        "scope": {"const": "matter"},
                        "client_id": _uuid(),
                        "matter_id": _uuid(),
                        "trust_account_id": _uuid(),
                        "balance_cents": _signed_cents(),
                    },
                    ["scope", "client_id", "matter_id", "trust_account_id", "balance_cents"],
                ),
                _obj(
                    {
                        "scope": {"const": "client"},
                        "client_id": _uuid(),
                        "balance_cents": _signed_cents(),
                    },
                    ["scope", "client_id", "balance_cents"],
                ),
                _obj(
                    {
                        "scope": {"const": "account"},
                        "trust_account_id": _uuid(),
                        "balance_cents": _signed_cents(),
                    },
                    ["scope", "trust_account_id", "balance_cents"],
                ),
            ],
        },
        "TrustFlag": {
            "description": "A below-zero flag for a matter, a client, or a trust account. Every active admin, the matter's active lead attorney, and each address in trust.flag_email_extra get an email. The email names the matter and its balances. Admins and the attorney also get an in-app notice.",
            "oneOf": [
                _trust_flag_schema("matter", ["client_id", "matter_id"]),
                _trust_flag_schema("client", ["client_id"]),
                _trust_flag_schema("account", ["trust_account_id"]),
            ],
        },
        "TrustFlagResolve": _obj({"note": {"type": "string", "minLength": 1}}, ["note"], "An attorney, staff member, or admin resolves the flag with a note."),
        # Invoice autopay (batch 3 PRD 5.7 and 5.9). No field holds a card number, bank account number, token or LawPay key.
        "AutopayCharge": _obj(
            {
                "id": _uuid(),
                "autopay_id": _uuid(),
                "invoice_id": _uuid(),
                "invoice_number": {"type": "string", "description": "The invoice's number, for display."},
                "matter_id": _uuid(),
                "scheduled_id": {"type": "string", "description": "The processor's id for the scheduled charge."},
                "processor": {"type": "string", "description": "Where the charge is scheduled: lawpay, or the id of the payment module that schedule_invoice went to (payment.plans.v1). Every call and event for the charge goes there."},
                "attention_code": _enum(["cancel_not_found", "cancel_unknown", "schedule_unknown", "set_aside", "occurrence_mismatch", "transaction_conflict", "amount_unknown"], "Set while staff need to check the charge with its payment module: the module didn't know it when asked to cancel it, or couldn't say whether it ran (nothing more is scheduled for the invoice until staff mark it checked), or a schedule the processor got no clear answer for may be held there (a cancelled row; nothing is scheduled for the invoice until staff mark it checked, and nothing after that unless they report the processor confirmed it won't run), or the module reported it paid or failed while Togavsu didn't hold it as scheduled for the autopay, so the event was set aside: any money is a trust deposit on the matter, not applied to the invoice; or an occurrence whose amount or date doesn't match the stored schedule (occurrence_mismatch: its money is a set-aside trust deposit, and checking it cancels the old schedule first), or a processor transaction already deposited for another charge or matter (transaction_conflict: nothing more is deposited, and checking a scheduled one cancels its schedule first), or a LawPay charge reported paid with no amount, or an amount of zero or less (amount_unknown: nothing is posted, the charge is read again until LawPay reports a positive amount, and checking it marks it paid)."),
                "attention": {"type": "string", "description": "What staff need to know about the charge, in plain words, such as its payment module being unreachable."},
                "amount_cents": _cents(),
                "scheduled_for": _date("The day the processor charges it: the invoice's due date, or the next day when that had passed."),
                "status": _enum(["scheduled", "paid", "failed", "cancelled"]),
                "lawpay_transaction_id": {"type": "string", "description": "The processor's transaction id, set once it has charged it (LawPay's, or the payment module's)."},
                "payment_id": _uuid("The trust deposit recorded for the paid charge."),
                "failure_reason": {"type": "string"},
                "created_at": _dt(),
                "updated_at": _dt(),
            },
            ["id", "autopay_id", "invoice_id", "invoice_number", "matter_id", "scheduled_id", "processor", "amount_cents", "scheduled_for", "status", "created_at", "updated_at"],
            "One invoice charge made from an autopay. Togavsu never asks for a failed charge again; a retry the processor makes by itself that collects is recorded once as paid.",
        ),
        "InvoiceAutopayChargeCheck": _obj(
            {
                "outcome": _enum(["collected", "not_charged"], "Required when the charge's attention_code is schedule_unknown, and ignored otherwise: what the processor did with the schedule whose outcome was unknown. collected: it charged it; the charge is marked paid and autopay never schedules the invoice again, so staff apply the payment they recorded by hand. not_charged: it confirmed the charge won't run, so the invoice may be scheduled again."),
            },
            None,
            "What staff found when they checked an autopay charge flagged for them. The body may be empty for any flag other than schedule_unknown.",
        ),
        "InvoiceAutopay": _obj(
            {
                "id": _uuid(),
                "matter_id": _uuid(),
                "matter_name": {"type": "string", "description": "The matter's number and name, for display."},
                "contact_id": _uuid("The client who turned it on."),
                "contact_name": {"type": "string", "description": "The client's name, for display."},
                "client_user_id": _uuid("The client's portal user."),
                "source_charge_id": {"type": "string", "description": "The processor's id for the charge whose card or bank account pays each invoice."},
                "source_payment_id": _uuid("The payment that charge recorded."),
                "processor": {"type": "string", "description": "lawpay, or the id of the payment module that made the source charge (payment.plans.v1). New invoice charges are scheduled there, whatever payments.processor says later."},
                "processor_name": {"type": "string", "description": "The processor's name, for display."},
                "attention": {"type": "string", "description": "Set while the autopay's payment module can't be reached, in plain words. Nothing new is scheduled and turning autopay off is refused until it can."},
                "cap_cents": _cents("The most charged for one invoice."),
                "authorization_text": {"type": "string", "description": "A frozen copy of the words the client agreed to."},
                "authorized_at": _dt(),
                "authorized_ip": {"type": "string", "description": "The address the client agreed from."},
                "status": _enum(["active", "stopped"]),
                "stopped_at": _dt(),
                "stopped_by": _uuid("Who turned it off."),
                "created_at": _dt(),
                "updated_at": _dt(),
                "charges": _arr(_ref("AutopayCharge")),
            },
            ["id", "matter_id", "matter_name", "contact_id", "contact_name", "client_user_id", "source_charge_id", "processor", "processor_name", "cap_cents", "authorization_text", "authorized_at", "authorized_ip", "status", "created_at", "updated_at", "charges"],
            "A client's standing authorization to pay a matter's future invoices from the card or bank account of one earlier charge, with LawPay or a payment module, up to cap_cents each.",
        ),
        "TrustReplenishment": _meta(
            {
                "matter_id": _uuid(),
                "client_id": _uuid(),
                "amount_requested_cents": _cents(),
                "threshold_cents": _null(_cents()),
                "invoice_id": _null(_uuid()),
                "message": {"type": "string"},
                "status": _enum(["active", "satisfied", "cancelled"]),
            },
            ["matter_id", "client_id", "amount_requested_cents", "message", "status"],
            "A replenishment request from the evergreen minimum or from collections.",
        ),
        "TrustReplenishmentClient": _obj(
            {
                "id": _uuid(),
                "matter_id": _uuid(),
                "amount_cents": _cents("Requested amount. The staff record calls it amount_requested_cents."),
                "message": {"type": "string"},
                "status": _enum(["active", "satisfied", "cancelled"]),
                "created_at": _dt(),
            },
            ["id", "matter_id", "amount_cents", "message", "status", "created_at"],
            "The fields a client gets for a replenishment request in JSON and MCP. No other field is returned.",
        ),
        "MeTrustMatter": _obj(
            {
                "matter_id": _uuid(),
                "balance_cents": _signed_cents("The calling client's own trust balance on the matter across every account."),
                "replenishment_requests": _arr(_ref("TrustReplenishmentClient")),
            },
            ["matter_id", "balance_cents", "replenishment_requests"],
            "One readable matter's trust summary for the calling client: own balance and active replenishment requests naming the client.",
        ),
        "ClientTrustLedgerEntry": _obj(
            {
                "date": _date("Calendar date of the ledger entry: created_at's date in the firm's time zone, or UTC when none is set."),
                "type": {"type": "string", "description": "Ledger entry_type as shown to the client."},
                "amount_cents": _signed_cents("Ledger amount for this entry."),
                "description": {"type": "string"},
            },
            ["date", "type", "amount_cents", "description"],
            "One ledger entry naming the calling client. It shows no account numbers and no other client's figures.",
        ),
        "TrustReplenishmentWrite": _obj(
            {
                "matter_id": _uuid(),
                "client_id": _uuid(),
                "amount_requested_cents": _cents(),
                "invoice_id": _null(_uuid()),
                "message": {"type": "string"},
            },
            ["matter_id", "client_id", "amount_requested_cents"],
        ),
        "TrustReconciliation": _meta(
            {
                "trust_account_id": _uuid(),
                "statement_on": _date(),
                "statement_balance_cents": _signed_cents(),
                "ledger_total_cents": _signed_cents(),
                "client_balances_sum_cents": _signed_cents(),
                "statement_difference_cents": _signed_cents("statement_balance_cents minus ledger_total_cents."),
                "client_sum_difference_cents": _signed_cents("ledger_total_cents minus client_balances_sum_cents."),
            },
            ["trust_account_id", "statement_on", "statement_balance_cents", "ledger_total_cents", "client_balances_sum_cents", "statement_difference_cents", "client_sum_difference_cents"],
            "A monthly reconciliation. The statement difference is stored, even when it's zero; client_sum_difference_cents is worked out from the stored totals each time it's read.",
        ),
        "TrustReconciliationWrite": _obj(
            {
                "trust_account_id": _uuid(),
                "statement_on": _date(),
                "statement_balance_cents": _signed_cents(),
            },
            ["trust_account_id", "statement_on", "statement_balance_cents"],
            "The caller enters the statement. The server computes the ledger total, the client sum, and both differences.",
        ),
        # Bank import, matching and the worksheet (PRD batch 3 sections 7.4 to 7.6, 7.10).
        "BankCsvMapping": _obj(
            {
                "no_header": {"type": "boolean", "description": "True when the file has no header row. Columns are then Column 1 to Column N."},
                "delimiter": {"type": "string", "maxLength": 1, "description": "One character. Empty is a comma."},
                "date_format": {"type": "string", "description": "One of the formats the preview lists in date_formats, such as MM/DD/YYYY."},
                "date": {"type": "string", "description": "Header of the date column."},
                "amount": {"type": "string", "description": "Header of the signed amount column. Use amount, or debit and credit."},
                "direction": {"type": "string", "description": "With amount: header of a column saying debit or credit, for banks that print every amount without a sign."},
                "decimal_comma": {"type": "boolean", "description": "True reads 1.500,00 as fifteen hundred."},
                "debit": {"type": "string", "description": "Header of the money out column."},
                "credit": {"type": "string", "description": "Header of the money in column."},
                "description": {"type": "string"},
                "check_number": {"type": "string"},
                "reference": {"type": "string"},
            },
            ["date_format", "date"],
            "Which CSV columns hold each value. The first CSV import for a trust account needs one; it's saved for the account and reused.",
        ),
        "BankStatementImportWrite": _obj(
            {
                "file_name": {"type": "string", "minLength": 1, "description": "The file's name, such as november.ofx. The extension helps tell the format."},
                "content_base64": {"type": "string", "minLength": 1, "description": "The file's bytes in base64. The file itself isn't kept."},
                "mapping": _ref("BankCsvMapping"),
                "statement": {"type": "integer", "minimum": 0, "description": "Which statement to import, from 0, when the file holds statements for several accounts and none ends in this account's last four digits."},
            },
            ["file_name", "content_base64"],
            "An OFX, QFX, QBO or CSV bank statement file for the trust account.",
        ),
        "BankStatementImport": _obj(
            {
                "id": _uuid(),
                "created_at": _dt(),
                "created_by": _uuid("User who imported the file."),
                "trust_account_id": _uuid(),
                "file_name": {"type": "string"},
                "sha256": {"type": "string", "pattern": "^[0-9a-f]{64}$", "description": "SHA-256 of the file's bytes."},
                "format": _enum(["ofx", "qfx", "qbo", "csv"]),
                "line_count": {"type": "integer", "minimum": 0},
                "imported_count": {"type": "integer", "minimum": 0},
                "skipped_count": {"type": "integer", "minimum": 0, "description": "Lines already imported from an earlier file."},
                "statement_end_on": _date("The statement's ending balance date, when the file has one."),
                "statement_balance_cents": _null(_signed_cents("The statement's ending balance, when the file has one.")),
            },
            ["id", "created_at", "created_by", "trust_account_id", "file_name", "sha256", "format", "line_count", "imported_count", "skipped_count", "statement_balance_cents"],
            "One imported statement file. The bank account number is never stored; only the trust account's last four digits are shown.",
        ),
        "BankStatementImportResult": _obj(
            {
                "import": _ref("BankStatementImport"),
                "imported": {"type": "integer", "minimum": 0},
                "already_imported": {"type": "integer", "minimum": 0},
                "left_out": {"type": "integer", "minimum": 0, "description": "CSV rows with no amount, such as an opening balance row."},
                "auto_matched": {"type": "integer", "minimum": 0},
                "needs_pick": {"type": "integer", "minimum": 0, "description": "New lines more than one ledger entry fits."},
                "suggestions": {"type": "integer", "minimum": 0, "description": "Suggested many-to-one matches now open on the account."},
                "mapping_saved": {"type": "boolean"},
            },
            ["import", "imported", "already_imported", "left_out", "auto_matched", "needs_pick", "suggestions", "mapping_saved"],
            "What an import did.",
        ),
        "BankCsvProposal": _obj(
            {
                "mapping": _ref("BankCsvMapping"),
                "headers": _arr({"type": "string"}),
                "missing": _arr({"type": "string"}),
                "sample": _arr(_arr({"type": "string"})),
            },
            ["mapping", "headers", "sample"],
            "A mapping guessed from the header row, with the headers and the first rows for a person to check.",
        ),
        "BankStatementPreview": _obj(
            {
                "file_name": {"type": "string"},
                "format": _enum(["ofx", "qfx", "qbo", "csv"]),
                "statements": _arr(_obj(
                    {
                        "index": {"type": "integer", "minimum": 0},
                        "label": {"type": "string", "description": "Account type and last four digits, such as Checking ending 4242."},
                        "lines": {"type": "integer", "minimum": 0},
                        "end_on": _date(),
                        "balance_cents": _null(_signed_cents()),
                        "matches_account": {"type": "boolean"},
                    },
                    ["index", "label", "lines", "balance_cents", "matches_account"],
                )),
                "needs_mapping": {"type": "boolean"},
                "saved_mapping": _null(_ref("BankCsvMapping")),
                "proposal": _null(_ref("BankCsvProposal")),
                "date_formats": _arr({"type": "string"}),
            },
            ["file_name", "format", "statements", "needs_mapping", "saved_mapping", "proposal", "date_formats"],
            "A statement file read without storing anything.",
        ),
        "BankLine": _obj(
            {
                "id": _uuid(),
                "trust_account_id": _uuid(),
                "import_id": _uuid(),
                "posted_on": _date(),
                "amount_cents": _signed_cents("Money in is positive, money out negative."),
                "description": {"type": "string"},
                "check_number": {"type": "string"},
                "reference": {"type": "string"},
                "status": _enum(["matched", "unmatched"]),
                "match_id": _uuid("The match group holding the line."),
                "candidate_entry_ids": _arr(_uuid(), "Unmatched ledger entries that fit an unmatched line one to one. More than one means a person picks."),
            },
            ["id", "trust_account_id", "import_id", "posted_on", "amount_cents", "description", "status", "candidate_entry_ids"],
            "One bank statement line.",
        ),
        "UnmatchedTrustEntry": _obj(
            {
                "entry": _ref("TrustEntry"),
                "signed_cents": _signed_cents("Effect on the client balance."),
                "book_on": _date("The check or slip date, or the day it was entered when it has none."),
                "status": _enum(["matched", "unmatched"]),
                "match_id": _uuid(),
                "matter_label": {"type": "string"},
                "client_name": {"type": "string"},
            },
            ["entry", "signed_cents", "book_on", "status", "matter_label", "client_name"],
            "A ledger entry no match holds.",
        ),
        "TrustMatchWrite": _obj(
            {
                "trust_account_id": _uuid(),
                "bank_line_ids": _arr(_uuid()),
                "ledger_ids": _arr(_uuid()),
            },
            ["trust_account_id"],
            "Bank lines and ledger entries on one account, all unmatched, whose totals are equal. At least two items in all. An accepted suggestion sends its ids here.",
        ),
        "TrustMatch": _obj(
            {
                "id": _uuid("The match group id."),
                "created_at": _dt(),
                "created_by": _uuid(),
                "trust_account_id": _uuid(),
                "automatic": {"type": "boolean"},
                "bank_line_ids": _arr(_uuid()),
                "ledger_ids": _arr(_uuid()),
                "amount_cents": _signed_cents("The bank lines' total."),
                "unmatched": {"type": "boolean"},
                "unmatched_at": _null(_dt()),
                "unmatched_by": _null(_uuid()),
            },
            ["id", "created_at", "created_by", "trust_account_id", "automatic", "bank_line_ids", "ledger_ids", "amount_cents", "unmatched", "unmatched_at", "unmatched_by"],
            "One match group. Its rows are append-only: an unmatch adds a row and the group stays readable.",
        ),
        "TrustMatchSuggestion": _obj(
            {
                "id": {"type": "string", "description": "Stable for the same grouping."},
                "trust_account_id": _uuid(),
                "bank_line_ids": _arr(_uuid()),
                "ledger_ids": _arr(_uuid()),
                "amount_cents": _signed_cents(),
                "posted_on": _date(),
                "first_book_on": _date(),
                "last_book_on": _date(),
            },
            ["id", "trust_account_id", "bank_line_ids", "ledger_ids", "amount_cents", "posted_on", "first_book_on", "last_book_on"],
            "A bank deposit that equals two or more unmatched card or ACH deposits booked on days in a row up to the bank date, within trust.recon_match_days.",
        ),
        "ReconciliationWorksheetEntry": _obj(
            {
                "entry_id": _uuid(),
                "book_on": _date(),
                "matter_id": _uuid(),
                "matter_label": {"type": "string"},
                "client_name": {"type": "string"},
                "description": {"type": "string"},
                "check_number": {"type": "string"},
                "amount_cents": _cents("Positive, also for money out."),
                "entry_type": {"type": "string", "description": "reversal when this row undoes an earlier entry, including a legacy reversal that kept the original type in storage."},
                "reverses_entry_id": _uuid("The original ledger entry this reversal undoes."),
            },
            ["entry_id", "book_on", "matter_id", "matter_label", "client_name", "description", "amount_cents"],
        ),
        "ReconciliationWorksheet": _obj(
            {
                "trust_account_id": _uuid(),
                "account_name": {"type": "string"},
                "end_on": _date(),
                "statement_balance_cents": _null(_signed_cents()),
                "statement_balance_source": _enum(["statement", "typed", "missing"]),
                "deposits_in_transit": _arr(_ref("ReconciliationWorksheetEntry")),
                "deposits_in_transit_cents": _cents(),
                "outstanding_checks": _arr(_ref("ReconciliationWorksheetEntry")),
                "outstanding_checks_cents": _cents(),
                "adjusted_bank_cents": _null(_signed_cents("Statement balance plus deposits in transit less outstanding checks.")),
                "book_cents": _signed_cents("Trust ledger balance on the end date."),
                "client_balances": _arr(_obj(
                    {
                        "client_id": _uuid(),
                        "client_name": {"type": "string"},
                        "matter_id": _uuid(),
                        "matter_label": {"type": "string"},
                        "balance_cents": _signed_cents(),
                    },
                    ["client_id", "client_name", "matter_id", "matter_label", "balance_cents"],
                )),
                "client_balances_cents": _signed_cents(),
                "differences": _arr(_obj(
                    {"between": _enum(["bank_book", "bank_clients", "book_clients"]), "label": {"type": "string"}, "amount_cents": _signed_cents()},
                    ["between", "label", "amount_cents"],
                )),
                "unmatched_bank_lines": _arr(_ref("BankLine")),
                "balanced": {"type": "boolean"},
            },
            ["trust_account_id", "account_name", "end_on", "statement_balance_cents", "statement_balance_source", "deposits_in_transit", "deposits_in_transit_cents",
             "outstanding_checks", "outstanding_checks_cents", "adjusted_bank_cents", "book_cents", "client_balances", "client_balances_cents", "differences",
             "unmatched_bank_lines", "balanced"],
            "The three-way reconciliation of one account on a statement end date.",
        ),
        "ReconciliationSignoffWrite": _obj(
            {"explanation": {"type": "string", "description": "Why the reconciliation doesn't balance. Required when it doesn't; it prints on the report."}},
            [],
            "Signs a stored reconciliation.",
        ),
        "ReconciliationReopenWrite": _obj(
            {"reason": {"type": "string", "minLength": 1, "description": "Why the signed version is reopened. Kept with it."}},
            ["reason"],
            "Reopens a signed reconciliation.",
        ),
        "ReconciliationSignoffMatch": _obj(
            {
                "id": _uuid("The match group id."),
                "automatic": {"type": "boolean"},
                "amount_cents": _signed_cents(),
                "bank_line_ids": _arr(_uuid()),
                "ledger_ids": _arr(_uuid()),
                "bank_lines": _arr({"type": "string"}, "Each bank line's date, description and amount."),
                "ledger_entries": _arr({"type": "string"}, "Each ledger entry's date, client and matter, description and signed amount."),
            },
            ["id", "automatic", "amount_cents", "bank_line_ids", "ledger_ids", "bank_lines", "ledger_entries"],
            "A match group as it stood at sign-off.",
        ),
        "ReconciliationSignoff": _obj(
            {
                "id": _uuid("The sign-off id."),
                "reconciliation_id": _uuid(),
                "trust_account_id": _uuid(),
                "statement_on": _date(),
                "version": {"type": "integer", "minimum": 1, "description": "1 for the first sign-off of the statement date, then one more after each reopen."},
                "signed_at": _dt(),
                "signed_by": _uuid(),
                "signer_name": {"type": "string"},
                "balanced": {"type": "boolean"},
                "explanation": {"type": "string", "description": "Empty when it balanced."},
                "report_file_id": _uuid("The saved report PDF, a trust record on the core's files."),
                "report_version_id": _uuid(),
                "reopened": {"type": "boolean"},
                "reopened_at": _null(_dt()),
                "reopened_by": _null(_uuid()),
                "reopened_by_name": {"type": "string"},
                "reopen_reason": {"type": "string"},
                "next_reconciliation_id": _null(_uuid("The unsigned reconciliation the reopen wrote for the next version.")),
                "worksheet": _ref("ReconciliationWorksheet"),
                "match_groups": _arr(_ref("ReconciliationSignoffMatch")),
            },
            ["id", "reconciliation_id", "trust_account_id", "statement_on", "version", "signed_at", "signed_by", "signer_name", "balanced", "explanation",
             "report_file_id", "report_version_id", "reopened", "reopened_at", "reopened_by", "next_reconciliation_id", "worksheet", "match_groups"],
            "One signed version of a reconciliation with its frozen worksheet and match groups. The row is append-only; a reopen adds a row and this version stays readable.",
        ),
        "ReconciliationReopenResult": _obj(
            {"reopened": _ref("ReconciliationSignoff"), "reconciliation": _ref("TrustReconciliation")},
            ["reopened", "reconciliation"],
            "The signed version, now reopened, and the new unsigned reconciliation for the next version.",
        ),
        "BindingContractEvent": _obj(
            {"contract": {"type":"string", "minLength":1}, "event": {"type":"string", "minLength":1},
             "event_id": {"type":"string", "format":"uuid"}, "occurred_at": _dt(),
             "data": {"type":"object", "additionalProperties":True}},
            ["contract", "event", "event_id", "occurred_at", "data"],
            "Provider event. Every enabled consumer that declares the contract, holds approved contracts:call, and is linked to this provider gets the fields unchanged. contract must match the route, and event can't use a core event namespace. The core queues each event_id once per consumer.",
        ),
        "TargetedContractEvent": _obj(
            {"id":{"type":"string", "minLength":1}, "contract":{"type":"string", "minLength":1},
             "consumer_id":{"type":"string", "minLength":1}, "occurred_at":_dt(),
             "action":{"type":"string", "minLength":1}, "payload":{}},
            ["id", "contract", "consumer_id", "occurred_at", "action"],
            "The older targeted envelope, still accepted. It goes only to consumer_id. action starts with the contract prefix (document.generated for documents.generate.v1) and stays outside core event namespaces.",
        ),
        "ProcessorPaymentRecord": _obj(
            {"intent_id":{"type":"string", "pattern":"^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$"},
             "matter_id":_uuid(), "contact_id":_uuid()},
            ["intent_id", "contact_id"],
            "Records an approved operating receipt once, bound to the consuming module and to a matter it created (the contact must be a party on it), or to a contact it created when matter_id is omitted. There's no viewer and no provider call. Money fields are refused, and a repeat returns the same Payment.",
        ),
        "CalendarOccupancyBlock": _obj(
            {"starts_at":_dt(), "ends_at":_dt(), "all_day":{"type":"boolean"}}, ["starts_at", "ends_at", "all_day"],
            "Firm-wide occupancy for a service call under calendar:read. Each block is an event that overlaps the requested interval and carries only starts_at, ends_at, and all_day.",
        ),
        "CalendarBusyBlock": _obj(
            {"starts_at": _dt(), "ends_at": _dt(), "all_day": {"type": "boolean"}},
            ["starts_at", "ends_at", "all_day"],
            "Occupancy only. It carries no event, matter, attendee, or author ids or details.",
        ),
        "ProcessorPaymentWrite": _obj(
            {"intent_id": {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$"},
             "amount_cents": {"type": "integer", "minimum": 1}, "destination": {"const": "operating"},
             "payment_token": {"type": "string", "minLength": 1, "writeOnly": True}},
            ["intent_id", "amount_cents", "destination", "payment_token"],
            "processor.payment.v1 authorize request. payment_token is a token from the processor's hosted fields; raw card data is never accepted. Both modules need approved payments:write, and so does the consumer's bearer. The core stores only a digest.",
        ),
        "ProcessorPaymentRecover": _obj(
            {"intent_id": {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$"}}, ["intent_id"],
            "Recovers an earlier processor.payment.v1 intent. An ambiguous attempt is never authorized a second time.",
        ),
        "ProcessorPaymentResult": _obj(
            {"intent_id": {"type": "string"}, "status": _enum(["approved", "declined", "pending"]),
             "amount_cents": {"type": "integer", "minimum": 1}, "destination": {"const": "operating"},
             "reference_number": {"type": "string", "minLength": 1, "maxLength": 200, "pattern": "\\S"}, "decline_code": {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$"}},
            ["intent_id", "status", "amount_cents", "destination"],
            "approved requires reference_number. declined refuses it, and pending refuses both reference_number and decline_code. Every result must match the original intent, amount, and destination. Only approved lets paid intake go on. The broker writes no core matter, contact, or payment.",
        ),
        "CalendarVideo": _obj(
            {"requested":{"type":"boolean"}, "provider":_null({"type":"string", "pattern":"^[a-z][a-z0-9-]{0,40}[a-z0-9]$", "minLength":2, "maxLength":42}),
             "host_user_id":_null(_uuid()), "provider_meeting_id":_null({"type":"string", "maxLength":200})},
            ["requested"],
            "Video booking details. requested is required on create. provider follows the manifest module-id rule (2 to 42 lowercase slug characters). A new or changed host must be an active core user; a host left unchanged stays after deactivation. location holds the join link.",
        ),
        "CalendarVideoPatch": _obj(
            {"requested": _null({"type":"boolean"}),
             "provider":_null({"type":"string", "pattern":"^[a-z][a-z0-9-]{0,40}[a-z0-9]$", "minLength":2, "maxLength":42}),
             "host_user_id":_null(_uuid()), "provider_meeting_id":_null({"type":"string", "maxLength":200})},
            [],
            "PATCH merges the supplied fields into the current video object under a row lock. Omitted fields stay; null clears a field, and a null requested goes back to false. A null video clears the whole object. A patch on an event with no video starts from requested false and null fields. A new or changed host must be active; an unchanged deactivated host stays.",
        ),
        "CalendarEvent": _meta(
            {
                "title": {"type": "string"},
                "kind": _enum(["court_date", "client_meeting", "deadline", "block", "other"]),
                "starts_at": _dt(),
                "ends_at": _dt(),
                "all_day": {"type": "boolean"},
                "video": _null(_ref("CalendarVideo")),
                "matter_id": _null(_uuid()),
                "location": {"type": "string"},
                "travel_minutes": {"type": "integer", "minimum": 0},
                "notes": {"type": "string"},
                "attendee_user_ids": _arr(_uuid()),
                "origin": _enum(["togavsu", "external"], "togavsu for an event made in Togavsu. external for an event that came in from an outside calendar and isn't linked to a matter yet."),
                "external_owner_user_id": _null(_uuid("User whose own outside calendar the event came from. Null for a Togavsu event or one from the firm calendar.")),
                "external_busy_only": {"type": "boolean", "description": "True when the event came from a user's own outside calendar. Anyone but its owner reads it as Busy with no location or notes."},
                "included": _ref("Included"),
            },
            ["title", "kind", "starts_at", "ends_at", "all_day", "attendee_user_ids"],
            "A calendar event.",
        ),
        "CalendarEventWrite": _obj(
            {
                "title": {"type": "string", "minLength": 1},
                "kind": _enum(["court_date", "client_meeting", "deadline", "block", "other"]),
                "starts_at": _dt(),
                "ends_at": _dt(),
                "all_day": {"type": "boolean"},
                "video": _null(_ref("CalendarVideo")),
                "matter_id": _null(_uuid()),
                "location": {"type": "string"},
                "travel_minutes": {"type": "integer", "minimum": 0},
                "notes": {"type": "string"},
                "attendee_user_ids": _arr(_uuid()),
            },
            ["title", "kind", "starts_at", "ends_at"],
        ),
        "Deadline": _meta(
            {
                "matter_id": _uuid(),
                "title": {"type": "string"},
                "due_on": _date(),
                "responsible_user_id": _uuid(),
                "status": _enum(["open", "done", "waived"]),
                "reminder_offsets_days": _arr({"type": "integer"}),
                "done_by": _null(_uuid()),
                "done_at": _null(_dt()),
                "included": _ref("Included"),
            },
            ["matter_id", "title", "due_on", "responsible_user_id", "status", "reminder_offsets_days"],
            "A deadline. Reminders use the offsets, or the firm default when the list is empty on create.",
        ),
        "DeadlineWrite": _obj(
            {
                "matter_id": _uuid(),
                "title": {"type": "string", "minLength": 1},
                "due_on": _date(),
                "responsible_user_id": _uuid(),
                "status": _enum(["open", "done", "waived"]),
                "reminder_offsets_days": _arr({"type": "integer"}),
            },
            ["matter_id", "title", "due_on", "responsible_user_id"],
        ),
        "AvailableDatesRequest": _obj(
            {
                "user_id": _uuid("Attorney whose calendar is read."),
                "start_date": _date(),
                "end_date": _null(_date("Defaults to the configured number of months after start_date.")),
                "include_half_days": {"type": "boolean"},
                "matter_id": _null(_uuid()),
                "court": {"type": "string"},
                "caption": {"type": "string"},
                "party_labels": _obj({"left": {"type": "string"}, "right": {"type": "string"}}, ["left", "right"]),
                "left_party_name": {"type": "string"},
                "right_party_name": {"type": "string"},
                "case_number": {"type": "string"},
                "firm_side": _enum(["left", "right"]),
                "purpose": {"type": "string"},
                "coordinate_with": {"type": "string"},
                "title": {"type": "string"},
                "service_date": _null(_date()),
                "letter_recipient": {"type": "string"},
                "letter_address": {"type": "string"},
                "letter_re": {"type": "string"},
                "letter_salutation": {"type": "string"},
            },
            ["user_id", "start_date"],
            "Read-only available-dates request. It writes no calendar event.",
        ),
        "AvailableDatesResponse": _obj(
            {
                "dates": _arr(_obj({"date": _date(), "portion": _enum(["full", "morning", "afternoon"])}, ["date", "portion"])),
                "pleading": {"type": "string"},
                "letter": {"type": "string"},
            },
            ["dates", "pleading", "letter"],
            "Days with no court date, block, or all-day event. Half days appear only when requested.",
        ),
        "IcalFeed": _meta(
            {
                "owner_user_id": _null(_uuid("Null is the firm feed.")),
                "revoked": {"type": "boolean"},
            },
            ["revoked"],
            "An iCal feed. The secret URL is returned only from create.",
        ),
        "IcalFeedCreated": _obj({"feed": _ref("IcalFeed"), "url": {"type": "string"}}, ["feed", "url"]),
        "IcalFeedWrite": _obj({"owner_user_id": _null(_uuid())}, description="Null owner creates the firm feed. A user id creates that user's feed."),
        "CalendarAccount": _obj(
            {
                "id": _uuid(),
                "provider": _enum(["google", "microsoft"]),
                "label": {"type": "string"},
                "status": _enum(["not_tested", "ok", "error"], "Result of the last test or sync on this account."),
                "last_error": {"type": "string", "description": "The last provider error in plain words, or empty."},
                "service_account_email": {"type": "string", "description": "Google service account email to share calendars with. Empty for Microsoft."},
                "tenant_id": {"type": "string", "description": "Microsoft tenant id. Empty for Google."},
                "client_id": {"type": "string", "description": "Microsoft client id. Empty for Google."},
                "delegated_admin": {"type": "string", "description": "Google Workspace admin email for domain-wide delegation, or empty."},
                "secret_set": {"type": "boolean", "description": "True when a key or client secret is stored. The secret itself is never returned."},
                "created_at": _null(_dt()),
            },
            ["id", "provider", "label", "status", "last_error", "service_account_email", "tenant_id", "client_id", "delegated_admin", "secret_set", "created_at"],
            "A connected Google or Microsoft 365 account for calendar sync. It never contains the service account key or client secret.",
        ),
        "CalendarAccountWrite": _obj(
            {
                "provider": _enum(["google", "microsoft"]),
                "label": {"type": "string"},
                "secret": {"type": "string", "writeOnly": True, "description": "Google service account JSON key or Microsoft client secret. Stored sealed and never returned. Empty keeps the stored one."},
                "delegated_admin": {"type": "string", "description": "Google Workspace admin email for domain-wide delegation. Optional."},
                "tenant_id": {"type": "string", "description": "Microsoft tenant id."},
                "client_id": {"type": "string", "description": "Microsoft client id."},
            },
            ["provider"],
            "Connects the account for a provider, or changes the one already connected for it.",
        ),
        "CalendarAccountList": _obj({"data": _arr(_ref("CalendarAccount")), "page": _ref("Page")}, ["data", "page"], "Every CalendarAccount row the caller may see, in one page. page.next_cursor is always null."),
        "CalendarLink": _obj(
            {
                "id": _uuid(),
                "account_id": _uuid(),
                "owner_user_id": _null(_uuid("User whose calendar this is. Null is the firm calendar.")),
                "calendar_id": {"type": "string", "description": "The outside calendar id. Empty is the user's own primary calendar at their Togavsu email."},
                "last_sync_at": _null(_dt()),
                "last_error": {"type": "string", "description": "The last sync error in plain words, or empty."},
                "push_active": {"type": "boolean", "description": "True while the provider sends change notices for this calendar."},
                "push_expires_at": _null(_dt()),
                "failed_changes": {"type": "integer", "minimum": 0, "description": "Changes this calendar kept refusing until calendar.sync_retry_limit tries ran out, so they were marked failed. Other changes still go out. syncCalendarLink tries them again."},
                "created_at": _null(_dt()),
            },
            ["id", "account_id", "owner_user_id", "calendar_id", "last_sync_at", "last_error", "push_active", "push_expires_at", "failed_changes", "created_at"],
            "One outside calendar linked to the firm calendar or to a user.",
        ),
        "CalendarLinkWrite": _obj(
            {
                "account_id": _uuid(),
                "owner_user_id": _null(_uuid("User whose calendar this is. Null or omitted is the firm calendar.")),
                "calendar_id": {"type": "string", "description": "The outside calendar id. Empty uses the user's own primary calendar at their Togavsu email, which needs Google domain-wide delegation or Microsoft. A user who isn't an admin may give only a calendar of their own: their Togavsu email, a Microsoft calendar in their own mailbox, or one the provider names them the owner of."},
            },
            ["account_id"],
            "Links an outside calendar to the firm calendar or to a user.",
        ),
        "CalendarLinkList": _obj({"data": _arr(_ref("CalendarLink")), "page": _ref("Page")}, ["data", "page"], "Every CalendarLink row the caller may see, in one page. page.next_cursor is always null."),
        "CalendarSyncResult": _obj(
            {
                "added": {"type": "integer", "minimum": 0},
                "changed": {"type": "integer", "minimum": 0},
                "removed": {"type": "integer", "minimum": 0},
                "put_back": {"type": "integer", "minimum": 0, "description": "Protected events deleted outside and written back out."},
                "outside_window": {"type": "integer", "minimum": 0, "description": "Outside events skipped because they fall outside calendar.sync_window_days."},
                "sent": {"type": "integer", "minimum": 0},
                "unchanged": {"type": "integer", "minimum": 0},
            },
            ["added", "changed", "removed", "put_back", "outside_window", "sent", "unchanged"],
            "Counts from one sync of a linked calendar.",
        ),
        "CalendarLinkTestResult": _obj(
            {"ok": {"type": "boolean"}, "message": {"type": "string", "description": "What happened, in plain words."}},
            ["ok", "message"],
            "Result of reading one event and writing and deleting one test event.",
        ),
        "CalendarEventLinkMatter": _obj(
            {
                "matter_id": _uuid(),
                "kind": _enum(["court_date", "client_meeting", "deadline", "block", "other"]),
            },
            ["matter_id", "kind"],
            "Links an outside event to a matter and gives it a kind.",
        ),
        "DeletedCalendarEvent": _obj(
            {
                "calendar_event_id": _uuid(),
                "title": {"type": "string"},
                "kind": _enum(["court_date", "client_meeting", "deadline", "block", "other"]),
                "matter_id": _null(_uuid()),
                "starts_at": _dt(),
                "ends_at": _dt(),
                "all_day": {"type": "boolean"},
                "summary": {"type": "string", "description": "Who deleted it and where, in plain words."},
                "deleted_at": _dt(),
            },
            ["calendar_event_id", "title", "kind", "matter_id", "starts_at", "ends_at", "all_day", "summary", "deleted_at"],
            "An event deleted in an outside calendar that the caller may restore.",
        ),
        "DeletedCalendarEventList": _obj({"data": _arr(_ref("DeletedCalendarEvent")), "page": _ref("Page")}, ["data", "page"], "Every DeletedCalendarEvent row the caller may see, in one page. page.next_cursor is always null."),
        "File": _meta(
            {
                "name": {"type": "string", "description": "The file's only name. The extension is part of the name."},
                "extension": {"type": "string"},
                "matter_id": _null(_uuid()),
                "contact_id": _null(_uuid()),
                "folder_id": _null(_uuid()),
                "category_id": _null(_uuid()),
                "document_type_id": _null({"type": "string", "description": "Key of the document type staff set, from listDocumentType. Null when none is set. Imported source text stays in import_metadata.document_type."}),
                "status": _null(_FILE_STATUS),
                "origin": _enum(["firm", "received"]),
                "financial_classification": _null(
                    _enum(
                        ["receipt", "invoice_pdf"],
                        "Set by the core. receipt is an expense receipt. invoice_pdf is a stored invoice PDF. Every other file leaves this null. A caller can't set it.",
                    )
                ),
                "attorney_only": {"type": "boolean"},
                "shared_with_client": {"type": "boolean"},
                "library": {
                    "type": "boolean",
                    "description": "Firm library file. When true, matter_id and contact_id are null. Firm roles only; Doc Tender doesn't process it.",
                },
                "record": {
                    "type": "boolean",
                    "description": "Kept as a record. Set only when the file is published and never cleared. A record's content never changes: a new version, a restored version, trash, purge and a move to another matter are refused for every caller, admins included. Its name, folder, status and sharing can still change.",
                },
                "source": {"type": "string"},
                "arrived_as": {"type": "string", "description": "Name the file arrived with. Kept for audit and page order. Not the display name."},
                "locked_fields": _arr(_enum(["name", "category", "matter", "grouping"])),
                "summary": _readable_text("Hover summary from the published Doc Tender result. Omitted when that result doesn't exist yet. Attorney-only text is {\"redacted\": true}."),
                "current_version_id": _null(_uuid()),
                "trashed_at": _null(_dt()),
                "trashed_by": _null(_uuid()),
                "warnings": _arr(_obj({"code": {"type": "string"}, "detail": {"type": "string"}}, ["code", "detail"])),
                "import_metadata": _ref("FileImportMetadata"),
                "doc_tender_labels": _ref("DocTenderLabels"),
                "included": _ref("Included"),
            },
            ["name", "extension", "origin", "attorney_only", "shared_with_client", "library", "record", "source", "locked_fields", "warnings"],
            "A core file record. Bytes live on a storage backend under an opaque key that this API doesn't return. financial_classification is server-owned: an expense receipt or a stored invoice PDF. Write requests can't set it. library is a firm-shared file with no matter or contact.",
        ),
        "FileImportMetadata": _obj(
            {
                "source_date": _null({"type": "string", "description": "Original source document date (YYYY-MM-DD or RFC3339 timestamp). Null when missing rather than fabricated."}),
                "category_id": _null({"type": "string", "description": "Category key retained from the import. Null when missing."}),
                "document_type": _null({"type": "string", "description": "Original source document type text. Null when missing."}),
                "summary": _null({"type": "string", "description": "Original source summary text. Null when missing."}),
                "source_status": _enum(["available", "unavailable"], "Explicit source availability recorded at import time."),
                "source_unavailable_reason": _null({"type": "string", "description": "Explicit reason recorded when source_status is unavailable."}),
                "missing_fields": _arr(_enum(["source_date", "category_id", "document_type", "summary"]), "Historical file metadata fields missing in the import rather than fabricated."),
            },
            ["source_date", "category_id", "document_type", "summary", "source_status", "source_unavailable_reason", "missing_fields"],
            "Historical import metadata preserved alongside the native immutable file and version. Omitted on ordinary files and client reads.",
        ),
        "FileRename": _obj({"name": {"type": "string", "minLength": 1}}, ["name"], "The extension stays. Each rename goes into the file's history."),
        "FileMove": _obj({"folder_id": _null(_uuid())}, ["folder_id"], "Moves the record between folders. Bytes stay where they are."),
        "FileStatusWrite": _obj({"status": _FILE_STATUS}, ["status"], "Mark draft, final, executed, filed, or received. Doc Tender never sets status."),
        "FileTrash": _obj({}, description="Moves the file to the trash. It stays listed and restorable."),
        "FilePurge": _obj({"confirm_name": {"type": "string", "minLength": 1}}, ["confirm_name"], "Admin only. The typed name must match. The audit row remains."),
        "FileVersion": _meta(
            {
                "file_id": _uuid(),
                "number": {"type": "integer", "minimum": 1},
                "storage_backend_id": _uuid(),
                "size_bytes": {"type": "integer", "minimum": 0},
                "sha256": {"type": "string", "pattern": "^[a-f0-9]{64}$"},
                "media_type": {"type": "string"},
                "saved_by": _uuid(),
                "how": _VERSION_HOW,
                "note": {"type": "string"},
                "quarantined": {"type": "boolean"},
                "included": _ref("Included"),
            },
            ["file_id", "number", "storage_backend_id", "size_bytes", "sha256", "media_type", "saved_by", "how", "quarantined"],
            "An immutable file version. The storage key isn't in the API.",
            mutable=False,
        ),
        "FileGrantView": _obj(
            {
                "name": {"type": "string"},
                "extension": {"type": "string"},
            },
            ["name", "extension"],
            "Complete file metadata for a file.version_created task grant. origin, created_by, and every other file field are absent.",
        ),
        "FileVersionGrantView": _obj(
            {
                "media_type": {"type": "string"},
                "size_bytes": {"type": "integer", "minimum": 0},
                "sha256": {"type": "string", "pattern": "^[a-f0-9]{64}$"},
                "quarantined": {"type": "boolean"},
            },
            ["media_type", "size_bytes", "sha256", "quarantined"],
            "Complete version metadata for a file.version_created task grant. storage_backend_id, saved_by, and created_by are absent.",
        ),
        "FileVersionGrantPage": _obj(
            {
                "projection": {"const": "grant"},
                "data": _arr(_ref("FileVersionGrantView")),
                "page": _ref("Page"),
            },
            ["projection", "data", "page"],
            "One page of grant version projections. projection is grant, so an empty page can't pass as a FileVersion page.",
        ),
        "FileRendition": _meta(
            {
                "file_version_id": _uuid(),
                "kind": _enum(["markdown", "pdf_preview", "grouped_pdf"]),
                "number": {"type": "integer", "minimum": 1},
                "size_bytes": {"type": "integer", "minimum": 0},
                "sha256": {"type": "string", "pattern": "^[a-f0-9]{64}$"},
                "made_by": {"type": "string"},
            },
            ["file_version_id", "kind", "number", "size_bytes", "sha256", "made_by"],
            "A rendition. Markdown copies are kept. Reprocessing adds a version and never overwrites one.",
            mutable=False,
        ),
        "FileUploadUserOwner": _obj(
            {"owner_kind": {"const": "user"}, "owner_user_id": _uuid("The signed-in user who started the upload.")},
            ["owner_kind", "owner_user_id"],
            "Interactive or client upload. The server sets the user. The client can't name another user.",
        ),
        "FileUploadModuleOwner": _obj(
            {"owner_kind": {"const": "module"}, "owner_module_id": _module_id("The installed module that owns this upload.")},
            ["owner_kind", "owner_module_id"],
            "Background upload. The installed module owns it, and no user id stands in for the module.",
        ),
        "FileUpload": _obj(
            {
                "id": _uuid(),
                "owner": {"oneOf": [_ref("FileUploadUserOwner"), _ref("FileUploadModuleOwner")]},
                "chunk_size_bytes": {"type": "integer", "minimum": 1},
                "next_offset": {"type": "integer", "minimum": 0, "description": "Byte offset of the next chunk after a dropped connection."},
                "size_bytes": {"type": "integer", "minimum": 0},
                "expires_at": _dt(),
                "status": _enum(["receiving", "staged", "published", "expired"]),
            },
            ["id", "owner", "chunk_size_bytes", "next_offset", "size_bytes", "expires_at", "status"],
            "A resumable upload. owner is a user or a module; an upload with neither is invalid. Chunk size is files.upload_chunk_bytes, 8 MiB (8,388,608 bytes) by default. status staged means the bytes are stored and no file record exists yet.",
        ),
        "FileUploadWrite": _obj(
            {
                "file_name": {"type": "string", "minLength": 1},
                "matter_id": _null(_uuid()),
                "contact_id": _null(_uuid()),
                "media_type": {"type": "string"},
                "size_bytes": {"type": "integer", "minimum": 0},
                "sha256": {"type": "string", "pattern": "^[a-f0-9]{64}$"},
                "library": {
                    "type": "boolean",
                    "description": "When true, matter_id and contact_id must be null. Creates a firm library file on publish.",
                },
            },
            ["file_name", "size_bytes"],
            "Starts an upload. size_bytes above files.max_upload_bytes is payload_too_large. library true requires matter_id and contact_id null.",
        ),
        "FileBulkItem": _obj(
            {
                "upload_id": _uuid(),
                "matter_id": _null(_uuid()),
                "contact_id": _null(_uuid()),
                "name": {"type": "string"},
                "status": _enum(["draft", "final", "executed", "filed", "received"]),
                "on_behalf_of_user_id": _uuid("Optional file author: an active staff member, attorney, or admin with write access to the file's matter or contact and its attorney_only flag, library files included. The caller's access is checked first, so a target the caller can't reach returns not_found whatever author is named. After that, every author failure returns the same validation error. The audit row still names the module and source service."),
                "attorney_only": {"type": "boolean"},
                "shared_with_client": {"type": "boolean"},
                "library": {
                    "type": "boolean",
                    "description": "When true, matter_id and contact_id must be null. Publishes a firm library file.",
                },
                "record": {
                    "type": "boolean",
                    "description": "When true, the new file is kept as a record: its content can never be replaced, and nobody, admins included, can trash, purge or move it to another matter. Only this publish can set it, and nothing clears it. Use it for received messages filed in full. A client portal user can't set it: a client publish with record true is refused with 403.",
                },
                "category_id": _null({"type": "string", "minLength": 1, "description": "Optional doc_categories key for historical file imports only (requires imported true or another import metadata field). Assigns and locks the imported category on publish and preserves it in import_metadata. Ordinary publication refuses category_id; use UpdateMetadata for ordinary files. Client portal users cannot set it."}),
                "imported": {
                    "type": "boolean",
                    "description": "Marks an authorized staged historical file import. Preserves source_date, category_id, document_type, summary, and source availability alongside the native immutable file, version, and audit provenance. Client portal users cannot set it.",
                },
                "source_date": _null({"type": "string", "description": "Original source document date (YYYY-MM-DD or RFC3339 timestamp). Omitted values on imported files are reported missing rather than fabricated."}),
                "document_type": _null({"type": "string", "description": "Original source document type text."}),
                "summary": _null({"type": "string", "description": "Original source summary text."}),
                "source_status": _enum(["available", "unavailable"], "Explicit source availability for imported files. Defaults to available when imported; unavailable requires source_unavailable_reason."),
                "source_unavailable_reason": _null({"type": "string", "description": "Required when source_status is unavailable."}),
            },
            ["upload_id"],
            "Publishes one staged upload. upload_id is unique in the batch. A repeated id rejects the batch. Publishing an upload that already has a file replays that file and emits no new version event. library true requires matter_id and contact_id null.",
        ),
        "FileVersionWrite": _obj(
            {
                "upload_id": _uuid(),
                "matter_id": _null(_uuid()),
                "contact_id": _null(_uuid()),
                "name": {"type": "string"},
                "status": _enum(["draft", "final", "executed", "filed", "received"]),
                "on_behalf_of_user_id": _uuid("Optional file author."),
                "attorney_only": {"type": "boolean"},
                "shared_with_client": {"type": "boolean"},
                "library": {"type": "boolean"},
                "record": {"type": "boolean"},
            },
            ["upload_id"],
            "Attaches one staged upload as a new version on an existing file. Historical file-creation import metadata fields are not accepted here.",
        ),
        "BackgroundFileGrantRequest": {
            "description": "Matter publication names one authorized matter. Unassigned ingestion names no matter. The body can't name a module id, a role, or an expiry.",
            "oneOf": [
                _obj(
                    {
                        "assignment": {"const": "matter"},
                        "matter_id": _uuid("The matter the service principal can already access."),
                        "source": _enum(["email", "zoom", "importer", "drop_folder"]),
                    },
                    ["assignment", "matter_id", "source"],
                ),
                _obj(
                    {
                        "assignment": {"const": "unassigned"},
                        "source": _enum(["email", "zoom", "importer", "drop_folder"]),
                        "contact_id": _null(_uuid("Optional contact this module is already authorized for.")),
                        "queue": {"type": "string", "minLength": 1, "description": "Optional review queue key owned by this module."},
                    },
                    ["assignment", "source"],
                ),
            ],
        },
        "BackgroundFileAuthorization": {
            "description": "Pre-upload grant the core issues. A matter grant names one matter. An unassigned grant creates files with no matter and can't assign one. It carries no admin rights.",
            "oneOf": [
                _obj(
                    {
                        "module_id": _module_id(),
                        "assignment": {"const": "matter"},
                        "matter_id": _uuid(),
                        "source": _enum(["email", "zoom", "importer", "drop_folder"]),
                        "allowed_operations": _arr({"type": "string"}),
                        "expires_at": _dt("Calls under the grant after this time are refused as forbidden."),
                        "revoked": {"type": "boolean"},
                        "expired": {"type": "boolean"},
                        "issued_by": {"const": "core"},
                        "upload_ids": _arr(_uuid(), "Uploads created under this grant. Empty until the first createFileUpload."),
                        "tenant_id": {"type": "string", "minLength": 1},
                    },
                    ["module_id", "assignment", "matter_id", "source", "allowed_operations", "expires_at", "revoked", "expired", "issued_by", "upload_ids", "tenant_id"],
                ),
                _obj(
                    {
                        "module_id": _module_id(),
                        "assignment": {"const": "unassigned"},
                        "matter_id": {"type": "null"},
                        "source": _enum(["email", "zoom", "importer", "drop_folder"]),
                        "allowed_operations": _arr({"type": "string"}),
                        "expires_at": _dt(),
                        "revoked": {"type": "boolean"},
                        "expired": {"type": "boolean"},
                        "issued_by": {"const": "core"},
                        "upload_ids": _arr(_uuid()),
                        "tenant_id": {"type": "string", "minLength": 1},
                        "contact_id": _null(_uuid()),
                        "queue": {"type": "string"},
                    },
                    ["module_id", "assignment", "matter_id", "source", "allowed_operations", "expires_at", "revoked", "expired", "issued_by", "upload_ids", "tenant_id"],
                ),
            ],
        },
        "FileMetadataWrite": _obj(
            {
                "attorney_only": {"type": "boolean"},
                "shared_with_client": {"type": "boolean"},
                "category_id": _null(_uuid()),
                "document_type_id": _null({"type": "string", "description": "Key of an active document type from listDocumentType. An empty string clears it; null leaves it alone."}),
                "matter_id": _null(_uuid()),
                "contact_id": _null(_uuid()),
            },
            description="Metadata a person may edit without a new file version. Doc Tender still can't replace a person-locked name, category, matter, or grouping. Change the name with renameFile and the folder with moveFile.",
        ),
        "FileLink": _meta(
            {
                "from_file_id": _uuid(),
                "to_file_id": _uuid(),
                "relationship": _enum(["conversion_of", "grouped_photo_source", "attachment"]),
            },
            ["from_file_id", "to_file_id", "relationship"],
            "A typed link. conversion_of: to_file was converted from from_file. grouped_photo_source: from_file is a photo in the grouped to_file. attachment: to_file is attached to from_file. A caller who can't read both files doesn't get the link. The relationship never changes after create.",
            mutable=False,
        ),
        "FileLinkWrite": _obj(
            {
                "to_file_id": _uuid(),
                "relationship": {"const": "attachment"},
            },
            ["to_file_id", "relationship"],
            "Creates an attachment link only. conversion_of and grouped_photo_source are produced by conversion and Doc Tender and are rejected here.",
        ),
        "ConversionResult": _obj(
            {"file": _ref("File"), "link": _ref("FileLink")},
            ["file", "link"],
            "The new file and the conversion_of link back to the source.",
        ),
        "FileHistoryEntry": _obj(
            {
                "at": _dt(),
                "actor_id": _null(_uuid()),
                "actor_kind": _enum(["staff", "client", "agent", "module", "system"]),
                "kind": _enum(["field_edit", "version_save"]),
                "field": {"type": "string"},
                "old_value": _readable_text("Previous value. Attorney-only text is {\"redacted\": true}."),
                "new_value": _readable_text("New value. Attorney-only text is {\"redacted\": true}."),
                "version_id": _null(_uuid("Set when kind is version_save.")),
            },
            ["at", "actor_kind", "kind"],
            "One file history row: a field edit or a version save. Visible to anyone who can read the file.",
        ),
        "FileArchiveEntry": {
            "description": (
                "One zip member. Set exactly one of version_id or rendition_id. path is relative and /-separated, at most 255 bytes, "
                "with no leading /, no backslash, no . or .. segment, and no control character. Paths must be unique, ignoring case."
            ),
            "oneOf": [
                _obj(
                    {
                        "file_id": _uuid(),
                        "version_id": _uuid(),
                        "path": {
                            "type": "string",
                            "minLength": 1,
                            "maxLength": 255,
                            "description": "Relative zip member path.",
                        },
                    },
                    ["file_id", "version_id", "path"],
                    "A file version written at path.",
                ),
                _obj(
                    {
                        "file_id": _uuid(),
                        "rendition_id": _uuid(),
                        "path": {
                            "type": "string",
                            "minLength": 1,
                            "maxLength": 255,
                            "description": "Relative zip member path.",
                        },
                    },
                    ["file_id", "rendition_id", "path"],
                    "A file rendition written at path.",
                ),
            ],
        },
        "FileArchiveRequest": {
            "description": (
                "Set exactly one of file_ids, folder_id, or entries. confirm_quarantine defaults to false. "
                "A quarantined version without confirmation returns quarantine_confirmation_required and no zip. "
                "Credentials are checked once, at the start; the zip finishes streaming even if the token expires midway."
            ),
            "oneOf": [
                _obj(
                    {
                        "file_ids": {"type": "array", "minItems": 1, "items": _uuid()},
                        "confirm_quarantine": {
                            "type": "boolean",
                            "description": "Must be true when any selected version is quarantined.",
                        },
                    },
                    ["file_ids"],
                    "Current versions of the named files.",
                ),
                _obj(
                    {
                        "folder_id": _uuid(),
                        "confirm_quarantine": {
                            "type": "boolean",
                            "description": "Must be true when any selected version is quarantined.",
                        },
                    },
                    ["folder_id"],
                    "Current versions of every file the caller may see in the folder.",
                ),
                _obj(
                    {
                        "entries": {
                            "type": "array",
                            "minItems": 1,
                            "items": _ref("FileArchiveEntry"),
                        },
                        "confirm_quarantine": {
                            "type": "boolean",
                            "description": "Must be true when any selected version is quarantined.",
                        },
                    },
                    ["entries"],
                    "Named version or rendition members.",
                ),
            ],
        },
        "QuarantineWrite": _obj({"quarantined": {"type": "boolean"}}, ["quarantined"], "A malware-scanning module sets the flag. The version stays visible."),
        "EditLock": _obj(
            {"file_id": _uuid(), "user_id": _uuid(), "since": _dt(), "renewed_at": _dt()},
            ["file_id", "user_id", "since", "renewed_at"],
            "The lock lapses after editor.lock_timeout without a renewal, 5 minutes by default.",
        ),
        "Folder": _meta(
            {"matter_id": _uuid(), "name": {"type": "string"}, "sort_order": {"type": "integer"}},
            ["matter_id", "name", "sort_order"],
            "A folder record. Moving a file between folders doesn't move bytes.",
        ),
        "FolderWrite": _obj({"matter_id": _uuid(), "name": {"type": "string", "minLength": 1}, "sort_order": {"type": "integer"}}, ["matter_id", "name"]),
        "StorageBackend": _meta(
            {
                "kind": _enum(["local_disk", "network_path", "s3", "dropbox"]),
                "name": {"type": "string"},
                "encryption": {"type": "boolean"},
                "default": {"type": "boolean"},
                "health": _enum(["unknown", "ok", "failed"]),
                "backed_up": {"type": "boolean"},
                "drop_folder": {"type": "boolean"},
                "settings": _obj(
                    {
                        **{key: {"type": "string"} for key in (
                            "path", "drop_path", "endpoint", "region", "bucket", "prefix",
                            "access_key", "api_base", "content_base",
                        )},
                        "secrets_set": {"type": "boolean"},
                    },
                    description="Public settings for this backend. Secret values are never returned.",
                ),
            },
            ["kind", "name", "encryption", "default", "health", "backed_up", "drop_folder"],
            "Storage adapter settings. Secrets are write-only. S3 and Dropbox encryption can't be turned off.",
        ),
        "StorageBackendWrite": _obj(
            {
                "kind": _enum(["local_disk", "network_path", "s3", "dropbox"]),
                "name": {"type": "string", "minLength": 1},
                "encryption": {"type": "boolean"},
                "default": {"type": "boolean"},
                "backed_up": {"type": "boolean"},
                "drop_folder": {"type": "boolean"},
                "settings": {"type": "object", "additionalProperties": True, "description": "Backend settings. Secret fields are stored encrypted and aren't returned."},
            },
            ["kind", "name"],
        ),
        "StorageMove": _meta(
            {
                "from_backend_id": _uuid(),
                "to_backend_id": _uuid(),
                "scope": _enum(["all", "matter"]),
                "matter_id": _null(_uuid()),
                "status": _enum(["running", "stopped", "checking", "awaiting_confirmation", "completed", "failed"]),
                "progress_done": {"type": "integer", "minimum": 0},
                "progress_total": {"type": "integer", "minimum": 0},
                "confirmed_by": _null(_uuid()),
            },
            ["from_backend_id", "to_backend_id", "scope", "status", "progress_done", "progress_total"],
            "A backend move. Old copies are deleted only after confirmation.",
        ),
        "StorageMoveWrite": _obj(
            {
                "from_backend_id": _uuid(),
                "to_backend_id": _uuid(),
                "scope": _enum(["all", "matter"]),
                "matter_id": _null(_uuid()),
            },
            ["from_backend_id", "to_backend_id", "scope"],
        ),
        "CourtProfile": _meta(
            {
                "name": {"type": "string"},
                "verified": {"type": "boolean"},
                "verified_by": _null(_uuid()),
                "verified_at": _null(_dt()),
                "body": {"type": "object", "additionalProperties": True, "description": "LawCraft court profile JSON, stored whole."},
            },
            ["name", "verified", "body"],
            "A firm court profile. An agent-made profile stays unverified until a person approves it.",
        ),
        "CourtProfileWrite": _obj(
            {"name": {"type": "string", "minLength": 1}, "body": {"type": "object", "additionalProperties": True}},
            ["name", "body"],
        ),
        "EditorInfo": _obj(
            {
                "commit": {"type": "string", "const": "6cf372f75e1fcd95bf190b72827eb41bd2ab4f90"},
                "source": {"type": "string", "const": "CharitonMedia/LawCraft"},
                "read_only": {"type": "boolean", "const": True},
            },
            ["commit", "source", "read_only"],
            "The LawCraft commit this build pins. No setting changes it.",
        ),
        "EditorCommand": _obj(
            {
                "id": {"type": "string"},
                "title": {"type": "string"},
                "parameters_schema": {"type": "object", "additionalProperties": True},
            },
            ["id", "title", "parameters_schema"],
            "An allowed headless command. Filesystem and network commands are absent from this list.",
        ),
        "EditorRun": _obj(
            {
                "commands": _arr(_obj({"id": {"type": "string"}, "parameters": {"type": "object", "additionalProperties": True}}, ["id"])),
                "save_as": _enum(["version", "new_file"]),
                "file_name": {"type": "string"},
            },
            ["commands", "save_as"],
            "Runs allowed commands on the current version. A filesystem or network command is command_refused.",
        ),
        "EditorRunResult": _obj(
            {"file": _ref("File"), "version": _ref("FileVersion")},
            ["file", "version"],
        ),
        "Conversion": _obj(
            {"format": _enum(["pdf", "docx", "odt", "rtf", "html", "markdown", "text"])},
            ["format"],
            "Makes a new file in the requested format, linked to its source.",
        ),
        "PleadingCreate": _obj(
            {
                "type": _enum(["motion", "notice", "answer", "petition"]),
                "title": {"type": "string", "minLength": 1},
            },
            ["type", "title"],
            "New pleading on a matter: the kind of pleading and its title.",
        ),
        "DocTenderJob": _meta(
            {
                "file_version_id": _uuid(),
                "stage": {"type": "string"},
                "status": _enum(
                    [
                        "queued",
                        "running",
                        "published",
                        "exception",
                        "not_processed_matter_closed",
                        "not_processed_library",
                        "held_for_provider",
                        "held_for_ai_setup",
                    ]
                ),
                "attempts": {"type": "integer", "minimum": 0},
                "next_attempt_at": _null(_dt()),
                "last_error": {"type": "string"},
            },
            ["file_version_id", "stage", "status", "attempts"],
            "A Doc Tender job. A closed matter is stored as not_processed_matter_closed and makes no model call. Library files are not_processed_library and never queued. Published labels come from getDocTenderResult.",
            mutable=False,
        ),
        "DocTenderException": _meta(
            {
                "file_id": _uuid(),
                "kind": _enum(["low_confidence", "check_disagreement", "unmatched_matter", "extraction_failed", "password_protected", "damaged", "unsupported_format", "provider_down", "label_failed", "category_failed"]),
                "detail": {"type": "string"},
                "best_answer": {"type": "object", "additionalProperties": True},
                "status": _enum(["open", "resolved"]),
                "resolved_by": _null(_uuid()),
                "resolved_at": _null(_dt()),
                "resolution": {"type": "string"},
            },
            ["file_id", "kind", "detail", "status"],
            "A review-queue item. The file stays listed and downloadable.",
        ),
        "DocTenderResolve": _obj(
            {
                "action": _enum(["accept", "correct", "assign_matter", "retry", "keep"]),
                "name": {"type": "string"},
                "category_id": _null(_uuid()),
                "matter_id": _null(_uuid()),
                "grouping": {"type": "string"},
                "note": {"type": "string"},
            },
            ["action"],
            "A person resolving an exception locks name, category, matter, or grouping when they set one. Doc Tender doesn't change a locked field later.",
        ),
        "Citation": {
            "description": "Where the field was read. At least one of page or timestamp is non-null.",
            "oneOf": [
                _obj(
                    {"page": {"type": "integer", "minimum": 1}, "timestamp": {"type": "null"}},
                    ["page"],
                    "Page only.",
                ),
                _obj(
                    {"page": {"type": "null"}, "timestamp": {"type": "string", "minLength": 1}},
                    ["timestamp"],
                    "Timestamp only.",
                ),
                _obj(
                    {
                        "page": {"type": "integer", "minimum": 1},
                        "timestamp": {"type": "string", "minLength": 1},
                    },
                    ["page", "timestamp"],
                    "Page and timestamp.",
                ),
            ],
        },
        "CitedField": _obj(
            {
                "name": {"type": "string"},
                "value": {"type": "string"},
                "confidence": {"type": "number", "minimum": 0, "maximum": 1},
                "citation": _ref("Citation"),
            },
            ["name", "value", "confidence", "citation"],
            "One critical field from labeling, with its confidence and citation.",
        ),
        "DocTenderResult": _obj(
            {
                "id": _uuid("The doc_tender_results row id. A module extension table keys to it."),
                "file_id": _uuid(),
                "file_version_id": _uuid(),
                "summary": _readable_text(),
                "name_parts": _obj(
                    {"what_it_is": {"type": "string"}, "doc_date": _null(_date())},
                    ["what_it_is"],
                ),
                "category_id": _null(_uuid()),
                "category_source": _enum(["model", "model_agreement", "person"]),
                "fields": _arr(_ref("CitedField")),
                "matter_id": _null(_uuid()),
                "markdown_rendition_id": _null(_uuid()),
                "labels": _ref("DocTenderLabels"),
            },
            ["id", "file_id", "file_version_id", "summary", "name_parts", "fields"],
            "Published Doc Tender labels for one file version. fields are the cited critical values.",
        ),
        "DocTenderLabels": _obj(
            {
                "status": {"type": "string", "description": "draft, approved, final, or filed. This is what the document says, not the file's status."},
                "provenance": {"type": "string", "description": "client_upload, court, opposing_counsel, government_agency, firm_generated, third_party, or unknown."},
                "parties": _arr({"type": "string"}),
                "doc_type": {"type": "string", "description": "Doc Tender's own wording for the document's type. Staff set document_type_id separately."},
                "discovery": _null(
                    _obj(
                        {"role": {"type": "string"}, "phase": {"type": "string"}, "kind": {"type": "string"}},
                        ["role", "phase", "kind"],
                    )
                ),
            },
            ["status", "provenance", "parties", "doc_type", "discovery"],
            "What Doc Tender's published label says about the document beyond its name, summary, and category. An empty string means the label didn't say. On a file, these are on getFile, listFile, and updateFileMetadata for firm staff once Doc Tender has published the file. A token without doc_tender:read doesn't get them.",
        ),
        "DocTenderFileStatus": _obj(
            {
                "status": {"type": "string", "description": "The newest job's status, or empty when no job has run. A library file reports not_processed_library with no job."},
                "label": {"type": "string"},
                "flags": _arr(
                    _obj(
                        {"kind": {"type": "string"}, "label": {"type": "string"}, "detail": {"type": "string"}},
                        ["kind", "label", "detail"],
                        "An open or kept review item on the file.",
                    )
                ),
            },
            ["status", "label", "flags"],
            "A file's Doc Tender state as the caller sees the file. Library files are not_processed_library.",
        ),
        "DocTenderModelChoices": {
            "type": "object",
            "description": "Model choices keyed by Doc Tender task: ocr, photo_description, photo_grouping, transcription, labeling, categorizing.",
            "additionalProperties": _arr({"type": "string"}),
        },
        "DocCategory": _meta(
            {
                "key": {"type": "string"},
                "description": {"type": "string"},
                "tier": _enum(["high", "standard"]),
                "folder_name": {"type": "string"},
                "active": {"type": "boolean"},
            },
            ["key", "description", "tier", "folder_name", "active"],
            "A Doc Tender category. Retiring sets active false and leaves the category on files that have it.",
        ),
        "DocCategoryWrite": _obj(
            {
                "key": {"type": "string", "minLength": 1},
                "description": {"type": "string"},
                "tier": _enum(["high", "standard"]),
                "folder_name": {"type": "string", "minLength": 1},
                "active": {"type": "boolean"},
            },
            ["key", "description", "tier", "folder_name"],
        ),
        "DocumentType": _meta(
            {
                "key": {"type": "string"},
                "description": {"type": "string"},
                "active": {"type": "boolean"},
            },
            ["key", "description", "active"],
            "A document type from the firm's own list, which staff set on files. Retiring sets active false and leaves the type on files that have it. A key files use can't be renamed.",
        ),
        "DocumentTypeWrite": _obj(
            {
                "key": {"type": "string", "minLength": 1, "description": "Lowercase letters, digits, and underscores."},
                "description": {"type": "string", "minLength": 1},
                "active": {"type": "boolean"},
            },
            ["key", "description"],
        ),
        "NamingPattern": _obj(
            {
                "pattern": {"type": "string", "minLength": 1},
                "allowed_tokens": _arr({"type": "string"}),
            },
            ["pattern", "allowed_tokens"],
            "The naming pattern setting. Allowed tokens are clientlast, clientfirst, matter#, mattername, what-it-is, doc-date, received-date, and category. A status token is refused.",
        ),
        "User": _meta(
            {
                "name": {"type": "string"},
                "email": {"type": "string", "format": "email"},
                "phone": {"type": "string"},
                "initials": {"type": "string"},
                "roles": _arr(_ROLE),
                "active": {"type": "boolean"},
                "default_hourly_rate_cents": _null(_cents()),
                "bar_number": {"type": "string"},
                "bar_state": {"type": "string"},
                "linked_contact_id": _null(_uuid()),
                "profile_file_id": _null(_uuid()),
                "access_ended_matters": {
                    "type": "integer",
                    "minimum": 0,
                    "description": "For a client on getMe: closed matters where the access window has ended. Absent for other roles.",
                },
                "included": _ref("Included"),
            },
            ["name", "email", "roles", "active"],
            "A user. Password, TOTP secret, and recovery codes aren't on this object.",
        ),
        "UserCreate": _obj(
            {
                "name": {"type": "string", "minLength": 1},
                "email": {"type": "string", "format": "email"},
                "phone": {"type": "string"},
                "roles": _arr(_ROLE),
                "password": {"type": "string", "minLength": 12},
                "default_hourly_rate_cents": _null(_cents()),
                "bar_number": {"type": "string"},
                "bar_state": {"type": "string"},
                "linked_contact_id": _null(_uuid()),
            },
            ["name", "email", "roles", "password"],
        ),
        "UserWrite": _obj(
            {
                "name": {"type": "string"},
                "email": {"type": "string", "format": "email"},
                "phone": {"type": "string"},
                "roles": _arr(_ROLE),
                "default_hourly_rate_cents": _null(_cents()),
                "bar_number": {"type": "string"},
                "bar_state": {"type": "string"},
                "linked_contact_id": _null(_uuid()),
                "initials": {"type": "string"},
            },
            description="Admin edits to a user. Self-service profile edits use MeProfileWrite.",
        ),
        "MeProfileWrite": _obj(
            {
                "name": {"type": "string"},
                "phone": {"type": "string"},
                "initials": {"type": "string"},
                "profile_file_id": _null(_uuid("Profile picture file record.")),
            },
            description="Fields the signed-in user may change on PATCH /api/v1/me. roles, email, and linked_contact_id are absent. Email changes use requestEmailChange and confirmEmailChange.",
        ),
        "MailingAddress": _obj(
            {
                "line1": {"type": "string"},
                "line2": {"type": "string"},
                "city": {"type": "string"},
                "region": {"type": "string"},
                "postal_code": {"type": "string"},
                "country": {"type": "string"},
            },
            ["line1", "city", "region", "postal_code", "country"],
            "Postal mailing address fields for the client's linked contact.",
        ),
        "MeContact": _obj(
            {
                "contact_id": _uuid("Linked contact id."),
                "email": _null({"type": "string", "format": "email"}),
                "phone": _null({"type": "string", "pattern": "^\\+[1-9]\\d{1,14}$", "description": "Primary phone in E.164."}),
                "address": _null(_ref("MailingAddress")),
            },
            ["contact_id", "email", "phone", "address"],
            "Primary email, phone, and mailing address of the client's linked contact. The sign-in email is separate.",
        ),
        "ClientAppointment": _obj(
            {
                "title": {"type": "string"},
                "kind": _enum(["client_meeting", "court_date"], "Upcoming appointment kinds a client may see."),
                "start": _dt("Event start (UTC)."),
                "end": _dt("Event end (UTC)."),
                "all_day": {"type": "boolean"},
                "location": {"type": "string"},
                "matter_id": _uuid("Matter the appointment belongs to."),
            },
            ["title", "kind", "start", "end", "all_day", "location", "matter_id"],
            "Upcoming client_meeting or court_date on a matter the client can read. No notes, attendees, or other calendar fields.",
        ),
        "MeContactWrite": _obj(
            {
                "email": {"type": "string", "format": "email"},
                "phone": _null({
                    "type": "string",
                    "pattern": "^\\s*(?:\\+[1-9]\\d{1,14})?\\s*$",
                    "description": "Trimmed E.164 phone. An explicit empty string removes the current primary phone, retaining its end-dated history row; the response phone is null. Whitespace-only strings also remove it. Omitted or null means no change.",
                }),
                "address": _ref("MailingAddress"),
            },
            description="Optional primary email, phone, and mailing address. Omitted fields stay as they are. The sign-in email changes only through requestEmailChange.",
        ),
        "EmailChangeRequest": _obj(
            {"email": {"type": "string", "format": "email"}},
            ["email"],
            "The address the caller wants. It isn't saved until confirmEmailChange.",
        ),
        "EmailChangePending": _obj(
            {"status": {"const": "verification_sent"}, "email": {"type": "string", "format": "email"}},
            ["status", "email"],
            "A verification message was sent to the new address. The current email is unchanged.",
        ),
        "EmailChangeConfirm": _obj(
            {"token": {"type": "string", "minLength": 1}},
            ["token"],
            "Token from the verification message. It changes only the caller's email.",
        ),
        "Session": _obj(
            {"id": _uuid(), "user_id": _uuid(), "created_at": _dt(), "expires_at": _dt(), "current": {"type": "boolean"}},
            ["id", "user_id", "created_at", "expires_at", "current"],
        ),
        "ApiToken": _meta(
            {
                "name": {"type": "string"},
                "owner_user_id": _null(_uuid()),
                "module_id": _null(_module_id()),
                "scopes": _arr({"type": "string"}),
                "revoked": {"type": "boolean"},
            },
            ["name", "scopes", "revoked"],
            "Token metadata. The secret is returned only from create.",
        ),
        "ApiTokenWrite": {
            "description": (
                "An admin issues a token bound to one user or one module. "
                "The scopes can't exceed the issuing credential's, or the owner's role or approved module permissions; a bearer never gains a scope it lacks. "
                "The running core binds a body with neither owner_user_id nor module_id to the calling user; this schema requires one of them."
            ),
            "oneOf": [
                _obj(
                    {
                        "name": {"type": "string", "minLength": 1},
                        "owner_user_id": _uuid("The user this token acts as."),
                        "scopes": {"type": "array", "minItems": 1, "items": {"type": "string", "minLength": 1}},
                    },
                    ["name", "owner_user_id", "scopes"],
                ),
                _obj(
                    {
                        "name": {"type": "string", "minLength": 1},
                        "module_id": _module_id("The installed module this token is bound to."),
                        "scopes": {"type": "array", "minItems": 1, "items": {"type": "string", "minLength": 1}},
                    },
                    ["name", "module_id", "scopes"],
                ),
            ],
        },
        "ApiTokenCreated": _obj({"token": _ref("ApiToken"), "secret": {"type": "string"}}, ["token", "secret"]),
        "Setting": _obj(
            {
                "key": {"type": "string"},
                "label": {"type": "string", "description": "Plain name shown on the admin Settings page."},
                "type": _enum(["string", "int", "bool", "cents", "duration", "enum", "json"]),
                "tab": {"type": "string"},
                "value": {"description": "Current value. A secret setting returns null and sets configured instead."},
                "default": {"description": "Starting value from the registry."},
                "configured": {"type": "boolean"},
                "locked": {"type": "boolean"},
                "help": {"type": "string"},
                "allowed": {"description": "Allowed values when the setting has a closed set."},
            },
            ["key", "label", "type", "tab", "configured", "locked", "help"],
            "One settings-registry row with key, label, type, tab, value, default, configured, locked, help, and optional allowed.",
        ),
        "SettingKey": _enum(setting_keys()),
        "SettingUpdate": _obj({"value": {"description": "New value, checked against the registry type and allowed set."}}, ["value"]),
        "Appearance": _obj(
            {
                "preset": _enum(["navy_gold", "charcoal_copper", "forest_cream", "maximum_contrast"]),
                "staff_sidebar": {"type": "string"},
                "staff_header": {"type": "string"},
                "staff_page": {"type": "string"},
                "staff_accent": {"type": "string"},
                "client_header": {"type": "string"},
                "heading_font": _enum(_FONTS),
                "body_font": _enum(_FONTS),
                "text_size": _enum(["sm", "md", "lg"]),
                "mode": _enum(["light", "dark", "device"]),
            },
            ["preset", "staff_sidebar", "staff_header", "staff_page", "staff_accent", "client_header", "heading_font", "body_font", "text_size", "mode"],
            "The same rows as the appearance.* settings. A change is visible on the next page load.",
        ),
        "ClientPortalTheme": _obj(
            {
                "client_header": {"type": "string", "description": "Client portal header color from Appearance."},
                "label": {"type": "string", "description": "Client portal label from Appearance."},
            },
            ["client_header", "label"],
            "Client portal colors and label as Appearance supplies them.",
        ),
        "FirmProfile": _obj(
            {
                "name": {"type": "string"},
                "short_name": {"type": "string"},
                "address": {"type": "string"},
                "phone": {"type": "string"},
                "email": {"type": "string"},
                "website": {"type": "string"},
                "logo_file_id": _null(_uuid("File id of the firm logo.")),
                "time_zone": {"type": "string"},
                "client_portal": _ref("ClientPortalTheme"),
            },
            ["name", "short_name", "address", "phone", "email", "website", "logo_file_id", "time_zone", "client_portal"],
            "Firm profile from firm.* settings plus the client portal appearance. Read only.",
        ),
        "BooksProfile": _obj(
            {
                "firm_name": {"type": "string"},
                "time_zone": {"type": "string"},
                "currency": _enum(["USD"], "Always USD."),
            },
            ["firm_name", "time_zone", "currency"],
            "Firm profile for a module with books read access.",
        ),
        "BooksMatter": _obj(
            {
                "id": _uuid(),
                "number": {"type": "string"},
                "name": {"type": "string"},
                "status": {"type": "string"},
                "client_contact_id": _null(_uuid("Primary client party contact.")),
                "responsible_attorney_user_id": _null(_uuid()),
            },
            ["id", "number", "name", "status", "client_contact_id", "responsible_attorney_user_id"],
            "Matter as a module with books read access sees it. A missing matter returns not_found.",
        ),
        "BooksBillingAddress": _obj(
            {
                "line1": {"type": "string"},
                "line2": {"type": "string"},
                "city": {"type": "string"},
                "region": {"type": "string"},
                "postal_code": {"type": "string"},
                "country": {"type": "string"},
            },
            ["line1", "line2", "city", "region", "postal_code", "country"],
            "Primary current mailing address for books sync.",
        ),
        "BooksContact": _obj(
            {
                "id": _uuid(),
                "kind": _KIND,
                "display_name": {"type": "string"},
                "given_name": {"type": "string"},
                "family_name": {"type": "string"},
                "organization_name": {"type": "string"},
                "email": {"type": "string"},
                "phone": {"type": "string"},
                "billing_address": _null(_ref("BooksBillingAddress")),
                "archived": {"type": "boolean"},
            },
            [
                "id",
                "kind",
                "display_name",
                "given_name",
                "family_name",
                "organization_name",
                "email",
                "phone",
                "billing_address",
                "archived",
            ],
            "Billing details for a contact the books reader may see. No date of birth, identifier, tags, or custom fields.",
        ),
        "UserDirectoryEntry": _obj(
            {
                "id": _uuid(),
                "name": {"type": "string"}, "work_email":{"type":"string","format":"email"},
                "roles": _arr(_ROLE),
                "active": {"type": "boolean"},
            },
            ["id", "name", "roles", "active"],
            "One directory row. Work email for staff and modules; no auth or rate fields. A client caller receives only id and name.",
        ),
        "UserDirectoryClient": _obj(
            {
                "id": _uuid(),
                "name": {"type": "string"},
            },
            ["id", "name"],
            "A directory row as a client sees it: active staff, attorney, and admin users only.",
        ),
        "ClientAccess": _obj(
            {
                "user_id": _uuid(),
                "email": {"type": "string"},
                "active": {"type": "boolean"},
                "must_change_password": {"type": "boolean"},
                "last_sign_in_at": _null(_dt()),
                "granted_at": _dt(),
            },
            ["user_id", "email", "active", "must_change_password", "last_sign_in_at", "granted_at"],
            "Portal access status for a client-only user linked to a contact.",
        ),
        "ClientAccessGrant": _obj(
            {
                "contact_id": _uuid(),
                "email": {"type": "string", "description": "Sign-in email for staff calls. Module calls ignore this field and use the contact's primary email."},
                "choose_password_until": _dt("Staff calls only. When this creates the access, answer with choose_password_path, good until this time. At most 60 days ahead."),
            },
            ["contact_id"],
            "Create or refresh client portal access for a contact.",
        ),
        "ClientAccessGrantResult": _obj(
            {
                "user_id": _uuid(),
                "created": {"type": "boolean"},
                "email": {"type": "string"},
                "mail_status": _enum(["sent", "failed", "skipped"]),
                "choose_password_path": {"type": "string", "description": "Only for a module's public page that just created the access, or a staff call that created it with choose_password_until: the one-use address where the client chooses their own password. Add next with a /portal/ path to go there afterwards. A repeated request answers without it."},
            },
            ["user_id", "created", "email", "mail_status"],
            "Grant result. Never includes the temporary password.",
        ),
        "ClientAccessTemporaryPassword": _obj(
            {"temporary_password": {"type": "string", "minLength": 12}},
            ["temporary_password"],
            "Temporary password, shown once. It's never logged or audited.",
        ),
        "ClientAccessStatus": _obj(
            {
                "user_id": _uuid(),
                "email": {"type": "string"},
                "active": {"type": "boolean"},
                "must_change_password": {"type": "boolean"},
            },
            ["user_id", "email", "active", "must_change_password"],
            "Active flag after deactivate or reactivate.",
        ),
        "Me": _ref("User"),
        "MeSettings": _obj(
            {
                "event_reminder_offsets_days": _arr({"type": "integer"}),
                "deadline_reminder_offsets_days": _arr({"type": "integer"}),
                "time_zone": {"type": "string", "description": "Personal display zone. Empty uses the firm zone."},
                "mode": _enum(["light", "dark", "device", "firm"]),
                "text_size": _enum(["sm", "md", "lg", "firm"]),
                "idle_timeout_seconds": {"type": "integer", "minimum": 60, "description": "At most the firm security.idle_timeout."},
            },
            ["event_reminder_offsets_days", "deadline_reminder_offsets_days", "time_zone", "mode", "text_size", "idle_timeout_seconds"],
        ),
        "PasswordChange": _obj({"current_password": {"type": "string"}, "new_password": {"type": "string", "minLength": 12}}, ["current_password", "new_password"]),
        "FactorReauthentication": {
            "description": (
                "Recent proof of an existing factor, required before resetTotp or regenerateRecoveryCodes. "
                "A boolean is refused. totp_code comes from the current secret; a code from the replacement doesn't count. "
                "reauthentication_token is a server-issued proof bound to this user and this action."
            ),
            "oneOf": [
                _obj({"current_password": {"type": "string", "minLength": 1}}, ["current_password"], "The current password."),
                _obj({"totp_code": {"type": "string", "minLength": 6, "maxLength": 8}}, ["totp_code"], "A code from the current authenticator."),
                _obj({"recovery_code": {"type": "string", "minLength": 1}}, ["recovery_code"], "An unused recovery code."),
                _obj({"reauthentication_token": {"type": "string", "minLength": 1}}, ["reauthentication_token"], "Server-issued proof for this user and action."),
            ],
        },
        "RecoveryCodes": _obj({"codes": _arr({"type": "string"})}, ["codes"], "Shown once."),
        "SidebarState": _obj(
            {
                "collapsed": {"type": "boolean"},
                "subgroups": _arr(_obj({"id": {"type": "string"}, "collapsed": {"type": "boolean"}}, ["id", "collapsed"])),
            },
            ["collapsed", "subgroups"],
            "Saved per user, so it follows the user to the next computer.",
        ),
        "NotificationPreference": _obj(
            {
                "kind": {"type": "string"},
                "in_app": {"type": "boolean"},
                "email": {"type": "boolean"},
                "email_required": {"type": "boolean"},
            },
            ["kind", "in_app", "email", "email_required"],
            "One cell of the preference grid. email_required true can't be turned off.",
        ),
        "NotificationPreferences": _obj({"items": _arr(_ref("NotificationPreference"))}, ["items"]),
        "HomeLayout": _meta(
            {
                "page": {"type": "string", "description": "The page the layout is for: home, or a page such as matter."},
                "name": {"type": "string"},
                "default": {"type": "boolean"},
                "widgets": _arr(_ref("LayoutWidget")),
            },
            ["page", "name", "default", "widgets"],
            "A named layout of one page (called a named setup away from home). The running core caps how many a user saves on each page with home.max_saved_layouts, 10 by default, and refuses the next one with layout_limit. The working layout is a separate resource and doesn't count.",
        ),
        "HomeLayoutWrite": _obj(
            {"name": {"type": "string", "minLength": 1}, "widgets": _arr(_ref("LayoutWidget"))},
            ["name", "widgets"],
        ),
        "LayoutWidget": _obj(
            {
                "widget_id": {"type": "string"},
                "x": {"type": "integer", "minimum": 0, "maximum": 11},
                "y": {"type": "integer", "minimum": 0},
                "w": {"type": "integer", "minimum": 1, "maximum": 12},
                "h": {"type": "integer", "minimum": 1},
                "filters": {"type": "object", "additionalProperties": True},
                "hidden": {
                    "type": "boolean",
                    "description": "Away from home, true hides the panel and keeps its place. Home can't hide a widget; leave it out of widgets instead.",
                },
            },
            ["widget_id", "x", "y", "w", "h"],
        ),
        "LayoutPage": _obj(
            {
                "id": {"type": "string"},
                "title": {"type": "string"},
                "tabs": _arr(_obj({"id": {"type": "string"}, "title": {"type": "string"}}, ["id", "title"])),
                "panels": _arr(
                    _obj(
                        {
                            "id": {"type": "string"},
                            "title": {"type": "string"},
                            "tab": {"type": "string"},
                            "side": {"type": "boolean"},
                            "hidden": {"type": "boolean"},
                        },
                        ["id", "title", "tab", "side", "hidden"],
                    )
                ),
            },
            ["id", "title", "tabs", "panels"],
            "A page other than home that keeps per-user layouts. In its layouts a panel is a LayoutWidget: x 0 for the main column and x 8 for the side, y its order, and default dimensions w 8 or 4 and h 1. Pasu panel width can shrink within its column and height ranges from 1 to 24. Pasu board filters may save state, priority, lane, assignment (firm board only), canonical column order and display labels. These are preferences, not record permissions. Module panels are named module.<module>.<item>.",
        ),
        "RoleLayout": _obj({"role": _ROLE, "page": {"type": "string", "description": "The page the layout is for: home, or a page id from GET /api/v1/layout-pages."}, "widgets": _arr(_ref("LayoutWidget"))}, ["role", "widgets"], "The admin-set starting layout for a role on one page."),
        "PanelMove": _obj({"past": {"type": "string", "description": "The id of the shown panel to swap with on up or down."}}, [], "Optional body of a single panel move."),
        "WidgetCatalogItem": _obj(
            {
                "id": {"type": "string"},
                "title": {"type": "string"},
                "target_path": {"type": "string"},
                "page_path": {"type": "string"},
            },
            ["id", "title", "target_path", "page_path"],
        ),
        "Widget": _obj(
            {
                "id": {"type": "string"},
                "title": {"type": "string"},
                "target": _obj({"path": {"type": "string"}, "query": {"type": "object", "additionalProperties": True}}, ["path", "query"]),
                "page_path": {"type": "string"},
                "rows": _arr(
                    _obj(
                        {"id": {"type": "string"}, "title": {"type": "string"}, "subtitle": {"type": "string"}, "target_path": {"type": "string"}},
                        ["id", "title", "target_path"],
                    )
                ),
            },
            ["id", "title", "target", "page_path", "rows"],
            "Widget payload. The title target carries the same filters as the rows.",
        ),
        "Notification": _meta(
            {
                "user_id": _uuid(),
                "kind": {"type": "string"},
                "title": {"type": "string"},
                "link": {"type": "string"},
                "read_at": _null(_dt()),
            },
            ["user_id", "kind", "title", "link"],
            "A notification for one user.",
        ),

        "PasuNoticeHistory": _obj({
            "notice": _ref("Notification"),
            "actions": _arr(_obj({"at": _dt(), "actor_id": {"type": "string"}, "label": {"type": "string"}},
                                 ["at", "actor_id", "label"])),
            "source_id": _uuid(),
            "current_link": {"type": "string"},
        }, ["notice", "actions"], "An original Pasu notice and its retained action metadata."),

        "ModuleMailWrite": {
            "type": "object",
            "additionalProperties": False,
            "required": ["subject", "text"],
            "properties": {
                "subject": {
                    "type": "string",
                    "minLength": 1,
                    "maxLength": 200,
                    "description": "One-line subject. 1 to 200 characters; no CR or LF.",
                },
                "text": {
                    "type": "string",
                    "minLength": 1,
                    "maxLength": 20000,
                    "description": "Plain-text body. With link_path the core appends https://{firm domain}{link_path} as the last line.",
                },
                "link_path": {
                    "type": "string",
                    "description": "Optional path starting with /portal/ or /modules/. The core appends the absolute URL to text.",
                },
                "matter_id": _uuid(
                    "Optional matter. Required with to_contact_ids. With any sent recipient, emits mail.sent on the timeline."
                ),
                "to_user_ids": {
                    "type": "array",
                    "minItems": 1,
                    "maxItems": 20,
                    "uniqueItems": True,
                    "items": _uuid(),
                    "description": "1 to 20 user ids. Inactive users are skipped. Viewer or service call.",
                },
                "to_contact_ids": {
                    "type": "array",
                    "minItems": 1,
                    "maxItems": 20,
                    "uniqueItems": True,
                    "items": _uuid(),
                    "description": "1 to 20 contact ids that are parties on matter_id. Viewer call only (admin, attorney, or staff).",
                },
                "to_visitor": {
                    "type": "string",
                    "description": "The address a visitor typed on the module's public page, when the firm has no contact for them yet. Sent with that visit's own public step, it carries no link. After that, a viewer call (admin, attorney, or staff) can answer the same address, link included. A few emails a visit each way, with no matter_id or link_path.",
                },
            },
            "description": (
                "sendModuleMail body. Set exactly one of to_user_ids, to_contact_ids or to_visitor. "
                "The core looks up the addresses and never returns them."
            ),
        },
        "ModuleMailRecipientResult": _obj(
            {
                "user_id": _uuid("Set when the recipient was a user."),
                "contact_id": _uuid("Set when the recipient was a contact."),
                "status": _enum(["sent", "failed", "skipped"], "Delivery outcome."),
                "error": {"type": "string", "description": "Skip or failure reason. Never an address."},
            },
            ["status"],
            "One recipient outcome. Addresses never appear.",
        ),
        
        "MailMatchRequest": {
            "type": "object",
            "additionalProperties": False,
            "properties": {
                "addresses": {"type": "array", "maxItems": 50, "items": {"type": "string"}, "description": "At most 50 email addresses."},
                "matter_numbers": {"type": "array", "maxItems": 50, "items": {"type": "string"}},
                "case_numbers": {"type": "array", "maxItems": 50, "items": {"type": "string"}},
                "name_tokens": {"type": "array", "maxItems": 50, "items": {"type": "string"}},
                "known_matter_ids": {"type": "array", "maxItems": 50, "items": _uuid(), "uniqueItems": True},
            },
            "description": "matchMail body. Each list holds at most 50 entries.",
        },
        "MailMatchContact": _obj(
            {
                "id": _uuid(),
                "given_name": {"type": "string"},
                "family_name": {"type": "string"},
                "full_name": {"type": "string"},
                "kind": {"type": "string"},
            },
            ["id"],
            "A non-archived contact whose current email matched an address.",
        ),
        "MailMatchClient": _obj(
            {"given_name": {"type": "string"}, "family_name": {"type": "string"}},
            [],
            "Client party names on a matched matter.",
        ),
        "MailMatchMatter": _obj(
            {
                "id": _uuid(),
                "number": {"type": "string"},
                "name": {"type": "string"},
                "status": {"type": "string"},
                "case_number": {"type": "string"},
                "practice_area": {"type": "string"},
                "clients": _arr({"$ref": "#/components/schemas/MailMatchClient"}),
                "via": _enum(["address", "matter_number", "case_number", "case_number_in_name", "client_name", "known"], "How the matter matched."),
            },
            ["id", "number", "name", "status", "via", "clients"],
            "One matched matter (at most 50 in the response).",
        ),
        "MailMatchResult": _obj(
            {
                "contacts_by_address": {
                    "type": "object",
                    "additionalProperties": _arr({"$ref": "#/components/schemas/MailMatchContact"}),
                    "description": "Map of requested address to matching non-archived contacts.",
                },
                "matters": _arr({"$ref": "#/components/schemas/MailMatchMatter"}),
                "match_token": {"type": "string", "description": "Service calls only: a task authorization naming the module and the returned matter ids, valid for 15 minutes."},
            },
            ["contacts_by_address", "matters"],
            "matchMail response.",
        ),
        "MailFilingGrantRequest": _obj(
            {
                "match_token": {"type": "string", "minLength": 1},
                "matter_id": _uuid("Must be in the match token."),
                "message_key": {"type": "string", "minLength": 1},
            },
            ["match_token", "matter_id", "message_key"],
            "issueMailFilingGrant body.",
        ),
        "MailFilingAuthorization": _obj(
            {
                "task_authorization": {"type": "string"},
                "module_id": {"type": "string"},
                "matter_id": _uuid(),
                "message_key": {"type": "string"},
                "expires_at": {"type": "string", "format": "date-time"},
                "allowed_operations": _arr({"type": "string"}),
                "issued_by": {"type": "string"},
            },
            ["task_authorization", "module_id", "matter_id", "message_key", "expires_at", "allowed_operations", "issued_by"],
            "Mail filing task authorization, valid for 15 minutes.",
        ),

        "FileShareLink": _obj(
            {
                "url": {"type": "string", "format": "uri", "description": "Absolute address that serves the file once. Shown only in this response."},
                "expires_at": {"type": "string", "format": "date-time"},
            },
            ["url", "expires_at"],
            "A short-lived single-file address (CORE-44).",
        ),
        "ModuleMailResult": _obj(
            {
                "results": _arr({"$ref": "#/components/schemas/ModuleMailRecipientResult"}),
            },
            ["results"],
            "Per-recipient outcomes for sendModuleMail.",
        ),

        "NotificationWrite": {
            "type": "object",
            "additionalProperties": False,
            "required": ["kind", "title", "link"],
            "properties": {
                "kind": {
                    "type": "string",
                    "minLength": 1,
                    "description": "Notification kind. A module token may send only its declared kinds as {module_id}.{kind}.",
                },
                "title": {"type": "string", "minLength": 1, "maxLength": 200},
                "link": {
                    "type": "string",
                    "minLength": 1,
                    "description": "Site path. A module token's link must start with /modules/{module_id}/ or /portal/{module_id}/.",
                },
                "matter_id": _uuid("Optional matter. Required for audience except admins. Recipients who can't read the matter are dropped."),
                "user_id": _uuid("One active user. With matter_id the user must read the matter."),
                "audience": _enum(
                    ["responsible_attorney", "matter_team", "admins", "admins_and_responsible_attorney"],
                    "Matter audience. matter_id may be omitted only for admins.",
                ),
                "recipient_roles": {
                    "type": "array",
                    "minItems": 1,
                    "uniqueItems": True,
                    "items": _enum(["admin", "accountant"]),
                    "description": "Service call only: active users holding any of these roles.",
                },
            },
            "description": (
                "createNotification body. Set exactly one of user_id, audience, or recipient_roles. "
                "The actor always comes from the token."
            ),
        },
        "CreateNotificationResult": _obj(
            {
                "created": {"type": "integer", "minimum": 0},
                "notification_ids": _arr(_uuid()),
            },
            ["created", "notification_ids"],
            "One notification row per resolved recipient.",
        ),
        "SearchHit": _obj(
            {
                "title": {"type": "string"},
                "subtitle": {"type": "string"},
                "record_type": {"type": "string"},
                "record_id": _uuid(),
                "target_path": {"type": "string"},
                "excerpt": _readable_text("Matching text. Attorney-only text is {\"redacted\": true}."),
            },
            ["title", "subtitle", "record_type", "record_id", "target_path"],
        ),
        "SearchResponse": _obj(
            {
                "query": {"type": "string"},
                "scope": {"type": "string"},
                "groups": _arr(_obj({"scope": {"type": "string"}, "hits": _arr(_ref("SearchHit"))}, ["scope", "hits"])),
            },
            ["query", "scope", "groups"],
            "Grouped hits. An empty group means no match; the search page then reads: No matches for {query} in {scope}.",
        ),
        "ClientNavEntry": _obj(
            {
                "module_id": {"type": "string", "minLength": 1},
                "tab_id": {"type": "string", "minLength": 1},
                "title": {"type": "string", "minLength": 1},
            },
            ["module_id", "tab_id", "title"],
            "One client portal nav tab from an enabled module.",
        ),
        "ClientNavContext": _obj(
            {"data": _arr(_ref("ClientNavEntry"))},
            ["data"],
            "Client portal navigation entries for tabs with nav true.",
        ),
        "NavContext": _obj(
            {
                "is_admin": {"type": "boolean"},
                "firm_short_name": {"type": "string"},
                "staff_portal_label": {"type": "string"},
                "sidebar_collapsed": {"type": "boolean"},
                "subgroups": _arr(_obj({"id": {"type": "string"}, "collapsed": {"type": "boolean"}}, ["id", "collapsed"])),
                "badges": {
                    "type": "object",
                    "additionalProperties": {"type": "integer", "minimum": 0},
                    "description": "Counts of records the viewer can read. Unreadable attorney-only rows are excluded before the count.",
                },
                "entries": {"type": "array", "items": {"type": "object", "additionalProperties": True}},
                "modules": {"type": "array", "items": {"type": "object", "additionalProperties": True}},
            },
            ["is_admin", "firm_short_name", "staff_portal_label", "sidebar_collapsed", "subgroups", "badges", "entries", "modules"],
            "Everything the sidebar needs. Leaving an entry out of the sidebar doesn't block access; each route checks access on its own.",
        ),
        "HelpSection": _meta({"title": {"type": "string"}, "sort_order": {"type": "integer"}}, ["title", "sort_order"]),
        "HelpSectionWrite": _obj({"title": {"type": "string", "minLength": 1}, "sort_order": {"type": "integer"}}, ["title"]),
        "HelpItem": _meta(
            {
                "section_id": _uuid(),
                "title": {"type": "string"},
                "kind": _enum(["text", "video", "image"]),
                "body": {"type": "string"},
                "file_id": _null(_uuid()),
                "sort_order": {"type": "integer"},
            },
            ["section_id", "title", "kind", "sort_order"],
        ),
        "HelpItemWrite": _obj(
            {
                "section_id": _uuid(),
                "title": {"type": "string", "minLength": 1},
                "kind": _enum(["text", "video", "image"]),
                "body": {"type": "string"},
                "file_id": _null(_uuid()),
                "sort_order": {"type": "integer"},
            },
            ["section_id", "title", "kind"],
        ),
        "HelpPage": _obj(
            {
                "id": {"type": "string"},
                "module_id": _module_id("Owner namespace. Always the module slug, not a path."),
                "title": {"type": "string"},
                "markdown": {"type": "string"},
                "keywords": _arr({"type": "string"}),
                "covers": _arr({"type": "string"}),
            },
            ["id", "module_id", "title", "markdown", "keywords", "covers"],
            "A module guide page under that module's heading.",
        ),
        "HelpPageWrite": _obj(
            {
                "id": {"type": "string", "minLength": 1},
                "title": {"type": "string", "minLength": 1},
                "markdown": {"type": "string"},
                "keywords": _arr({"type": "string"}),
                "covers": _arr({"type": "string"}),
            },
            ["id", "title", "markdown"],
        ),
        "HelpTopic": _obj(
            {"id": {"type": "string"}, "title": {"type": "string"}, "screen": {"type": "string"}, "path": {"type": "string"}},
            ["id", "title", "screen", "path"],
            "A core guide topic opened from a screen's ? icon.",
        ),
        "HelpTopicPage": _obj(
            {
                "id": {"type": "string"},
                "title": {"type": "string"},
                "screen": {"type": "string", "description": "The screen it is about, or empty."},
                "path": {"type": "string", "description": "The page in Help."},
                "where": {"type": "string"},
                "module": {"type": "string", "description": "The module whose page it is, or empty."},
                "summary": {"type": "string"},
                "roles": {"type": "array", "items": {"type": "string"}, "description": "Staff roles that can open the screen. Empty when the page doesn't say."},
                "markdown": {"type": "string"},
            },
            ["id", "title", "screen", "path", "where", "module", "summary", "roles", "markdown"],
            "One page of the guide, for a program that reads it page by page.",
        ),
        "HelpPassage": _obj(
            {
                "topic_id": {"type": "string"},
                "title": {"type": "string"},
                "heading": {"type": "string", "description": "The section's own heading. Empty for a topic's opening words."},
                "text": {"type": "string", "description": "The section in Markdown."},
                "path": {"type": "string", "description": "The topic in Help."},
                "screen": {"type": "string", "description": "The screen it is about, or empty."},
                "where": {"type": "string"},
                "roles": {"type": "array", "items": {"type": "string"}, "description": "Staff roles that can open the screen. Empty when the page doesn't say."},
                "module": {"type": "string", "description": "The module whose page it is, or empty for the core guide and the firm's own help."},
            },
            ["topic_id", "title", "heading", "text", "path", "screen", "where", "roles", "module"],
            "A section of the guide that can be read alone.",
        ),
        "AuditEntry": _obj(
            {
                "id": _uuid(),
                "at": _dt(),
                "actor_id": _null({"type":"string","description":"User UUID, or the authenticated module id for a background service actor."}),
                "actor_kind": _ACTOR,
                "role": {"type": "string"},
                "source": {"type": "string", "description": "ui, api token id, or module id."},
                "entity_type": {"type": "string"},
                "entity_id": {"type": "string"},
                "field": {"type": "string"},
                "old_value": _readable_text("Previous value. Attorney-only text is {\"redacted\": true}."),
                "new_value": _readable_text("New value. Attorney-only text is {\"redacted\": true}."),
                "reason": _readable_text("Why the row changed. Attorney-only text is {\"redacted\": true}."),
                "kind": _enum(["create", "update", "delete"]),
            },
            ["id", "at", "actor_kind", "source", "entity_type", "entity_id", "kind"],
            "One append-only audit row.",
        ),
        "Event": _meta(
            {
                "actor_kind": _ACTOR,
                "actor_id": _null({"type":"string","description":"User UUID or module id for a module actor."}),
                "actor_name":{"type":"string", "description":"User display name when available; never a raw id."},
                "module_id": {"type":"string", "description":"Module through which the actor acted, or empty for a direct action."},
                "action": {"type": "string"},
                "record_type": {"type": "string"},
                "record_id": {"type": "string"},
                "matter_id": _null(_uuid()),
                "summary": _readable_text(),
                "client_visible": {"type": "boolean"},
            },
            ["actor_kind", "action", "record_type", "record_id", "summary", "client_visible"],
            "An activity-stream event. The server sets actor_kind and actor_id.",
            mutable=False,
        ),
        "EventWrite": _obj(
            {
                "action": {"type": "string", "minLength": 1},
                "record_type": {"type": "string"},
                "record_id": {"type": "string"},
                "matter_id": _null(_uuid()),
                "summary": {"type": "string", "minLength": 1},
                "client_visible": {"type": "boolean"},
            },
            ["action", "record_type", "record_id", "summary"],
            "A module appends an event. The server sets the actor from the token.",
        ),
        "TaskAuthorization": _obj(
            {
                "module_id": _module_id("The registered module this delivery is for."),
                "event_id": _uuid("The event id. The grant works for this event only."),
                "event_type": {"type": "string"},
                "file_id": _uuid(),
                "version_id": _uuid(),
                "matter_id": _null(_uuid()),
                "allowed_operations": _arr({"type": "string"}, "Operation ids the grant permits. Any other operation is forbidden."),
                "allowed_fields": _arr({"type": "string"}, "Metadata fields the grant permits."),
                "expires_at": _dt("Calls under the grant after this time are refused as forbidden."),
                "revoked": {"type": "boolean", "description": "True once the core revokes the grant; calls under it are then forbidden."},
            },
            [
                "module_id",
                "event_id",
                "event_type",
                "file_id",
                "version_id",
                "allowed_operations",
                "allowed_fields",
                "expires_at",
                "revoked",
            ],
            "A grant for one event's file and version, as this document defines it for file.version_created. The running core doesn't issue it, and file.version_created deliveries carry none.",
        ),
        "WebhookEvent": _obj(
            {
                "id": _uuid(),
                "type": {"type": "string"},
                "occurred_at": _dt(),
                "actor_kind": _ACTOR,
                "actor_id": _null(_uuid()),
                "record_type": {"type": "string"},
                "record_id": {"type": "string"},
                "matter_id": _null(_uuid()),
                "summary": _readable_text("Plain summary, or {\"redacted\": true} when the text is attorney-only."),
                "task_authorization": _null(_ref("TaskAuthorization")),
                "processor_authorization": _null(_ref("ProcessorAuthorization")),
                "background_file_authorization": _null(_ref("BackgroundFileAuthorization")),
                "client_id": _null(_uuid()),
                "trust_account_id": _null(_uuid()),
                "balance_cents": _null({"type": "integer", "description": "The balance after the entry, in cents. A negative value is below zero."}),
                "trust_entry_id": _null(_uuid("Ledger row that left the balance below zero.")),
                "balance_scope": _null(_enum(["matter", "client", "account"])),
                "invoice_id": _null(_uuid("invoices.* and payments.*: the invoice the event is about.")),
                "plan_id": _null(_uuid("payments.plan_*: the payment plan.")),
                "occurrence_id": _null(_uuid("payments.plan_occurrence_*: the installment.")),
                "autopay_id": _null(_uuid("payments.autopay_*: the autopay source.")),
                "payment_id": _null(_uuid("payments.*: the recorded payment, when there is one.")),
                "amount_cents": _null({"type": "integer", "description": "invoices.*: the invoice's balance due when the event was queued. payments.*: the amount of the installment or charge. In cents."}),
            },
            ["id", "type", "occurred_at", "actor_kind", "record_type", "record_id", "summary"],
            "Signed webhook body. X-Togavsu-Signature is t=<unix>,v1=<hex>: an HMAC-SHA256, keyed with the module's webhook secret, of the timestamp, a dot, and the raw body. X-Togavsu-Timestamp repeats the signed timestamp. Refuse a timestamp more than five minutes off and compare the HMAC in constant time. The kit also accepts the older sha256=<hex> raw-body HMAC, whose timestamp isn't signed and gives no replay protection. Store event ids and drop repeats with either form. A plain hash of the body isn't a signature.\n\nThe running core sends id, action, record_type, record_id, matter_id when there is one, occurred_at, and module; this schema calls the action type and lists actor_kind, actor_id, summary, and task_authorization, which the core doesn't send.\n\nA grant goes only to the module it names: file.background_authorized carries background_file_authorization, and payment.processor_authorized and payment.refund_authorized carry processor_authorization and refund_authorization. A file.* event needs events:read, files:read, a subscription, and the module's read access to the file where it sits now, so attorney-only files stay hidden. A purge doesn't stop file.purged, or an earlier event for the same file, from being queued under that same check, though ordinary reads of the purged file return not_found. A missing file row never delivers, and any other visibility error stops the event from being queued. trust.flag_raised adds client_id, trust_account_id, balance_cents, trust_entry_id, and balance_scope, and goes only to a subscriber with trust:read.\n\nCore update 3 (CORE-41) adds invoices.sent (sent beside invoice.sent), invoices.due_soon (once a day for each open invoice due today or in the next 14 days), calendar.event_created, calendar.event_updated, and calendar.event_deleted (sent beside calendar_event.*), and the payments.* plan and autopay events. They need the same read scope as the record they name (invoices:read, calendar:read, payments:read) and follow the same access rules. invoices.* and payments.* add invoice_id, plan_id, occurrence_id, autopay_id, payment_id, and amount_cents where they apply. None carries card or bank details. An event sent under a second name has its own id, so a module that subscribes to both names gets both.\n\n" + MODULE_SENDER_DESCRIPTION,
        ),
        "Backup": _meta(
            {
                "id": _BACKUP_ID,
                "status": _enum(
                    ["completed", "deleting"],
                    "The supervisor records a backup only after its archive and checksum are written, so a listed backup is completed. deleting means a delete started and didn't finish, most often because a destination copy couldn't be removed; delete it again to finish.",
                ),
                "checksum": {"type": "string", "description": "SHA-256 of the encrypted archive, as the downloaded file and every destination copy must match."},
                "bytes": {"type": "integer", "minimum": 0},
                "kind": _enum(["nightly", "pre_update", "manual", "safety", "imported"]),
                "files": {"type": "boolean", "description": "The archive holds every file version and rendition (Markdown copies included) from the backed-up storage backends. False for the safety backup a restore takes while the core is stopped."},
                "destination_errors": {"type": "array", "items": {"type": "string"}, "description": "Destinations the archive couldn't be copied to. Every active admin also gets an email."},
            },
            ["status", "kind"],
            "A backup archive. The bytes are encrypted with the backup passphrase.",
            mutable=False,
        ),
        "BackupDestination": _meta(
            {
                "kind": _enum(["local_path", "network_path", "s3", "sftp"]),
                "name": {"type": "string"},
                "retention_days": {"type": "integer", "minimum": 1},
            },
            ["kind", "name", "retention_days"],
        ),
        "BackupDestinationWrite": _obj(
            {
                "kind": _enum(["local_path", "network_path", "s3", "sftp"]),
                "name": {"type": "string", "minLength": 1},
                "retention_days": {"type": "integer", "minimum": 1},
                "settings": {"type": "object", "additionalProperties": True},
            },
            ["kind", "name", "retention_days"],
        ),
        "Restore": _meta(
            {
                "id": {"type": "string", "pattern": "^restore-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$", "description": "Supervisor restore id."},
                "backup_id": _null(_BACKUP_ID),
                "error": {"type": "string", "description": "Why a failed restore stopped. invalid_backup includes a damaged or partial file set, refused before the database swap. files_rolled_back means the file bytes could not be written, so the safety backup taken before the swap was restored as a separate restore of that backup and the previous data is live. files_not_restored means the database was restored, the file bytes were not, and the rollback didn't complete."},
                "status": _enum(["running", "completed", "failed"]),
                "interrupts_users": {"type": "boolean", "const": True},
                "reenter": {"type": "array", "items": {"type": "string"}, "description": "Secrets the admin must enter again, present only when the backup came from another computer and doesn't carry its field encryption key (older archives). Each line names a setting, a storage backend's connection settings, a module's secrets, two-factor enrollments, or client identifiers sealed with that missing key. Absent when nothing was lost."},
                "module_data": {"type": "array", "items": {"type": "string"}, "description": "One line per module that keeps its own files: put back from the backup, not put back and why, or kept as it was because the backup has none for it. Absent when no module keeps files."},
                "modules_stopped": {"type": "array", "items": {"type": "string"}, "description": "The modules the restore left stopped. Each stays stopped until an admin starts it: read its module_data line first, then disable and enable it under Administrative > Modules. Absent when the restore left none stopped."},
            },
            ["status", "interrupts_users"],
            "A restore. Users can't work while it runs. When the core comes back from the database swap, every call except the health check and the supervisor's file import returns 503 restore_in_progress until the restored files are back in place.",
            mutable=False,
        ),
        "ScheduledRestore": _obj(
            {
                "status": {"type": "string", "const": "scheduled"},
                "backup_id": _null(dict(_BACKUP_ID, description="The stored backup, or null for an uploaded archive.")),
                "interrupts_users": {"type": "boolean", "const": True},
                "starts_at": _dt("When the restore starts."),
                "warning_minutes": {"type": "integer", "minimum": 1, "maximum": 240, "description": "Minutes every signed-in user gets to save their work before the restore starts."},
                "reason": {"type": "string", "maxLength": 300, "description": "Shown with the countdown to every signed-in user except clients, who see only the countdown. Empty when the admin gave none."},
                "seconds_left": {"type": "integer", "minimum": 0, "description": "Seconds until the restore starts, counted by the server. getScheduledRestore sets it."},
                "created_at": _dt(),
                "created_by": _uuid("The admin who set the restore."),
            },
            ["status", "backup_id", "interrupts_users", "starts_at", "warning_minutes", "reason", "created_at", "created_by"],
            "A restore waiting on its countdown. It has no id until it starts; created_at names it for cancelScheduledRestore. Every signed-in user sees the countdown, and the firm's people see the reason.",
        ),
        "RestoreNotice": _obj(
            {
                "state": _enum(["none", "scheduled", "running", "called_off", "finished", "recovery_pending"], "scheduled: a restore is waiting on its countdown. running: its start time has passed and Togavsu is starting it. called_off: an admin called it off, or it didn't start, in the last 10 minutes. finished: the newest restore completed or failed in the last 24 hours. recovery_pending: staff can work while the supervisor reconciles the outcome."),
                "starts_at": _null(_dt("When the restore starts or started. Set for scheduled, running, and called_off.")),
                "seconds_left": _null({"type": "integer", "minimum": 0, "description": "Seconds until the restore starts, counted by the server. Set only for scheduled."}),
                "reason": {"type": "string", "description": "The admin's reason, for the firm's people. Empty when there is none, and always empty for a client, who sees only the countdown."},
                "backup_made_at": _null(_dt("When the backup being restored was made, when Togavsu knows it.")),
                "outcome": _null(_enum(["completed", "failed", "cancelled", "did_not_start"])),
                "at": _null(_dt("When the restore was called off or finished.")),
                "restore_id": _null({"type": "string", "pattern": "^restore-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$", "description": "Supervisor restore id, once the supervisor has one."}),
                "time_zone": {"type": "string", "description": "The firm's time zone, such as America/Chicago, for showing these times. Empty when it isn't set."},
            },
            ["state", "starts_at", "seconds_left", "reason", "backup_made_at", "outcome", "at", "restore_id", "time_zone"],
            "What every signed-in user should see about a restore. Reading it doesn't count as activity.",
        ),
        "BackupUpload": _obj(
            {
                "upload_token": {"type": "string"},
                "checksum": _null({"type": "string", "description": "SHA-256 of the whole archive. null until the last part is in."}),
                "bytes": {"type": "integer", "minimum": 0, "description": "Bytes stored so far."},
                "next_offset": {"type": "integer", "minimum": 0, "description": "Where the next part starts. Equals bytes."},
                "complete": {"type": "boolean", "description": "true once the whole archive is in. Only a complete upload restores."},
            },
            ["upload_token", "checksum", "bytes", "next_offset", "complete"],
            "Returned when an admin uploads a backup archive, whole or one part at a time. Pass upload_token to createRestore as the restore source once complete is true; the upload alone restores nothing.",
        ),
        "RestoreWrite": _obj(
            {
                "backup_id": _null(dict(_BACKUP_ID, description="A stored backup. Omit when upload_token is set.")),
                "upload_token": {"type": "string", "description": "From createBackupUpload, including an archive that was downloaded and uploaded again."},
                "passphrase": {"type": "string", "minLength": 1, "description": "Backup passphrase set at first-run setup."},
                "warning_minutes": {"type": "integer", "minimum": 0, "maximum": 240, "description": "Minutes every signed-in user gets to save their work before the restore starts. Leave it out to use backups.restore_warning_minutes. 0 starts the restore at once."},
                "reason": {"type": "string", "maxLength": 300, "description": "Shown to every signed-in user with the countdown. Up to 300 characters."},
            },
            ["passphrase"],
            "One source is required: backup_id or upload_token. passphrase is always required. A body with neither source is validation_failed.",
        ),
        "CarryoverCounts": _obj(
            {name: {"type": "integer", "minimum": 0} for name in ("pending", "applied", "waiting", "conflict", "left_out", "refused")},
            ["pending", "applied", "waiting", "conflict", "left_out", "refused"],
            "Items by status, history rows aside. listCarryover reads only the saved marks, so there every item not brought back or left out counts as pending; getCarryover splits out the rest.",
        ),
        "CarryoverMark": _obj(
            {
                "state": _enum(["applied", "left_out"]),
                "at": _dt(),
                "by": {"type": "string", "description": "User id that acted, or system."},
                "job": {"type": "string", "description": "The bring-back job that wrote the item."},
            },
            ["state", "at"],
            "What the admin did with an item.",
        ),
        "CarryoverJob": _obj(
            {
                "id": _CARRY_JOB_ID,
                "carryover_id": _CARRY_ID,
                "status": _enum(
                    ["running", "completed", "failed", "interrupted"],
                    "interrupted means a supervisor restart cut the job off before it wrote anything; completed after a restart means every item was written.",
                ),
                "items": _arr(_CARRY_KEY, "Keys asked for, history rows that come with them included."),
                "force": {"type": "boolean"},
                "by": {"type": "string", "description": "User id that started the job."},
                "started": _dt(),
                "finished": _dt("When the job ended. Absent while it runs."),
                "applied": {"type": "integer", "minimum": 0, "description": "Rows written."},
                "error": {"type": "string", "description": "What went wrong, in plain words. A database error names the rule the change broke, never a value from a record."},
                "stopped": _arr({"type": "string"}, "Core containers the job stopped and starts again. The job saves this list before it stops anything, and stops nothing if it can't."),
                "restart": {"type": "boolean", "description": "True while a stopped core hasn't come back healthy. The supervisor keeps starting it, at startup and on its schedule, until it does."},
            },
            ["id", "carryover_id", "status", "items", "started", "applied"],
            "One bring-back. It stops Togavsu, writes the items in one transaction, and starts Togavsu again, so users are cut off for a moment. A failed write writes nothing.",
        ),
        "CarryoverItem": _obj(
            {
                "key": _CARRY_KEY,
                "table": {"type": "string", "description": "Schema and table, such as core.billing_records or a module's <schema>.<table>."},
                "kind": {"type": "string", "description": "Document kind for the core's practice_records and billing_records tables, such as time_entry or matter."},
                "record_id": {"type": "string"},
                "matter_id": {"type": "string", "description": "The matter the record belongs to: read from the record, or from the records it belongs to (a file version's file, an invoice line's invoice)."},
                "matter_from": {"type": "string", "description": "A second matter the record touches: the matter it had before staff moved it, or the other matter a link joins."},
                "matter_name": {"type": "string", "description": "That matter's name, when it is in the database now. A matter added after the backup has none until it is brought back."},
                "matter_number": {"type": "string", "description": "That matter's number, with matter_name."},
                "label": {"type": "string", "description": "Plain noun for the record, such as time entry, trust sign-off or matter."},
                "op": _enum(["added", "changed", "deleted"], "What staff did to the record after the backup."),
                "fields": _arr({"type": "string"}, "Columns that changed."),
                "status": _enum(
                    ["pending", "applied", "waiting", "conflict", "left_out", "refused"],
                    "applied: brought back. waiting: this version has no place for the record until an update adds one. refused: a change or delete on a table that only takes new rows, a secret sealed with a key the restore replaced, which has to be entered again, or a file version, rendition or location whose stored contents can't be checked to open with the key Togavsu uses now. conflict: the record changed again after the restore, or the live record has a column added since the backup that holds a value the saved record would lose; bringing it back needs force.",
                ),
                "reason": {"type": "string", "description": "Why the item is waiting, refused or in conflict, in plain words."},
                "history_count": {"type": "integer", "minimum": 0, "description": "Audit log and timeline rows about the record. They come back with it."},
                "needs": _arr(_CARRY_KEY, "Other new work in the list that the record points to, such as a file's new version, and that isn't back yet. Bringing the record back needs these keys named with it."),
                "mark": _ref("CarryoverMark"),
            },
            ["key", "table", "record_id", "op", "status", "history_count", "label"],
            "One record saved after the backup. It carries no values from the record.",
        ),
        "Carryover": _obj(
            {
                "id": _CARRY_ID,
                "restore_id": {"type": "string", "pattern": "^restore-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$"},
                "backup_id": _BACKUP_ID,
                "safety_backup_id": dict(_BACKUP_ID, description="The safety backup the restore took first. It holds every record in this list until local retention removes it."),
                "source": {"type": "string", "description": "Where the restore came from, when it wasn't a backup on this server."},
                "created_at": _dt(),
                "counts": _ref("CarryoverCounts"),
                "history": {"type": "integer", "minimum": 0, "description": "Audit log and timeline rows in the list."},
                "job": _ref("CarryoverJob"),
                "items": _arr(_ref("CarryoverItem"), "The records, from getCarryover and leaveOutCarryover only."),
                "history_ready": {"type": "integer", "minimum": 0, "description": "Audit log, timeline and other history rows that bringBackCarryover with all writes now. A list can hold such rows with no item pending, as when a download of a file that didn't change leaves only an audit row and a timeline event; all brings them back on their own."},
                "unreadable": {"type": "boolean", "description": "From listCarryover only: true when Togavsu couldn't open this list, for example after the Backup passphrase setting changed while the supervisor was stopped. Its counts and history read zero and it has no job; the other lists are shown as usual."},
                "problem": {"type": "string", "description": "Why an unreadable list couldn't be opened, in one sentence."},
            },
            ["id", "restore_id", "backup_id", "safety_backup_id", "created_at", "counts", "history"],
            "Work saved after a restored backup. A restore collects every record that differs from the backup before Togavsu starts again. Nothing removes the list but deleteCarryover. Carry-over is admin-only: the list shows and brings back the work on every matter.",
        ),
        "CarryoverBringBack": _obj(
            {
                "items": dict(_arr(_CARRY_KEY, "Keys from getCarryover. A named item that was left out still comes back. An item that points to other new work, such as a file and its new version, needs that work named too, or brought back first; otherwise the call is refused and lists the missing keys. all skips such an item when its other work stays out."), maxItems=10000),
                "all": {"type": "boolean", "description": "Every pending item not left out, and every history row still to write (history_ready), even when no item is pending."},
                "force": {"type": "boolean", "description": "Also bring back conflict items, replacing what was saved after the restore."},
            },
            description="Name items or set all. Togavsu records the caller as the one who brought them back.",
        ),
        "CarryoverLeaveOut": _obj(
            {
                "items": dict(_arr(_CARRY_KEY), maxItems=10000),
                "all": {"type": "boolean", "description": "Every item not brought back."},
                "undo": {"type": "boolean", "description": "Take the left-out mark away."},
            },
            description="Name items or set all. Leaving an item out deletes nothing; it can be brought back later.",
        ),
        "UpdateRecord": _meta(
            {
                "status": _enum(["running", "completed", "aborted"]),
                "from_image": {"type": "string"},
                "to_image": {"type": "string"},
                "reason": {"type": "string"},
            },
            ["status"],
            "One core update attempt.",
            mutable=False,
        ),
        "UpdateStart": _obj(
            {},
            description="Starts an update now. Scheduled runs keep to the update window; this admin call can run outside it.",
        ),
        "ManifestNetworkEntry": {
            **_obj(
                {
                    "host": {"type": "string", "description": "Lower-case DNS name, *.domain, or *. IP literals are refused."},
                    "host_setting": {"type": "string", "minLength": 1, "description": "Key of a string setting in the same manifest. Only a firm admin can save or change it, under Admin > Modules or through the admin settings API; a write with the module's own credentials is refused and audited, whatever network approval the module holds. The saved value names a mail or HTTPS server, LAN hosts included. For port 443 it's a bare host or an https URL with no port or port 443; for a mail port it's a bare host, or host:port when the port matches the entry. CONNECT reaches only the saved host. Unsafe addresses and the core's own interface subnets are refused."},
                    "port": {"type": "integer", "description": "Defaults to 443 for host. Required for host_setting: 25, 465, 587, 143, 993, or 443."},
                    "reason": {"type": "string", "minLength": 1, "maxLength": 500},
                    "required": {"type": "boolean", "default": True},
                },
                ["reason"],
                "Declared internet access. Set exactly one of host or host_setting. *.domain doesn't match the bare domain. Host * ignores its port.",
            ),
            "oneOf": [{"required": ["host"], "not": {"required": ["host_setting"]}}, {"required": ["host_setting", "port"], "not": {"required": ["host"]}, "properties": {"port": {"enum": [25, 465, 587, 143, 993, 443]}}}],
            "allOf": [{
                "if": {"properties": {"host": {"not": {"const": "*"}}}},
                "then": {"properties": {"port": {"minimum": 1, "maximum": 65535}}},
            }],
        },
        "ModuleReport": _obj(
            {"reason": {"type": "string", "minLength": 1, "maxLength": 500}},
            ["reason"], "Reports an installed marketplace module to the marketplace that lists it.",
        ),
        "ModuleReportAnswer": {"type":"object","additionalProperties":True,"description":"The marketplace's answer to the firm's report."},
        "Module": _obj(
            {
                "id": {"type": "string"},
                "name": {"type": "string"},
                "version": {"type": "string"},
                "enabled": {"type": "boolean"},
                "permissions": _arr(_obj({"scope": {"type": "string"}, "reason": {"type": "string", "description": "Declared reason from the signed manifest being approved."}, "required": {"type": "boolean"}, "approved": {"type": "boolean"}, "network": _ref("ManifestNetworkEntry")}, ["scope", "reason", "required", "approved"])),
                "replaces": _null(_enum(["time", "trust", "calendar"])),
                "status": _enum(["awaiting_approval", "installed", "disabled", "uninstalling"]),
                "startup": {**_enum(["pending_approval", "installed", "starting", "running", "failed"]), "description": "Actual bring-up beside status: pending_approval while permissions wait, installed after approval, starting while the container comes up, running when the supervisor reports it healthy, failed when start or health failed."},
                "last_error": {"type": "string", "description": "The last module-specific start or health error, or empty."},
                "price": {
                    "description": "Manifest price. The older string form fills price_display only; the structured form uses amount_cents, currency, interval, and note. The core never charges it.",
                    "oneOf": [
                        {"type": "string"},
                        _obj(
                            {
                                "amount_cents": _cents(),
                                "currency": {"type": "string", "minLength": 3, "maxLength": 3},
                                "interval": _enum(["month", "year"]),
                                "note": {"type": "string"},
                            },
                        ),
                    ],
                },
                "price_display": {
                    "type": "string",
                    "description": "Price text shown on the install screen.",
                },
            },
            ["id", "name", "version", "enabled", "permissions", "status", "startup", "last_error"],
            "An installed module. permissions includes network approvals named network:{host}:{port} or network-setting:{key}:{port}; * uses port 0. Network approvals never become API token scopes.",
        ),
        "ModuleContractLink": _obj(
            {
                "id": {"type": "string"},
                "contract": {"type": "string"},
                "consumer_id": {"type": "string"},
                "provider_id": {"type": "string"},
                "created_at": {"type": "string", "format": "date-time"},
            },
            ["id", "contract", "consumer_id", "provider_id", "created_at"],
            "An admin-approved link between a consumer module and a provider module for one named contract.",
        ),
        "ModuleContractLinkOption": _obj(
            {
                "contract": {"type": "string"},
                "consumer_id": {"type": "string"},
                "consumer_name": {"type": "string"},
                "provider_id": {"type": "string", "description": "Blank in state no_provider."},
                "provider_name": {"type": "string", "description": "Blank in state no_provider."},
                "state": {**_enum(["linked", "ready", "needs_approval", "module_off", "provider_taken", "no_provider"]), "description": "ready means createModuleContractLink works now. needs_approval: blocked_by names the module and the permission it still needs. module_off: one of the two is turned off. provider_taken: another provider serves the contract and the two can't both. no_provider: no installed module provides it."},
                "link_id": {"type": "string", "description": "The link to pass to deleteModuleContractLink. Blank unless state is linked."},
                "blocked_by": _null(_obj(
                    {
                        "module_id": {"type": "string"},
                        "module_name": {"type": "string"},
                        "permission": {"type": "string", "description": "The permission an admin still has to approve. Blank for other states."},
                    },
                    ["module_id", "module_name", "permission"],
                    "The module that keeps the two from being linked.",
                )),
            },
            ["contract", "consumer_id", "consumer_name", "provider_id", "provider_name", "state", "link_id", "blocked_by"],
            "A module, a contract it uses, and one installed module that provides it.",
        ),
        "ModuleSetupPlan": _obj(
            {
                "id": {"type": "string", "description": "Changes when any version, permission, or link in the plan does. Pass it as plan_id."},
                "modules": _arr(_obj(
                    {
                        "id": {"type": "string"},
                        "name": {"type": "string"},
                        "version": {"type": "string"},
                        "action": {**_enum(["install", "approve", "finish", "update"]), "description": "approve: it waits for its permissions. finish: approved earlier, but its install was cut off."},
                        "summary": {"type": "string", "description": "What the module does, in a line."},
                        "optional": {"type": "boolean", "description": "True for a module that all leaves out unless modules names it."},
                        "added_for": {"type": "string", "description": "Why the plan has a module nobody asked for. Blank for the others."},
                        "permissions": _arr(_obj({"scope": {"type": "string"}, "reason": {"type": "string"}, "required": {"type": "boolean"}, "approved": {"type": "boolean"}, "network": _ref("ManifestNetworkEntry")}, ["scope", "reason", "required", "approved"])),
                        "public_pages": _arr({"type": "string"}),
                        "public_operations": {**_arr({"type": "string"}), "description": "The calls a visitor to its public pages can make."},
                        "price": {"type": "string", "description": "What the module itself says it costs. Togavsu never charges it."},
                        "warning": {"type": "string", "description": "The marketplace's warning about this version. Blank when it has none."},
                    },
                    ["id", "name", "version", "action", "summary", "optional", "added_for", "permissions", "public_pages", "public_operations", "price", "warning"],
                )),
                "links": _arr(_obj(
                    {
                        "contract": {"type": "string"},
                        "for": {"type": "string", "description": "What the one uses the other for, in words."},
                        "consumer_id": {"type": "string"},
                        "consumer_name": {"type": "string"},
                        "provider_id": {"type": "string"},
                        "provider_name": {"type": "string"},
                    },
                    ["contract", "for", "consumer_id", "consumer_name", "provider_id", "provider_name"],
                )),
            },
            ["id", "modules", "links"],
            "What a module setup does. A module with nothing to do isn't listed.",
        ),
        "ModuleSetupRequest": _obj(
            {
                "modules": _arr({"type": "string"}),
                "all": {"type": "boolean"},
                "plan_id": {"type": "string", "description": "The id of the plan the person said yes to."},
                "decline": {"type": "object", "additionalProperties": _arr({"type": "string"}), "description": "Optional permissions to refuse: scopes by module id."},
            },
            [],
            "The yes to a plan from planModuleSetup, for modules or for all.",
        ),
        "ModuleSetupJob": _obj(
            {
                "id": {"type": "string", "description": "The module's id."},
                "name": {"type": "string"},
                "version": {"type": "string"},
                "action": _enum(["install", "approve", "finish", "update", "start"]),
                "state": _enum(["waiting", "running", "done", "failed"]),
                "message": {"type": "string", "description": "What went wrong. Blank otherwise."},
            },
            ["id", "name", "version", "action", "state", "message"],
            "One module of the latest setup.",
        ),
        "ModuleStaffBanner": _obj(
            {
                "module_id": {"type": "string"},
                "path": {"type": "string"},
                "height": {"type": "integer"},
                "src": {"type": "string"},
            },
            ["module_id", "path", "height", "src"],
            "One staff banner slot for an enabled module.",
        ),
        "ModuleInstall": _obj(
            {"source": _enum(["local", "marketplace"]), "listing_id": {"type": "string"}, "version": {"type": "string"}},
            ["source"],
            "Marketplace install. A local package goes to the same path as multipart.",
        ),
        "ModuleUpdate": _obj(
            {
                "source": _enum(["marketplace", "local"]),
                "version": {"type": "string", "description": "Required when source is marketplace. The package manifest supplies it for a local upload."},
            },
            ["source"],
            "Selects the next version. A local package goes to the same path as multipart.",
        ),
        "ModuleUpdateResult": _obj(
            {
                "module": _ref("Module"),
                "previous_version": {"type": "string"},
                "outcome": _enum(["updated", "awaiting_approval", "kept_previous"]),
            },
            ["module", "previous_version", "outcome"],
            "awaiting_approval: new permissions wait for an admin and the old version keeps running. kept_previous: a failed signature, migration, or health check left the installed version in place.",
        ),
        "ModulePermissions": _obj(
            {"decisions": _arr(_obj({"scope": {"type": "string"}, "decision": _enum(["approve", "decline"])}, ["scope", "decision"]))},
            ["decisions"],
            "Approves or declines scopes and network entries from the signed manifest. A network decision uses the scope key Module.permissions returns. The signed manifest decides what's required; a required flag on this request is ignored. "
            "Declining a required permission cancels the install. A declined optional permission stays off the token. "
            "When a new version asks for more, the previous version keeps running.",
        ),
        "ModuleUninstall": _obj(
            {"data": _enum(["keep", "delete"]), "confirmation": {"type": "string"}, "backup_id": _null(_uuid())},
            ["data", "confirmation"],
            "confirmation must equal the module id for keep and delete alike. delete drops the module's schema only after a backup. backup_id can name a completed backup from this installation, taken after the module was disabled and its data last changed; leave it empty and the core takes a new backup first.",
        ),
        "TrustedKey": _meta(
            {
                "name": {"type": "string"},
                "public_key_pem": {"type": "string"},
                "key_id": {"type": "string", "minLength": 1, "description": "SHA-256 key id of public_key_pem."},
                "built_in": {"type": "boolean", "readOnly": True, "description": "True for the Chariton Media (built in) key that ships with the core."},
                "removed": {"type": "boolean", "readOnly": True, "description": "True when built-in trust has been removed; false for ordinary local keys."},
            },
            ["name", "public_key_pem", "key_id", "built_in", "removed"],
            TRUSTED_KEY_DESCRIPTION,
        ),
        "DocTenderError": _obj(
            {"error": _ref("Problem")},
            ["error"],
            "Doc Tender error body. The running core wraps code and message as {\"error\": {\"code\": ..., \"message\": ...}}.",
        ),
        "TrustedKeyWrite": _obj({"name": {"type": "string", "minLength": 1}, "public_key_pem": {"type": "string", "minLength": 1}}, ["name", "public_key_pem"]),
        "DomainHandler": _obj(
            {"domain": _enum(["time", "trust", "calendar"]), "module_id": {"type": "string"}, "handler": _enum(["core", "module"])},
            ["domain", "handler"],
            "Which implementation serves the domain. Switching back to the core sets module_id empty and handler core. Core data stays readable.",
        ),
        "DomainHandlerWrite": _obj({"module_id": {"type": "string"}}, description="Empty module_id restores the core."),
        "MarketplaceListing": _obj(
            {
                "id": {"type": "string"},
                "name": {"type": "string"},
                "author": {"type": "string"},
                "version": {"type": "string"},
                "signing_key": {"type": "string", "minLength": 1, "description": "Author's verified signing key."},
                "permissions": _arr({"type": "string"}, "Scopes the module requests."),
                "network": _arr({"type": "string"}, "Plain-language internet destinations with their signed reasons."),
                "version_history": _arr(
                    _obj(
                        {"version": {"type": "string"}, "released_at": _dt()},
                        ["version", "released_at"],
                    )
                ),
                "price_note": {"type": "string", "description": "The provider's price text for the listing, including any provider disclaimer. Togavsu never sells or bills modules."},
                "flagged": {"type": "boolean"},
                "flag_note": {"type": "string"},
                "pulled": {"type": "boolean"},
                "notice": {"type": "string"},
            },
            ["id", "name", "author", "version", "signing_key", "permissions", "version_history", "price_note", "flagged", "pulled", "notice"],
            "A marketplace listing as the core shows it. The notice says the marketplace doesn't review modules.",
        ),
        "ModuleAlert": _meta(
            {"module_id": {"type": "string"}, "kind": _enum(["flag", "pull", "malware", "restore"]), "note": {"type": "string"}},
            ["module_id", "kind", "note"],
            "An alert sent to admins on the dashboard and by email.",
        ),
        "ContextToken": _obj(
            {
                "token": {"type": "string"},
                "expires_at": _dt(),
                "viewer_user_id": _uuid("The caller. A client can't name another user."),
                "roles": _arr(_ROLE, "The caller's roles. A client token never gains a firm role."),
                "matter_id": _null(_uuid()),
                "allowed_operations": _arr({"type": "string"}, "Operation ids this token may accompany."),
            },
            ["token", "expires_at", "viewer_user_id", "roles", "allowed_operations"],
            "Short-lived signed context, separate from the session cookie. A client's token covers only that client's own shared matter and the upload operations.",
        ),
        "ContextTokenRequest": _obj(
            {"matter_id": _null(_uuid())},
            description="The viewer is the signed-in caller. The body can't set user_id or roles.",
        ),
        "ModuleSecret": _obj(
            {
                "name": {
                    "type": "string",
                    "pattern": "^[a-z0-9/_-]{1,128}$",
                    "description": "Secret name. Matches the path; slash names are allowed.",
                },
                "value": {
                    "type": "string",
                    "minLength": 1,
                    "maxLength": 16384,
                    "description": "Clear secret value for the calling module only.",
                },
            },
            ["name", "value"],
            "One sealed secret, opened for the calling module.",
        ),
        "ModuleSecretWrite": _obj(
            {
                "value": {
                    "type": "string",
                    "minLength": 1,
                    "maxLength": 16384,
                    "description": "Clear secret value; sealed at rest with the core key.",
                },
            },
            ["value"],
            "Body for putModuleSecret.",
        ),
        "ModuleDevice": _obj(
            {
                "id": _uuid(),
                "module_id": _module_id(),
                "user_id": _uuid(),
                "name": {"type": "string"},
                "created_at": _dt(),
                "last_used_at": _dt(),
                "secret": {
                    "type": "string",
                    "description": "Clear device secret. Returned only from createModuleDeviceGrant.",
                },
            },
            ["id", "module_id", "user_id", "name", "created_at", "last_used_at"],
            "One module device grant. List leaves the secret out.",
        ),
        "ModuleDeviceWrite": _obj(
            {
                "module_id": _module_id("Installed module that declares device_connect."),
                "name": {"type": "string", "description": "Optional label for this device."},
            },
            ["module_id"],
            "Body for createModuleDeviceGrant.",
        ),
        "DeviceContextRequest": _obj(
            {
                "secret": {
                    "type": "string",
                    "minLength": 1,
                    "description": "Device grant secret from createModuleDeviceGrant or the device-connect page.",
                },
                "matter_id": _null(_uuid()),
            },
            ["secret"],
            "Body for exchangeModuleDeviceGrant.",
        ),
        "ManifestPrice": {
            "description": "Shown on the install screen. The core never charges it. A plain string is a price note.",
            "oneOf": [
                {"type": "string"},
                _obj(
                    {
                        "amount_cents": {"type": "integer", "minimum": 0},
                        "currency": {"type": "string", "description": "Three-letter code. Required when amount_cents is above 0."},
                        "interval": _enum(["month", "year"], "Required when amount_cents is above 0."),
                        "note": {"type": "string"},
                    },
                    [],
                ),
            ],
        },
        "ManifestContainer": {**_obj(
            {
                "image": {"type": "string", "minLength": 1},
                "digest": {"type": "string", "pattern": "^sha256:[0-9a-f]{64}$"},
                "port": {"type": "integer", "minimum": 1, "maximum": 65535},
                "events": {"type": "string", "description": "Module path that gets signed event webhooks."},
                "system_mail": {"type": "string", "description": "Module path that gets core system mail. Needs mail:system."},
                "data_dir": {"type": "string", "pattern": "^/[A-Za-z0-9._/-]{1,199}$", "description": "Folder where the module keeps its own files, such as /data. It gets a volume that stays through updates and goes into every backup. Leave it out if the module keeps everything in its database schema."},
                "quiesce": {"type": "string", "pattern": "^/[A-Za-z0-9._~/-]{0,199}$", "description": "Module path the core posts to around a backup: {\"action\":\"quiesce\",\"backup\":\"<id>\"} before the data folder is copied, and {\"action\":\"resume\",\"backup\":\"<id>\"} after. The module finishes its writes under way, holds new ones, and answers 2xx once it is quiet. Signed like event webhooks. Required when data_dir is set."},
            },
            ["image", "digest", "port"],
            "The image the supervisor runs, pinned by digest.",
        ), "dependentRequired": {"data_dir": ["quiesce"]}},
        "ManifestPermission": _obj(
            {
                "scope": {"type": "string", "minLength": 1},
                "required": {"type": "boolean", "default": True},
                "reason": {"type": "string"},
            },
            ["scope"],
            "One requested scope. Declining a required scope cancels the install.",
        ),
        "ManifestWidgetTarget": _obj(
            {
                "tab": {"type": "string", "description": "A tab id in this manifest."},
                "page": {"type": "string", "description": "A core page path on this site."},
                "params": _arr({"type": "string", "pattern": "^[a-z_][a-z0-9_]{0,62}$"}, "Filter parameters passed through."),
            },
            [],
            "Set exactly one of tab or page.",
        ),
        "ManifestSize": _obj({"w": {"type": "integer", "minimum": 1}, "h": {"type": "integer", "minimum": 1}}, ["w", "h"]),
        "ManifestWidget": _obj(
            {
                "id": {"type": "string", "minLength": 1},
                "title": {"type": "string", "minLength": 1},
                "path": {"type": "string", "pattern": "^/", "description": "Module path that serves the widget."},
                "size": _ref("ManifestSize"),
                "sizes": _arr(_ref("ManifestSize"), "Other grid sizes the widget may take."),
                "target": _ref("ManifestWidgetTarget"),
                "roles": _arr(_ROLE),
            },
            ["id", "title", "path", "target"],
            "A home-screen widget. Install refuses one without a click-through target.",
        ),
        "ManifestHelpPage": _obj(
            {
                "id": {"type": "string", "pattern": "^[a-z][a-z0-9_-]{0,62}$"},
                "title": {"type": "string", "minLength": 1},
                "body": {"type": "string", "description": "Markdown body. The core sanitizes it when it renders the page."},
                "keywords": _arr({"type": "string"}, "Search keywords."),
                "covers": _arr({"type": "string"}, "What this page covers. Each entry starts with the module id and a dot, such as matter-clock.hours, or with /modules/ and the module id. If any entry breaks this rule, core doesn't publish the guide and records the refusal as the module's last error."),
            },
            ["id", "title"],
            "One guide page.",
        ),
        "ManifestHelp": _obj(
            {
                "heading": {"type": "string", "description": "Guide heading. Defaults to the module name."},
                "pages": _arr(_ref("ManifestHelpPage")),
            },
            [],
            "Module guide. Install adds these pages to the help center, and an update replaces them.",
        ),
        "ManifestTab": _obj(
            {
                "id": {"type": "string", "pattern": "^[a-z][a-z0-9_-]{0,62}$"},
                "title": {"type": "string", "minLength": 1},
                "placement": _enum(["home", "matter", "client"]),
                "path": {"type": "string", "pattern": "^/", "description": "Path the module serves the tab at under /m/{module_id}, such as /tab. It starts with one slash and can't contain \"..\"."},
                "params": _arr({"type": "string", "pattern": "^[a-z_][a-z0-9_]{0,62}$"}, "Query parameters the core passes through."),
                "nav": {"type": "boolean", "default": True, "description": "False keeps a client tab out of portal navigation."},
            },
            ["id", "title", "placement", "path"],
            "A home, matter, or client tab.",
        ),
        "ManifestPhoneItem": _obj(
            {
                "id": {"type": "string", "pattern": "^[a-z][a-z0-9_-]{0,62}$"},
                "title": {"type": "string", "minLength": 1},
                "path": {"type": "string", "pattern": "^/"},
            },
            ["id", "title", "path"],
            "An action beside contact phone rows. Needs contacts:read.",
        ),
        "ManifestMatterItem": _obj(
            {
                "id": {"type": "string", "pattern": "^[a-z][a-z0-9_-]{0,62}$"},
                "kind": _enum(["panel", "action"]),
                "title": {"type": "string", "minLength": 1},
                "path": {"type": "string", "pattern": "^/"},
            },
            ["id", "kind", "title", "path"],
            "A matter-screen panel or action.",
        ),
        "ManifestLink": _obj(
            {
                "id": {"type": "string", "pattern": "^[a-z][a-z0-9_-]{0,62}$"},
                "title": {"type": "string", "minLength": 1},
                "path": {"type": "string", "pattern": "^/"},
                "section": _enum(["top", "communications", "documents", "litigation", "money", "intake", "activity", "system"], "Sidebar only."),
                "subgroup": {"type": "string", "description": "Sidebar only."},
                "icon": {"type": "string", "description": "Sidebar only. A name in the core icon set."},
                "order": {"type": "integer", "description": "Sidebar only."},
                "badge": _obj({"path": {"type": "string", "pattern": "^/"}, "tone": _enum(["normal", "warning"])}, ["path", "tone"], "Sidebar only."),
            },
            ["id", "title", "path"],
            "A sidebar entry, quick-create item, or search scope. A sidebar path must match a home tab.",
        ),
        "ManifestNotification": _obj(
            {
                "kind": {"type": "string", "pattern": "^[a-z][a-z0-9_]{0,47}$"},
                "label": {"type": "string", "minLength": 1},
                "default_channels": {"type": "array", "minItems": 1, "items": _enum(["in_app", "email"])},
            },
            ["kind", "label", "default_channels"],
            "A notification kind. The core names it {module_id}.{kind}.",
        ),
        "ManifestInboundWebhook": _obj(
            {
                "id": {"type": "string"},
                "path": {"type": "string"},
                "forward_authorization": {"type": "boolean", "default": False, "description": "Needs webhooks:authorization."},
            },
            ["id", "path"],
            "A provider webhook at POST /hooks/{module_id}/{id}.",
        ),
        "ManifestColumn": _obj(
            {
                "name": {"type": "string", "pattern": "^[a-z_][a-z0-9_]{0,62}$"},
                "attorney_only": {"type": "boolean", "description": "Shown to attorneys, staff and admins. Redacted for clients, accountants and a module reading as itself."},
            },
            ["name"],
        ),
        "ManifestExtension": _obj(
            {
                "name": {"type": "string", "pattern": "^[a-z_][a-z0-9_]{0,62}$"},
                "record": _enum(MODULE_DATA_RECORDS),
                "table": {"type": "string", "minLength": 1},
                "key": {"type": "string", "minLength": 1},
                "columns": {"type": "array", "minItems": 1, "items": _ref("ManifestColumn")},
            },
            ["name", "record", "table", "key", "columns"],
            "Extension table keyed by a core record's id, readable through include=.",
        ),
        "ManifestView": _obj(
            {
                "name": {"type": "string", "pattern": "^[a-z_][a-z0-9_]{0,62}$"},
                "record": _enum(MODULE_DATA_RECORDS),
                "key": {"type": "string", "minLength": 1},
                "columns": {"type": "array", "minItems": 1, "items": _ref("ManifestColumn")},
            },
            ["name", "record", "key", "columns"],
            "Read view keyed to one core record. include= needs scope views:{module_id}.{view}:read.",
        ),
        "ManifestCustomField": _obj(
            {
                "record": _enum(MODULE_DATA_RECORDS),
                "key": {"type": "string", "pattern": "^[a-z_][a-z0-9_]{0,62}$"},
                "label": {"type": "string", "minLength": 1},
                "type": {"type": "string"},
            },
            ["record", "key", "label"],
            "A field the module adds to a core record's Custom Fields card.",
        ),
        "ManifestData": _obj(
            {
                "extends": _arr(_ref("ManifestExtension")),
                "views": _arr(_ref("ManifestView")),
                "custom_fields": _arr(_ref("ManifestCustomField")),
            },
            [],
            "Optional data contribution. The core runs the package's migrations/NNNN_name.sql files in order.",
        ),
        "ManifestSetting": _obj(
            {
                "key": {"type": "string", "pattern": "^[a-z_][a-z0-9_]{0,62}$"},
                "label": {"type": "string"},
                "type": _enum(["string", "int", "bool", "enum"]),
                "default": {"type": "string"},
                "required": {"type": "boolean"},
                "secret": {"type": "boolean"},
                "options": _arr({"type": "string"}, "Required for an enum."),
            },
            ["key", "type"],
            "One field of the module's settings form.",
        ),
        "ManifestLayoutPage": _obj(
            {
                "id": {"type": "string", "pattern": "^[a-z][a-z0-9-]*$", "maxLength": 32},
                "title": {"type": "string", "minLength": 1, "maxLength": 80},
                "tabs": {
                    **_arr(_obj({"id": {"type": "string", "pattern": "^[a-z][a-z0-9-]*$", "maxLength": 32}, "title": {"type": "string", "minLength": 1, "maxLength": 80}}, ["id", "title"])),
                    "maxItems": 12,
                },
                "panels": {
                    **_arr(
                        _obj(
                            {
                                "id": {"type": "string", "pattern": "^[a-z][a-z0-9-]*$", "maxLength": 32},
                                "title": {"type": "string", "minLength": 1, "maxLength": 80},
                                "tab": {"type": "string", "description": "One of the page's tabs; empty on a page with tabs means the first tab."},
                                "side": {"type": "boolean", "description": "Starts in the side column."},
                                "hidden": {"type": "boolean", "description": "Starts hidden."},
                            },
                            ["id", "title"],
                        ),
                        "Panels in the order the screen draws them before anyone arranges it.",
                    ),
                    "minItems": 1,
                    "maxItems": 40,
                },
            },
            ["id", "title", "panels"],
            "A module screen whose panels each user arranges. The core keeps each user's arrangement and saved setups under the page id m.{module_id}.{id}, lists it in GET /api/v1/layout-pages while the module is enabled, and serves it to the module with its token and the frame's context token.",
        ),
        "ManifestAiTask": _obj(
            {"id": {"type": "string", "pattern": "^[a-z][a-z0-9_-]{0,62}$"}, "description": {"type": "string"}},
            ["id"],
            "A task the module runs through the core's AI settings. Needs ai:use.",
        ),
        "ManifestContractProvide": _obj(
            {
                "contract": {"type": "string", "pattern": "^[a-z][a-z0-9_-]*(\\.[a-z][a-z0-9_-]*)+$"},
                "many": {"type": "boolean"},
                "operations": {
                    "type": "array",
                    "minItems": 1,
                    "items": _obj({"name": {"type": "string", "pattern": "^[a-z][a-z0-9_-]{0,62}$"}, "path": {"type": "string", "pattern": "^/"}}, ["name", "path"]),
                },
            },
            ["contract", "operations"],
            "A contract this module provides. Needs contracts:provide.",
        ),
        "ModuleManifest": _obj(
            {
                "id": _module_id("Module slug, 2 to 42 characters: a lowercase letter, then lowercase letters, digits, or hyphens, ending in a letter or digit. It's the same pattern as the {module_id} path parameter. These core source and identity labels are reserved: core, upload, client_upload, editor, billing, drop_folder, ui, api_token, module, service, system, api, manual, timer, import."),
                "name": {"type": "string", "minLength": 1},
                "version": {"type": "string", "pattern": "^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$"},
                "author": {"type": "string", "minLength": 1},
                "homepage": {"type": "string"},
                "license": {"type": "string"},
                "price": _ref("ManifestPrice"),
                "container": _ref("ManifestContainer"),
                "network": {"type":"array","items":_ref("ManifestNetworkEntry"),"maxItems":32,"description":"Absent means the older unrestricted access; [] means no internet. A marketplace upload must include it."},
                "permissions": _arr(_ref("ManifestPermission")),
                "widgets": _arr(_ref("ManifestWidget")),
                "help": _ref("ManifestHelp"),
                "tabs": _arr(_ref("ManifestTab")),
                "contact_phone_items": _arr(_ref("ManifestPhoneItem")),
                "matter_items": _arr(_ref("ManifestMatterItem")),
                "sidebar": _arr(_ref("ManifestLink")),
                "quick_create": _arr(_ref("ManifestLink")),
                "search_scopes": _arr(_ref("ManifestLink")),
                "notifications": _arr(_ref("ManifestNotification")),
                "inbound_webhooks": _arr(_ref("ManifestInboundWebhook")),
                "client_home": {"type": "string", "description": "A client tab id. It's the portal landing tab."},
                "device_connect": {"type": "string", "description": "Module path the device-connect page sends to with #grant=."},
                "payment_processor": _obj(
                    {"destinations": {"type": "array", "minItems": 1, "items": _enum(["operating", "trust"])}},
                    ["destinations"],
                    "Registers the module as a payment processor. Needs payments:write, and trust:write for a trust destination.",
                ),
                "events": _arr({"type": "string", "pattern": "^[a-z_]+\\.([a-z_]+|\\*)$"}, "Event subscriptions such as matter.created or matter.*. Needs events:read."),
                "emits": _arr({"type": "string"}),
                "data": _ref("ManifestData"),
                "replaces": _enum(["", "time", "trust", "calendar"]),
                "settings": _arr(_ref("ManifestSetting")),
                "ai_tasks": _arr(_ref("ManifestAiTask")),
                "provides": _arr(_ref("ManifestContractProvide")),
                "consumes": _arr(_obj({"contract": {"type": "string", "pattern": "^[a-z][a-z0-9_-]*(\\.[a-z][a-z0-9_-]*)+$"}}, ["contract"]), "Needs contracts:call."),
                "public_pages": _arr(_obj({"path": {"type": "string", "pattern": "^/"}}, ["path"]), "Paths served at /p/{module_id}/ with no sign-in. Needs public_pages:serve."),
                "public_operations": _arr({"type": "string"}, "operationIds a public-page step token may call."),
                "staff_operations": _arr(
                    {"type": "string"},
                    "operationIds the module may call for a signed-in staff member only because it lists them here. adoptIntakeWorkflow is one.",
                ),
                "staff_banner": _obj(
                    {"path": {"type": "string", "pattern": "^/"}, "height": {"type": "integer", "minimum": 1, "maximum": 400}},
                    ["path", "height"],
                    "A slot above every staff page. Needs banner:show.",
                ),
                "layout_pages": {**_arr(_ref("ManifestLayoutPage"), "Module screens each user arranges, with unique ids."), "maxItems": 20},
            },
            ["id", "name", "version", "author", "container"],
            "Signed togavsu-module.yaml as JSON. The core refuses unknown fields at every level. "
            "A widget without a click-through target fails install. "
            "Install adds the help pages to the help center.",
        ),
        "ModulePackageUpload": _obj(
            {
                "package": {
                    "type": "string",
                    "contentMediaType": "application/octet-stream",
                    "description": "Signed module package bytes.",
                }
            },
            ["package"],
            "Multipart body for a local signed package. The JSON ModuleInstall body is the marketplace alternative on the same path.",
        ),
        "AiProvider": _obj(
            {
                "provider": _enum(["anthropic", "openai", "openai_compatible", "local"]),
                "configured": {"type": "boolean"},
                "last4": {"type": "string"},
                "base_url": {"type": "string"},
            },
            ["provider", "configured"],
            "Provider status. The API key is never returned.",
        ),
        "AiKey": _obj(
            {"api_key": {"type": "string"}, "base_url": {"type": "string"}},
            [],
            "Hosted providers need api_key. The local provider may send base_url alone, which keeps any stored key, or an empty api_key, which clears it.",
        ),
        "ProviderCheck": _obj({"ok": {"type": "boolean"}, "detail": {"type": "string"}}, ["ok"]),
        "AiCallRequest": _obj(
            {"task": {"type": "string", "minLength": 1}, "input": {"type": "object", "additionalProperties": True}, "matter_id": _null(_uuid())},
            ["task", "input"],
            "A module asks the core to run a model. The module never gets the provider key.",
        ),
        "AiCall": _meta(
            {
                "task": {"type": "string"},
                "provider": {"type": "string"},
                "model": {"type": "string"},
                "tokens_in": {"type": "integer", "minimum": 0},
                "tokens_out": {"type": "integer", "minimum": 0},
                "cost_micro_usd": {
                    "type": "integer",
                    "minimum": 0,
                    "description": "Sum of attempt costs in millionths of a US dollar; 15000 is $0.015. Zero means the call had no price.",
                },
                "fell_back": {"type": "boolean"},
                "attempts": _arr(_ref("AiCallAttempt")),
                "output": {"type": "object", "additionalProperties": True},
                "requester": {"type": "string"},
            },
            ["task", "provider", "model", "tokens_in", "tokens_out", "cost_micro_usd", "fell_back", "attempts", "requester"],
            "One AI call log row. cost_micro_usd is an integer count of millionths of a US dollar and equals the sum of attempts.",
            mutable=False,
        ),
        "AiCallAttempt": _obj(
            {
                "provider": {"type": "string"},
                "model": {"type": "string"},
                "status": {"type": "string"},
                "tokens_in": {"type": "integer", "minimum": 0},
                "tokens_out": {"type": "integer", "minimum": 0},
                "cost_micro_usd": {
                    "type": "integer",
                    "minimum": 0,
                    "description": "This attempt's cost in millionths of a US dollar, including a failed attempt that was billed.",
                },
            },
            ["provider", "model", "status", "tokens_in", "tokens_out", "cost_micro_usd"],
            "One provider attempt inside an AI call log row.",
        ),
        "ProblemReport": _meta({"page": {"type": "string"}, "message": {"type": "string"}, "user_id": _uuid()}, ["page", "message", "user_id"]),
        "ProblemReportWrite": _obj({"page": {"type": "string"}, "message": {"type": "string", "minLength": 1}}, ["message"]),
        "SeatCount": _obj(
            {"active_seats": {"type": "integer", "minimum": 0}, "by_role": {"type": "object", "additionalProperties": {"type": "integer"}}},
            ["active_seats", "by_role"],
            "Active seats a commercial host can bill from. Client-only users count in by_role but not in active_seats. No license key is checked.",
        ),
        "ConflictRecord": _meta(
            {
                "created_by": {"type": "string", "description": "Viewer user id or background module id."},
                "name": {"type": "string"},
                "aliases": _arr({"type": "string"}),
                "date_of_birth": _null(_date()),
                "relationship": _enum(["prior_client", "opposing_party", "related_party", "other"]),
                "scope": _enum(["client", "matter"]),
                "reason": _null({"type": "string", "description": "Attorney-only reason. Shown to attorneys, staff and admins. Null when none was given. Clients, accountants and a module reading as itself get the text [redacted]."}),
                "matter_id": _null(_uuid()),
                "from_date": _null(_date()),
                "to_date": _null(_date()),
                "source": {"type": "string"},
                "included": _ref("Included"),
            },
            ["name", "aliases", "relationship", "scope", "reason"],
        ),
        "ConflictRecordWrite": _obj(
            {
                "name": {"type": "string", "minLength": 1},
                "aliases": _arr({"type": "string"}),
                "date_of_birth": _null(_date()),
                "relationship": _enum(["prior_client", "opposing_party", "related_party", "other"]),
                "scope": _enum(["client", "matter"]),
                "reason": {"type": "string"},
                "matter_id": _null(_uuid()),
                "from_date": _null(_date()),
                "to_date": _null(_date()),
                "source": {"type": "string"},
            },
            ["name", "relationship", "scope"],
        ),
        "ConflictHit": _obj(
            {
                "id": _uuid(),
                "no_go": {"type":"object","properties":{"success":{"type":"boolean"},"audit_record_id":{"type":"string"},"errors":{"type":"array","items":{"type":"string"}}},"required":["success","errors"],"additionalProperties":False,"description":"Refund outcome and errors staff can see. It never holds a conflict reason."},
                "matched_record_type": _enum(["contact", "party", "conflict_record"]),
                "matched_id": _uuid(),
                "score": {"type": "integer", "minimum": 0, "maximum": 100},
                "name": {"type": "string"},
                "decision": _null(_enum(["clear", "escalate", "no_go"])),
                "reason": _null({"type": "string", "description": "Attorney-only decision reason. Shown to attorneys, staff and admins. Null when none was given. Clients, accountants and a module reading as itself get the text [redacted]."}),
            },
            ["id", "matched_record_type", "matched_id", "score", "name"],
        ),
        "ConflictCheck": _meta(
            {"created_by": {"type": "string", "description": "Viewer user id or background module id."}, "matter_id": _uuid(), "names": _arr({"type": "string"}), "no_go": {"type":"object","properties":{"success":{"type":"boolean"},"audit_record_id":{"type":"string"},"errors":{"type":"array","items":{"type":"string"},"description":"Warnings or sequence errors. A failure after a refund went out includes the refund's confirmation id and amount. The refund, its reversal, and any email already sent stand."}},"required":["success","errors"],"additionalProperties":False},
                "hits": _arr(_ref("ConflictHit"))},
            ["matter_id", "hits"],
            "Hits that score at or above practice.conflict_score_minimum, 60 by default. The core scores hits in its own code, outside the database.",
        ),
        "ConflictDecision": _obj(
            {"hit_id": _uuid(), "decision": _enum(["clear", "escalate", "no_go"]), "reason": {"type": "string"}},
            ["hit_id", "decision"],
            "An attorney, staff member, or admin records one decision, No-Go included. Attorneys, staff and admins read conflict reasons; any other caller gets them redacted. No-Go won't start without a client email and configured system mail. Before it calls LawPay, the core commits a refund-started mark. No-Go then tries to refund the latest completed LawPay operating card payment for the consultation, reverses that payment right away with the reason and refund id, and emails the client. One core transaction then clears the four intake fields, locks the client's portal user (or records that none was locked), sets status conflict_no_go and intake_conflicts_result no_go, and writes and checks the conflict audit seal. If the email or that transaction fails, the core changes roll back; the refund, its reversal, and any email already sent stand. A repeated decision reuses the refund id, amount, and timestamp of the first one. If writing the reversal fails, the core logs and shows the No-Go refund id and sends the missed-charge email. A refund-started mark with no reversal records the refund outcome as unknown: check the LawPay console. The core issues no second refund and never retries or queues one.",
        ),
        "PracticeArea": _meta(
            {
                "name": {"type": "string"},
                "matter_types": _arr({"type": "string"}),
                "stages": _arr({"type": "string"}),
                "active": {"type": "boolean"},
                "default_folders": _arr({"type": "string"}),
            },
            ["name", "matter_types", "stages", "active", "default_folders"],
        ),
        "PracticeAreaDirectoryEntry": _obj(
            {"id": _uuid(), "name": {"type": "string"}, "active": {"type": "boolean"}},
            ["id", "name", "active"],
            "Only these fields are returned to module service tokens and core-signed public steps. Viewer reads keep PracticeArea.",
        ),
        "PracticeAreaWrite": _obj(
            {
                "name": {"type": "string", "minLength": 1},
                "matter_types": _arr({"type": "string"}),
                "stages": _arr({"type": "string"}),
                "active": {"type": "boolean"},
                "default_folders": _arr({"type": "string"}),
            },
            ["name"],
        ),
        "County": _meta({"name": {"type": "string"}, "state": {"type": "string"}}, ["name", "state"]),
        "CountyWrite": _obj({"name": {"type": "string", "minLength": 1}, "state": {"type": "string", "minLength": 2, "maxLength": 2}}, ["name", "state"]),
        "ReferralSource": _meta(
            {
                "name": {"type": "string"},
                "kind": _enum(["person", "organization", "advertising", "web", "other"]),
                "contact_id": _null(_uuid()),
                "active": {"type": "boolean"},
            },
            ["name", "kind", "active"],
        ),
        "ReferralSourceWrite": _obj(
            {
                "name": {"type": "string", "minLength": 1},
                "kind": _enum(["person", "organization", "advertising", "web", "other"]),
                "contact_id": _null(_uuid()),
                "active": {"type": "boolean"},
            },
            ["name", "kind"],
        ),
        "PartyRole": _meta({"key": {"type": "string"}, "label": {"type": "string"}, "active": {"type": "boolean"}}, ["key", "label", "active"]),
        "PartyRoleWrite": _obj({"key": {"type": "string"}, "label": {"type": "string", "minLength": 1}, "active": {"type": "boolean"}}, ["label"]),
        "FeeItem": _meta(
            {
                "name": {"type": "string"},
                "description": {"type": "string"},
                "default_amount_cents": _cents(),
                "practice_area_id": _null(_uuid()),
                "active": {"type": "boolean"},
            },
            ["name", "description", "default_amount_cents", "active"],
            "A fee catalog item. Deactivating it leaves past invoices as they were.",
        ),
        "FeeItemWrite": _obj(
            {
                "name": {"type": "string", "minLength": 1},
                "description": {"type": "string"},
                "default_amount_cents": _cents(),
                "practice_area_id": _null(_uuid("A practice area the firm has; an unknown one is refused. null means any area.")),
                "active": {"type": "boolean"},
            },
            ["name", "default_amount_cents"],
        ),
        "ActivityType": _meta({"name": {"type": "string"}, "active": {"type": "boolean"}}, ["name", "active"]),
        "ActivityTypeWrite": _obj({"name": {"type": "string", "minLength": 1}, "active": {"type": "boolean"}}, ["name"]),
        "ExpenseType": _meta(
            {"name": {"type": "string"}, "active": {"type": "boolean"}, "markup_percent": _null({"type": "integer", "minimum": 0})},
            ["name", "active", "markup_percent"],
            "markup_percent is the type's own default markup for a new expense while billing.expense_markup_enabled is on; null means the firm default, billing.expense_markup_percent.",
        ),
        "ExpenseTypeWrite": _obj(
            {
                "name": {"type": "string", "minLength": 1},
                "active": {"type": "boolean"},
                "markup_percent": _null({"type": "integer", "minimum": 0, "maximum": 1000}),
            },
            ["name"],
            "markup_percent sets the type's own default markup; null clears it so the type uses the firm default.",
        ),
        "CustomFieldDefinition": _meta(
            {
                "record_type": _enum(["matter", "contact", "time_entry", "expense"]),
                "key": {"type": "string"},
                "label": {"type": "string"},
                "field_type": _enum(["text", "long_text", "number", "money", "date", "boolean", "pick_list", "contact"]),
                "sort_order": {"type": "integer"},
                "required": {"type": "boolean"},
                "practice_area_ids": _arr(_uuid(), "Empty means every practice area."),
                "options": _arr({"type": "string"}),
                "retired": {"type": "boolean"},
                "module_id": {"type": "string"},
            },
            ["record_type", "key", "label", "field_type", "sort_order", "required", "practice_area_ids", "retired"],
            "A custom field. Adding one doesn't change the database schema. Retiring one hides it and keeps its values.",
        ),
        "CustomFieldDefinitionWrite": _obj(
            {
                "record_type": _enum(["matter", "contact", "time_entry", "expense"]),
                "key": {"type": "string"},
                "label": {"type": "string", "minLength": 1},
                "field_type": _enum(["text", "long_text", "number", "money", "date", "boolean", "pick_list", "contact"]),
                "sort_order": {"type": "integer"},
                "required": {"type": "boolean"},
                "practice_area_ids": _arr(_uuid()),
                "options": _arr({"type": "string"}),
            },
            ["record_type", "label", "field_type"],
        ),
        "CustomFieldValue": _obj(
            {"definition_id": _uuid(), "key": {"type": "string"}, "value": {"description": "JSON value matching the field type."}},
            ["definition_id", "key"],
        ),
        "CustomFieldInput": {
            "description": "One custom-field value written with the record. Set exactly one value key, matching the definition type. Other properties are refused.",
            "oneOf": [
                _obj({"definition_id": _uuid(), "key": {"type": "string", "minLength": 1}, "text": {"type": "string"}}, ["definition_id", "key", "text"]),
                _obj({"definition_id": _uuid(), "key": {"type": "string", "minLength": 1}, "long_text": {"type": "string"}}, ["definition_id", "key", "long_text"]),
                _obj({"definition_id": _uuid(), "key": {"type": "string", "minLength": 1}, "number": {"type": "number"}}, ["definition_id", "key", "number"]),
                _obj({"definition_id": _uuid(), "key": {"type": "string", "minLength": 1}, "money_cents": {"type": "integer"}}, ["definition_id", "key", "money_cents"]),
                _obj({"definition_id": _uuid(), "key": {"type": "string", "minLength": 1}, "date": _date()}, ["definition_id", "key", "date"]),
                _obj({"definition_id": _uuid(), "key": {"type": "string", "minLength": 1}, "boolean": {"type": "boolean"}}, ["definition_id", "key", "boolean"]),
                _obj({"definition_id": _uuid(), "key": {"type": "string", "minLength": 1}, "pick": {"type": "string"}}, ["definition_id", "key", "pick"]),
                _obj({"definition_id": _uuid(), "key": {"type": "string", "minLength": 1}, "contact_id": _uuid()}, ["definition_id", "key", "contact_id"]),
            ],
        },
        "CustomFieldValuesWrite": _obj({"values": _arr(_ref("CustomFieldValue"))}, ["values"]),
        "ReportTable": _obj(
            {
                "report": {"type": "string"},
                "columns": _arr({"type": "string"}),
                "rows": {"type": "array", "items": {"type": "object", "additionalProperties": True}},
            },
            ["report", "columns", "rows"],
            "A report. format=csv returns the same rows as text/csv.",
        ),
        "BillingWorklist": _obj(
            {
                "flat_fee": _arr(_ref("FlatFeeRow")),
                "hourly": _arr(_ref("HourlyRow")),
            },
            ["flat_fee", "hourly"],
        ),
        "FlatFeeRow": _obj(
            {
                "matter_id": _uuid(),
                "client_id": _null(_uuid()),
                "flat_fee_cents": _null(_cents()),
                "trust_balance_cents": _signed_cents(),
                "status": _enum(["needs_fee_amount", "awaiting_trust_funds", "ready_to_apply", "collected"]),
            },
            ["matter_id", "trust_balance_cents", "status"],
        ),
        "HourlyRow": _obj(
            {"matter_id": _uuid(), "unbilled_cents": _cents()},
            ["matter_id", "unbilled_cents"],
        ),
        "FlatFeeApply": _obj(
            {
                "client_id": _uuid("Which client's trust is debited when the matter has more than one client."),
                "trust_account_id": _uuid("The active firm account that holds that client's matter balance."),
                "amount_cents": _cents("Explicit amount. The screen may prefill the matter's flat fee; the server never does."),
            },
            ["client_id", "trust_account_id", "amount_cents"],
            "Applies the flat fee from the named client and trust account. No other account on the matter is debited.",
        ),
        "LoginRequest": _obj({"email": {"type": "string", "format": "email"}, "password": {"type": "string"}}, ["email", "password"]),
        "LoginResponse": _obj(
            {
                "status": _enum(["totp_required", "enrollment_required", "authenticated"]),
                "totp_token": {"type": "string"},
                "enrollment_token": {"type": "string"},
                "user": _ref("User"),
                "csrf_token": {"type": "string"},
                "must_change_password": {"type": "boolean", "description": "True when the signed-in user must change a temporary password before other work."},
                "next": _enum(["totp", "enroll", "change_password", "ready"]),
            },
            ["status"],
            "totp_required carries totp_token and next=totp. enrollment_required carries enrollment_token, next=enroll and no session; the secret is returned by startTotpEnrollment or by first-run setup, not here. authenticated sets the session cookie and returns csrf_token. next=change_password means the session is open but the temporary password must be changed before the account is ready. next=ready means sign-in is complete.",
        ),
        "EnrollmentChallenge": _obj(
            {
                "status": {"const": "totp_enrollment_required"},
                "enrollment_token": {"type": "string"},
                "otpauth_uri": {"type": "string"},
                "secret": {"type": "string", "description": "Base32 TOTP secret, shown once."},
            },
            ["status", "enrollment_token", "otpauth_uri", "secret"],
            "Issued before a session exists. Send enrollment_token to confirmTotpEnrollment next.",
        ),
        "TotpResetChallenge": _obj(
            {
                "status": {"const": "totp_reset_pending"},
                "enrollment_token": {"type": "string", "minLength": 1},
                "expires_at": _dt("The token is refused after this time."),
                "otpauth_uri": {"type": "string"},
                "secret": {"type": "string", "description": "Pending base32 secret, shown once. It turns on only after confirmTotpReset."},
            },
            ["status", "enrollment_token", "expires_at", "otpauth_uri", "secret"],
            "Authenticated reset challenge. The current secret stays active until confirmTotpReset. The token is single-use.",
        ),
        "TotpResetConfirm": _obj(
            {
                "enrollment_token": {"type": "string", "minLength": 1},
                "code": {"type": "string", "minLength": 6, "maxLength": 8},
            },
            ["enrollment_token", "code"],
            "Confirms the pending reset. The caller is the signed-in user.",
        ),
        "EnrollmentStart": _obj(
            {"enrollment_token": {"type": "string", "minLength": 1}},
            ["enrollment_token"],
            "Token from a login response whose status is enrollment_required.",
        ),
        "EnrollmentConfirm": _obj(
            {
                "enrollment_token": {"type": "string", "minLength": 1},
                "code": {"type": "string", "minLength": 6},
            },
            ["enrollment_token", "code"],
            "Confirms the first TOTP code. No session is needed.",
        ),
        "SessionStarted": _obj(
            {
                "status": {"const": "authenticated"},
                "user": _ref("User"),
                "csrf_token": {"type": "string"},
                "recovery_codes": _arr({"type": "string"}),
                "must_change_password": {"type": "boolean"},
                "next": _enum(["change_password", "ready"]),
            },
            ["status", "user", "csrf_token", "recovery_codes"],
            "Session cookie plus the initial recovery codes, returned once. next=ready unless a temporary password still must be changed.",
        ),
        "TotpRequest": _obj({"totp_token": {"type": "string"}, "code": {"type": "string", "minLength": 6}}, ["totp_token", "code"]),
        "RecoveryLoginRequest": _obj({"totp_token": {"type": "string"}, "recovery_code": {"type": "string"}}, ["totp_token", "recovery_code"]),
        "PasswordResetRequest": _obj({"email": {"type": "string", "format": "email"}}, ["email"]),
        "PasswordResetConfirm": _obj({"token": {"type": "string"}, "new_password": {"type": "string", "minLength": 12}}, ["token", "new_password"]),
        "SetupStatus": _obj({"ready": {"type": "boolean"}, "setup_code_required": {"type": "boolean", "description": "True while setup is open. The code and its hash are never returned."}}, ["ready"]),
        "SetupRequest": _obj(
            {
                "setup_code": {"type": "string", "minLength": 1, "writeOnly": True, "description": "Current one-time code from the core install log or core setup-code. Case is ignored, as are spaces and hyphens."},
                "firm_name": {"type": "string", "minLength": 1},
                "time_zone": {"type": "string", "minLength": 1},
                "admin_name": {"type": "string", "minLength": 1},
                "admin_email": {"type": "string", "format": "email"},
                "password": {"type": "string", "minLength": 12},
                "backup_passphrase": {"type": "string", "minLength": 12},
            },
            ["setup_code", "firm_name", "time_zone", "admin_name", "admin_email", "password", "backup_passphrase"],
            "First-run setup requires the current setup code. A missing or wrong code returns 403 setup_code_invalid and writes no firm or account data. A second completed setup returns already_set_up. Two-factor enrollment is optional by default.",
        ),
        "Health": _obj({"status": {"type": "string", "const": "ok"}, "version": {"type": "string"}, "demo": {"type": "boolean", "description": "True only in a public demo build. Release images report false."}}, ["status", "version", "demo"]),
        "MailPassword": _obj({"password": {"type": "string", "minLength": 1}}, ["password"]),
        "MailTest": _obj({"to": {"type": "string", "format": "email"}}, ["to"]),
        "JsonRpcRequest": _obj(
            {
                "jsonrpc": {"const": "2.0"},
                "id": {"description": "Request id."},
                "method": {"type": "string"},
                "params": {"type": "object", "additionalProperties": True},
            },
            ["jsonrpc", "method"],
            "MCP JSON-RPC. Methods: initialize, ping, tools/list, and tools/call, plus the notifications/initialized notification. For tools/call, params.name is an operationId and params.arguments holds path parameters, query parameters, idempotency_key, and body. X-CSRF-Token is the HTTP header on POST /mcp, not a field of params.arguments. The running core needs a session or a bearer on every method except notifications/initialized.",
        ),
        "JsonRpcResponse": _obj(
            {
                "jsonrpc": {"const": "2.0"},
                "id": {"description": "Request id."},
                "result": {"description": "Tool result or tools list."},
                "error": {"type": "object", "additionalProperties": True},
            },
            ["jsonrpc"],
        ),
        "ScopeCatalogEntry": _obj({"scope": {"type": "string"}, "description": {"type": "string"}}, ["scope", "description"]),
    }
)

_apply_trust_result = copy.deepcopy(SCHEMAS["Payment"])
_apply_trust_result["properties"]["payments"] = {
    "type": "array",
    "description": "Every payment this apply-trust wrote. A flat-fee invoice with costs writes the fee payment and a second payment for the rest.",
    "items": _ref("Payment"),
}
_apply_trust_result["properties"]["applied_cents"] = _cents("Total cents applied across every payment this call wrote.")
_apply_trust_result["required"] = list(_apply_trust_result.get("required", [])) + ["payments", "applied_cents"]
_apply_trust_result["description"] = (
    "Apply-trust result. Payment fields describe the primary payment, which is the fee payment when a flat fee was settled. "
    "payments lists every payment written, and applied_cents is their total."
)
SCHEMAS["ApplyTrustResult"] = _apply_trust_result
SCHEMAS["InvoiceApplyTrustOption"] = _obj(
    {
        "trust_account_id": _uuid(),
        "label": {"type": "string", "description": "Distinct visible label for this eligible account."},
        "matter_id": _uuid(),
        "matter_label": {"type": "string"},
        "available_cents": _cents("Funds available on this account for the invoice matter now."),
        "client_id": _uuid(),
        "client_name": {"type": "string"},
    },
    ["trust_account_id", "label", "matter_id", "matter_label", "available_cents", "client_id"],
    "One active trust account that can fund the invoice.",
)
SCHEMAS["InvoiceApplyTrust"] = _obj(
    {
        "invoice_id": _uuid(),
        "need_choice": {"type": "boolean", "description": "True when more than one eligible account can fund the invoice."},
        "suggested_cents": _cents("Amount the apply-trust form prefills."),
        "options": {"type": "array", "items": _ref("InvoiceApplyTrustOption")},
    },
    ["invoice_id", "need_choice", "suggested_cents", "options"],
    "Eligible trust funding sources for an invoice. Inactive accounts are omitted.",
)

# Included is an open object. additionalProperties false with no properties rejects extensions.
SCHEMAS["Included"] = {
    "type": "object",
    "description": SCHEMAS["Included"]["description"],
    "additionalProperties": {"type": "object", "additionalProperties": True},
}


def _accept_included(schema: dict) -> None:
    """Optional included on the record, or on every oneOf branch of it. Never required."""
    branches = schema.get("oneOf")
    if branches:
        for branch in branches:
            _accept_included(branch)
        return
    schema.setdefault("properties", {}).setdefault("included", _ref("Included"))


# Every extension target's read schema carries optional included, so include= has somewhere to put rows.
# Pasu state and links are projections of the canonical native task service.
_pasu_version = {"type": "integer", "minimum": 1}
_pasu_due = {"anyOf": [{"type": "string", "format": "date"}, {"const": ""}]}
_pasu_in_progress = {
    "type": "boolean",
    "description": "Someone has started this open task. Its state stays open until it is done or waived, and closing it clears this.",
}
_pasu_details = {
    "title": {"type": "string", "minLength": 1, "maxLength": 250},
    "description": {"type": "string", "maxLength": 16000},
    "lane": {"type": "string", "minLength": 1, "maxLength": 80},
    "priority": _enum(["low", "normal", "high", "urgent"]),
    "due_on": _pasu_due,
}
_pasu_task = {
    **_pasu_details, "id": _uuid(), "matter_id": _null(_uuid()), "assignee_id": _null(_uuid()),
    "created_by": _uuid(), "created_at": _dt(), "updated_at": _dt(), "version": _pasu_version,
    "state": _enum(["open", "done", "waived"]), "in_progress": _pasu_in_progress, "source": _enum(["manual", "stage"]),
}
SCHEMAS.update({
    "PasuTask": _obj({**_pasu_task, "artifact": _ref("PasuArtifact"), "stage": _ref("PasuStage")}, list(_pasu_task)),
    "PasuTaskDraft": _obj({
        **_pasu_details, "matter_id": _null(_uuid()), "assignee_id": _null(_uuid()),
    }, ["title"]),
    "PasuTaskEdit": _obj({
        **_pasu_details, "version": _pasu_version, "state": _enum(["open", "done", "waived"]), "in_progress": _pasu_in_progress,
    }, ["version"]),
    "PasuTaskVersion": _obj({"version": _pasu_version}, ["version"]),
    "PasuTaskAssignment": _obj({"version": _pasu_version, "assignee_id": _null(_uuid())}, ["version", "assignee_id"]),
    "PasuTaskArtifactWrite": _obj({"version": _pasu_version, "artifact": _null(_ref("PasuArtifact"))}, ["version", "artifact"]),
    "PasuArtifact": _obj({"file_id": _uuid(), "version_id": _uuid()}, ["file_id", "version_id"]),
    "PasuStage": _obj({"run_id": _uuid(), "stage_id": _uuid(), "checkpoint_id": _uuid()}, ["run_id", "stage_id", "checkpoint_id"]),
    "PasuTaskComment": _obj({
        "id": _uuid(), "task_id": _uuid(), "created_by": _uuid(), "created_at": _dt(), "body": {"type": "string"},
    }, ["id", "task_id", "created_by", "created_at", "body"]),
    "PasuTaskCommentWrite": _obj({"body": {"type": "string", "minLength": 1, "maxLength": 16000}}, ["body"]),
    "PasuInboxItem": _obj({
        "id": _uuid(), "task_id": _uuid(), "sender_id": _uuid(), "recipient_id": _uuid(),
        "created_at": _dt(), "accepted_at": _null(_dt()), "accepted_task_version": _null(_pasu_version),
    }, ["id", "task_id", "sender_id", "recipient_id", "created_at", "accepted_at", "accepted_task_version"]),
    "PasuInboxDelegate": _obj({
        "recipient_id": _uuid(), "request_key": {"type": "string", "minLength": 1, "maxLength": 100},
    }, ["recipient_id", "request_key"]),
    "PasuInboxSend": _obj({
        "task_id": _uuid(), "recipient_id": _uuid(), "request_key": {"type": "string", "minLength": 1, "maxLength": 100},
    }, ["task_id", "recipient_id", "request_key"]),
})

# Pasu assistant (PASU-08) plans, runs and checkpoints are projections of the
# bounded assistant runtime. Stage artifacts reuse the PasuArtifact file+version
# pair. Checkpoints carry sanitized markers only, never provider text.
_pasu_assistant_kind = _enum(["document_summary", "scheduling_proposal", "draft"])
_pasu_assistant_version = {"type": "integer", "minimum": 1}
_pasu_assistant_stage = {
    "id": _uuid(), "position": {"type": "integer", "minimum": 1, "maximum": 6}, "kind": _pasu_assistant_kind,
    "title": {"type": "string", "minLength": 1, "maxLength": 250},
    "instructions": {"type": "string", "maxLength": 4000},
    "output_name": {"type": "string", "minLength": 1},
    "input_file_id": _uuid("Pinned input file."), "input_version_id": _uuid("Pinned input version."),
    "review_required": {"type": "boolean"}, "requires_assignment": {"type": "boolean"},
    "task_id": _uuid("Canonical Kanban task created by acceptance."),
    "depends_on": _arr({"type": "integer", "minimum": 1}, "Earlier stage positions this stage waits for."),
}
_pasu_assistant_stage_read = [
    "id", "position", "kind", "title", "output_name", "review_required", "requires_assignment", "depends_on",
]
_pasu_assistant_checkpoint = {
    "id": _uuid(), "stage_id": _uuid(), "attempt": {"type": "integer", "minimum": 1}, "actor": _uuid(),
    "created_at": _dt(), "finished_at": _dt("Set when the attempt finished."),
    "outcome": _enum(["started", "succeeded", "review", "failed"]),
    "connection_id": {"type": "string", "description": "Selected route; empty while an attempt is only started."},
    "model": {"type": "string", "description": "Selected model; empty while an attempt is only started."},
    "detail": {"type": "string", "description": "Sanitized failure marker; never provider text."},
    "checks": _arr(_ref("PasuAssistantCheck"), "Deterministic check results."),
    "artifact": _ref("PasuArtifact"),
}
_pasu_assistant_checkpoint_read = ["id", "stage_id", "attempt", "actor", "created_at", "outcome", "connection_id", "model", "checks"]
_pasu_assistant_stage_run = {
    "stage_id": _uuid(), "position": {"type": "integer", "minimum": 1}, "kind": _pasu_assistant_kind,
    "title": {"type": "string", "minLength": 1, "maxLength": 250},
    "state": _enum(["pending", "running", "failed", "completed", "review"]),
    "attempt": {"type": "integer", "minimum": 0}, "last_actor": _uuid(),
    "artifact": _ref("PasuArtifact"),
    "checkpoint": _ref("PasuAssistantCheckpoint"),
    "updated_at": _dt(),
}
_pasu_assistant_stage_run_read = ["stage_id", "position", "kind", "title", "state", "attempt", "updated_at"]
_pasu_assistant_run = {
    "id": _uuid(), "plan_id": _uuid(), "started_by": _uuid(), "started_at": _dt(), "updated_at": _dt(),
    "version": _pasu_assistant_version, "state": _enum(["in_progress", "paused", "completed"]),
    "finished_at": _dt("Set when the run completed."),
    "pause_reason": {"type": "string", "description": "Sanitized marker; empty when the run is not paused."},
    "stages": _arr(_ref("PasuAssistantStageRun"), "Stage progress in position order."),
}
_pasu_assistant_run_read = ["id", "plan_id", "started_by", "started_at", "updated_at", "version", "state", "pause_reason", "stages"]
_pasu_assistant_plan = {
    "id": _uuid(), "matter_id": _null(_uuid("Plan matter; null is a matterless office plan.")),
    "created_by": _uuid(), "created_at": _dt(), "updated_at": _dt(), "version": _pasu_assistant_version,
    "title": {"type": "string", "minLength": 1, "maxLength": 250},
    "objective": {"type": "string", "minLength": 1, "maxLength": 4000},
    "state": _enum(["proposed", "accepted", "rejected"]),
    "decided_by": _uuid(), "decided_at": _dt(),
    "stages": _arr(_ref("PasuAssistantStage")),
    "run": _ref("PasuAssistantRun"),
}
_pasu_assistant_plan_read = ["id", "matter_id", "created_by", "created_at", "updated_at", "version", "title", "objective", "state", "stages"]
SCHEMAS.update({
    "PasuAssistantStage": _obj(dict(_pasu_assistant_stage), list(_pasu_assistant_stage_read)),
    "PasuAssistantCheck": _obj({"name": {"type": "string", "minLength": 1}, "passed": {"type": "boolean"}},
        ["name", "passed"]),
    "PasuAssistantModel": _obj({
        "connection_id": {"type": "string", "minLength": 1},
        "connection_revision": {"type": "integer", "minimum": 1},
        "model": {"type": "string", "minLength": 1},
        "availability": _enum(["unknown", "available", "unavailable"]),
    }, ["connection_id", "connection_revision", "model", "availability"]),
    "PasuAssistantCheckpoint": _obj(dict(_pasu_assistant_checkpoint), list(_pasu_assistant_checkpoint_read)),
    "PasuAssistantStageRun": _obj(dict(_pasu_assistant_stage_run), list(_pasu_assistant_stage_run_read)),
    "PasuAssistantRun": _obj(dict(_pasu_assistant_run), list(_pasu_assistant_run_read)),
    "PasuAssistantPlan": _obj(dict(_pasu_assistant_plan), list(_pasu_assistant_plan_read)),
    "PasuAssistantOrientation": _obj({
        "plan_id": _uuid(), "matter_id": _null(_uuid()),
        "objective": {"type": "string", "minLength": 1, "maxLength": 4000},
        "data_class": _enum(["general", "protected"]),
        "stage": _ref("PasuAssistantStage"),
        "depends_on": _arr(_ref("PasuAssistantStageRun"), "Dependency stages with their current run states."),
        "checkpoints": _arr(_ref("PasuAssistantCheckpoint"), "Attempt history, oldest first."),
        "models": _arr(_ref("PasuAssistantModel"), "Approved bot-stage routes for this data class."),
    }, ["plan_id", "matter_id", "objective", "data_class", "stage", "depends_on", "checkpoints", "models"]),
    "PasuAssistantStageDraft": _obj({
        "kind": _pasu_assistant_kind, "title": {"type": "string", "minLength": 1, "maxLength": 250},
        "instructions": {"type": "string", "maxLength": 4000},
        "output_name": {"type": "string", "minLength": 1},
        "input_file_id": _null(_uuid()), "input_version_id": _null(_uuid()),
        "review_required": {"type": "boolean"}, "requires_assignment": {"type": "boolean"},
        "depends_on": _arr({"type": "integer", "minimum": 1}, "Earlier stage positions only; acyclic by construction."),
    }, ["kind"]),
    "PasuAssistantPropose": _obj({
        "matter_id": _null(_uuid("Plan matter; null proposes a matterless office plan.")),
        "objective": {"type": "string", "minLength": 1, "maxLength": 4000},
        "title": {"type": "string", "minLength": 1, "maxLength": 250},
        "input_file_id": _null(_uuid()), "input_version_id": _null(_uuid()),
        "stages": _arr(_ref("PasuAssistantStageDraft"), "Explicit stage list; omitted proposes from the objective using the documented keyword and ordinary-draft rules."),
    }, ["objective"]),
    "PasuAssistantEdit": _obj({
        "version": _pasu_assistant_version, "title": {"type": "string", "minLength": 1, "maxLength": 250},
        "objective": {"type": "string", "minLength": 1, "maxLength": 4000},
        "stages": _arr(_ref("PasuAssistantStageDraft"), "Full replacement stage list, 1 to 6 stages."),
    }, ["version", "stages"]),
    "PasuAssistantDecision": _obj({"version": _pasu_assistant_version, "decision": _enum(["accept", "reject"])},
        ["version", "decision"]),
    "PasuAssistantExecute": _obj({
        "connection_id": {"type": "string", "minLength": 1}, "connection_revision": {"type": "integer", "minimum": 1},
        "model": {"type": "string", "minLength": 1},
    }, ["connection_id", "connection_revision", "model"]),
    "PasuAssistantReview": _obj({"decision": _enum(["approve", "reject"])}, ["decision"]),
})


for _key, _schema_name, _scope, _reads in CORE_EXTENSION_TARGETS:
    _accept_included(SCHEMAS[_schema_name])


def _query(name: str, schema: dict, description: str, required: bool = False) -> dict:
    return {"name": name, "in": "query", "required": required, "schema": schema, "description": description}


QUERY = {
 "phone_id": _query("phone_id", _ref("Uuid"), "Contact phone id."),
    "e164": _query(
        "e164",
        {"type": "string", "pattern": "^\\+[1-9][0-9]{6,14}$"},
        "Phone number in E.164 form, such as +15555550100. Encode the plus as %2B.",
    ),
    "page": _query(
        "page",
        {
            "type": "string",
            "maxLength": 77,
            "pattern": "^(?:[a-z0-9][a-z0-9-]{0,63}|m\\.[a-z][a-z0-9-]{0,40}[a-z0-9]\\.[a-z][a-z0-9-]{0,31})$",
            "default": "home",
        },
        "The page whose layout this is: home (the default), a core page GET /api/v1/layout-pages lists, such as matter, or a module page id m.<module>.<page>. A core id is at most 64 characters. A module id is m. plus a module id of 2 to 42 characters, a dot, and a page id of 1 to 32 characters, 77 characters at most.",
    ),
    "cursor": {
        "name": "cursor",
        "in": "query",
        "required": False,
        "schema": {"type": "string"},
        "description": "Opaque cursor from page.next_cursor.",
    },
    "limit": {
        "name": "limit",
        "in": "query",
        "required": False,
        "schema": {"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
        "description": "Page size. Defaults to api.page_size, or to the list's own page-size setting; api.max_page_size caps it.",
    },
    "include": _query(
        "include",
        {"type": "string"},
        "Comma-separated module-id.view names to join. Example: matter-clock.targets.",
    ),
    "format": _query("format", _enum(["json", "csv"]), "json is the default. csv returns text/csv."),
    "q": _query("q", {"type": "string"}, "Case-insensitive substring."),
    "pickable": _query(
        "pickable",
        {"type": "boolean"},
        "When true, leaves out closed, archived and conflict no-go matters, as the forms that create or assign leave them out.",
    ),
    "tab": _query(
        "tab",
        {"type": "string"},
        "Lists only the settings on this tab, such as agents_api or doc_tender. Each row's tab field holds the same ids. An unknown tab returns an empty list. A module caller gets its one row either way.",
    ),
    "archived": _query("archived", {"type": "boolean"}, "Filter by the archived flag. Default lists omit archived rows."),
    "kind": _query("kind", {"type": "string"}, "Kind filter. The operation description lists the values."),
    "tag": _query("tag", {"type": "string"}, "Tag filter."),
    "email": _query("email", {"type": "string"}, "Exact-match contact email filter, for service-call lookups."),
    "phone": _query("phone", {"type": "string"}, "Exact-match contact phone filter in E.164, for service-call lookups."),

    "matter_id": _query("matter_id", _ref("Uuid"), "Matter filter."),
    "contact_id": _query("contact_id", _ref("Uuid"), "Contact filter."),
    "status": _query("status", {"type": "string"}, "Status filter."),
    "user_id": _query("user_id", _ref("Uuid"), "User filter."),
    "author_id": _query("author_id", _ref("Uuid"), "Note author filter."),
    "from_date": _query("from_date", _date(), "Inclusive start date."),
    "to_date": _query("to_date", _date(), "Inclusive end date."),
    "from_time": _query("from_time", _dt(), "Inclusive start timestamp."),
    "to_time": _query("to_time", _dt(), "Exclusive end timestamp."),
    "scope": _query("scope", {"type": "string"}, "Search scope: all, matters, people, invoices, files, or a module scope."),
    "billable": _query("billable", {"type": "boolean"}, "Billable filter."),
    "invoice_id": _query("invoice_id", _ref("Uuid"), "Invoice filter."),
    "trust_account_id": _query("trust_account_id", _ref("Uuid"), "Trust account filter."),
    "flag_scope": _query("flag_scope", _enum(["matter", "client", "account"]), "Trust flag scope. matter, client, or account."),
    "client_id": _query("client_id", _ref("Uuid"), "Client contact filter."),
    "actor_kind": _query("actor_kind", _ACTOR, "Activity actor kind."),
    "actor_id": _query("actor_id", _ref("Uuid"), "Activity actor id."),
    "audit_actor_id": _query("actor_id", {"type": "string"}, "A user's UUID, or a module id, as the rows return it in actor_id."),
    "entity_type": _query("entity_type", {"type": "string"}, "Audit entity type."),
    "entity_id": _query("entity_id", {"type": "string"}, "Audit entity id."),
    "folder_id": _query("folder_id", _ref("Uuid"), "Folder filter."),
    "category_id": _query("category_id", _ref("Uuid"), "Category filter."),
    "document_type_id": _query("document_type_id", {"type": "string"}, "Document type filter: a type's key, as files return it, or its id."),
    "trashed": _query("trashed", {"type": "boolean"}, "Trash filter. Default is false."),
    "attorney_only": _query("attorney_only", {"type": "boolean"}, "Attorney-only file filter."),
    "library": _query("library", {"type": "boolean"}, "Library file filter. When true, only firm library files; when false, only non-library files."),
    "practice_area_id": _query("practice_area_id", _ref("Uuid"), "Practice area filter."),
    "active": _query("active", {"type": "boolean"}, "Active filter."),
    "role": _query("role", _ROLE, "Role filter. Matches users who hold this role."),
    "ids": {
        "name": "ids",
        "in": "query",
        "required": False,
        "style": "form",
        "explode": True,
        "schema": {
            "type": "array",
            "maxItems": 100,
            "items": {"$ref": "#/components/schemas/Uuid"},
        },
        "description": "Up to 100 user ids. When set, only those users are returned.",
    },
    "origin": _query("origin", _enum(["togavsu", "external"]), "Event origin filter. external returns events that came in from an outside calendar."),
    "view": _query("view", _enum(["day", "week", "month", "busy", "occupancy"]), "Calendar view. busy returns occupancy only. It requires user_id, from_time, and to_time and refuses the matter_id and kind filters."),
    "disposition": _query("disposition", _enum(["inline", "attachment"]), "Download disposition."),
    "confirm": _query("confirm", {"type": "boolean"}, "Must be true to download a quarantined version."),
    "confirm_quarantine": _query("confirm_quarantine", {"type": "boolean"}, "Must be true to download a quarantined file. Omitted or false returns quarantine_confirmation_required with no bytes."),
    "pinned": _query("pinned", {"type": "boolean"}, "Pinned note filter."),
    "read": _query("read", {"type": "boolean"}, "Read notification filter."),
    "billing_type": _query("billing_type", _BILLING, "Matter billing type."),
    "responsible_user_id": _query("responsible_user_id", _ref("Uuid"), "Lead attorney filter."),
    "record_type": _query("record_type", {"type": "string"}, "Custom field record type."),
    "screen": _query("screen", {"type": "string"}, "Guide topic screen id."),
    "section_id": _query("section_id", _ref("Uuid"), "Help section filter."),
    "as_of": _query("as_of", _date(), "Report as-of date."),
    "ai_task": _query("task", {"type": "string"}, "AI task filter, such as labeling, categorizing, ocr, summaries, or a module task."),
    "ai_provider": _query("provider", _enum(["anthropic", "openai", "compatible", "local"]), "AI provider filter."),
    "ai_module_id": _query("module_id", {"type": "string"}, "Module that asked. Calls the core made itself have no module."),
    "custom": {
        "name": "custom",
        "in": "query",
        "required": False,
        "style": "deepObject",
        "explode": True,
        "schema": {"type": "object", "additionalProperties": {"type": "string"}},
        "description": "Custom field filters, as custom[key]=value.",
    },
}

PARAM_SCHEMA = {
    "piece": {"type": "integer", "minimum": 0, "maximum": 1000},
    "token": {"type": "string", "minLength": 32},
    "setting_key": _ref("SettingKey"),
    "module_id": _module_id(),
    "contract": {
        "type": "string",
        "minLength": 3,
        "maxLength": 128,
        "pattern": r"^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)+$",
        "description": "Named, versioned module service contract, such as phone.provider.v1.",
    },
    "operation": {
        "type": "string",
        "minLength": 1,
        "maxLength": 63,
        "pattern": "^[a-z][a-z0-9_-]{0,62}$",
        "description": "Operation name on a provided module contract.",
    },
    "hook_id": {
        "type": "string",
        "minLength": 1,
        "maxLength": 63,
        "pattern": "^[a-z][a-z0-9_-]{0,62}$",
        "description": "Inbound webhook id from the module manifest.",
    },
    "name": {
        "type": "string",
        "minLength": 1,
        "maxLength": 128,
        "pattern": "^[a-z0-9/_-]{1,128}$",
        "description": "Module secret name. It may include /, as in qbo/client_secret.",
    },
    "domain": _enum(["time", "trust", "calendar"]),
    "provider": _enum(["anthropic", "openai", "openai_compatible", "local"]),
    "role": _ROLE,
    "panel": {
        "type": "string",
        "pattern": "^[a-z0-9][a-z0-9._-]{0,191}$",
        "description": "A panel id from GET /api/v1/layout-pages, or a module panel named module.<module>.<item>.",
    },
    "op": _enum(["hide", "show", "up", "down", "side", "main"]),
    "widget_id": _enum(
        [
            "my-time",
            "running-timer",
            "unbilled",
            "my-open-matters",
            "upcoming-deadlines",
            "todays-calendar",
            "trust-alerts",
            "replenishment-requests",
            "ar-aging",
            "recent-activity",
            "pending-conflict-checks",
            "module-alerts",
        ]
    ),
    "report_id": _enum(
        [
            "unbilled-time",
            "time-by-user",
            "ar-aging",
            "payments-received",
            "write-offs",
            "trust-balances",
            "trust-client-ledger",
            "trust-account-ledger",
            "reconciliations",
            "doc-tender-spend",
        ]
    ),
    "secret": {"type": "string", "minLength": 20},
    "share_token": {"type": "string", "pattern": "^[A-Za-z0-9_-]{43}$"},
    "name": {
        "type": "string",
        "pattern": "^[a-z0-9/_-]{1,128}$",
        "description": "Module secret name. It may include slashes.",
    },
    "page_id": {"type": "string", "minLength": 1},
    "listing_id": {"type": "string", "minLength": 1},
    "topic_id": {"type": "string", "minLength": 1},
}

COMPONENTS = {
    "securitySchemes": {
        "sessionCookie": {
            "type": "apiKey",
            "in": "cookie",
            "name": "togavsu_session",
            "description": "Browser session cookie. HTTP-only, Secure, SameSite=Lax. Unsafe cookie requests send X-CSRF-Token.",
        },
        "bearerAuth": {
            "type": "http",
            "scheme": "bearer",
            "bearerFormat": "togavsu-token",
            "description": "Revocable bearer token for an agent or a module. The token needs the operation's scopes, and the role check still runs.",
        },
    },
    "parameters": {
        "idempotencyKey": {
            "name": "Idempotency-Key",
            "in": "header",
            "required": False,
            "schema": {"type": "string", "minLength": 1, "maxLength": 200},
            "description": "Optional on writes, 1 to 200 characters. The same key and body replay the stored response for api.idempotency_retention_hours (24 by default). The same key with a different body returns idempotency_conflict.",
        },
        "csrfToken": {
            "name": "X-CSRF-Token",
            "in": "header",
            "required": False,
            "schema": {"type": "string"},
            "description": "Required when the session cookie authenticates an unsafe method. Ignored for a bearer token. Sending both the cookie and a bearer token returns 400 validation on field authorization; this document calls that ambiguous_auth.",
        },
    },
    "headers": {
        "RequestId": {
            "description": "Request id.",
            "schema": {"type": "string", "format": "uuid"},
        },
        "RetryAfter": {
            "description": "Seconds to wait.",
            "schema": {"type": "integer", "minimum": 0},
        },
        "Allow": {
            "description": "Methods this path accepts. GET routes also list HEAD.",
            "schema": {"type": "string"},
        },
    },
    "responses": {},
    "schemas": SCHEMAS,
}

_PROBLEM_CONTENT = {
    "application/problem+json": {"schema": _ref("Problem")},
    "application/json": {"schema": _ref("Problem")},
}
_DOC_TENDER_ERROR_CONTENT = {"application/json": {"schema": _ref("DocTenderError")}}
COMPONENTS["responses"] = {
    "Problem": {"description": "A problem+json error. Some billing payment errors send the same fields as application/json.", "content": _PROBLEM_CONTENT},
    "Unauthorized": {"description": "Missing or invalid authentication.", "content": _PROBLEM_CONTENT},
    "Forbidden": {"description": "Signed in, but the role or scope doesn't allow this.", "content": _PROBLEM_CONTENT},
    "NotFound": {
        "description": "The record is missing, or the caller's role or client scope doesn't reach it. The body is the same either way.",
        "content": _PROBLEM_CONTENT,
    },
    "Conflict": {"description": "The write conflicts with the record's current state, or an Idempotency-Key was reused with a different body.", "content": _PROBLEM_CONTENT},
    "Unprocessable": {"description": "The body or a batch failed validation. A failed batch writes nothing.", "content": _PROBLEM_CONTENT},
    "TooManyRequests": {
        "description": "Too many requests. The running core allows each bearer token security.api_rate_per_minute requests a minute, 600 by default. Some module service calls also have their own limit for each module, modules.service_call_limit.<operationId>, 120 a minute by default.",
        "headers": {"Retry-After": {"$ref": "#/components/headers/RetryAfter"}},
        "content": _PROBLEM_CONTENT,
    },
    "InternalError": {
        "description": "The core could not finish the request. The body is code internal with a message.",
        "content": _PROBLEM_CONTENT,
    },
    "MethodNotAllowed": {
        "description": "The path is mounted, but this method is not. The body is the plain ServeMux text Method Not Allowed.",
        "headers": {"Allow": {"$ref": "#/components/headers/Allow"}},
        "content": {"text/plain": {"schema": {"type": "string", "const": "Method Not Allowed\n"}}},
    },
    "DocTenderProblem": {"description": "A Doc Tender error. The body wraps the problem as {\"error\": {...}}.", "content": _DOC_TENDER_ERROR_CONTENT},
    "DocTenderUnauthorized": {"description": "Missing or invalid authentication.", "content": _DOC_TENDER_ERROR_CONTENT},
    "DocTenderForbidden": {"description": "Signed in, but the role or scope doesn't allow this.", "content": _DOC_TENDER_ERROR_CONTENT},
    "DocTenderNotFound": {
        "description": "The record is missing, or the caller's role or client scope doesn't reach it. The body is the same either way.",
        "content": _DOC_TENDER_ERROR_CONTENT,
    },
    "DocTenderConflict": {"description": "The write conflicts with the record's current state, or an Idempotency-Key was reused with a different body.", "content": _DOC_TENDER_ERROR_CONTENT},
    "DocTenderUnprocessable": {"description": "The body or a batch failed validation. A failed batch writes nothing.", "content": _DOC_TENDER_ERROR_CONTENT},
    "DocTenderTooManyRequests": {
        "description": "Too many requests.",
        "headers": {"Retry-After": {"$ref": "#/components/headers/RetryAfter"}},
        "content": _DOC_TENDER_ERROR_CONTENT,
    },
    "DocTenderInternalError": {
        "description": "Doc Tender could not finish the request. The body wraps code internal with a message.",
        "content": _DOC_TENDER_ERROR_CONTENT,
    },
}

# Setting catalog is extension data, not a schema.
SETTINGS_CATALOG = SETTINGS
