"""Component schemas for the Togavsu OpenAPI 3.1 proposal."""

from __future__ import annotations

import copy

from contract.metadata import CORE_EXTENSION_TARGETS, CORE_PAGE_TARGETS, MODULE_ID_PATTERN, MODULE_SENDER_DESCRIPTION, TRUSTED_KEY_DESCRIPTION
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
]


def _trust_reversal_schema() -> dict:
    """Read response only. A client cannot post this shape through TrustEntryWrite."""
    return _obj(
        {
            "id": _uuid(),
            "created_at": _dt(),
            "created_by": _uuid("User who posted the compensation, or the nil id for System."),
            "trust_account_id": _uuid(),
            "client_id": _uuid(),
            "matter_id": _uuid(),
            "entry_type": {"const": "reversal"},
            "amount_cents": {
                "type": "integer",
                "not": {"const": 0},
                "description": "Signed cents. Negative debits the client and pairs with direction debit. Positive credits the client and pairs with direction credit.",
            },
            "direction": _enum(["credit", "debit"], "debit undoes a deposit. credit undoes a withdrawal, transfer, or refund."),
            "method": _PAY_METHOD,
            "description": {"type": "string"},
            "reverses_entry_id": _uuid("The original ledger row. This compensation does not edit that row."),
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


def _trust_entry_schema(*, read: bool, adjustment: bool) -> dict:
    non_adjust = ["deposit", "withdrawal", "transfer_to_operating", "refund"]
    properties = {
        "trust_account_id": _uuid(),
        "client_id": _uuid(),
        "matter_id": _uuid(),
        "method": _PAY_METHOD,
        "description": {"type": "string", "minLength": 1} if not read else {"type": "string"},
        "reverses_entry_id": _null(_uuid()),
    }
    required = ["trust_account_id", "client_id", "matter_id", "entry_type", "amount_cents", "method", "description"]
    if adjustment:
        properties["entry_type"] = {"const": "adjustment"}
        properties["amount_cents"] = {
            "type": "integer",
            "not": {"const": 0},
            "description": "Signed cents. Positive credits the client. Negative debits the client.",
        }
        properties["adjustment_direction"] = _enum(
            ["credit", "debit"],
            "credit matches a positive amount. debit matches a negative amount.",
        )
        required.append("adjustment_direction")
    else:
        properties["entry_type"] = _enum(non_adjust)
        properties["amount_cents"] = _cents("Zero or greater. Direction comes from entry_type, not from the sign.")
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


def _date(description: str = "Calendar date.") -> dict:
    return {"type": "string", "format": "date", "description": description}


def _cents(description: str = "Integer cents, zero or greater.") -> dict:
    return {"type": "integer", "minimum": 0, "description": description}


def _signed_cents(description: str = "Integer cents. Negative is a balance or an adjustment, not a ledger amount.") -> dict:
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
        "description": description or 'Plain text, or {"redacted": true} when the caller cannot read an attorney-only value.',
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


def _meta(extra: dict, required: list[str], description: str = "", mutable: bool = True) -> dict:
    properties = {
        "id": _uuid(),
        "created_at": _dt(),
        "created_by": _uuid("User who created the row, or the nil id for System."),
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
            patch["properties"]["status"] = _enum(
                ["prospect", "open", "on_hold"],
                "PATCH may move among prospect, open, and on_hold. closed is closeMatter only. A closed matter is not updated here.",
            )
            patch["description"] = (
                "Ordinary matter updates. Omitted fields stay as they are. "
                "status cannot be closed and cannot change a closed matter. "
                "closeMatter closes. reopenMatter restores the status from before the close."
            )
            generated["MatterWritePatch"] = patch
            continue
        if name.endswith("Write"):
            patch = copy.deepcopy(schema)
            patch.pop("required", None)
            note = " Patch: every field is optional."
            patch["description"] = (patch.get("description") or name) + note
            if name == "CalendarEventWrite":
                patch["properties"]["video"] = _null(_ref("CalendarVideoPatch"))
            generated[name + "Patch"] = patch
    schemas.update(generated)
    return schemas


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
    "Seeded party roles. The admin can add more; those use their own key.",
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
    """One flag shape. scope is const so matter, client, and account do not overlap."""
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
            "Attorney-only text withheld from this caller. Events, webhooks, file summaries, and history rows use this same object.",
        ),
        "Uuid": _uuid(),
        "Role": _ROLE,
        "Problem": _obj(
            {
                "type": {"type": "string", "format": "uri", "description": "Problem type URI under the firm origin."},
                "title": {"type": "string"},
                "status": {"type": "integer"},
                "code": _enum(PROBLEM_CODES),
                "detail": {"type": "string"},
                "request_id": _uuid("Request id, also sent as X-Request-Id."),
                "errors": _arr(_ref("FieldError")),
            },
            ["type", "title", "status", "code", "detail", "request_id"],
            "Error body for every non-2xx JSON response.",
        ),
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
                "next_cursor": _null({"type": "string", "description": "Opaque cursor. Null is the last page."}),
            },
            ["limit", "next_cursor"],
            "Cursor page. The client passes next_cursor back as the cursor parameter.",
        ),
        "Included": _obj(
            {},
            description="Module extension rows keyed by module-id.view. A table that is not keyed to this core record cannot be included.",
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
                "identifier": _redacted({"type": "string"}, "SSN or EIN. Redacted without attorney-only access, including for an accountant."),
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
                "identifier": {"type": "string", "description": "SSN or EIN. Stored encrypted. Never returned in the clear to a caller without attorney-only access."},
                "identifier_kind": _null(_enum(["ssn", "ein"])),
                "entity_type": {"type": "string"},
                "formation_state": {"type": "string"},
                "formation_date": _null(_date()),
                "source": {"type": "string"},
                "custom_fields": _arr(_ref("CustomFieldInput")),
            },
            ["kind"],
            "Writable contact fields. full_name is computed. custom_fields is written in the same transaction as the contact. Required definitions that apply must be present.",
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
            "Postal address. History is a new row, not an overwrite of an effective range.",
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
                "intake_dob": _null(_date("Core matter intake date of birth; separate from custom fields.")),
                "opposing_party": _null({"type": "string"}),
                "situation_brief": _null({"type": "string"}),
                "intake_flags": _arr({"type": "string"}),
                "intake_conflicts_result": {"type":"string", "readOnly":True, "description":"Core sets no_go after the No-Go transaction and seal succeed."},
                "stage": {"type": "string"},
                "case_number": {"type": "string"},
                "state_case_number": {"type": "string"},
                "court": {"type": "string"},
                "county_id": _null(_uuid()),
                "client_position": {"type": "string"},
                "opened_on": _date(),
                "closed_on": _null(_date("Last close date. Reopen does not clear it.")),
                "close_reason": {"type": "string"},
                "status_before_close": _null(_MATTER_STATUS),
                "statute_of_limitations_on": _null(_date()),
                "billing_type": _BILLING,
                "flat_fee_cents": _null(_cents()),
                "matter_rate_cents": _null(_cents()),
                "responsible_attorney_user_id": _null(_uuid()),
                "assigned_staff_user_ids": _arr(_uuid()),
                "referral_source_id": _null(_uuid()),
                "evergreen_minimum_cents": _null(_cents()),
                "pro_bono": {"type": "boolean"},
                "zero_fee": {"type": "boolean", "description": "Zero fee is not pro bono. These matters drop out of AR aging and collections."},
                "also_asked_about_practice_area_id": _null(_uuid()),
                "unchecked_conflicts": {"type": "boolean", "description": "True until every party has a conflict check."},
                "archived": {"type": "boolean", "description": "Set by archiveMatter. Distinct from closed."},
                "custom_fields": _arr(_ref("CustomFieldValue")),
                "glance": _ref("MatterGlance"),
                "included": _ref("Included"),
            },
            ["number", "name", "practice_area_id", "status", "billing_type", "opened_on", "pro_bono", "zero_fee", "unchecked_conflicts", "archived", "custom_fields", "glance"],
            "A matter for staff. A client receives MatterClient. Walled matters are omitted for a caller who is not on the wall.",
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
            "The client allowlist for matter JSON and MCP. A field that is not here is not returned.",
        ),
        "MatterWrite": _obj(
            {
                "name": {"type": "string", "minLength": 1},
                "practice_area_id": _uuid(),
                "status": _MATTER_STATUS,
                "intake_dob": _null(_date("Core matter intake date of birth; separate from custom fields.")),
                "opposing_party": _null({"type": "string"}),
                "situation_brief": _null({"type": "string"}),
                "intake_flags": _arr({"type": "string"}),
                "stage": {"type": "string"},
                "case_number": {"type": "string"},
                "state_case_number": {"type": "string"},
                "court": {"type": "string"},
                "county_id": _null(_uuid()),
                "client_position": {"type": "string"},
                "opened_on": _date(),
                "statute_of_limitations_on": _null(_date()),
                "billing_type": _BILLING,
                "flat_fee_cents": _null(_cents()),
                "matter_rate_cents": _null(_cents()),
                "responsible_attorney_user_id": _null(_uuid()),
                "assigned_staff_user_ids": _arr(_uuid()),
                "referral_source_id": _null(_uuid()),
                "evergreen_minimum_cents": _null(_cents()),
                "pro_bono": {"type": "boolean"},
                "zero_fee": {"type": "boolean"},
                "also_asked_about_practice_area_id": _null(_uuid()),
                "custom_fields": _arr(_ref("CustomFieldInput")),
            },
            ["name", "practice_area_id", "billing_type", "opened_on"],
            "Writable matter fields. The four intake fields are core fields written by intake modules through core. Conflict No-Go is a fixed lifecycle status, independent of admin stages. number is assigned. Close and reopen use their own methods. custom_fields is written in the same transaction. A required field for this practice area must be present.",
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
            "At a Glance card.",
        ),
        "CloseMatter": _obj({"reason": {"type": "string"}}, [], "Close reason. The close is stored even when warnings are present."),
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
            "Close result. warnings does not stop the close. The preview method returns the same shape and writes nothing.",
        ),
        "ReopenMatter": _obj({"reason": {"type": "string", "minLength": 1}}, ["reason"], "Required reason. The previous status is restored. Close date and close reason stay on the record."),
        "MergeRequest": _obj({"survivor_id": _uuid("Record that remains.")}, ["survivor_id"]),
        "MergeResult": _obj(
            {
                "survivor_id": _uuid(),
                "archived_id": _uuid(),
                "modules_relinked": _arr(_obj({"module_id": {"type": "string"}, "rows": {"type": "integer", "minimum": 0}}, ["module_id", "rows"])),
            },
            ["survivor_id", "archived_id", "modules_relinked"],
            "Merge moves module foreign keys in the same transaction and archives the other record. It does not hard-delete.",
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
        "MatterWall": _obj(
            {
                "matter_id": _uuid(),
                "user_ids": _arr(_uuid(), "Users allowed through the wall. Empty removes the wall."),
            },
            ["matter_id", "user_ids"],
            "Replacement set of users on the wall. Anyone else loses the matter from lists, search, widgets, reports, and the API.",
        ),
        "MatterMarker": _meta(
            {
                "matter_id": _uuid(),
                "marker_id": _uuid(),
                "practice_area_id": _null(_uuid("Set when the marker is Also asked about.")),
            },
            ["matter_id", "marker_id"],
            "A marker pinned to a matter. Pro bono and zero fee are also booleans on the matter.",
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
            "Own-namespace marker. The module id comes from the signed token, not this body.",
        ),
        "ModuleMarker": _meta(
            {
                "label": {"type": "string", "minLength": 1, "maxLength": 40},
                "color": {"type": "string", "pattern": "^#[0-9A-Fa-f]{6}$"},
                "active": {"type": "boolean"},
                "module_id": _module_id("Signed module that owns this marker."),
                "namespace": _module_id("Same value as module_id. Firm markers are not stored on this route."),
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
                    "description": "Module that moved the agreement to sent; only that module may service-call it to signed (CORE-25).",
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
                "rich_text": {"type": "boolean", "description": "True when an agent or module wrote the note. The server sanitizes it before display."},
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
            "custom_fields is written in the same transaction as the time entry. Definitions follow the matter's practice area.",
        ),
        "Timer": _meta(
            {
                "matter_id": _null(_uuid("The timer's matter. Null until one is picked; saving needs a matter.")),
                "user_id": _uuid(),
                "started_at": _dt(),
                "accumulated_seconds": {"type": "integer", "minimum": 0, "description": "Seconds already counted. Pause stores them. Resume does not zero them."},
                "status": _enum(["running", "paused"]),
                "description": {"type": "string", "description": "What the work is. Copied to the time entry when the timer is saved or stopped."},
                "activity_type_id": _null(_uuid("Activity type chosen for the time entry, if any.")),
            },
            ["matter_id", "user_id", "started_at", "accumulated_seconds", "status"],
            "An active timer: running or paused. List and resume return only these. stopTimer returns StoppedTimer instead. accumulated_seconds survives pause and resume. A user has at most billing.timers_active_max active timers (default 3, as in the staff portal).",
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
            "Terminal timer. status is stopped. It is not an active timer and is not returned by list or resume.",
        ),
        "TimerWrite": _obj(
            {"matter_id": _uuid("Optional. A timer may start with no matter; the matter is picked before it saves."), "description": {"type": "string"}},
            None,
            "Starts a timer for the caller, on a matter or with no matter yet. If a paused timer already exists for that user and matter, the server resumes it and keeps accumulated_seconds instead of creating a second timer. One timer per matter. Starting a timer past billing.timers_active_max (default 3) is a 409 conflict.",
        ),
        "TimerPatch": _obj(
            {"matter_id": _null(_uuid("The new matter, or null to clear it; the timer then keeps running with no matter until one is picked before it saves.")), "description": {"type": "string"}, "activity_type_id": _uuid()},
            None,
            "Changes the timer's matter, description or activity type. Omitted fields stay as they are; matter_id null clears the matter. Moving to a matter that already has the caller's active timer is a conflict.",
        ),
        "TimerSave": _obj(
            {
                "matter_id": _uuid("Defaults to the timer's matter. Required one way or the other."),
                "user_id": _uuid("Defaults to the caller."),
                "worked_on": _date("Defaults to today."),
                "increments": {"type": "integer", "minimum": 1, "description": "Defaults to the timed seconds rounded up to the firm's increment, at least one increment."},
                "description": {"type": "string", "description": "Defaults to the timer's description. Required one way or the other."},
                "activity_type_id": _uuid("Defaults to the timer's activity type. Required one way or the other."),
                "billable": {"type": "boolean"},
            },
            None,
            "Stops the timer and saves one reviewed time entry from it: this body is the review (the Timers popout's save form sends it), so the entry is finished and needs_review is false. stopTimer, which stops without a review, creates a draft that needs review.",
        ),
        "TimerStopResult": _obj(
            {"timer": _ref("StoppedTimer"), "time_entry": _ref("TimeEntry")},
            ["timer", "time_entry"],
            "Stopping a timer creates one draft time entry. timer.status is stopped and timer.time_entry_id is that time entry.",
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
            "custom_fields is written in the same transaction as the expense. Definitions follow the matter's practice area.",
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
                "status": _INVOICE_STATUS,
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
                "sent_at": _null(_dt()),
                "paid_at": _null(_dt()),
                "client_message": {"type": "string"},
                "internal_notes": {"type": "string", "description": "Staff only. Absent from InvoiceClient."},
                "imported": {"type": "boolean", "description": "Opening-invoice import marker (CORE-37)."},
                "import_source": {
                    "type": "string",
                    "enum": ["form", "csv", "api"],
                    "description": "How the opening invoice was imported.",
                },
                "external_ref": {"type": "string", "description": "Firm-unique import key; re-runs skip matching rows."},
                "document_of_record_file_id": {
                    "type": "string",
                    "format": "uuid",
                    "description": "Original invoice PDF shown instead of a render (CORE-37).",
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
                "imported": {"type": "boolean", "description": "Opening-invoice import marker (CORE-37)."},
                "document_of_record_file_id": {
                    "type": "string",
                    "format": "uuid",
                    "description": "Original invoice PDF shown instead of a render (CORE-37).",
                },
                "document_of_record_version_id": {
                    "type": "string", "format": "uuid", "readOnly": True,
                    "description": "Immutable file version pinned when the invoice was imported.",
                },
            },
            ["id", "matter_id", "number", "issued_on", "status", "lines", "subtotal_cents", "adjustment_cents", "interest_cents", "total_cents", "amount_paid_cents", "balance_due_cents"],
            "The client allowlist for invoice JSON, CSV, and MCP. A field that is not here is not returned, including a field added to the staff invoice later.",
        ),
        "InvoiceClientHistoryEntry": _obj(
            {
                "at": _dt(),
                "actor_kind": _ACTOR,
                "field": _enum(["status", "total_cents", "amount_paid_cents", "balance_due_cents", "sent_at", "paid_at", "client_message", "lines"]),
            },
            ["at", "actor_kind", "field"],
            "Client invoice history. old_value and new_value are absent. internal_notes is not a field.",
        ),
        "InvoicePatch": _obj(
            {
                "client_message": {"type": "string"},
                "internal_notes": {"type": "string"},
                "dispute_status": {"type": "string"},
                "dispute_notes": {"type": "string"},
                "issued_on": _date(),
            },
            description="Fields that can change after the invoice leaves draft. Draft lines, fee items, and the adjustment use updateInvoiceDraft.",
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
            "One row result, identical in preview and commit. Row is one-based; index is zero-based. A failed batch writes nothing, including rows marked ok.",
        ),
        "InvoiceWrite": _obj(
            {
                "matter_id": _uuid(),
                "number": {"type": "string", "minLength": 1},
                "issued_on": _date(),
                "due_on": _date("Optional due date on opening and historic imports (CORE-37)."),
                "status": _INVOICE_STATUS,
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
                "client_message": {"type": "string"},
                "internal_notes": {"type": "string", "description": "Staff invoice only. Omitted from a client projection."},
                "external_ref": {"type": "string", "description": "Firm-unique import key; re-runs skip matching rows."},
                "document_of_record_file_id": {
                    "type": "string",
                    "format": "uuid",
                    "description": "Original invoice PDF shown instead of a render (CORE-37).",
                },
                "document_of_record_version_id": {
                    "type": "string", "format": "uuid", "readOnly": True,
                    "description": "Immutable file version pinned when the invoice was imported.",
                },
                "source": {
                    "type": "string",
                    "enum": ["form", "csv", "api"],
                    "description": "Opening import channel (CORE-37). The core sets imported and import_source from this; do not send those response-only fields on write.",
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
            "One invoice in a bulk import. Every amount is integer cents. The batch is rejected unless subtotal, adjustment, interest, total, payments, write-off, and balance reconcile. Opening imports may set source, external_ref, document_of_record_file_id and due_on (CORE-37).",
        ),
        "InvoiceDraftRequest": {
            "description": (
                "Drafts unbilled time and expenses for one matter, a list of matters, or a date range. "
                "A flat-fee matter bills the fee. Exactly one selector is set: matter_id, or matter_ids, or from_date with to_date. "
                "A date range does not require a matter id. The server drafts only matters the caller is allowed to bill."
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
                    "Draft authorized matters with unbilled work on these dates. matter_id is not required.",
                ),
            ],
        },
        "InvoiceSend": _obj(
            {"deliver": _enum(["email", "file"])},
            ["deliver"],
            "email sends the PDF by system mail and marks the invoice sent. file marks it sent without mail; the PDF is GET .../pdf.",
        ),
        "Reason": _obj({"reason": {"type": "string", "minLength": 1}}, ["reason"]),
        "ApplyTrust": _obj(
            {
                "client_id": _uuid("The client whose trust is debited. A matter can have more than one client."),
                "trust_account_id": _uuid("The active firm account that holds this client's matter balance. The server does not pick another account."),
                "amount_cents": _cents("Explicit amount. The server does not substitute the balance."),
            },
            ["client_id", "trust_account_id", "amount_cents"],
            "Moves trust funds from the named account to operating, posts one ledger entry, and applies a payment to the invoice.",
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
                "trust_account_id": _null(_uuid("Set when destination is trust. Null when destination is operating.")),
                "trust_entry_id": _null(_uuid()),
                "fee_type": {"type":"string"},
                "is_pro_bono": {"type":"boolean"},
                "source": {"type": "string", "description": "manual, api, lawpay or a module id."},
                "refunded_cents": _cents("Sum of pending and completed refunds. Read-only."),
                "refund_state": _enum(["none", "partial", "full"], "Read-only aggregate. Payment status stays completed."),
                "replenishment_request_id": _null(_uuid("Optional active replenishment this trust payment satisfies.")),
                "imported": {
                    "type": "boolean",
                    "description": "True when this is the amount-paid-to-date payment from an opening invoice import: method other, no money moved (CORE-37).",
                },
                "included": _ref("Included"),
            },
            ["contact_id", "matter_id", "amount_cents", "destination", "method", "status", "source", "trust_account_id", "refunded_cents", "refund_state"],
            "A payment. Amount, destination, and trust account do not change after create. A correction is a reversal. Refunds update refunded_cents and refund_state only. Opening-import amount-paid posts set imported true.",
        ),
        "PaymentWrite": {
            "description": "Records a payment. Standard and emergency consultation fee_type values on operating payments use the current consult-fees setting for every method, unless is_pro_bono. Off or unset consultation fees are refused. destination trust requires trust_account_id of an active authorized firm account. destination operating omits trust_account_id. internal_transfer is reserved for apply-trust.",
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
                "reference_number": {"type": "string"},
                "status": _enum(["pending", "completed"]),
            },
            ["amount_cents", "reason"],
            "Creates a refund on a completed payment. status defaults to pending. Zero or more than the remaining amount is refund_exceeds_payment.",
        ),
        "PaymentRefundStatusWrite": _obj(
            {"status": _enum(["pending", "completed", "failed"])},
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
            "Pending may become completed or failed. The same status is idempotent and writes nothing. "
            "Completed, failed, and reversed do not move through this method. "
            "A settled correction is reversePayment, which needs trust:withdraw when the payment posted trust. "
            "Sending failed for a completed payment is rejected. reversed cannot become completed.",
        ),
        "ProcessorInitializationWrite": {
            "description": "Asks the core to authorize one registered processor. destination trust requires trust_account_id. destination operating omits it. The grant is delivered to the module and is not in this request.",
            "oneOf": [
                _obj(
                    {
                        "processor_module_id": _module_id(),
                        "contact_id": _uuid(),
                        "matter_id": _uuid(),
                        "amount_cents": _cents(),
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
                        "destination": {"const": "trust"},
                        "trust_account_id": _uuid(),
                        "invoice_id": _null(_uuid()),
                        "replenishment_request_id": _null(_uuid()),
                    },
                    ["processor_module_id", "contact_id", "matter_id", "amount_cents", "destination", "trust_account_id"],
                ),
            ],
        },
        "ProcessorInitialization": _obj(
            {
                "id": _uuid(),
                "payment_id": _uuid("Reserved at authorization. createPayment must use this id and cannot insert a second payment for this initialization."),
                "processor_module_id": _module_id(),
                "contact_id": _uuid(),
                "matter_id": _uuid(),
                "amount_cents": _cents(),
                "destination": _PAY_DEST,
                "trust_account_id": _null(_uuid("Null when destination is operating.")),
                "invoice_id": _null(_uuid()),
                "replenishment_request_id": _null(_uuid()),
                "status": _enum(["authorized", "denied"]),
                "expires_at": _dt(),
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
            "Bounded processor capability issued by the core. It is not an admin grant and it does not require a signed-in viewer.",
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
            "A firm trust bank account. The full account number is not stored.",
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
                "An adjustment amount is signed: positive credits the client and negative debits the client. "
                "A reversal is read-only compensation: amount_cents is signed, direction is debit when the amount is negative, "
                "and reverses_entry_id names the original row. TrustEntryWrite does not accept entry_type reversal."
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
            "The entry is posted. flags is non-empty when the matter, client, or account balance went below zero.",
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
            "description": "One balance the caller can tie to an owner. matter sets client_id and matter_id. client sets client_id. account sets trust_account_id.",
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
            "description": "A below-zero flag for a matter, a client, or a trust account. Email goes to the admins and the responsible attorney.",
            "oneOf": [
                _trust_flag_schema("matter", ["client_id", "matter_id"]),
                _trust_flag_schema("client", ["client_id"]),
                _trust_flag_schema("account", ["trust_account_id"]),
            ],
        },
        "TrustFlagResolve": _obj({"note": {"type": "string", "minLength": 1}}, ["note"], "An attorney or admin resolves the flag with a note."),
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
                "amount_cents": _cents("Requested amount. Renamed from amount_requested_cents for the client allowlist."),
                "message": {"type": "string"},
                "status": _enum(["active", "satisfied", "cancelled"]),
                "created_at": _dt(),
            },
            ["id", "matter_id", "amount_cents", "message", "status", "created_at"],
            "The client allowlist for replenishment JSON and MCP. A field that is not here is not returned.",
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
                "date": _date("Calendar date of the ledger entry (UTC date of created_at)."),
                "type": {"type": "string", "description": "Ledger entry_type as shown to the client."},
                "amount_cents": _signed_cents("Ledger amount for this entry."),
                "description": {"type": "string"},
            },
            ["date", "type", "amount_cents", "description"],
            "One ledger entry naming the calling client. No account numbers and no other client's figures.",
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
            "A monthly reconciliation. Differences are stored, including zero.",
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
        "BindingContractEvent": _obj(
            {"contract": {"type":"string", "minLength":1}, "event": {"type":"string", "minLength":1},
             "event_id": {"type":"string", "format":"uuid"}, "occurred_at": _dt(),
             "data": {"type":"object", "additionalProperties":True}},
            ["contract", "event", "event_id", "occurred_at", "data"],
            "Binding batch 2 event, unchanged to all approved linked consumers. Contract equals route; event cannot use a core event namespace. Deduplicate event_id permanently.",
        ),
        "TargetedContractEvent": _obj(
            {"id":{"type":"string", "minLength":1}, "contract":{"type":"string", "minLength":1},
             "consumer_id":{"type":"string", "minLength":1}, "occurred_at":_dt(),
             "action":{"type":"string", "minLength":1}, "payload":{}},
            ["id", "contract", "consumer_id", "occurred_at", "action"],
            "Also accepted unchanged: targeted 2f envelope, delivered only to consumer_id. Existing action-prefix rules apply.",
        ),
        "ProcessorPaymentRecord": _obj(
            {"intent_id":{"type":"string", "pattern":"^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$"},
             "matter_id":_uuid(), "contact_id":_uuid()},
            ["intent_id", "contact_id"],
            "Record an approved operating receipt once, bound to the consuming module and newly created matter (contact must be its party), or a newly created contact when matter_id is omitted. No viewer or provider call. Money fields are forbidden; repeats return the same Payment.",
        ),
        "CalendarOccupancyBlock": _obj(
            {"starts_at":_dt(), "ends_at":_dt(), "all_day":{"type":"boolean"}}, ["starts_at", "ends_at", "all_day"],
            "Service-only firm-wide occupancy under calendar:read, including events on walled matters only when they have no assigned attendee user (no active attendee users; inactive users do not count). Start/end and all_day only: all_day is the sole widening of the times-only shape; exact requested interval overlap; no identifiers, video or other details.",
        ),
        "CalendarBusyBlock": _obj(
            {"starts_at": _dt(), "ends_at": _dt(), "all_day": {"type": "boolean"}},
            ["starts_at", "ends_at", "all_day"],
            "Occupancy only, including walled events. No event, matter, attendee or author identifiers or details.",
        ),
        "ProcessorPaymentWrite": _obj(
            {"intent_id": {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$"},
             "amount_cents": {"type": "integer", "minimum": 1}, "destination": {"const": "operating"},
             "payment_token": {"type": "string", "minLength": 1, "writeOnly": True}},
            ["intent_id", "amount_cents", "destination", "payment_token"],
            "processor.payment.v1 authorize: a processor-hosted field token only. Approved payments:write required on both modules and consumer bearer. Never raw card data. Core stores a digest only.",
        ),
        "ProcessorPaymentRecover": _obj(
            {"intent_id": {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$"}}, ["intent_id"],
            "Recover a previously attempted processor.payment.v1 intent. Never reauthorizes an ambiguous attempt.",
        ),
        "ProcessorPaymentResult": _obj(
            {"intent_id": {"type": "string"}, "status": _enum(["approved", "declined", "pending"]),
             "amount_cents": {"type": "integer", "minimum": 1}, "destination": {"const": "operating"},
             "reference_number": {"type": "string", "minLength": 1, "maxLength": 200, "pattern": "\\S"}, "decline_code": {"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$"}},
            ["intent_id", "status", "amount_cents", "destination"],
            "Approved requires reference_number, declined forbids it; pending forbids both optional fields. All results must match the original intent/amount/destination. Only approved permits paid-intake continuation. No core matter/contact/payment write occurs in the broker.",
        ),
        "CalendarVideo": _obj(
            {"requested":{"type":"boolean"}, "provider":_null({"type":"string", "pattern":"^[a-z][a-z0-9-]{0,40}[a-z0-9]$", "minLength":2, "maxLength":42}),
             "host_user_id":_null(_uuid()), "provider_meeting_id":_null({"type":"string", "maxLength":200})},
            ["requested"],
            "Video booking metadata. Requested is required on create. Provider follows the manifest module-id rule (2 to 42 lowercase slug characters). New or changed hosts must be active core users; unchanged hosts may remain after deactivation. Location holds the join link.",
        ),
        "CalendarVideoPatch": _obj(
            {"requested": _null({"type":"boolean"}),
             "provider":_null({"type":"string", "pattern":"^[a-z][a-z0-9-]{0,40}[a-z0-9]$", "minLength":2, "maxLength":42}),
             "host_user_id":_null(_uuid()), "provider_meeting_id":_null({"type":"string", "maxLength":200})},
            [],
            "PATCH merges supplied fields against the current video object under a row lock. Omitted fields are preserved; null clears a field (requested resets to false). Whole video null clears the object. A patch on absent video starts with requested false and null fields. New or changed hosts must be active; an unchanged deactivated host is preserved.",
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
            "Read-only available-dates request. It creates, changes, and deletes no calendar event.",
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
        "File": _meta(
            {
                "name": {"type": "string", "description": "The file's only name. The extension is part of the name."},
                "extension": {"type": "string"},
                "matter_id": _null(_uuid()),
                "contact_id": _null(_uuid()),
                "folder_id": _null(_uuid()),
                "category_id": _null(_uuid()),
                "status": _null(_FILE_STATUS),
                "origin": _enum(["firm", "received"]),
                "financial_classification": _null(
                    _enum(
                        ["receipt", "invoice_pdf"],
                        "Set by the core. receipt is an expense receipt. invoice_pdf is a stored invoice PDF. Every other file leaves this null. A caller cannot set it.",
                    )
                ),
                "attorney_only": {"type": "boolean"},
                "shared_with_client": {"type": "boolean"},
                "library": {
                    "type": "boolean",
                    "description": "Firm library file. When true, matter_id and contact_id are null. Firm roles only; Doc Tender does not process it.",
                },
                "source": {"type": "string"},
                "arrived_as": {"type": "string", "description": "Name the file arrived with. Kept for audit and page order. Not the display name."},
                "locked_fields": _arr(_enum(["name", "category", "matter", "grouping"])),
                "summary": _readable_text("Hover summary from the published Doc Tender result. Omitted when that result does not exist yet. Attorney-only text is {\"redacted\": true}."),
                "current_version_id": _null(_uuid()),
                "trashed_at": _null(_dt()),
                "trashed_by": _null(_uuid()),
                "warnings": _arr(_obj({"code": {"type": "string"}, "detail": {"type": "string"}}, ["code", "detail"])),
                "included": _ref("Included"),
            },
            ["name", "extension", "origin", "attorney_only", "shared_with_client", "library", "source", "locked_fields", "warnings"],
            "A core file record. Bytes live on a storage backend under an opaque key that this API does not return. financial_classification is server-owned: an expense receipt or a stored invoice PDF. Write requests cannot set it. library is a firm-shared file with no matter or contact.",
        ),
        "FileRename": _obj({"name": {"type": "string", "minLength": 1}}, ["name"], "The extension stays. A rename is edit history."),
        "FileMove": _obj({"folder_id": _null(_uuid())}, ["folder_id"], "Moves the record between folders. Bytes stay where they are."),
        "FileStatusWrite": _obj({"status": _FILE_STATUS}, ["status"], "Mark draft, final, executed, or filed. A model does not set status."),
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
            "An immutable file version. The storage key is not in the API.",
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
            "One page of grant version projections. projection is grant so an empty data array is not also a FileVersion page.",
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
            "A rendition. Markdown copies are kept. Reprocessing adds a version and does not overwrite.",
            mutable=False,
        ),
        "FileUploadUserOwner": _obj(
            {"owner_kind": {"const": "user"}, "owner_user_id": _uuid("The signed-in user who started the upload.")},
            ["owner_kind", "owner_user_id"],
            "Interactive or client upload. The server sets the user. The client cannot name another user.",
        ),
        "FileUploadModuleOwner": _obj(
            {"owner_kind": {"const": "module"}, "owner_module_id": _module_id("The installed module that owns this upload.")},
            ["owner_kind", "owner_module_id"],
            "Background upload. The owner is the installed module. There is no fabricated user id.",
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
            "A resumable upload. owner is either a user or a module. An upload with neither is invalid. Chunks are files.upload_chunk_bytes, starting at 8 MB. status staged means the bytes are stored and no file record exists yet.",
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
                "on_behalf_of_user_id": _uuid("Optional active staff, attorney or admin with write access to the actual matter/contact placement and attorney_only flag, including library publications; recorded as file author. Caller access is checked first: an inaccessible target returns the same not_found regardless of author. Once the caller may write, all author failures return the same validation error. Module and source service remain in audit."),
                "attorney_only": {"type": "boolean"},
                "shared_with_client": {"type": "boolean"},
                "library": {
                    "type": "boolean",
                    "description": "When true, matter_id and contact_id must be null. Publishes a firm library file.",
                },
            },
            ["upload_id"],
            "Publishes one staged upload. upload_id is unique in the batch. A repeated id rejects the batch. Publishing an upload that already has a file replays that file and emits no new version event. library true requires matter_id and contact_id null.",
        ),
        "BackgroundFileGrantRequest": {
            "description": "Matter publication names one authorized matter. Unassigned ingestion names no matter. The body cannot name a module id, a role, or an expiry.",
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
                        "contact_id": _null(_uuid("Optional contact already authorized for this module. Not a matter guess.")),
                        "queue": {"type": "string", "minLength": 1, "description": "Optional review queue key owned by this module."},
                    },
                    ["assignment", "source"],
                ),
            ],
        },
        "BackgroundFileAuthorization": {
            "description": "Core-issued pre-upload grant. Matter grants name one matter. Unassigned grants create files with no matter and cannot assign one. Not an admin grant.",
            "oneOf": [
                _obj(
                    {
                        "module_id": _module_id(),
                        "assignment": {"const": "matter"},
                        "matter_id": _uuid(),
                        "source": _enum(["email", "zoom", "importer", "drop_folder"]),
                        "allowed_operations": _arr({"type": "string"}),
                        "expires_at": _dt("After this instant the grant is forbidden."),
                        "revoked": {"type": "boolean"},
                        "expired": {"type": "boolean"},
                        "issued_by": {"const": "core"},
                        "upload_ids": _arr(_uuid(), "Uploads created under this grant. Empty until createFileUpload."),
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
                "matter_id": _null(_uuid()),
                "contact_id": _null(_uuid()),
            },
            description="Metadata a person may edit without a new file version. Doc Tender still cannot replace a person-locked name, category, matter, or grouping. Name stays on the rename method. Folder stays on the move method.",
        ),
        "FileLink": _meta(
            {
                "from_file_id": _uuid(),
                "to_file_id": _uuid(),
                "relationship": _enum(["conversion_of", "grouped_photo_source", "attachment"]),
            },
            ["from_file_id", "to_file_id", "relationship"],
            "A typed link. conversion_of: to_file was converted from from_file. grouped_photo_source: from_file is a photo in the grouped to_file. attachment: to_file is attached to from_file. A caller who cannot read either file does not receive the link. The relationship does not change after create.",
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
                "One zip member. Exactly one of version_id or rendition_id. path is relative, /-separated, at most 255 bytes, "
                "with no leading /, no backslash, no . or .. segment and no control character; paths are unique without regard to case."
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
                "Exactly one of file_ids, folder_id or entries. confirm_quarantine defaults to false. "
                "A quarantined version without confirmation returns quarantine_confirmation_required and no zip. "
                "Credentials are checked once when the request starts; the zip streams to completion after token expiry."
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
                    "Named version or rendition members (CORE-21).",
                ),
            ],
        },
        "QuarantineWrite": _obj({"quarantined": {"type": "boolean"}}, ["quarantined"], "A malware-scanning module sets the flag. The version stays visible."),
        "EditLock": _obj(
            {"file_id": _uuid(), "user_id": _uuid(), "since": _dt(), "renewed_at": _dt()},
            ["file_id", "user_id", "since", "renewed_at"],
            "The lock lapses after editor.lock_timeout_seconds without a renewal. The starting value is 5 minutes.",
        ),
        "Folder": _meta(
            {"matter_id": _uuid(), "name": {"type": "string"}, "sort_order": {"type": "integer"}},
            ["matter_id", "name", "sort_order"],
            "A folder record. Moving a file between folders does not move bytes.",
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
            },
            ["kind", "name", "encryption", "default", "health", "backed_up", "drop_folder"],
            "Storage adapter settings. Secrets are write-only. S3 and Dropbox encryption cannot be turned off.",
        ),
        "StorageBackendWrite": _obj(
            {
                "kind": _enum(["local_disk", "network_path", "s3", "dropbox"]),
                "name": {"type": "string", "minLength": 1},
                "encryption": {"type": "boolean"},
                "default": {"type": "boolean"},
                "backed_up": {"type": "boolean"},
                "drop_folder": {"type": "boolean"},
                "settings": {"type": "object", "additionalProperties": True, "description": "Backend settings. Secret fields are stored encrypted and are not returned."},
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
                "commit": {"type": "string", "const": "3b0d76e06eb780ea6c1b70fe42f8a818380a6f94"},
                "source": {"type": "string", "const": "CharitonMedia/LawCraft"},
                "read_only": {"type": "boolean", "const": True},
            },
            ["commit", "source", "read_only"],
            "Pinned LawCraft commit. It is not a setting.",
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
            "A Doc Tender job. A closed matter is stored as not_processed_matter_closed and makes no model call. Library files are not_processed_library and never queued. The published labels are getDocTenderResult, not this object.",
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
            "A person resolving an exception locks name, category, matter, or grouping when they set one. Doc Tender does not change a locked field later.",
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
                "id": _uuid("The doc_tender_results row. An extension table keys to this id."),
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
            },
            ["id", "file_id", "file_version_id", "summary", "name_parts", "fields"],
            "Published Doc Tender labels for one file version. fields are the cited critical values.",
        ),
        "DocTenderFileStatus": _obj(
            {
                "status": {"type": "string", "description": "The newest job's status; empty when no job has run. Library files report not_processed_library with no job."},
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
            "A user. Password, TOTP secret, and recovery codes are not on this object.",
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
            "Client-linked contact primary email, phone and mailing address. Sign-in email is separate.",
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
            "Upcoming client_meeting or court_date on a matter the client can read. No notes, attendees or other calendar fields.",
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
            description="Optional primary email, phone and mailing address. Omitted fields are left unchanged. Sign-in email stays on requestEmailChange.",
        ),
        "EmailChangeRequest": _obj(
            {"email": {"type": "string", "format": "email"}},
            ["email"],
            "The address the caller wants. It is not saved until confirmEmailChange.",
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
                "Requested scopes must be within the issuing credential and within that owner's role or approved module permissions. "
                "A bearer cannot gain scopes it does not already hold."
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
                "type": _enum(["string", "integer", "number", "boolean", "json", "uuid"]),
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
            "Firm books profile for a module books reader (CORE-02).",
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
            "Matter projection for a module books reader. A walled matter is not_found.",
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
            "Billing details for a contact the books reader may see. No date of birth, identifier, tags or custom fields.",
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
            "Client projection of a directory row: active staff, attorney or admin users only.",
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
                "email": {"type": "string", "description": "Sign-in email. Defaults to the contact's primary email."},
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
            },
            ["user_id", "created", "email", "mail_status"],
            "Grant result. Never includes the temporary password.",
        ),
        "ClientAccessTemporaryPassword": _obj(
            {"temporary_password": {"type": "string", "minLength": 12}},
            ["temporary_password"],
            "Temporary password shown once. Never logged or audited.",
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
                "idle_timeout_seconds": {"type": "integer", "minimum": 60, "description": "At most the firm security.idle_timeout_seconds."},
            },
            ["event_reminder_offsets_days", "deadline_reminder_offsets_days", "time_zone", "mode", "text_size", "idle_timeout_seconds"],
        ),
        "PasswordChange": _obj({"current_password": {"type": "string"}, "new_password": {"type": "string", "minLength": 12}}, ["current_password", "new_password"]),
        "FactorReauthentication": {
            "description": (
                "Recent proof of an existing factor, required before resetTotp or regenerateRecoveryCodes. "
                "A boolean is not accepted. totp_code is a code for the current secret, not the replacement. "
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
            "Saved per user and applied on the next computer.",
        ),
        "NotificationPreference": _obj(
            {
                "kind": {"type": "string"},
                "in_app": {"type": "boolean"},
                "email": {"type": "boolean"},
                "email_required": {"type": "boolean"},
            },
            ["kind", "in_app", "email", "email_required"],
            "One cell of the preference grid. email_required true cannot be turned off.",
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
            "A named layout of one page (a named setup, off home). The cap is home.saved_layouts_per_user, starting at 10, on each page: every page has its own count. The working layout is a different resource and does not count.",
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
                    "description": "Off home: the panel is hidden. Home leaves a widget out of the layout instead.",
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
            "A page other than home that keeps per-user layouts. In its layouts a panel is a LayoutWidget: x 0 and w 8 for the main column, x 8 and w 4 for the side column, y its order, h 1. Module panels are named module.<module>.<item>.",
        ),
        "RoleLayout": _obj({"role": _ROLE, "widgets": _arr(_ref("LayoutWidget"))}, ["role", "widgets"], "The admin-set default layout for a role."),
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
            "Widget payload. The title target carries the same filters as the rows. A walled matter is absent.",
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
                    "description": "Optional path starting with /portal/ or /modules/. Absolute URL is appended to text.",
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
            },
            "description": (
                "sendModuleMail body (CORE-04). Exactly one of to_user_ids or to_contact_ids. "
                "The core resolves addresses and never returns them."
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
            "description": "matchMail body (CORE-26). Each list is at most 50 entries.",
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
                "match_token": {"type": "string", "description": "Service call only: task authorization naming the module and returned matter ids, valid 15 minutes."},
            },
            ["contacts_by_address", "matters"],
            "matchMail response (CORE-26).",
        ),
        "MailFilingGrantRequest": _obj(
            {
                "match_token": {"type": "string", "minLength": 1},
                "matter_id": _uuid("Must be in the match token and unwalled."),
                "message_key": {"type": "string", "minLength": 1},
            },
            ["match_token", "matter_id", "message_key"],
            "issueMailFilingGrant body (CORE-27).",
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
            "Mail filing task authorization (CORE-27), valid 15 minutes.",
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
                "matter_id": _uuid("Optional matter. Required for audience except admins. Wall drops excluded recipients."),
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
                "createNotification body (CORE-03). Exactly one of user_id, audience, or recipient_roles. "
                "The actor is the token, not a field in the body."
            ),
        },
        "CreateNotificationResult": _obj(
            {
                "created": {"type": "integer", "minimum": 0},
                "notification_ids": _arr(_uuid()),
            },
            ["created", "notification_ids"],
            "One notification row per resolved recipient after wall drops.",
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
            "Grouped hits. An empty group is the no-match result. The UI sentence is: No matches for {query} in {scope}.",
        ),
        "ClientNavEntry": _obj(
            {
                "module_id": {"type": "string", "minLength": 1},
                "tab_id": {"type": "string", "minLength": 1},
                "title": {"type": "string", "minLength": 1},
            },
            ["module_id", "tab_id", "title"],
            "One client portal nav tab from an enabled module (CORE-10).",
        ),
        "ClientNavContext": _obj(
            {"data": _arr(_ref("ClientNavEntry"))},
            ["data"],
            "Client portal navigation entries for tabs with nav true (CORE-10).",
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
                    "description": "Counts of records the viewer can read. Walled matters and unreadable attorney-only rows are excluded before the count.",
                },
                "entries": {"type": "array", "items": {"type": "object", "additionalProperties": True}},
                "modules": {"type": "array", "items": {"type": "object", "additionalProperties": True}},
            },
            ["is_admin", "firm_short_name", "staff_portal_label", "sidebar_collapsed", "subgroups", "badges", "entries", "modules"],
            "Everything the sidebar needs. Hiding an entry here is not the access check.",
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
            "An activity-stream event. Clients cannot spoof actor_kind or actor_id.",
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
                "event_id": _uuid("The event id. A different event cannot reuse the grant."),
                "event_type": {"type": "string"},
                "file_id": _uuid(),
                "version_id": _uuid(),
                "matter_id": _null(_uuid()),
                "allowed_operations": _arr({"type": "string"}, "Operation ids the grant permits. Others are forbidden."),
                "allowed_fields": _arr({"type": "string"}, "Metadata fields the grant permits."),
                "expires_at": _dt("After this instant the grant is forbidden."),
                "revoked": {"type": "boolean", "description": "A core revocation makes the grant forbidden."},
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
            "Core-issued capability for one event's file and version. It is not an admin grant and it does not require an iframe token.",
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
                "summary": _readable_text("Plain summary, or {\"redacted\": true} when the text is attorney-only. Null is not a summary."),
                "task_authorization": _null(_ref("TaskAuthorization")),
                "processor_authorization": _null(_ref("ProcessorAuthorization")),
                "background_file_authorization": _null(_ref("BackgroundFileAuthorization")),
                "client_id": _null(_uuid()),
                "trust_account_id": _null(_uuid()),
                "balance_cents": _null({"type": "integer", "description": "Resulting balance in cents. Negative is below zero."}),
                "trust_entry_id": _null(_uuid("Ledger row that left the balance below zero.")),
                "balance_scope": _null(_enum(["matter", "client", "account"])),
            },
            ["id", "type", "occurred_at", "actor_kind", "record_type", "record_id", "summary"],
            "Signed webhook body. X-Togavsu-Signature is t=<unix>,v1=<hex> HMAC-SHA256 of timestamp + dot + raw body, keyed with the module's webhook secret; X-Togavsu-Timestamp repeats the signed timestamp, checked within five minutes with constant-time comparison. The kit also accepts sha256=<hex> raw-body HMAC with an optional unsigned timestamp, which offers no timestamp replay protection. Deduplicate event ids for both forms. A plain hash of the body is not a signature. file.version_created includes task_authorization for the subscribed module. payment.processor_authorized includes processor_authorization for the registered processor. file.background_authorized includes background_file_authorization for the installed module. Other events set all three to null. Ordinary file events require events:read, files:read and a subscription, and use the retained file row’s current placement visibility at enqueue. Only the purge marker is ignored, so file.purged and earlier pending file events can deliver after purge; walled and attorney-only files remain hidden, and ordinary file reads still return not_found. Missing file services or rows fail closed; other visibility errors abort enqueue. trust.flag_raised also includes client_id, trust_account_id, balance_cents, trust_entry_id, and balance_scope, and it is delivered only to a subscriber with trust:read. " + MODULE_SENDER_DESCRIPTION,
        ),
        "Backup": _meta(
            {
                "id": _BACKUP_ID,
                "status": _enum(["running", "completed", "failed"]),
                "checksum": {"type": "string", "description": "SHA-256 of the encrypted archive, as the downloaded file and every destination copy must match."},
                "bytes": {"type": "integer", "minimum": 0},
                "kind": _enum(["nightly", "pre_update", "manual", "safety", "imported"]),
                "files": {"type": "boolean", "description": "The archive holds every file version and rendition (Markdown copies included) from the backed-up storage backends. False for the safety backup a restore takes while the core is stopped."},
                "destination_errors": {"type": "array", "items": {"type": "string"}, "description": "Destinations the archive could not be copied to. The admin is mailed as well."},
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
                "error": {"type": "string", "description": "Why a failed restore stopped. invalid_backup includes a damaged or partial file set, refused before the database swap. files_rolled_back means the file bytes could not be written, so the safety backup taken before the swap was restored as a separate restore of that backup and the previous data is live. files_not_restored means the database was restored, the file bytes were not, and the rollback did not complete."},
                "status": _enum(["running", "completed", "failed"]),
                "interrupts_users": {"type": "boolean", "const": True},
                "reenter": {"type": "array", "items": {"type": "string"}, "description": "Secrets the admin must enter again, present only when the backup came from another computer and does not carry its field encryption key (older archives). Each line names a setting, a storage backend's connection settings, a module's secrets, two-factor enrollments or sealed client identifiers sealed with that missing key. Absent when nothing was lost."},
            },
            ["status", "interrupts_users"],
            "A restore. This is the operation that interrupts users.",
            mutable=False,
        ),
        "BackupUpload": _obj(
            {
                "upload_token": {"type": "string"},
                "checksum": {"type": "string"},
                "bytes": {"type": "integer", "minimum": 0},
            },
            ["upload_token", "checksum", "bytes"],
            "Produced by uploading a backup archive the admin downloaded. The token is the source for a restore. It is not itself a restore.",
        ),
        "RestoreWrite": _obj(
            {
                "backup_id": _null(dict(_BACKUP_ID, description="A stored backup. Omit when upload_token is set.")),
                "upload_token": {"type": "string", "description": "From createBackupUpload, including an archive that was downloaded and uploaded again."},
                "passphrase": {"type": "string", "minLength": 1, "description": "Backup passphrase set at first-run setup."},
            },
            ["passphrase"],
            "One source is required: backup_id or upload_token. passphrase is always required. A body with neither source is validation_failed.",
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
            description="Starts an update now. A scheduled run stays inside the window. This admin action may run outside the window.",
        ),
        "ManifestNetworkEntry": {
            **_obj(
                {
                    "host": {"type": "string", "description": "Lower-case DNS name, *.domain, or *. IP literals are refused."},
                    "host_setting": {"type": "string", "minLength": 1, "description": "Key of a string setting in the same manifest. Only a firm admin may save or change this setting through Admin > Modules or the admin settings API; module-credential writes are refused and audited regardless of network approval. Its saved admin address is a mail or HTTPS server, including LAN hosts. Port 443 accepts a bare host or an https URL with no port or port 443; mail ports accept a bare host or host:port only when the port matches the entry. Only the saved host is permitted through CONNECT; unsafe addresses and core interface subnets are refused."},
                    "port": {"type": "integer", "description": "Defaults to 443 for host; required for host_setting: 25, 465, 587, 143, 993 or 443."},
                    "reason": {"type": "string", "minLength": 1, "maxLength": 500},
                    "required": {"type": "boolean", "default": True},
                },
                ["reason"],
                "Declared internet access. Exactly one of host or host_setting. A wildcard excludes its apex. Host * ignores its port.",
            ),
            "oneOf": [{"required": ["host"], "not": {"required": ["host_setting"]}}, {"required": ["host_setting", "port"], "not": {"required": ["host"]}, "properties": {"port": {"enum": [25, 465, 587, 143, 993, 443]}}}],
            "allOf": [{
                "if": {"properties": {"host": {"not": {"const": "*"}}}},
                "then": {"properties": {"port": {"minimum": 1, "maximum": 65535}}},
            }],
        },
        "ModuleReport": _obj(
            {"reason": {"type": "string", "minLength": 1, "maxLength": 500}},
            ["reason"], "Reports an installed marketplace module to its marketplace.",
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
                "price": {
                    "description": "Manifest price (CORE-35): legacy string form is price_display only; structured form uses amount_cents, currency, interval, note. The core never charges it.",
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
                    "description": "Human-readable price shown on the install screen (CORE-35).",
                },
            },
            ["id", "name", "version", "enabled", "permissions", "status"],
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
            "An admin-approved consumer↔provider link for one named contract (CORE-31).",
        ),
        "ModuleStaffBanner": _obj(
            {
                "module_id": {"type": "string"},
                "path": {"type": "string"},
                "height": {"type": "integer"},
                "src": {"type": "string"},
            },
            ["module_id", "path", "height", "src"],
            "One staff banner slot for an enabled module (CORE-34).",
        ),
        "ModuleInstall": _obj(
            {"source": _enum(["local", "marketplace"]), "listing_id": {"type": "string"}, "version": {"type": "string"}},
            ["source"],
            "Marketplace install. A local package is multipart on the same path.",
        ),
        "ModuleUpdate": _obj(
            {
                "source": _enum(["marketplace", "local"]),
                "version": {"type": "string", "description": "Required when source is marketplace. The package manifest supplies it for a local upload."},
            },
            ["source"],
            "Selects the next version. A local package is the multipart alternative on the same path.",
        ),
        "ModuleUpdateResult": _obj(
            {
                "module": _ref("Module"),
                "previous_version": {"type": "string"},
                "outcome": _enum(["updated", "awaiting_approval", "kept_previous"]),
            },
            ["module", "previous_version", "outcome"],
            "awaiting_approval means new permissions are waiting and the old version keeps running. kept_previous means a failed signature, migration, or health check left the installed version in place.",
        ),
        "ModulePermissions": _obj(
            {"decisions": _arr(_obj({"scope": {"type": "string"}, "decision": _enum(["approve", "decline"])}, ["scope", "decision"]))},
            ["decisions"],
            "Approves or declines scopes and network entries from the signed manifest. Network decisions use the scope key returned in Module.permissions. required on this request is ignored. "
            "A declined required permission cancels the install. Declining an optional permission leaves it off the token. "
            "The previous version keeps running when a new version asks for more.",
        ),
        "ModuleUninstall": _obj(
            {"data": _enum(["keep", "delete"]), "confirmation": {"type": "string"}, "backup_id": _null(_uuid())},
            ["data", "confirmation"],
            "delete drops the schema only after backup_id names a completed backup and confirmation equals the module id.",
        ),
        "TrustedKey": _meta(
            {
                "name": {"type": "string"},
                "public_key_pem": {"type": "string"},
                "built_in": {"type": "boolean", "readOnly": True, "description": "True for the fixed Chariton Media (built in) key."},
                "removed": {"type": "boolean", "readOnly": True, "description": "True when built-in trust has been removed; false for ordinary local keys."},
            },
            ["name", "public_key_pem", "built_in", "removed"],
            TRUSTED_KEY_DESCRIPTION,
        ),
        "TrustedKeyWrite": _obj({"name": {"type": "string", "minLength": 1}, "public_key_pem": {"type": "string", "minLength": 1}}, ["name", "public_key_pem"]),
        "DomainHandler": _obj(
            {"domain": _enum(["time", "trust", "calendar"]), "module_id": {"type": "string"}, "handler": _enum(["core", "module"])},
            ["domain", "handler"],
            "Which implementation serves the domain. Switching back sets module_id empty and handler core. Core data stays readable.",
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
                "price_note": {"type": "string", "description": "The provider's listing price information, including any provider disclaimer. Togavsu never sells or bills modules."},
                "flagged": {"type": "boolean"},
                "flag_note": {"type": "string"},
                "pulled": {"type": "boolean"},
                "notice": {"type": "string"},
            },
            ["id", "name", "author", "version", "signing_key", "permissions", "version_history", "price_note", "flagged", "pulled", "notice"],
            "A marketplace listing as the core shows it. The notice states that the marketplace does not review modules.",
        ),
        "ModuleAlert": _meta(
            {"module_id": {"type": "string"}, "kind": _enum(["flag", "pull", "malware", "restore"]), "note": {"type": "string"}},
            ["module_id", "kind", "note"],
            "An alert delivered to admins by dashboard and email.",
        ),
        "ContextToken": _obj(
            {
                "token": {"type": "string"},
                "expires_at": _dt(),
                "viewer_user_id": _uuid("The caller. A client cannot name another user."),
                "roles": _arr(_ROLE, "The caller's roles. A client token does not gain firm roles."),
                "matter_id": _null(_uuid()),
                "allowed_operations": _arr({"type": "string"}, "Operation ids this token may accompany."),
            },
            ["token", "expires_at", "viewer_user_id", "roles", "allowed_operations"],
            "Short-lived signed context. It is not the session cookie. A client receives only their own shared matter and the upload operations.",
        ),
        "ContextTokenRequest": _obj(
            {"matter_id": _null(_uuid())},
            description="The viewer is the authenticated caller. user_id and roles are not accepted.",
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
            "One sealed secret opened for the calling module (CORE-06).",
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
            "One module device grant (CORE-28). The secret is omitted on list.",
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
        "ManifestMigration": _obj(
            {
                "version": {"type": "integer", "minimum": 1},
                "name": {"type": "string", "pattern": "^[a-z][a-z0-9_]{0,62}$"},
                "checksum": {"type": "string", "pattern": "^sha256:[a-f0-9]{64}$"},
            },
            ["version", "name", "checksum"],
            "Reference to one numbered migration. This contract records the checksum. Applying the SQL is pending and is not performed here.",
        ),
        "ManifestExtension": _obj(
            {
                "core_record": _enum([row[0] for row in CORE_EXTENSION_TARGETS]),
                "table": {"type": "string", "pattern": "^[a-z][a-z0-9_]{0,62}$"},
                "primary_key": {"const": "id"},
                "foreign_key": {"const": "id"},
            },
            ["core_record", "table", "primary_key", "foreign_key"],
            "Extension table whose primary key is the core record id. The foreign key points at that same id.",
        ),
        "ManifestView": _obj(
            {
                "name": {"type": "string", "pattern": "^[a-z][a-z0-9_]{0,62}$"},
                "core_record": _enum([row[0] for row in CORE_EXTENSION_TARGETS]),
                "key_column": {"const": "id"},
                "columns": {"type": "array", "minItems": 1, "items": {"type": "string", "pattern": "^[a-z][a-z0-9_]{0,62}$"}},
                "scope": {"type": "string", "pattern": "^views:" + MODULE_ID_PATTERN[1:-1] + r"\.[a-z0-9_]+:read$"},
            },
            ["name", "core_record", "key_column", "columns", "scope"],
            "Published read view keyed to one core record. include= uses scope views:{module_id}.{view}:read.",
        ),
        "ManifestCustomField": {
            "description": (
                "A module-owned custom field. The key is namespaced by the signed manifest id. "
                "Ownership is that id, not a module id supplied by the caller. "
                "Section 8.14 types and record targets. Adding a field does not change the database schema."
            ),
            "oneOf": [
                _obj(
                    {
                        "record_type": _enum(["matter", "contact", "time_entry", "expense"]),
                        "key": {"type": "string", "pattern": "^[a-z0-9][a-z0-9-]*\\.[a-z][a-z0-9_]{0,62}$"},
                        "label": {"type": "string", "minLength": 1},
                        "field_type": _enum(["text", "long_text", "number", "money", "date", "boolean", "contact"]),
                        "required": {"type": "boolean", "description": "Defaults to false when omitted."},
                        "sort_order": {"type": "integer"},
                        "practice_area_ids": _arr(_uuid(), "When present, the field shows only on those practice areas."),
                    },
                    ["record_type", "key", "label", "field_type", "sort_order"],
                ),
                _obj(
                    {
                        "record_type": _enum(["matter", "contact", "time_entry", "expense"]),
                        "key": {"type": "string", "pattern": "^[a-z0-9][a-z0-9-]*\\.[a-z][a-z0-9_]{0,62}$"},
                        "label": {"type": "string", "minLength": 1},
                        "field_type": {"const": "pick_list"},
                        "required": {"type": "boolean"},
                        "sort_order": {"type": "integer"},
                        "options": {"type": "array", "minItems": 1, "items": {"type": "string", "minLength": 1}},
                        "practice_area_ids": _arr(_uuid(), "When present, the field shows only on those practice areas."),
                    },
                    ["record_type", "key", "label", "field_type", "sort_order", "options"],
                ),
            ],
        },
        "ManifestData": _obj(
            {
                "migrations": _arr(_ref("ManifestMigration")),
                "extensions": _arr(_ref("ManifestExtension")),
                "views": _arr(_ref("ManifestView")),
                "custom_fields": _arr(_ref("ManifestCustomField")),
            },
            [],
            "Optional data contribution. Omit data, or send an empty object, when the module stores nothing. "
            "Custom fields and extension tables are the two ways a module adds fields to a core record. "
            "A present declaration that breaks this shape is rejected. Migration execution and custom-field registration remain pending.",
        ),
        "ManifestPermission": {
            "description": (
                "Canonical form is scope plus required. required defaults to true. "
                "A string is shorthand for required true. The core normalizes that shorthand only after the package signature verifies."
            ),
            "oneOf": [
                {"type": "string", "minLength": 1},
                _obj(
                    {"scope": {"type": "string", "minLength": 1}, "required": {"type": "boolean"}},
                    ["scope"],
                    "required defaults to true when omitted.",
                ),
            ],
        },
        "ModuleManifest": _obj(
            {
                "id": _module_id("Module slug. The same pattern as the {module_id} path parameter. Not a path. Core-only source and identity labels are reserved: core, upload, client_upload, editor, billing, drop_folder, ui, api_token, module, service, system, api, manual, timer, import."),
                "name": {"type": "string"},
                "version": {"type": "string"},
                "author": {"type": "string"},
                "homepage": {"type": "string"},
                "license": {"type": "string"},
                "price_note": {"type": "string"},
                "image": _obj({"reference": {"type": "string"}, "digest": {"type": "string"}}, ["reference", "digest"]),
                "network": {"type":"array","items":_ref("ManifestNetworkEntry"),"maxItems":32,"description":"Absent means legacy unrestricted access; [] means no internet. Required for marketplace uploads."},
                "permissions": _arr(_ref("ManifestPermission"), "Requested scopes. A string means required. An object may set required false."),
                "contact_phone_items": _arr(_obj({"id":{"type":"string"},"title":{"type":"string"},"path":{"type":"string"}},["id","title","path"],"Actions beside contact phone rows; requires contacts:read. Module paths are framed with a viewer context.")),
                "inbound_webhooks": _arr(_obj({"id":{"type":"string"},"path":{"type":"string"},"forward_authorization":{"type":"boolean","default":False}},["id","path"],"Per-hook Authorization forwarding requires approved webhooks:authorization. Provider credentials are never core auth.")),
                "widgets": _arr(_ref("ManifestWidget")),
                "sidebar": _arr(_ref("ManifestSidebarEntry")),
                "sidebar_panel": _ref("ManifestSidebarPanel"),
                "quick_create": _arr(_ref("ManifestQuickCreate")),
                "search_scopes": _arr(_ref("ManifestSearchScope")),
                "matter_screen": _ref("ManifestMatterScreen"),
                "help": _ref("ManifestHelp"),
                "tabs": _arr(_ref("ManifestTab")),
                "event_subscriptions": _arr({"type": "string"}),
                "replaces": _null(_enum(["time", "trust", "calendar"])),
                "settings_schema": {"type": "object", "additionalProperties": True},
                "data": _ref("ManifestData"),
            },
            ["id", "name", "version", "image", "permissions"],
            "Signed togavsu-module.yaml as JSON. A widget without a click-through target fails install. "
            "help and tabs may be omitted. A present help object or tab must be a complete contribution. "
            "Registering manifest help pages into the help center at install remains pending.",
        ),
        "ManifestWidgetTarget": {
            "description": "A module-local page, or an allowlisted core page with typed filters. Not a raw URL.",
            "oneOf": [
                _obj(
                    {
                        "kind": {"const": "module"},
                        "path": _module_local_path("Module-local path. The core opens /m/{module_id}/{path}."),
                        "filters": {
                            "type": "object",
                            "additionalProperties": {"type": "string"},
                            "description": "Filter parameters passed to the module page.",
                        },
                        "scopes": _arr({"type": "string"}),
                        "roles": _arr(_ROLE),
                    },
                    ["kind", "path", "scopes", "roles"],
                    "The module's own page.",
                ),
                _obj(
                    {
                        "kind": {"const": "core"},
                        "route": _enum(
                            sorted(CORE_PAGE_TARGETS),
                            "Allowlisted core page. The core checks that page's role, scope, and matter wall on open.",
                        ),
                        "filters": _obj(
                            {
                                "matter_id": _null(_uuid("Matter filter. A walled matter the caller cannot see is not_found.")),
                                "from_date": _date(),
                                "to_date": _date(),
                                "view": _enum(["day", "week", "month"]),
                            },
                            [],
                            "Typed filters for the core page. Unknown keys are rejected.",
                        ),
                        "scopes": _arr({"type": "string"}),
                        "roles": _arr(_ROLE),
                    },
                    ["kind", "route", "scopes", "roles"],
                    "A core page. route is an identifier, not a URL.",
                ),
            ],
        },
        "ManifestWidget": _obj(
            {
                "id": {"type": "string", "minLength": 1, "maxLength": 64, "pattern": "^[a-z0-9][a-z0-9-]{0,63}$"},
                "title": {"type": "string", "minLength": 1},
                "default_size": _obj({"w": {"type": "integer"}, "h": {"type": "integer"}}, ["w", "h"]),
                "allowed_sizes": _arr(_obj({"w": {"type": "integer"}, "h": {"type": "integer"}}, ["w", "h"])),
                "target": _ref("ManifestWidgetTarget"),
            },
            ["id", "title", "default_size", "allowed_sizes", "target"],
            "target is required. Install refuses a widget that omits it. allowed_sizes lists the grid sizes the widget may take.",
        ),
        "ManifestHelpCover": {
            "description": "The widget, tab, or matter-screen item this guide page covers.",
            "oneOf": [
                _obj({"kind": {"const": "widget"}, "id": {"type": "string", "minLength": 1, "pattern": "^[a-z0-9][a-z0-9-]{0,63}$"}}, ["kind", "id"]),
                _obj({"kind": {"const": "tab"}, "id": {"type": "string", "minLength": 1, "pattern": "^[a-z0-9][a-z0-9-]{0,63}$"}}, ["kind", "id"]),
                _obj({"kind": {"const": "screen"}, "id": {"type": "string", "minLength": 1, "pattern": "^[a-z0-9][a-z0-9-]{0,63}$"}}, ["kind", "id"]),
            ],
        },
        "ManifestHelpPage": _obj(
            {
                "id": {"type": "string", "minLength": 1, "maxLength": 64, "pattern": "^[a-z0-9][a-z0-9-]{0,63}$"},
                "title": {"type": "string", "minLength": 1},
                "markdown": {"type": "string", "minLength": 1, "description": "Markdown body. The core sanitizes it when rendering."},
                "keywords": _arr({"type": "string", "minLength": 1}, "Search keywords."),
                "covers": {"type": "array", "minItems": 1, "items": {"$ref": "#/components/schemas/ManifestHelpCover"}},
            },
            ["id", "title", "markdown", "keywords", "covers"],
            "One guide page. covers names widgets, tabs, or matter-screen items in this manifest.",
        ),
        "ManifestHelp": _obj(
            {
                "heading": {
                    "type": "string",
                    "minLength": 1,
                    "description": "Guide heading. Defaults to the module name. The owner namespace is always the module id.",
                },
                "pages": {"type": "array", "minItems": 1, "items": {"$ref": "#/components/schemas/ManifestHelpPage"}},
            },
            ["pages"],
            "Module guide. Omit help when the module has no pages. An empty object is not a guide. "
            "Copying these pages into the help center at install remains pending.",
        ),
        "ManifestTab": _obj(
            {
                "id": {"type": "string", "minLength": 1, "maxLength": 64, "pattern": "^[a-z0-9][a-z0-9-]{0,63}$"},
                "title": {"type": "string", "minLength": 1},
                "placement": _enum(["home-screen", "matter-screen"], "Home screen or matter screen."),
                "target": _module_local_path("Module-local path. The core opens /m/{module_id}/{target}."),
                "guide": {
                    "type": "string",
                    "minLength": 1,
                    "pattern": "^[a-z0-9][a-z0-9-]{0,63}$",
                    "description": "Help page id in this manifest. The ? icon opens that page.",
                },
                "scopes": _arr({"type": "string"}),
                "roles": _arr(_ROLE),
            },
            ["id", "title", "placement", "target", "scopes", "roles"],
            "A home-screen or matter-screen tab. Placement is not an admin or profile page. target is module-local.",
        ),
        "ManifestSidebarEntry": _obj(
            {
                "id": {
                    "type": "string",
                    "minLength": 1,
                    "maxLength": 64,
                    "pattern": "^[a-z0-9][a-z0-9-]{0,63}$",
                    "description": "Stable id unique within the module manifest.",
                },
                "section": {"type": "string"},
                "subgroup": {"type": "string"},
                "label": {"type": "string"},
                "icon": {"type": "string"},
                "order": {"type": "integer"},
                "badge": _enum(["normal", "warning"]),
                "target": _module_local_path("Module-local path. The core opens /m/{module_id}/{target}. Schemes, absolute URLs, and .. are refused."),
                "scopes": _arr({"type": "string"}, "Approved scopes required to render the entry and to open the target."),
                "roles": _arr(_ROLE, "Roles that may render the entry and open the target."),
            },
            ["id", "section", "label", "icon", "order", "target", "scopes", "roles"],
            "A sidebar entry. id is unique in the manifest. target is a module-local path, not a core route or another module's path. Two ids with different targets open two pages.",
        ),
        "ManifestSidebarPanel": _obj(
            {
                "id": {"type": "string", "minLength": 1, "maxLength": 64, "pattern": "^[a-z0-9][a-z0-9-]{0,63}$"},
                "title": {"type": "string", "minLength": 1},
                "slot": {"const": "top-band", "description": "The one slot under the sidebar top band."},
                "target": _module_local_path("Module-local path. The core opens /m/{module_id}/{target}."),
                "scopes": _arr({"type": "string"}),
                "roles": _arr(_ROLE),
            },
            ["id", "title", "slot", "target", "scopes", "roles"],
            "At most one panel under the top band. target is module-local, and the caller's role and scopes are checked before it is shown.",
        ),
        "ManifestQuickCreate": _obj(
            {
                "id": {"type": "string", "minLength": 1, "maxLength": 64, "pattern": "^[a-z0-9][a-z0-9-]{0,63}$"},
                "label": {"type": "string"},
                "target": _module_local_path("Module-local path opened by quick create."),
                "scopes": _arr({"type": "string"}),
                "roles": _arr(_ROLE),
            },
            ["id", "label", "target", "scopes", "roles"],
            "A quick-create item. target is a module-local path. The same normalization and role and scope checks apply as sidebar entries.",
        ),
        "ManifestSearchScope": _obj(
            {"id": {"type": "string"}, "label": {"type": "string"}},
            ["id", "label"],
            "A search scope the core merges into header search.",
        ),
        "ManifestMatterPanel": _obj(
            {
                "id": {"type": "string", "minLength": 1, "maxLength": 64, "pattern": "^[a-z0-9][a-z0-9-]{0,63}$"},
                "title": {"type": "string"},
                "target": _module_local_path("Module-local path this panel opens."),
                "scopes": _arr({"type": "string"}),
                "roles": _arr(_ROLE),
            },
            ["id", "title", "target", "scopes", "roles"],
            "A matter-screen panel. target is required and is not derived from the id.",
        ),
        "ManifestMatterAction": _obj(
            {
                "id": {"type": "string", "minLength": 1, "maxLength": 64, "pattern": "^[a-z0-9][a-z0-9-]{0,63}$"},
                "label": {"type": "string"},
                "target": _module_local_path("Module-local path this action opens."),
                "scopes": _arr({"type": "string"}),
                "roles": _arr(_ROLE),
            },
            ["id", "label", "target", "scopes", "roles"],
            "A matter-screen action. target is required and is not derived from the id.",
        ),
        "ManifestMatterScreen": _obj(
            {
                "panels": _arr(_ref("ManifestMatterPanel")),
                "actions": _arr(_ref("ManifestMatterAction")),
            },
            ["panels", "actions"],
            "Matter-screen panels and actions. Each has its own module-local target.",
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
        "AiKey": _obj({"api_key": {"type": "string", "minLength": 1}, "base_url": {"type": "string"}}, ["api_key"]),
        "ProviderCheck": _obj({"ok": {"type": "boolean"}, "detail": {"type": "string"}}, ["ok"]),
        "AiCallRequest": _obj(
            {"task": {"type": "string", "minLength": 1}, "input": {"type": "object", "additionalProperties": True}, "matter_id": _null(_uuid())},
            ["task", "input"],
            "A module asks the core to run a model. The module does not receive the provider key.",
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
                    "description": "Sum of attempt costs in millionths of a US dollar. 15000 is $0.015000. Zero is an unpriced call.",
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
            "Active seats for a commercial host to bill from. Client-only users are counted in by_role and not in active_seats. No license key is checked.",
        ),
        "ConflictRecord": _meta(
            {
                "created_by": {"type": "string", "description": "Viewer user id or background module id."},
                "name": {"type": "string"},
                "aliases": _arr({"type": "string"}),
                "date_of_birth": _null(_date()),
                "relationship": _enum(["prior_client", "opposing_party", "other"]),
                "scope": _enum(["client", "matter"]),
                "reason": _redacted({"type": "string"}, "Attorney-only reason."),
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
                "relationship": _enum(["prior_client", "opposing_party", "other"]),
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
                "no_go": {"type":"object","properties":{"success":{"type":"boolean"},"audit_record_id":{"type":"string"},"errors":{"type":"array","items":{"type":"string"}}},"required":["success","errors"],"additionalProperties":False,"description":"Recorded refund outcome and errors visible to staff; contains no conflict reason."},
                "matched_record_type": _enum(["contact", "party", "conflict_record"]),
                "matched_id": _uuid(),
                "score": {"type": "integer", "minimum": 0, "maximum": 100},
                "name": {"type": "string"},
                "decision": _null(_enum(["clear", "escalate", "no_go"])),
                "reason": _redacted({"type": "string"}, "Attorney-only decision reason."),
            },
            ["id", "matched_record_type", "matched_id", "score", "name"],
        ),
        "ConflictCheck": _meta(
            {"created_by": {"type": "string", "description": "Viewer user id or background module id."}, "matter_id": _uuid(), "names": _arr({"type": "string"}), "no_go": {"type":"object","properties":{"success":{"type":"boolean"},"audit_record_id":{"type":"string"},"errors":{"type":"array","items":{"type":"string"},"description":"Advisory problems or sequence errors; a failure after an issued refund includes its confirmation id and amount. Refund/reversal and any sent email stand."}},"required":["success","errors"],"additionalProperties":False},
                "hits": _arr(_ref("ConflictHit"))},
            ["matter_id", "hits"],
            "Hits at or above practice.conflict_score_floor. Scoring runs in the application, not in SQL.",
        ),
        "ConflictDecision": _obj(
            {"hit_id": _uuid(), "decision": _enum(["clear", "escalate", "no_go"]), "reason": {"type": "string"}},
            ["hit_id", "decision"],
            "An attorney records one decision. Only an attorney records No-Go; every other role receives redacted conflict reasons. A missing client email or unconfigured system mail prevents No-Go from starting. Core commits a refund-started mark before calling LawPay. No-Go first attempts the latest completed LawPay operating card consultation refund and immediately reverses that payment with reason and refund id, then emails the client. One core transaction clears the four core intake fields, locks the core Client user (or records not locked), sets status conflict_no_go and intake_conflicts_result no_go, and writes and validates the dedicated conflict audit seal (LAW-18). A failed email or transaction leaves those core changes rolled back; refund/reversal and any sent email stand. A repeated decision reuses the reversed refund id, amount and original timestamp. A reversal-write failure logs and displays the No-Go refund id and sends the missed-charge email. A later mark without reversal records refund outcome unknown: check the LawPay console, with no new refund. No retry or queue.",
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
            "A catalog item. Deactivating it leaves past invoices as they were.",
        ),
        "FeeItemWrite": _obj(
            {
                "name": {"type": "string", "minLength": 1},
                "description": {"type": "string"},
                "default_amount_cents": _cents(),
                "practice_area_id": _null(_uuid()),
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
            "A custom field. Adding one does not change the database schema. Retiring hides it and keeps values.",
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
            "description": "One custom-field value written with the record. Exactly one value key is set, and it must match the definition type. Other properties are rejected.",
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
                "amount_cents": _cents("Explicit amount. The UI may prefill the matter flat fee; the server does not."),
            },
            ["client_id", "trust_account_id", "amount_cents"],
            "Applies the flat fee from the named client and trust account. A different account on the same matter is not debited.",
        ),
        "LoginRequest": _obj({"email": {"type": "string", "format": "email"}, "password": {"type": "string"}}, ["email", "password"]),
        "LoginResponse": _obj(
            {
                "status": _enum(["totp_required", "enrollment_required", "authenticated"]),
                "totp_token": {"type": "string"},
                "enrollment_token": {"type": "string"},
                "user": _ref("User"),
                "csrf_token": {"type": "string"},
            },
            ["status"],
            "totp_required carries totp_token for a user who already enrolled. enrollment_required carries enrollment_token and no session; the secret is returned by startTotpEnrollment or by first-run setup, not here. authenticated sets the session cookie and returns csrf_token.",
        ),
        "EnrollmentChallenge": _obj(
            {
                "status": {"const": "totp_enrollment_required"},
                "enrollment_token": {"type": "string"},
                "otpauth_uri": {"type": "string"},
                "secret": {"type": "string", "description": "Base32 TOTP secret, shown once."},
            },
            ["status", "enrollment_token", "otpauth_uri", "secret"],
            "Issued before a session exists. The next call is confirmTotpEnrollment.",
        ),
        "TotpResetChallenge": _obj(
            {
                "status": {"const": "totp_reset_pending"},
                "enrollment_token": {"type": "string", "minLength": 1},
                "expires_at": _dt("The token is refused after this time."),
                "otpauth_uri": {"type": "string"},
                "secret": {"type": "string", "description": "Pending base32 secret, shown once. It is not active yet."},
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
            "Confirms the first TOTP code. No session is required.",
        ),
        "SessionStarted": _obj(
            {
                "status": {"const": "authenticated"},
                "user": _ref("User"),
                "csrf_token": {"type": "string"},
                "recovery_codes": _arr({"type": "string"}),
            },
            ["status", "user", "csrf_token", "recovery_codes"],
            "Session cookie plus the initial recovery codes, returned once.",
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
        "Health": _obj({"status": {"type": "string", "const": "ok"}, "version": {"type": "string"}, "demo": {"type": "boolean", "description": "True only in a public demo build; release images must report false."}}, ["status", "version", "demo"]),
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
            "MCP JSON-RPC. Methods: initialize, tools/list, tools/call. tools/call params.name is an operationId. params.arguments contains path parameters, query parameters, idempotency_key, and body. X-CSRF-Token is the HTTP header on POST /mcp, not a field of params.arguments.",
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
for _key, _schema_name, _scope, _reads in CORE_EXTENSION_TARGETS:
    _accept_included(SCHEMAS[_schema_name])


def _query(name: str, schema: dict, description: str, required: bool = False) -> dict:
    return {"name": name, "in": "query", "required": required, "schema": schema, "description": description}


QUERY = {
 "phone_id": _query("phone_id", _ref("Uuid"), "Contact phone id."),
    "page": _query(
        "page",
        {"type": "string", "pattern": "^[a-z0-9][a-z0-9-]{0,63}$", "default": "home"},
        "The page whose layout this is: home (the default) or a page GET /api/v1/layout-pages lists, such as matter.",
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
        "description": "Page size. Replaced from api.page_size and api.max_page_size, or from the list's own page-size setting.",
    },
    "include": _query(
        "include",
        {"type": "string"},
        "Comma-separated module-id.view names to join. Example: matter-clock.targets.",
    ),
    "format": _query("format", _enum(["json", "csv"]), "json is the default. csv returns text/csv."),
    "q": _query("q", {"type": "string"}, "Case-insensitive substring."),
    "archived": _query("archived", {"type": "boolean"}, "Filter by the archived flag. Default lists omit archived rows."),
    "kind": _query("kind", {"type": "string"}, "Kind filter. The resource description names the values."),
    "tag": _query("tag", {"type": "string"}, "Tag filter."),
    "email": _query("email", {"type": "string"}, "Exact-match contact email filter (CORE-30 service-call lookup)."),
    "phone": _query("phone", {"type": "string"}, "Exact-match contact phone E.164 filter (CORE-30 service-call lookup)."),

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
    "entity_type": _query("entity_type", {"type": "string"}, "Audit entity type."),
    "entity_id": _query("entity_id", {"type": "string"}, "Audit entity id."),
    "folder_id": _query("folder_id", _ref("Uuid"), "Folder filter."),
    "category_id": _query("category_id", _ref("Uuid"), "Category filter."),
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
    "view": _query("view", _enum(["day", "week", "month", "busy", "occupancy"]), "Calendar view. busy returns occupancy only across matter walls; requires user_id, from_time and to_time and refuses matter_id/kind filters."),
    "disposition": _query("disposition", _enum(["inline", "attachment"]), "Download disposition."),
    "confirm": _query("confirm", {"type": "boolean"}, "Must be true to download a quarantined version."),
    "confirm_quarantine": _query("confirm_quarantine", {"type": "boolean"}, "Must be true to download a quarantined file. Omitted or false returns quarantine_confirmation_required and no bytes."),
    "pinned": _query("pinned", {"type": "boolean"}, "Pinned note filter."),
    "read": _query("read", {"type": "boolean"}, "Read notification filter."),
    "billing_type": _query("billing_type", _BILLING, "Matter billing type."),
    "responsible_user_id": _query("responsible_user_id", _ref("Uuid"), "Responsible attorney filter."),
    "record_type": _query("record_type", {"type": "string"}, "Custom field record type."),
    "screen": _query("screen", {"type": "string"}, "Guide topic screen id."),
    "section_id": _query("section_id", _ref("Uuid"), "Help section filter."),
    "as_of": _query("as_of", _date(), "Report as-of date."),
    "ai_task": _query("task", {"type": "string"}, "AI task filter, such as labeling, categorizing, ocr, summaries or a module task."),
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
    "token": {"type": "string", "minLength": 32},
    "setting_key": _ref("SettingKey"),
    "module_id": _module_id(),
    "contract": {
        "type": "string",
        "minLength": 3,
        "maxLength": 128,
        "pattern": r"^[a-z][a-z0-9_-]*(\.[a-z][a-z0-9_-]*)+$",
        "description": "Named, versioned module service contract (CORE-31), such as phone.provider.v1.",
    },
    "operation": {
        "type": "string",
        "minLength": 1,
        "maxLength": 63,
        "pattern": "^[a-z][a-z0-9_-]{0,62}$",
        "description": "Operation name on a provided module contract (CORE-31).",
    },
    "hook_id": {
        "type": "string",
        "minLength": 1,
        "maxLength": 63,
        "pattern": "^[a-z][a-z0-9_-]{0,62}$",
        "description": "Inbound webhook id from the module manifest (CORE-07).",
    },
    "name": {
        "type": "string",
        "minLength": 1,
        "maxLength": 128,
        "pattern": "^[a-z0-9/_-]{1,128}$",
        "description": "Module secret name. May include / (for example qbo/client_secret).",
    },
    "domain": _enum(["time", "trust", "calendar"]),
    "provider": _enum(["anthropic", "openai", "openai_compatible", "local"]),
    "role": _ROLE,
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
    "name": {
        "type": "string",
        "pattern": "^[a-z0-9/_-]{1,128}$",
        "description": "Module secret name (CORE-06). May include slashes.",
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
            "description": "Revocable bearer token for an agent or a module. Scopes are required in addition to the role check.",
        },
    },
    "parameters": {
        "idempotencyKey": {
            "name": "Idempotency-Key",
            "in": "header",
            "required": False,
            "schema": {"type": "string", "minLength": 1, "maxLength": 200},
            "description": "Optional on writes. The same key and body replay the original response for api.idempotency_retention_hours. The same key and a different body returns idempotency_conflict.",
        },
        "csrfToken": {
            "name": "X-CSRF-Token",
            "in": "header",
            "required": False,
            "schema": {"type": "string"},
            "description": "Required when the session cookie authenticates an unsafe method. Ignored for a bearer token. Sending both the cookie and a bearer token returns ambiguous_auth.",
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
    },
    "responses": {},
    "schemas": SCHEMAS,
}

_PROBLEM_CONTENT = {"application/problem+json": {"schema": _ref("Problem")}}
COMPONENTS["responses"] = {
    "Problem": {"description": "A problem+json error.", "content": _PROBLEM_CONTENT},
    "Unauthorized": {"description": "Missing or invalid authentication.", "content": _PROBLEM_CONTENT},
    "Forbidden": {"description": "Authenticated, but the role or scope does not allow this.", "content": _PROBLEM_CONTENT},
    "NotFound": {
        "description": "The record is missing, or a matter wall hides it. Both cases use not_found.",
        "content": _PROBLEM_CONTENT,
    },
    "Conflict": {"description": "The write conflicts with current state, including an Idempotency-Key reused with a different body.", "content": _PROBLEM_CONTENT},
    "Unprocessable": {"description": "The body or a batch failed validation. A failed batch writes nothing.", "content": _PROBLEM_CONTENT},
    "TooManyRequests": {
        "description": "Rate limit. The limit is security.api_rate_limit_per_minute.",
        "headers": {"Retry-After": {"$ref": "#/components/headers/RetryAfter"}},
        "content": _PROBLEM_CONTENT,
    },
}

# Setting catalog is extension data, not a schema.
SETTINGS_CATALOG = SETTINGS
