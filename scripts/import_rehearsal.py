#!/usr/bin/env python3
"""Minimal local-only API transfer and reconciliation utility for Togavsu.

Uses only supported native Togavsu HTTP APIs and Python's standard library.
No database drivers, no live database connections, no automatic mapping engine,
and no source-specific adapter logic live here. Source schema discovery,
source-specific adapters, and private reconciliation outputs remain local.
"""

from __future__ import annotations

import argparse
import datetime
import hashlib
import json
import os
import pathlib
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
import uuid
from typing import Any

DATE_RE = re.compile(r"^\d{4}-\d{2}-\d{2}$")
LOOPBACK_HOSTS = {"localhost", "127.0.0.1", "::1"}

SUPPORTED_INVOICE_STATUSES = {"draft", "sent", "viewed", "paid", "void"}
SUPPORTED_MATTER_STATUSES = {"prospect", "open", "on_hold", "closed", "conflict_no_go"}
SUPPORTED_BILLING_TYPES = {"hourly", "flat", "mixed", "contingency"}
SUPPORTED_CONTACT_KINDS = {"person", "organization"}
SUPPORTED_CONFLICT_RELATIONSHIPS = {
    "client",
    "opposing_party",
    "adverse_party",
    "related_party",
    "co_party",
    "witness",
    "judge",
    "opposing_counsel",
    "other",
}
SUPPORTED_CONFLICT_SCOPES = {"firm", "matter"}
SUPPORTED_PAYMENT_METHODS = {"cash", "check", "card", "ach", "other"}
SUPPORTED_TRUST_ENTRY_TYPES = {"deposit", "withdrawal", "transfer_to_operating"}
SUPPORTED_FILE_SOURCE_STATUSES = {"available", "unavailable"}

ALLOWED_TOP_KEYS = {
    "bundle_id",
    "source_system",
    "synthetic",
    "setup",
    "contacts",
    "matters",
    "matter_parties",
    "conflict_records",
    "time_entries",
    "expenses",
    "invoices",
    "trust_payments",
    "trust_applications",
    "trust_ledger_entries",
    "trust_reversals",
    "payments",
    "payment_reversals",
    "notes",
    "files",
    "unresolved_rows",
    "unsupported_history",
}

ALLOWED_SETUP_KEYS = {
    "practice_areas",
    "activity_types",
    "expense_types",
    "trust_accounts",
    "custom_field_definitions",
}

ALLOWED_FIELDS: dict[str, set[str]] = {
    "setup.practice_areas": {"source_id", "name", "stages", "target_id", "create_if_missing"},
    "setup.activity_types": {"source_id", "name", "target_id", "create_if_missing"},
    "setup.expense_types": {"source_id", "name", "target_id", "create_if_missing"},
    "setup.trust_accounts": {"source_id", "name", "bank", "last_four", "iolta", "target_id", "create_if_missing"},
    "setup.custom_field_definitions": {
        "source_id",
        "record_type",
        "key",
        "label",
        "field_type",
        "options",
        "required",
        "target_id",
        "create_if_missing",
    },
    "contacts": {
        "source_id",
        "kind",
        "given_name",
        "middle_name",
        "family_name",
        "preferred_name",
        "prefix",
        "suffix",
        "organization_name",
        "entity_type",
        "date_of_birth",
        "date_of_death",
        "formation_date",
        "formation_state",
        "also_known_as",
        "source",
        "custom_fields",
    },
    "matters": {
        "source_id",
        "number",
        "name",
        "practice_area_source_id",
        "practice_area_name",
        "practice_area_id",
        "billing_type",
        "status",
        "opened_on",
        "closed_on",
        "stage",
        "case_number",
        "court",
        "opposing_party",
        "matter_rate_cents",
        "flat_fee_cents",
        "evergreen_minimum_cents",
        "pro_bono",
        "zero_fee",
        "imported",
        "default_number",
        "custom_fields",
    },
    "matter_parties": {
        "source_id",
        "matter_source_id",
        "contact_source_id",
        "role",
        "primary",
        "notes",
    },
    "conflict_records": {
        "source_id",
        "matter_source_id",
        "name",
        "relationship",
        "scope",
        "aliases",
        "date_of_birth",
        "from_date",
        "to_date",
        "reason",
        "source",
    },
    "time_entries": {
        "source_id",
        "matter_source_id",
        "worked_on",
        "increments",
        "description",
        "activity_type_source_id",
        "activity_type_name",
        "activity_type_id",
        "billable",
        "rate_cents",
        "source",
    },
    "expenses": {
        "source_id",
        "matter_source_id",
        "incurred_on",
        "description",
        "amount_cents",
        "expense_type_source_id",
        "expense_type_name",
        "expense_type_id",
        "billable",
        "markup_percent",
        "source",
    },
    "invoices": {
        "source_id",
        "matter_source_id",
        "number",
        "external_ref",
        "issued_on",
        "due_on",
        "sent_at",
        "paid_at",
        "status",
        "source_status",
        "lines",
        "payments",
        "subtotal_cents",
        "adjustment_cents",
        "adjustment_reason",
        "interest_cents",
        "total_cents",
        "amount_paid_cents",
        "balance_due_cents",
        "write_off_cents",
        "write_off_reason",
        "void_reason",
        "client_message",
        "internal_notes",
        "source",
    },
    "invoice_lines": {
        "kind",
        "source_id",
        "time_entry_source_id",
        "expense_source_id",
        "description",
        "amount_cents",
        "quantity",
        "rate_cents",
    },
    "invoice_payments": {
        "source_id",
        "contact_source_id",
        "amount_cents",
        "method",
        "reference_number",
        "received_on",
        "source",
    },
    "trust_payments": {
        "source_id",
        "contact_source_id",
        "matter_source_id",
        "trust_account_source_id",
        "trust_account_name",
        "trust_account_id",
        "amount_cents",
        "method",
        "reference_number",
        "received_on",
        "source",
    },
    "trust_applications": {
        "source_id",
        "invoice_source_id",
        "contact_source_id",
        "trust_account_source_id",
        "trust_account_name",
        "trust_account_id",
        "amount_cents",
        "effective_on",
        "paid_at",
    },
    "trust_ledger_entries": {
        "source_id",
        "trust_account_source_id",
        "trust_account_name",
        "trust_account_id",
        "contact_source_id",
        "matter_source_id",
        "entry_type",
        "amount_cents",
        "method",
        "check_number",
        "effective_on",
        "description",
        "invoice_source_id",
    },
    "trust_reversals": {
        "source_id",
        "reverses_source_id",
        "reason",
        "effective_on",
    },
    "payments": {
        "source_id",
        "contact_source_id",
        "matter_source_id",
        "invoice_source_id",
        "amount_cents",
        "method",
        "reference_number",
        "received_on",
        "source",
    },
    "payment_reversals": {
        "source_id",
        "payment_source_id",
        "reason",
        "effective_on",
    },
    "notes": {
        "source_id",
        "matter_source_id",
        "contact_source_id",
        "title",
        "body",
        "original_date",
        "original_author_id",
        "source_author",
        "tags",
        "pinned",
        "status",
    },
    "files": {
        "source_id",
        "matter_source_id",
        "contact_source_id",
        "file_path",
        "file_name",
        "media_type",
        "source_date",
        "category_id",
        "document_type",
        "summary",
        "source_status",
        "source_unavailable_reason",
        "record",
        "status",
    },
    "unresolved_rows": {"source_id", "entity", "reason", "raw_reference", "action_required"},
    "unsupported_history": {"source_id", "category", "reason", "record_count", "read_only_lookup"},
}


class ApiError(RuntimeError):
    def __init__(self, method: str, path: str, status: int, body: str):
        super().__init__(f"{method} {path} returned HTTP {status}: {body}")
        self.method = method
        self.path = path
        self.status = status
        self.body = body


class ApiClient:
    """Thin stdlib HTTP client for supported native Togavsu APIs."""

    def __init__(self, base_url: str, token: str, *, read_only: bool = False, timeout: int = 30):
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.read_only = read_only
        self.timeout = timeout
        self.write_count = 0

    def _headers(self, extra: dict[str, str] | None = None) -> dict[str, str]:
        h = {"Accept": "application/json"}
        if self.token:
            h["Authorization"] = f"Bearer {self.token}"
        if extra:
            h.update(extra)
        return h

    def request_raw(
        self,
        method: str,
        path: str,
        *,
        body: bytes | None = None,
        headers: dict[str, str] | None = None,
    ) -> tuple[int, bytes]:
        upper = method.upper()
        if self.read_only and upper != "GET":
            raise RuntimeError(f"Refused {upper} {path} during no-write mode")
        if upper != "GET":
            self.write_count += 1
        url = self.base_url + path
        req = urllib.request.Request(url, data=body, headers=self._headers(headers), method=upper)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                return resp.status, resp.read()
        except urllib.error.HTTPError as exc:
            err_body = exc.read().decode("utf-8", "replace")
            raise ApiError(upper, path, exc.code, err_body) from exc

    def request_json(
        self,
        method: str,
        path: str,
        payload: Any = None,
        *,
        idempotency_key: str | None = None,
    ) -> Any:
        headers: dict[str, str] = {}
        data: bytes | None = None
        if payload is not None:
            data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            headers["Content-Type"] = "application/json"
        if idempotency_key:
            headers["Idempotency-Key"] = idempotency_key
        _, raw = self.request_raw(method, path, body=data, headers=headers)
        if not raw:
            return {}
        return json.loads(raw.decode("utf-8"))

    def list_all(self, path: str, params: dict[str, str] | None = None) -> list[dict[str, Any]]:
        out: list[dict[str, Any]] = []
        cursor: str | None = None
        seen_cursors: set[str] = set()
        while True:
            q = dict(params or {})
            if cursor:
                q["cursor"] = cursor
            qs = ("?" + urllib.parse.urlencode(q)) if q else ""
            doc = self.request_json("GET", path + qs)
            rows = doc.get("data") or []
            out.extend(rows)
            nxt = doc.get("next_cursor")
            if not nxt or nxt in seen_cursors:
                break
            seen_cursors.add(nxt)
            cursor = nxt
        return out


def check_local_url(base_url: str, allow_remote: bool) -> None:
    parsed = urllib.parse.urlparse(base_url)
    if parsed.scheme not in ("http", "https") or not parsed.hostname:
        raise ValueError(f"Invalid --base-url: {base_url!r}")
    if not allow_remote and parsed.hostname.lower() not in LOOPBACK_HOSTS:
        raise ValueError(
            f"Refusing non-loopback host {parsed.hostname!r} for local-only utility; "
            "pass --allow-remote only for an explicitly authorized non-production target."
        )


def valid_date(raw: Any) -> bool:
    if not isinstance(raw, str) or not DATE_RE.match(raw):
        return False
    try:
        datetime.date.fromisoformat(raw)
        return True
    except ValueError:
        return False


def valid_date_or_timestamp(raw: Any) -> bool:
    if valid_date(raw):
        return True
    if not isinstance(raw, str) or "T" not in raw:
        return False
    try:
        datetime.datetime.fromisoformat(raw.replace("Z", "+00:00"))
        return True
    except ValueError:
        return False


def normalize_timestamp_for_compare(expected: str, actual: Any) -> bool:
    if not isinstance(actual, str):
        return False
    if valid_date(expected):
        return actual == expected or actual.startswith(expected + "T00:00:00")
    try:
        exp_dt = datetime.datetime.fromisoformat(expected.replace("Z", "+00:00")).astimezone(datetime.timezone.utc)
        act_dt = datetime.datetime.fromisoformat(actual.replace("Z", "+00:00")).astimezone(datetime.timezone.utc)
        return exp_dt == act_dt
    except ValueError:
        return expected == actual


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def safe_bundle_file(bundle_dir: pathlib.Path, rel_path: str) -> pathlib.Path | None:
    candidate = (bundle_dir / rel_path).resolve()
    root = bundle_dir.resolve()
    try:
        candidate.relative_to(root)
    except ValueError:
        return None
    return candidate


def idem_key(bundle_id: str, entity: str, source_id: str) -> str:
    return str(uuid.uuid5(uuid.NAMESPACE_URL, f"togavsu-import:{bundle_id}:{entity}:{source_id}"))


def load_state(path: pathlib.Path | None) -> dict[str, dict[str, dict[str, Any]]]:
    if path is None or not path.exists():
        return {}
    raw = json.loads(path.read_text(encoding="utf-8"))
    return raw.get("mappings", {}) if isinstance(raw, dict) else {}


def save_state(path: pathlib.Path | None, bundle_id: str, mappings: dict[str, dict[str, dict[str, Any]]]) -> None:
    if path is None:
        return
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(path.suffix + ".tmp")
    doc = {"bundle_id": bundle_id, "mappings": mappings}
    tmp.write_bytes((json.dumps(doc, indent=2, sort_keys=True, ensure_ascii=False) + "\n").encode("utf-8"))
    tmp.replace(path)


def fetch_target_snapshot(client: ApiClient) -> dict[str, list[dict[str, Any]]]:
    return {
        "practice_areas": client.list_all("/api/v1/practice-areas"),
        "activity_types": client.list_all("/api/v1/activity-types"),
        "expense_types": client.list_all("/api/v1/expense-types"),
        "trust_accounts": client.list_all("/api/v1/trust-accounts"),
        "custom_field_definitions": client.list_all("/api/v1/custom-field-definitions"),
        "matters": client.list_all("/api/v1/matters"),
        "invoices": client.list_all("/api/v1/invoices"),
    }


def _check_unknown(section: str, row: dict[str, Any], idx: int, allowed: set[str], findings: dict[str, list[dict[str, Any]]]) -> None:
    extras = sorted(k for k in row.keys() if k not in allowed)
    for key in extras:
        findings["unknown_fields"].append({"section": section, "index": idx, "field": key})


def _require_fields(
    section: str,
    row: dict[str, Any],
    idx: int,
    fields: list[str],
    findings: dict[str, list[dict[str, Any]]],
) -> None:
    for f in fields:
        val = row.get(f)
        if val is None or (isinstance(val, str) and not val.strip()):
            findings["missing_required"].append({"section": section, "index": idx, "source_id": row.get("source_id"), "field": f})


def _check_setup_lookup(
    section: str,
    setup_rows: list[dict[str, Any]],
    target_rows: list[dict[str, Any]],
    *,
    match_field: str,
    findings: dict[str, list[dict[str, Any]]],
) -> tuple[set[str], dict[str, str]]:
    """Validate explicit setup/reference mappings and detect ambiguous target names."""
    source_ids: set[str] = set()
    by_name: dict[str, list[dict[str, Any]]] = {}
    by_id: dict[str, dict[str, Any]] = {}
    for tr in target_rows:
        tid = str(tr.get("id", ""))
        if tid:
            by_id[tid] = tr
        key = str(tr.get(match_field, "")).strip().lower()
        if key:
            by_name.setdefault(key, []).append(tr)

    resolved: dict[str, str] = {}
    for idx, row in enumerate(setup_rows):
        _check_unknown(section, row, idx, ALLOWED_FIELDS[section], findings)
        _require_fields(section, row, idx, ["source_id"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in source_ids:
                findings["duplicates"].append({"section": section, "index": idx, "field": "source_id", "value": sid})
            source_ids.add(sid)
        tid = row.get("target_id")
        if tid:
            if tid not in by_id:
                findings["ambiguous_mappings"].append(
                    {"section": section, "index": idx, "source_id": sid, "reason": f"target_id {tid!r} not found on target"}
                )
            elif sid:
                resolved[sid] = tid
            continue
        name = str(row.get(match_field, "")).strip()
        if not name:
            findings["missing_required"].append({"section": section, "index": idx, "source_id": sid, "field": match_field})
            continue
        matches = by_name.get(name.lower(), [])
        if len(matches) > 1:
            findings["ambiguous_mappings"].append(
                {
                    "section": section,
                    "index": idx,
                    "source_id": sid,
                    "field": match_field,
                    "value": name,
                    "reason": f"matches {len(matches)} target records",
                }
            )
        elif len(matches) == 1:
            if sid:
                resolved[sid] = str(matches[0]["id"])
        elif not row.get("create_if_missing"):
            findings["ambiguous_mappings"].append(
                {
                    "section": section,
                    "index": idx,
                    "source_id": sid,
                    "field": match_field,
                    "value": name,
                    "reason": "no matching target record and create_if_missing is not true",
                }
            )
    return source_ids, resolved


def validate_bundle(
    bundle: dict[str, Any],
    bundle_dir: pathlib.Path,
    target: dict[str, list[dict[str, Any]]],
    state: dict[str, dict[str, dict[str, Any]]],
    *,
    reuse_existing: bool = False,
) -> dict[str, Any]:
    findings: dict[str, list[dict[str, Any]]] = {
        "unknown_fields": [],
        "missing_required": [],
        "duplicates": [],
        "ambiguous_mappings": [],
        "invalid_values": [],
    }

    for k in sorted(bundle.keys()):
        if k not in ALLOWED_TOP_KEYS:
            findings["unknown_fields"].append({"section": "root", "index": 0, "field": k})

    if not isinstance(bundle.get("bundle_id"), str) or not bundle["bundle_id"].strip():
        findings["missing_required"].append({"section": "root", "index": 0, "field": "bundle_id"})

    setup = bundle.get("setup") or {}
    if not isinstance(setup, dict):
        findings["invalid_values"].append({"section": "setup", "index": 0, "reason": "setup must be an object"})
        setup = {}
    for k in sorted(setup.keys()):
        if k not in ALLOWED_SETUP_KEYS:
            findings["unknown_fields"].append({"section": "setup", "index": 0, "field": k})

    pa_ids, _ = _check_setup_lookup(
        "setup.practice_areas", setup.get("practice_areas") or [], target.get("practice_areas") or [], match_field="name", findings=findings
    )
    act_ids, _ = _check_setup_lookup(
        "setup.activity_types", setup.get("activity_types") or [], target.get("activity_types") or [], match_field="name", findings=findings
    )
    exp_type_ids, _ = _check_setup_lookup(
        "setup.expense_types", setup.get("expense_types") or [], target.get("expense_types") or [], match_field="name", findings=findings
    )
    ta_ids, _ = _check_setup_lookup(
        "setup.trust_accounts", setup.get("trust_accounts") or [], target.get("trust_accounts") or [], match_field="name", findings=findings
    )

    # Custom field definitions (matched by record_type + key).
    cf_defs_by_key: dict[tuple[str, str], str] = {}
    cf_setup_ids: set[str] = set()
    target_cf_by_rk: dict[tuple[str, str], list[dict[str, Any]]] = {}
    for row in target.get("custom_field_definitions") or []:
        rk = (str(row.get("record_type", "")), str(row.get("key", "")))
        target_cf_by_rk.setdefault(rk, []).append(row)
    for idx, row in enumerate(setup.get("custom_field_definitions") or []):
        sec = "setup.custom_field_definitions"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "record_type", "key", "label", "field_type"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in cf_setup_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            cf_setup_ids.add(sid)
        rk = (str(row.get("record_type", "")), str(row.get("key", "")))
        if rk[0] and rk[1]:
            cf_defs_by_key[rk] = str(sid or rk[1])
            matches = target_cf_by_rk.get(rk, [])
            if len(matches) > 1:
                findings["ambiguous_mappings"].append(
                    {"section": sec, "index": idx, "source_id": sid, "field": "key", "value": rk[1], "reason": f"matches {len(matches)} target definitions"}
                )
            elif len(matches) == 0 and not row.get("create_if_missing") and not row.get("target_id"):
                findings["ambiguous_mappings"].append(
                    {"section": sec, "index": idx, "source_id": sid, "field": "key", "value": rk[1], "reason": "no matching target custom field definition"}
                )
    for rk, rows in target_cf_by_rk.items():
        if len(rows) == 1 and rk not in cf_defs_by_key:
            cf_defs_by_key[rk] = str(rows[0]["id"])

    def _check_unique_name_lookup(
        section: str,
        idx: int,
        sid: Any,
        field_name: str,
        name_val: str,
        target_rows: list[dict[str, Any]],
    ) -> None:
        matches = [r for r in target_rows if str(r.get("name", "")).strip().lower() == name_val.strip().lower()]
        if len(matches) > 1:
            findings["ambiguous_mappings"].append(
                {"section": section, "index": idx, "source_id": sid, "field": field_name, "value": name_val, "reason": f"matches {len(matches)} target records"}
            )
        elif len(matches) == 0:
            findings["ambiguous_mappings"].append(
                {"section": section, "index": idx, "source_id": sid, "field": field_name, "value": name_val, "reason": "no matching target record"}
            )

    # Contacts
    contact_ids: set[str] = set()
    for idx, row in enumerate(bundle.get("contacts") or []):
        sec = "contacts"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "kind"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in contact_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            contact_ids.add(sid)
        kind = row.get("kind")
        if kind and kind not in SUPPORTED_CONTACT_KINDS:
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "kind", "value": kind})
        elif kind == "person" and not (row.get("given_name") or row.get("family_name")):
            findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "given_name/family_name"})
        elif kind == "organization" and not row.get("organization_name"):
            findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "organization_name"})
        for df in ("date_of_birth", "date_of_death", "formation_date"):
            if row.get(df) and not valid_date(row[df]):
                findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": df, "value": row[df]})
        for cf_key in (row.get("custom_fields") or {}).keys():
            if ("contact", cf_key) not in cf_defs_by_key:
                findings["ambiguous_mappings"].append(
                    {"section": sec, "index": idx, "source_id": sid, "field": f"custom_fields.{cf_key}", "reason": "unmapped custom field key"}
                )

    # Matters
    matter_ids: set[str] = set()
    matter_numbers: set[str] = set()
    target_matter_nums = {str(m.get("number", "")).strip(): str(m.get("id", "")) for m in (target.get("matters") or []) if m.get("number")}
    for idx, row in enumerate(bundle.get("matters") or []):
        sec = "matters"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "name", "billing_type", "opened_on"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in matter_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            matter_ids.add(sid)
        if not row.get("number") and not row.get("default_number"):
            findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "number"})
        num = str(row.get("number", "")).strip()
        if num:
            if num in matter_numbers:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "number", "value": num})
            matter_numbers.add(num)
            if num in target_matter_nums and sid not in (state.get("matters") or {}) and not reuse_existing:
                findings["duplicates"].append(
                    {"section": sec, "index": idx, "field": "number", "value": num, "reason": "already exists on target"}
                )
        if row.get("billing_type") and row["billing_type"] not in SUPPORTED_BILLING_TYPES:
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "billing_type", "value": row["billing_type"]})
        status = row.get("status", "open")
        if status not in SUPPORTED_MATTER_STATUSES:
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "status", "value": status})
        if row.get("opened_on") and not valid_date(row["opened_on"]):
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "opened_on", "value": row["opened_on"]})
        if status == "closed":
            if not row.get("closed_on"):
                findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "closed_on"})
            elif not valid_date(row["closed_on"]):
                findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "closed_on", "value": row["closed_on"]})
            elif row.get("opened_on") and valid_date(row["opened_on"]) and row["closed_on"] < row["opened_on"]:
                findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "closed_on", "reason": "closed_on before opened_on"})
        if row.get("practice_area_source_id"):
            if row["practice_area_source_id"] not in pa_ids:
                findings["ambiguous_mappings"].append(
                    {"section": sec, "index": idx, "source_id": sid, "field": "practice_area_source_id", "value": row["practice_area_source_id"], "reason": "unknown practice_area_source_id"}
                )
        elif row.get("practice_area_name"):
            _check_unique_name_lookup(sec, idx, sid, "practice_area_name", row["practice_area_name"], target.get("practice_areas") or [])
        elif not row.get("practice_area_id"):
            findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "practice_area_source_id"})
        for cf_key in (row.get("custom_fields") or {}).keys():
            if ("matter", cf_key) not in cf_defs_by_key:
                findings["ambiguous_mappings"].append(
                    {"section": sec, "index": idx, "source_id": sid, "field": f"custom_fields.{cf_key}", "reason": "unmapped custom field key"}
                )

    # Matter parties
    party_ids: set[str] = set()
    party_pairs: set[tuple[str, str, str]] = set()
    for idx, row in enumerate(bundle.get("matter_parties") or []):
        sec = "matter_parties"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "matter_source_id", "contact_source_id", "role"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in party_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            party_ids.add(sid)
        msid, csid, role = row.get("matter_source_id"), row.get("contact_source_id"), row.get("role")
        if msid and msid not in matter_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id", "value": msid, "reason": "unknown matter_source_id"})
        if csid and csid not in contact_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "contact_source_id", "value": csid, "reason": "unknown contact_source_id"})
        if msid and csid and role:
            key = (msid, csid, role)
            if key in party_pairs:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "matter_party", "value": list(key)})
            party_pairs.add(key)

    # Conflict records
    conflict_ids: set[str] = set()
    for idx, row in enumerate(bundle.get("conflict_records") or []):
        sec = "conflict_records"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "name", "relationship", "scope"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in conflict_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            conflict_ids.add(sid)
        if row.get("relationship") and row["relationship"] not in SUPPORTED_CONFLICT_RELATIONSHIPS:
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "relationship", "value": row["relationship"]})
        if row.get("scope") and row["scope"] not in SUPPORTED_CONFLICT_SCOPES:
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "scope", "value": row["scope"]})
        if row.get("matter_source_id") and row["matter_source_id"] not in matter_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id", "value": row["matter_source_id"], "reason": "unknown matter_source_id"})

    # Time entries
    time_ids: set[str] = set()
    for idx, row in enumerate(bundle.get("time_entries") or []):
        sec = "time_entries"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "matter_source_id", "worked_on", "increments", "description"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in time_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            time_ids.add(sid)
        if row.get("matter_source_id") and row["matter_source_id"] not in matter_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id", "value": row["matter_source_id"], "reason": "unknown matter_source_id"})
        if row.get("worked_on") and not valid_date(row["worked_on"]):
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "worked_on", "value": row["worked_on"]})
        if row.get("activity_type_source_id"):
            if row["activity_type_source_id"] not in act_ids:
                findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "activity_type_source_id", "value": row["activity_type_source_id"], "reason": "unknown activity_type_source_id"})
        elif row.get("activity_type_name"):
            _check_unique_name_lookup(sec, idx, sid, "activity_type_name", row["activity_type_name"], target.get("activity_types") or [])
        elif not row.get("activity_type_id"):
            findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "activity_type_source_id"})

    # Expenses
    expense_ids: set[str] = set()
    for idx, row in enumerate(bundle.get("expenses") or []):
        sec = "expenses"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "matter_source_id", "incurred_on", "description", "amount_cents"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in expense_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            expense_ids.add(sid)
        if row.get("matter_source_id") and row["matter_source_id"] not in matter_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id", "value": row["matter_source_id"], "reason": "unknown matter_source_id"})
        if row.get("incurred_on") and not valid_date(row["incurred_on"]):
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "incurred_on", "value": row["incurred_on"]})
        if row.get("expense_type_source_id"):
            if row["expense_type_source_id"] not in exp_type_ids:
                findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "expense_type_source_id", "value": row["expense_type_source_id"], "reason": "unknown expense_type_source_id"})
        elif row.get("expense_type_name"):
            _check_unique_name_lookup(sec, idx, sid, "expense_type_name", row["expense_type_name"], target.get("expense_types") or [])
        elif not row.get("expense_type_id"):
            findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "expense_type_source_id"})

    # Invoices
    invoice_ids: set[str] = set()
    invoice_numbers: set[str] = set()
    invoice_ext_refs: set[str] = set()
    target_inv_nums = {str(i.get("number", "")).strip(): str(i.get("id", "")) for i in (target.get("invoices") or []) if i.get("number")}
    for idx, row in enumerate(bundle.get("invoices") or []):
        sec = "invoices"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(
            sec,
            row,
            idx,
            ["source_id", "matter_source_id", "number", "issued_on", "status", "lines", "subtotal_cents", "total_cents", "amount_paid_cents", "balance_due_cents"],
            findings,
        )
        sid = row.get("source_id")
        if sid:
            if sid in invoice_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            invoice_ids.add(sid)
        num = str(row.get("number", "")).strip()
        if num:
            if num in invoice_numbers:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "number", "value": num})
            invoice_numbers.add(num)
            if num in target_inv_nums and sid not in (state.get("invoices") or {}) and not reuse_existing:
                findings["duplicates"].append(
                    {"section": sec, "index": idx, "field": "number", "value": num, "reason": "already exists on target"}
                )
        ext = str(row.get("external_ref", "")).strip()
        if ext:
            if ext in invoice_ext_refs:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "external_ref", "value": ext})
            invoice_ext_refs.add(ext)
        if row.get("matter_source_id") and row["matter_source_id"] not in matter_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id", "value": row["matter_source_id"], "reason": "unknown matter_source_id"})
        if row.get("status") and row["status"] not in SUPPORTED_INVOICE_STATUSES:
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "status", "value": row["status"]})
        for df in ("issued_on", "due_on"):
            if row.get(df) and not valid_date(row[df]):
                findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": df, "value": row[df]})
        for tf in ("sent_at", "paid_at"):
            if row.get(tf) and not valid_date_or_timestamp(row[tf]):
                findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": tf, "value": row[tf]})
        lines = row.get("lines") or []
        for lidx, line in enumerate(lines):
            _check_unknown("invoice_lines", line, lidx, ALLOWED_FIELDS["invoice_lines"], findings)
            if line.get("time_entry_source_id") and line["time_entry_source_id"] not in time_ids:
                findings["ambiguous_mappings"].append({"section": "invoice_lines", "index": lidx, "source_id": sid, "field": "time_entry_source_id", "value": line["time_entry_source_id"], "reason": "unknown time_entry_source_id"})
            if line.get("expense_source_id") and line["expense_source_id"] not in expense_ids:
                findings["ambiguous_mappings"].append({"section": "invoice_lines", "index": lidx, "source_id": sid, "field": "expense_source_id", "value": line["expense_source_id"], "reason": "unknown expense_source_id"})
        linked_pays = row.get("payments") or []
        pay_sum = 0
        for pidx, pay in enumerate(linked_pays):
            _check_unknown("invoice_payments", pay, pidx, ALLOWED_FIELDS["invoice_payments"], findings)
            _require_fields("invoice_payments", pay, pidx, ["amount_cents", "method", "received_on"], findings)
            if pay.get("contact_source_id") and pay["contact_source_id"] not in contact_ids:
                findings["ambiguous_mappings"].append({"section": "invoice_payments", "index": pidx, "source_id": sid, "field": "contact_source_id", "value": pay["contact_source_id"], "reason": "unknown contact_source_id"})
            if pay.get("method") and pay["method"] not in SUPPORTED_PAYMENT_METHODS:
                findings["invalid_values"].append({"section": "invoice_payments", "index": pidx, "source_id": sid, "field": "method", "value": pay["method"]})
            if pay.get("received_on") and not valid_date(pay["received_on"]):
                findings["invalid_values"].append({"section": "invoice_payments", "index": pidx, "source_id": sid, "field": "received_on", "value": pay["received_on"]})
            if isinstance(pay.get("amount_cents"), int):
                pay_sum += pay["amount_cents"]
        sub = row.get("subtotal_cents", 0)
        adj = row.get("adjustment_cents", 0)
        intr = row.get("interest_cents", 0)
        tot = row.get("total_cents", 0)
        paid = row.get("amount_paid_cents", 0)
        bal = row.get("balance_due_cents", 0)
        wo = row.get("write_off_cents", 0)
        if all(isinstance(x, int) for x in (sub, adj, intr, tot, paid, bal, wo)):
            if sub + adj + intr != tot or tot - paid - wo != bal:
                findings["invalid_values"].append(
                    {"section": sec, "index": idx, "source_id": sid, "field": "totals", "reason": "invoice cents do not reconcile"}
                )
            if linked_pays and pay_sum != paid:
                findings["invalid_values"].append(
                    {"section": sec, "index": idx, "source_id": sid, "field": "payments", "reason": f"sum(payments)={pay_sum} != amount_paid_cents={paid}"}
                )

    # Trust payments, trust applications, trust ledger entries, trust reversals
    trust_source_ids: set[str] = set()
    for sec in ("trust_payments", "trust_applications", "trust_ledger_entries"):
        seen_sec: set[str] = set()
        for idx, row in enumerate(bundle.get(sec) or []):
            _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
            req = ["source_id", "amount_cents"]
            if sec == "trust_payments":
                req += ["contact_source_id", "matter_source_id", "method", "received_on"]
            elif sec == "trust_applications":
                req += ["invoice_source_id", "contact_source_id", "effective_on"]
            else:
                req += ["contact_source_id", "matter_source_id", "entry_type", "method", "effective_on", "description"]
            _require_fields(sec, row, idx, req, findings)
            sid = row.get("source_id")
            if sid:
                if sid in seen_sec:
                    findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
                seen_sec.add(sid)
                trust_source_ids.add(sid)
            if row.get("contact_source_id") and row["contact_source_id"] not in contact_ids:
                findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "contact_source_id", "value": row["contact_source_id"], "reason": "unknown contact_source_id"})
            if row.get("matter_source_id") and row["matter_source_id"] not in matter_ids:
                findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id", "value": row["matter_source_id"], "reason": "unknown matter_source_id"})
            if row.get("invoice_source_id") and row["invoice_source_id"] not in invoice_ids:
                findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "invoice_source_id", "value": row["invoice_source_id"], "reason": "unknown invoice_source_id"})
            if row.get("trust_account_source_id"):
                if row["trust_account_source_id"] not in ta_ids:
                    findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "trust_account_source_id", "value": row["trust_account_source_id"], "reason": "unknown trust_account_source_id"})
            elif row.get("trust_account_name"):
                _check_unique_name_lookup(sec, idx, sid, "trust_account_name", row["trust_account_name"], target.get("trust_accounts") or [])
            elif not row.get("trust_account_id"):
                findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "trust_account_source_id"})
            if sec == "trust_ledger_entries" and row.get("entry_type") and row["entry_type"] not in SUPPORTED_TRUST_ENTRY_TYPES:
                findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "entry_type", "value": row["entry_type"]})
            for df in ("received_on", "effective_on"):
                if row.get(df) and not valid_date(row[df]):
                    findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": df, "value": row[df]})
            if row.get("paid_at") and not valid_date_or_timestamp(row["paid_at"]):
                findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "paid_at", "value": row["paid_at"]})

    rev_ids: set[str] = set()
    for idx, row in enumerate(bundle.get("trust_reversals") or []):
        sec = "trust_reversals"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "reverses_source_id", "reason", "effective_on"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in rev_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            rev_ids.add(sid)
        if row.get("reverses_source_id") and row["reverses_source_id"] not in trust_source_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "reverses_source_id", "value": row["reverses_source_id"], "reason": "unknown reverses_source_id"})
        if row.get("effective_on") and not valid_date(row["effective_on"]):
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "effective_on", "value": row["effective_on"]})

    # Standalone payments & payment reversals
    pay_ids: set[str] = set()
    for idx, row in enumerate(bundle.get("payments") or []):
        sec = "payments"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "contact_source_id", "matter_source_id", "amount_cents", "method", "received_on"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in pay_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            pay_ids.add(sid)
        if row.get("contact_source_id") and row["contact_source_id"] not in contact_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "contact_source_id", "value": row["contact_source_id"], "reason": "unknown contact_source_id"})
        if row.get("matter_source_id") and row["matter_source_id"] not in matter_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id", "value": row["matter_source_id"], "reason": "unknown matter_source_id"})
        if row.get("invoice_source_id") and row["invoice_source_id"] not in invoice_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "invoice_source_id", "value": row["invoice_source_id"], "reason": "unknown invoice_source_id"})
        if row.get("received_on") and not valid_date(row["received_on"]):
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "received_on", "value": row["received_on"]})

    pay_rev_ids: set[str] = set()
    for idx, row in enumerate(bundle.get("payment_reversals") or []):
        sec = "payment_reversals"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "payment_source_id", "reason"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in pay_rev_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            pay_rev_ids.add(sid)
        if row.get("payment_source_id") and row["payment_source_id"] not in pay_ids and row["payment_source_id"] not in trust_source_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "payment_source_id", "value": row["payment_source_id"], "reason": "unknown payment_source_id"})
        if row.get("effective_on") and not valid_date(row["effective_on"]):
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "effective_on", "value": row["effective_on"]})

    # Notes
    note_ids: set[str] = set()
    for idx, row in enumerate(bundle.get("notes") or []):
        sec = "notes"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "title", "body"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in note_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            note_ids.add(sid)
        if not row.get("matter_source_id") and not row.get("contact_source_id"):
            findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id/contact_source_id"})
        if row.get("matter_source_id") and row["matter_source_id"] not in matter_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id", "value": row["matter_source_id"], "reason": "unknown matter_source_id"})
        if row.get("contact_source_id") and row["contact_source_id"] not in contact_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "contact_source_id", "value": row["contact_source_id"], "reason": "unknown contact_source_id"})
        if row.get("original_date") and not valid_date_or_timestamp(row["original_date"]):
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "original_date", "value": row["original_date"]})

    # Files
    file_ids: set[str] = set()
    for idx, row in enumerate(bundle.get("files") or []):
        sec = "files"
        _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)
        _require_fields(sec, row, idx, ["source_id", "file_path"], findings)
        sid = row.get("source_id")
        if sid:
            if sid in file_ids:
                findings["duplicates"].append({"section": sec, "index": idx, "field": "source_id", "value": sid})
            file_ids.add(sid)
        if not row.get("matter_source_id") and not row.get("contact_source_id"):
            findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id/contact_source_id"})
        if row.get("matter_source_id") and row["matter_source_id"] not in matter_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "matter_source_id", "value": row["matter_source_id"], "reason": "unknown matter_source_id"})
        if row.get("contact_source_id") and row["contact_source_id"] not in contact_ids:
            findings["ambiguous_mappings"].append({"section": sec, "index": idx, "source_id": sid, "field": "contact_source_id", "value": row["contact_source_id"], "reason": "unknown contact_source_id"})
        src_status = row.get("source_status", "available")
        if src_status not in SUPPORTED_FILE_SOURCE_STATUSES:
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "source_status", "value": src_status})
        if src_status == "unavailable" and not row.get("source_unavailable_reason"):
            findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "source_unavailable_reason"})
        if src_status == "available" and row.get("source_unavailable_reason"):
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "source_unavailable_reason", "reason": "not allowed when source_status is available"})
        if row.get("source_date") and not valid_date_or_timestamp(row["source_date"]):
            findings["invalid_values"].append({"section": sec, "index": idx, "source_id": sid, "field": "source_date", "value": row["source_date"]})
        fp = row.get("file_path")
        if fp:
            resolved_fp = safe_bundle_file(bundle_dir, fp)
            if resolved_fp is None or not resolved_fp.is_file():
                findings["missing_required"].append({"section": sec, "index": idx, "source_id": sid, "field": "file_path", "value": fp})

    # Unresolved rows & unsupported history (exception items — validated for shape, never blocked)
    for sec in ("unresolved_rows", "unsupported_history"):
        for idx, row in enumerate(bundle.get(sec) or []):
            _check_unknown(sec, row, idx, ALLOWED_FIELDS[sec], findings)

    blocking_count = sum(len(v) for v in findings.values())
    return {
        "ok": blocking_count == 0,
        "blocking_count": blocking_count,
        "findings": findings,
        "exceptions": {
            "unresolved_rows": list(bundle.get("unresolved_rows") or []),
            "unsupported_history": list(bundle.get("unsupported_history") or []),
            "unresolved_count": len(bundle.get("unresolved_rows") or []),
            "unsupported_count": len(bundle.get("unsupported_history") or []),
        },
    }


def _resolve_or_create_ref(
    client: ApiClient,
    bundle_id: str,
    section: str,
    endpoint: str,
    rows: list[dict[str, Any]],
    existing: list[dict[str, Any]],
    state: dict[str, dict[str, dict[str, Any]]],
    state_path: pathlib.Path | None,
    *,
    match_key_fn,
    build_payload_fn,
    counts: dict[str, dict[str, int]],
) -> None:
    sec_state = state.setdefault(section, {})
    by_id = {str(r["id"]): r for r in existing}
    by_key: dict[Any, list[dict[str, Any]]] = {}
    for r in existing:
        by_key.setdefault(match_key_fn(r), []).append(r)

    created = 0
    reused = 0
    for row in rows:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid].get("target_id") in by_id:
            reused += 1
            continue
        if row.get("target_id") and row["target_id"] in by_id:
            sec_state[sid] = {"target_id": row["target_id"]}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        k = match_key_fn(row)
        matches = by_key.get(k, [])
        if len(matches) == 1:
            sec_state[sid] = {"target_id": str(matches[0]["id"])}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        if len(matches) > 1:
            raise RuntimeError(f"Ambiguous target lookup for {section} {sid!r}: {len(matches)} matches")
        if not row.get("create_if_missing"):
            raise RuntimeError(f"Missing target lookup for {section} {sid!r}")
        resp = client.request_json("POST", endpoint, build_payload_fn(row), idempotency_key=idem_key(bundle_id, section, sid))
        tid = str(resp["id"])
        sec_state[sid] = {"target_id": tid}
        by_id[tid] = resp
        by_key.setdefault(k, []).append(resp)
        save_state(state_path, bundle_id, state)
        created += 1
    counts[section] = {"created": created, "reused": reused}


def apply_bundle(
    client: ApiClient,
    bundle: dict[str, Any],
    bundle_dir: pathlib.Path,
    state: dict[str, dict[str, dict[str, Any]]],
    state_path: pathlib.Path | None,
    *,
    reuse_existing: bool = False,
) -> dict[str, Any]:
    bundle_id = bundle["bundle_id"]
    target = fetch_target_snapshot(client)
    counts: dict[str, dict[str, int]] = {}
    setup = bundle.get("setup") or {}

    # 1. Explicit setup/lookup references
    _resolve_or_create_ref(
        client, bundle_id, "practice_areas", "/api/v1/practice-areas",
        setup.get("practice_areas") or [], target["practice_areas"], state, state_path,
        match_key_fn=lambda r: str(r.get("name", "")).strip().lower(),
        build_payload_fn=lambda r: {"name": r["name"], "stages": r.get("stages") or ["Intake", "Active"]},
        counts=counts,
    )
    _resolve_or_create_ref(
        client, bundle_id, "activity_types", "/api/v1/activity-types",
        setup.get("activity_types") or [], target["activity_types"], state, state_path,
        match_key_fn=lambda r: str(r.get("name", "")).strip().lower(),
        build_payload_fn=lambda r: {"name": r["name"]},
        counts=counts,
    )
    _resolve_or_create_ref(
        client, bundle_id, "expense_types", "/api/v1/expense-types",
        setup.get("expense_types") or [], target["expense_types"], state, state_path,
        match_key_fn=lambda r: str(r.get("name", "")).strip().lower(),
        build_payload_fn=lambda r: {"name": r["name"]},
        counts=counts,
    )
    _resolve_or_create_ref(
        client, bundle_id, "trust_accounts", "/api/v1/trust-accounts",
        setup.get("trust_accounts") or [], target["trust_accounts"], state, state_path,
        match_key_fn=lambda r: str(r.get("name", "")).strip().lower(),
        build_payload_fn=lambda r: {
            "bank": r["bank"], "name": r["name"], "last_four": r["last_four"], "iolta": bool(r.get("iolta", True))
        },
        counts=counts,
    )
    _resolve_or_create_ref(
        client, bundle_id, "custom_field_definitions", "/api/v1/custom-field-definitions",
        setup.get("custom_field_definitions") or [], target["custom_field_definitions"], state, state_path,
        match_key_fn=lambda r: (str(r.get("record_type", "")), str(r.get("key", ""))),
        build_payload_fn=lambda r: {
            k: r[k] for k in ("record_type", "key", "label", "field_type", "options", "required") if k in r
        },
        counts=counts,
    )

    # Refresh reference lookup maps after explicit setup.
    ref_pa = {r["name"].strip().lower(): str(r["id"]) for r in client.list_all("/api/v1/practice-areas")}
    ref_act = {r["name"].strip().lower(): str(r["id"]) for r in client.list_all("/api/v1/activity-types")}
    ref_exp = {r["name"].strip().lower(): str(r["id"]) for r in client.list_all("/api/v1/expense-types")}
    ref_ta = {r["name"].strip().lower(): str(r["id"]) for r in client.list_all("/api/v1/trust-accounts")}
    ref_cf = {
        (str(r["record_type"]), str(r["key"])): str(r["id"])
        for r in client.list_all("/api/v1/custom-field-definitions")
    }

    def tid(section: str, source_id: str) -> str:
        return str(state[section][source_id]["target_id"])

    def resolve_ref(row: dict[str, Any], sec: str, sid_key: str, name_key: str, id_key: str, ref_map: dict[str, str]) -> str:
        if row.get(sid_key):
            return tid(sec, row[sid_key])
        if row.get(id_key):
            return str(row[id_key])
        return ref_map[str(row[name_key]).strip().lower()]

    def put_custom_fields(record_type: str, endpoint: str, cf_values: dict[str, Any] | None) -> None:
        if not cf_values:
            return
        values = []
        for k, v in cf_values.items():
            values.append({"definition_id": ref_cf[(record_type, k)], "key": k, "value": v})
        client.request_json("PUT", endpoint, {"values": values})

    # 2. Contacts
    sec_state = state.setdefault("contacts", {})
    existing_contacts = client.list_all("/api/v1/contacts")
    existing_contacts_by_id = {str(c["id"]): c for c in existing_contacts}
    existing_contacts_by_key = {
        (c.get("kind"), c.get("given_name") or "", c.get("family_name") or "", c.get("organization_name") or "", c.get("date_of_birth") or ""): str(c["id"])
        for c in existing_contacts
    }
    created = reused = 0
    for row in bundle.get("contacts") or []:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid]["target_id"] in existing_contacts_by_id:
            reused += 1
            continue
        ckey = (row.get("kind"), row.get("given_name") or "", row.get("family_name") or "", row.get("organization_name") or "", row.get("date_of_birth") or "")
        if reuse_existing and ckey in existing_contacts_by_key:
            sec_state[sid] = {"target_id": existing_contacts_by_key[ckey]}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {k: v for k, v in row.items() if k not in ("source_id", "custom_fields")}
        resp = client.request_json("POST", "/api/v1/contacts", payload, idempotency_key=idem_key(bundle_id, "contacts", sid))
        cid = str(resp["id"])
        put_custom_fields("contact", f"/api/v1/contacts/{cid}/custom-fields", row.get("custom_fields"))
        sec_state[sid] = {"target_id": cid}
        save_state(state_path, bundle_id, state)
        created += 1
    counts["contacts"] = {"created": created, "reused": reused}

    # 3. Matters
    sec_state = state.setdefault("matters", {})
    existing_matters = client.list_all("/api/v1/matters")
    existing_matters_by_id = {str(m["id"]): m for m in existing_matters}
    existing_matters_by_num = {str(m.get("number", "")).strip(): str(m["id"]) for m in existing_matters if m.get("number")}
    created = reused = 0
    for row in bundle.get("matters") or []:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid]["target_id"] in existing_matters_by_id:
            reused += 1
            continue
        num = str(row.get("number", "")).strip()
        if reuse_existing and num and num in existing_matters_by_num:
            sec_state[sid] = {"target_id": existing_matters_by_num[num]}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {
            k: v
            for k, v in row.items()
            if k not in ("source_id", "practice_area_source_id", "practice_area_name", "custom_fields")
        }
        payload["practice_area_id"] = resolve_ref(row, "practice_areas", "practice_area_source_id", "practice_area_name", "practice_area_id", ref_pa)
        payload.setdefault("imported", True)
        resp = client.request_json("POST", "/api/v1/matters", payload, idempotency_key=idem_key(bundle_id, "matters", sid))
        mid = str(resp["id"])
        put_custom_fields("matter", f"/api/v1/matters/{mid}/custom-fields", row.get("custom_fields"))
        sec_state[sid] = {"target_id": mid}
        save_state(state_path, bundle_id, state)
        created += 1
    counts["matters"] = {"created": created, "reused": reused}

    # 4. Matter parties
    sec_state = state.setdefault("matter_parties", {})
    created = reused = 0
    parties_cache: dict[str, list[dict[str, Any]]] = {}
    for row in bundle.get("matter_parties") or []:
        sid = row["source_id"]
        mid = tid("matters", row["matter_source_id"])
        cid = tid("contacts", row["contact_source_id"])
        if mid not in parties_cache:
            parties_cache[mid] = client.list_all("/api/v1/matter-parties", {"matter_id": mid})
        by_id = {str(p["id"]): p for p in parties_cache[mid]}
        if sid in sec_state and sec_state[sid]["target_id"] in by_id:
            reused += 1
            continue
        match = next((p for p in parties_cache[mid] if str(p.get("contact_id")) == cid and p.get("role") == row["role"]), None)
        if reuse_existing and match is not None:
            sec_state[sid] = {"target_id": str(match["id"])}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {"matter_id": mid, "contact_id": cid, "role": row["role"]}
        if "primary" in row:
            payload["primary"] = bool(row["primary"])
        if "notes" in row:
            payload["notes"] = row["notes"]
        resp = client.request_json("POST", "/api/v1/matter-parties", payload, idempotency_key=idem_key(bundle_id, "matter_parties", sid))
        sec_state[sid] = {"target_id": str(resp["id"])}
        parties_cache[mid].append(resp)
        save_state(state_path, bundle_id, state)
        created += 1
    counts["matter_parties"] = {"created": created, "reused": reused}

    # 5. Conflict records
    sec_state = state.setdefault("conflict_records", {})
    existing_conflicts = client.list_all("/api/v1/conflict-records")
    existing_conflicts_by_id = {str(c["id"]): c for c in existing_conflicts}
    created = reused = 0
    for row in bundle.get("conflict_records") or []:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid]["target_id"] in existing_conflicts_by_id:
            reused += 1
            continue
        mid = tid("matters", row["matter_source_id"]) if row.get("matter_source_id") else None
        match = next(
            (c for c in existing_conflicts if c.get("name") == row["name"] and c.get("relationship") == row["relationship"] and (c.get("matter_id") or None) == mid),
            None,
        )
        if reuse_existing and match is not None:
            sec_state[sid] = {"target_id": str(match["id"])}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {k: v for k, v in row.items() if k not in ("source_id", "matter_source_id")}
        if mid:
            payload["matter_id"] = mid
        resp = client.request_json("POST", "/api/v1/conflict-records", payload, idempotency_key=idem_key(bundle_id, "conflict_records", sid))
        sec_state[sid] = {"target_id": str(resp["id"])}
        save_state(state_path, bundle_id, state)
        created += 1
    counts["conflict_records"] = {"created": created, "reused": reused}

    # 6. Time entries
    sec_state = state.setdefault("time_entries", {})
    created = reused = 0
    time_cache: dict[str, list[dict[str, Any]]] = {}
    for row in bundle.get("time_entries") or []:
        sid = row["source_id"]
        mid = tid("matters", row["matter_source_id"])
        if mid not in time_cache:
            time_cache[mid] = client.list_all("/api/v1/time-entries", {"matter_id": mid})
        by_id = {str(t["id"]): t for t in time_cache[mid]}
        if sid in sec_state and sec_state[sid]["target_id"] in by_id:
            reused += 1
            continue
        match = next(
            (t for t in time_cache[mid] if t.get("worked_on") == row["worked_on"] and t.get("increments") == row["increments"] and t.get("description") == row["description"]),
            None,
        )
        if reuse_existing and match is not None:
            sec_state[sid] = {"target_id": str(match["id"])}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {
            k: v
            for k, v in row.items()
            if k not in ("source_id", "matter_source_id", "activity_type_source_id", "activity_type_name")
        }
        payload["matter_id"] = mid
        payload["activity_type_id"] = resolve_ref(row, "activity_types", "activity_type_source_id", "activity_type_name", "activity_type_id", ref_act)
        resp = client.request_json("POST", "/api/v1/time-entries", payload, idempotency_key=idem_key(bundle_id, "time_entries", sid))
        sec_state[sid] = {"target_id": str(resp["id"])}
        time_cache[mid].append(resp)
        save_state(state_path, bundle_id, state)
        created += 1
    counts["time_entries"] = {"created": created, "reused": reused}

    # 7. Expenses
    sec_state = state.setdefault("expenses", {})
    created = reused = 0
    exp_cache: dict[str, list[dict[str, Any]]] = {}
    for row in bundle.get("expenses") or []:
        sid = row["source_id"]
        mid = tid("matters", row["matter_source_id"])
        if mid not in exp_cache:
            exp_cache[mid] = client.list_all("/api/v1/expenses", {"matter_id": mid})
        by_id = {str(e["id"]): e for e in exp_cache[mid]}
        if sid in sec_state and sec_state[sid]["target_id"] in by_id:
            reused += 1
            continue
        match = next(
            (e for e in exp_cache[mid] if e.get("incurred_on") == row["incurred_on"] and e.get("amount_cents") == row["amount_cents"] and e.get("description") == row["description"]),
            None,
        )
        if reuse_existing and match is not None:
            sec_state[sid] = {"target_id": str(match["id"])}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {
            k: v
            for k, v in row.items()
            if k not in ("source_id", "matter_source_id", "expense_type_source_id", "expense_type_name")
        }
        payload["matter_id"] = mid
        payload["expense_type_id"] = resolve_ref(row, "expense_types", "expense_type_source_id", "expense_type_name", "expense_type_id", ref_exp)
        resp = client.request_json("POST", "/api/v1/expenses", payload, idempotency_key=idem_key(bundle_id, "expenses", sid))
        sec_state[sid] = {"target_id": str(resp["id"])}
        exp_cache[mid].append(resp)
        save_state(state_path, bundle_id, state)
        created += 1
    counts["expenses"] = {"created": created, "reused": reused}

    # 8. Historical Invoices (+ linked operating payments replayed once)
    sec_state = state.setdefault("invoices", {})
    existing_invs = client.list_all("/api/v1/invoices")
    existing_invs_by_id = {str(i["id"]): i for i in existing_invs}
    existing_invs_by_num = {str(i.get("number", "")).strip(): str(i["id"]) for i in existing_invs if i.get("number")}
    existing_invs_by_ext = {str(i.get("external_ref", "")).strip(): str(i["id"]) for i in existing_invs if i.get("external_ref")}
    created = reused = 0
    for row in bundle.get("invoices") or []:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid]["target_id"] in existing_invs_by_id:
            reused += 1
            continue
        ext = str(row.get("external_ref") or f"{bundle_id}:{sid}").strip()
        num = str(row.get("number", "")).strip()
        if reuse_existing and (ext in existing_invs_by_ext or num in existing_invs_by_num):
            found_id = existing_invs_by_ext.get(ext) or existing_invs_by_num[num]
            sec_state[sid] = {"target_id": found_id}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        lines_out = []
        for line in row.get("lines") or []:
            ln = {k: v for k, v in line.items() if k not in ("time_entry_source_id", "expense_source_id")}
            if line.get("time_entry_source_id"):
                ln["source_id"] = tid("time_entries", line["time_entry_source_id"])
            elif line.get("expense_source_id"):
                ln["source_id"] = tid("expenses", line["expense_source_id"])
            lines_out.append(ln)
        pays_out = []
        for lp in row.get("payments") or []:
            p_item = {k: v for k, v in lp.items() if k not in ("source_id", "contact_source_id")}
            if lp.get("contact_source_id"):
                p_item["contact_id"] = tid("contacts", lp["contact_source_id"])
            pays_out.append(p_item)
        item = {
            k: v
            for k, v in row.items()
            if k not in ("source_id", "matter_source_id", "lines", "payments")
        }
        item["matter_id"] = tid("matters", row["matter_source_id"])
        item["external_ref"] = ext
        item["lines"] = lines_out
        if pays_out:
            item["payments"] = pays_out
        item.setdefault("adjustment_cents", 0)
        item.setdefault("interest_cents", 0)
        item.setdefault("write_off_cents", 0)
        resp = client.request_json("POST", "/api/v1/invoices:bulk", {"items": [item]}, idempotency_key=idem_key(bundle_id, "invoices", sid))
        rows_out = resp.get("data") or []
        if rows_out:
            inv_id = str(rows_out[0]["id"])
            sec_state[sid] = {"target_id": inv_id}
            save_state(state_path, bundle_id, state)
            created += 1
        else:
            # Already existed by external_ref and skipped natively.
            refreshed = {str(i.get("external_ref", "")): str(i["id"]) for i in client.list_all("/api/v1/invoices")}
            sec_state[sid] = {"target_id": refreshed[ext]}
            save_state(state_path, bundle_id, state)
            reused += 1
    counts["invoices"] = {"created": created, "reused": reused}

    # 9. Trust payments (posts ONE payment + ONE trust deposit preserving received_on = effective_on)
    sec_state = state.setdefault("trust_payments", {})
    existing_pays = client.list_all("/api/v1/payments")
    existing_pays_by_id = {str(p["id"]): p for p in existing_pays}
    created = reused = 0
    for row in bundle.get("trust_payments") or []:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid]["target_id"] in existing_pays_by_id:
            reused += 1
            continue
        mid = tid("matters", row["matter_source_id"])
        cid = tid("contacts", row["contact_source_id"])
        ta_id = resolve_ref(row, "trust_accounts", "trust_account_source_id", "trust_account_name", "trust_account_id", ref_ta)
        match = next(
            (
                p
                for p in existing_pays
                if p.get("destination") == "trust"
                and str(p.get("matter_id")) == mid
                and str(p.get("trust_account_id")) == ta_id
                and p.get("amount_cents") == row["amount_cents"]
                and p.get("received_on") == row["received_on"]
                and (p.get("reference_number") or "") == (row.get("reference_number") or "")
            ),
            None,
        )
        if reuse_existing and match is not None:
            sec_state[sid] = {"target_id": str(match["id"]), "trust_entry_id": str(match.get("trust_entry_id", ""))}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {
            "contact_id": cid,
            "matter_id": mid,
            "trust_account_id": ta_id,
            "amount_cents": row["amount_cents"],
            "destination": "trust",
            "method": row["method"],
            "received_on": row["received_on"],
            "imported": True,
        }
        if row.get("reference_number"):
            payload["reference_number"] = row["reference_number"]
        if row.get("source"):
            payload["source"] = row["source"]
        resp = client.request_json("POST", "/api/v1/payments", payload, idempotency_key=idem_key(bundle_id, "trust_payments", sid))
        sec_state[sid] = {"target_id": str(resp["id"]), "trust_entry_id": str(resp.get("trust_entry_id", ""))}
        existing_pays.append(resp)
        save_state(state_path, bundle_id, state)
        created += 1
    counts["trust_payments"] = {"created": created, "reused": reused}

    # 10. Trust applications (apply-trust with effective_on and optional distinct paid_at)
    sec_state = state.setdefault("trust_applications", {})
    created = reused = 0
    for row in bundle.get("trust_applications") or []:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid]["target_id"] in existing_pays_by_id:
            reused += 1
            continue
        inv_id = tid("invoices", row["invoice_source_id"])
        cid = tid("contacts", row["contact_source_id"])
        ta_id = resolve_ref(row, "trust_accounts", "trust_account_source_id", "trust_account_name", "trust_account_id", ref_ta)
        match = next(
            (
                p
                for p in existing_pays
                if str(p.get("invoice_id")) == inv_id
                and p.get("method") == "internal_transfer"
                and str(p.get("trust_account_id")) == ta_id
                and p.get("amount_cents") == row["amount_cents"]
                and p.get("received_on") == row["effective_on"]
            ),
            None,
        )
        if reuse_existing and match is not None:
            sec_state[sid] = {"target_id": str(match["id"]), "trust_entry_id": str(match.get("trust_entry_id", ""))}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {
            "client_id": cid,
            "trust_account_id": ta_id,
            "amount_cents": row["amount_cents"],
            "effective_on": row["effective_on"],
        }
        if row.get("paid_at"):
            payload["paid_at"] = row["paid_at"]
        resp = client.request_json(
            "POST",
            f"/api/v1/invoices/{inv_id}/apply-trust",
            payload,
            idempotency_key=idem_key(bundle_id, "trust_applications", sid),
        )
        sec_state[sid] = {"target_id": str(resp["id"]), "trust_entry_id": str(resp.get("trust_entry_id", ""))}
        existing_pays.append(resp)
        save_state(state_path, bundle_id, state)
        created += 1
    counts["trust_applications"] = {"created": created, "reused": reused}

    # 11. Direct trust ledger entries
    sec_state = state.setdefault("trust_ledger_entries", {})
    existing_ledger = client.list_all("/api/v1/trust-ledger")
    existing_ledger_by_id = {str(e["id"]): e for e in existing_ledger}
    created = reused = 0
    for row in bundle.get("trust_ledger_entries") or []:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid]["target_id"] in existing_ledger_by_id:
            reused += 1
            continue
        mid = tid("matters", row["matter_source_id"])
        cid = tid("contacts", row["contact_source_id"])
        ta_id = resolve_ref(row, "trust_accounts", "trust_account_source_id", "trust_account_name", "trust_account_id", ref_ta)
        inv_id = tid("invoices", row["invoice_source_id"]) if row.get("invoice_source_id") else None
        signed_amt = row["amount_cents"] if row["entry_type"] == "deposit" else -row["amount_cents"]
        match = next(
            (
                e
                for e in existing_ledger
                if str(e.get("trust_account_id")) == ta_id
                and str(e.get("matter_id")) == mid
                and e.get("entry_type") == row["entry_type"]
                and abs(int(e.get("amount_cents", 0))) == abs(signed_amt)
                and e.get("effective_on") == row["effective_on"]
                and (e.get("check_number") or "") == (row.get("check_number") or "")
                and e.get("description") == row["description"]
            ),
            None,
        )
        if reuse_existing and match is not None:
            sec_state[sid] = {"target_id": str(match["id"])}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload: dict[str, Any] = {
            "trust_account_id": ta_id,
            "client_id": cid,
            "matter_id": mid,
            "entry_type": row["entry_type"],
            "amount_cents": row["amount_cents"],
            "method": row["method"],
            "effective_on": row["effective_on"],
            "description": row["description"],
        }
        if row.get("check_number"):
            payload["check_number"] = row["check_number"]
        if inv_id:
            payload["invoice_id"] = inv_id
        resp = client.request_json("POST", "/api/v1/trust-ledger", payload, idempotency_key=idem_key(bundle_id, "trust_ledger_entries", sid))
        entry = resp.get("entry", resp)
        sec_state[sid] = {"target_id": str(entry["id"])}
        existing_ledger.append(entry)
        save_state(state_path, bundle_id, state)
        created += 1
    counts["trust_ledger_entries"] = {"created": created, "reused": reused}

    # 12. Trust reversals
    sec_state = state.setdefault("trust_reversals", {})
    existing_ledger = client.list_all("/api/v1/trust-ledger")
    existing_ledger_by_id = {str(e["id"]): e for e in existing_ledger}
    created = reused = 0

    def trust_entry_id_for(source_id: str) -> str:
        for sec in ("trust_ledger_entries", "trust_payments", "trust_applications"):
            if source_id in (state.get(sec) or {}):
                rec = state[sec][source_id]
                return str(rec.get("trust_entry_id") or rec["target_id"])
        raise KeyError(f"Unknown trust source_id {source_id!r}")

    for row in bundle.get("trust_reversals") or []:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid]["target_id"] in existing_ledger_by_id:
            reused += 1
            continue
        orig_id = trust_entry_id_for(row["reverses_source_id"])
        match = next((e for e in existing_ledger if e.get("reverses_entry_id") == orig_id), None)
        if reuse_existing and match is not None:
            sec_state[sid] = {"target_id": str(match["id"]), "reverses_entry_id": orig_id}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {"reason": row["reason"], "effective_on": row["effective_on"]}
        resp = client.request_json(
            "POST",
            f"/api/v1/trust-ledger/{orig_id}/reversals",
            payload,
            idempotency_key=idem_key(bundle_id, "trust_reversals", sid),
        )
        entry = resp.get("entry", resp)
        sec_state[sid] = {"target_id": str(entry["id"]), "reverses_entry_id": orig_id}
        existing_ledger.append(entry)
        save_state(state_path, bundle_id, state)
        created += 1
    counts["trust_reversals"] = {"created": created, "reused": reused}

    # 13. Standalone operating payments
    sec_state = state.setdefault("payments", {})
    existing_pays = client.list_all("/api/v1/payments")
    existing_pays_by_id = {str(p["id"]): p for p in existing_pays}
    created = reused = 0
    for row in bundle.get("payments") or []:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid]["target_id"] in existing_pays_by_id:
            reused += 1
            continue
        mid = tid("matters", row["matter_source_id"])
        cid = tid("contacts", row["contact_source_id"])
        inv_id = tid("invoices", row["invoice_source_id"]) if row.get("invoice_source_id") else None
        match = next(
            (
                p
                for p in existing_pays
                if p.get("destination") == "operating"
                and str(p.get("matter_id")) == mid
                and (p.get("invoice_id") or None) == inv_id
                and p.get("amount_cents") == row["amount_cents"]
                and p.get("received_on") == row["received_on"]
                and (p.get("reference_number") or "") == (row.get("reference_number") or "")
            ),
            None,
        )
        if reuse_existing and match is not None:
            sec_state[sid] = {"target_id": str(match["id"])}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {
            "contact_id": cid,
            "matter_id": mid,
            "amount_cents": row["amount_cents"],
            "destination": "operating",
            "method": row["method"],
            "received_on": row["received_on"],
            "imported": True,
        }
        if inv_id:
            payload["invoice_id"] = inv_id
        if row.get("reference_number"):
            payload["reference_number"] = row["reference_number"]
        if row.get("source"):
            payload["source"] = row["source"]
        resp = client.request_json("POST", "/api/v1/payments", payload, idempotency_key=idem_key(bundle_id, "payments", sid))
        sec_state[sid] = {"target_id": str(resp["id"])}
        existing_pays.append(resp)
        save_state(state_path, bundle_id, state)
        created += 1
    counts["payments"] = {"created": created, "reused": reused}

    # 14. Payment reversals
    sec_state = state.setdefault("payment_reversals", {})
    created = reused = 0
    for row in bundle.get("payment_reversals") or []:
        sid = row["source_id"]
        pay_sid = row["payment_source_id"]
        pay_id = str((state.get("payments") or {}).get(pay_sid, (state.get("trust_payments") or {}).get(pay_sid, {})).get("target_id", ""))
        if sid in sec_state and sec_state[sid]["target_id"] == pay_id:
            reused += 1
            continue
        cur = client.request_json("GET", f"/api/v1/payments/{pay_id}")
        if reuse_existing and cur.get("status") == "reversed":
            sec_state[sid] = {"target_id": pay_id}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {"reason": row["reason"]}
        if row.get("effective_on"):
            payload["effective_on"] = row["effective_on"]
        client.request_json("POST", f"/api/v1/payments/{pay_id}/reverse", payload, idempotency_key=idem_key(bundle_id, "payment_reversals", sid))
        sec_state[sid] = {"target_id": pay_id}
        save_state(state_path, bundle_id, state)
        created += 1
    counts["payment_reversals"] = {"created": created, "reused": reused}

    # 15. Notes (IMPORT-05 provenance)
    sec_state = state.setdefault("notes", {})
    existing_notes = client.list_all("/api/v1/notes")
    existing_notes_by_id = {str(n["id"]): n for n in existing_notes}
    created = reused = 0
    for row in bundle.get("notes") or []:
        sid = row["source_id"]
        if sid in sec_state and sec_state[sid]["target_id"] in existing_notes_by_id:
            reused += 1
            continue
        mid = tid("matters", row["matter_source_id"]) if row.get("matter_source_id") else None
        cid = tid("contacts", row["contact_source_id"]) if row.get("contact_source_id") else None
        match = next(
            (
                n
                for n in existing_notes
                if (n.get("matter_id") or None) == mid
                and (n.get("contact_id") or None) == cid
                and n.get("title") == row["title"]
                and n.get("body") == row["body"]
            ),
            None,
        )
        if reuse_existing and match is not None:
            sec_state[sid] = {"target_id": str(match["id"])}
            save_state(state_path, bundle_id, state)
            reused += 1
            continue
        payload = {k: v for k, v in row.items() if k not in ("source_id", "matter_source_id", "contact_source_id")}
        payload["imported"] = True
        if mid:
            payload["matter_id"] = mid
        if cid:
            payload["contact_id"] = cid
        resp = client.request_json("POST", "/api/v1/notes", payload, idempotency_key=idem_key(bundle_id, "notes", sid))
        sec_state[sid] = {"target_id": str(resp["id"])}
        existing_notes.append(resp)
        save_state(state_path, bundle_id, state)
        created += 1
    counts["notes"] = {"created": created, "reused": reused}

    # 16. Staged file uploads + publish with IMPORT-06 metadata
    sec_state = state.setdefault("files", {})
    existing_files = client.list_all("/api/v1/files")
    existing_files_by_id = {str(f["id"]): f for f in existing_files}
    created = reused = 0
    for row in bundle.get("files") or []:
        sid = row["source_id"]
        fp = safe_bundle_file(bundle_dir, row["file_path"])
        assert fp is not None
        raw_bytes = fp.read_bytes()
        expected_sha = sha256_bytes(raw_bytes)
        fname = row.get("file_name") or fp.name
        mid = tid("matters", row["matter_source_id"]) if row.get("matter_source_id") else None
        cid = tid("contacts", row["contact_source_id"]) if row.get("contact_source_id") else None
        if sid in sec_state and sec_state[sid]["target_id"] in existing_files_by_id:
            reused += 1
            continue
        if reuse_existing:
            match = None
            for ef in existing_files:
                if (ef.get("matter_id") or None) == mid and ef.get("name") == fname:
                    vers = client.list_all(f"/api/v1/files/{ef['id']}/versions")
                    if any(v.get("sha256") == expected_sha for v in vers):
                        match = ef
                        break
            if match is not None:
                sec_state[sid] = {"target_id": str(match["id"]), "sha256": expected_sha}
                save_state(state_path, bundle_id, state)
                reused += 1
                continue
        up_payload: dict[str, Any] = {
            "file_name": fname,
            "size_bytes": len(raw_bytes),
            "media_type": row.get("media_type") or "application/octet-stream",
            "sha256": expected_sha,
        }
        if mid:
            up_payload["matter_id"] = mid
        if cid:
            up_payload["contact_id"] = cid
        up = client.request_json("POST", "/api/v1/file-uploads", up_payload)
        up_id = str(up["id"])
        chunk_size = int(up.get("chunk_size") or len(raw_bytes) or 1)
        offset = 0
        total = len(raw_bytes)
        while offset < total:
            end = min(offset + chunk_size, total)
            chunk = raw_bytes[offset:end]
            client.request_raw(
                "PUT",
                f"/api/v1/file-uploads/{up_id}",
                body=chunk,
                headers={
                    "Content-Type": "application/octet-stream",
                    "Content-Range": f"bytes {offset}-{end - 1}/{total}",
                },
            )
            offset = end
        client.request_json("POST", f"/api/v1/file-uploads/{up_id}/complete", {})
        pub_payload: dict[str, Any] = {"upload_id": up_id, "imported": True}
        if mid:
            pub_payload["matter_id"] = mid
        if cid:
            pub_payload["contact_id"] = cid
        for fkey in ("source_date", "category_id", "document_type", "summary", "source_status", "source_unavailable_reason", "record", "status"):
            if fkey in row and row[fkey] is not None:
                pub_payload[fkey] = row[fkey]
        resp = client.request_json("POST", "/api/v1/files", pub_payload, idempotency_key=idem_key(bundle_id, "files", sid))
        sec_state[sid] = {"target_id": str(resp["id"]), "sha256": expected_sha}
        existing_files.append(resp)
        save_state(state_path, bundle_id, state)
        created += 1
    counts["files"] = {"created": created, "reused": reused}

    return {"counts": counts, "api_writes": client.write_count}


def reconcile_bundle(
    client: ApiClient,
    bundle: dict[str, Any],
    bundle_dir: pathlib.Path,
    state: dict[str, dict[str, dict[str, Any]]],
) -> dict[str, Any]:
    mismatches: list[dict[str, Any]] = []
    record_counts: dict[str, dict[str, int]] = {}

    def check(kind: str, source_id: str, field: str, expected: Any, actual: Any) -> None:
        if expected != actual:
            mismatches.append(
                {"kind": kind, "source_id": source_id, "field": field, "expected": expected, "actual": actual}
            )

    def check_ts(kind: str, source_id: str, field: str, expected: str, actual: Any) -> None:
        if not normalize_timestamp_for_compare(expected, actual):
            mismatches.append(
                {"kind": kind, "source_id": source_id, "field": field, "expected": expected, "actual": actual}
            )

    def tid(section: str, source_id: str) -> str:
        return str((state.get(section) or {}).get(source_id, {}).get("target_id", ""))

    # Contacts
    contacts = bundle.get("contacts") or []
    verified_contacts = 0
    for row in contacts:
        cid = tid("contacts", row["source_id"])
        if not cid:
            mismatches.append({"kind": "contact", "source_id": row["source_id"], "field": "target_id", "expected": "mapped", "actual": None})
            continue
        got = client.request_json("GET", f"/api/v1/contacts/{cid}")
        verified_contacts += 1
        check("contact", row["source_id"], "kind", row["kind"], got.get("kind"))
        if row.get("date_of_birth"):
            check("contact", row["source_id"], "date_of_birth", row["date_of_birth"], got.get("date_of_birth"))
        if row.get("formation_date"):
            check("contact", row["source_id"], "formation_date", row["formation_date"], got.get("formation_date"))
        if row.get("custom_fields"):
            got_cf = {cf.get("key"): cf.get("value") for cf in (got.get("custom_fields") or [])}
            for k, v in row["custom_fields"].items():
                check("contact", row["source_id"], f"custom_fields.{k}", v, got_cf.get(k))
    record_counts["contacts"] = {"expected": len(contacts), "verified": verified_contacts}

    # Matters (identifiers, opened_on, status, closed_on, custom fields)
    matters = bundle.get("matters") or []
    verified_matters = 0
    matter_target_to_source: dict[str, str] = {}
    for row in matters:
        mid = tid("matters", row["source_id"])
        if not mid:
            mismatches.append({"kind": "matter", "source_id": row["source_id"], "field": "target_id", "expected": "mapped", "actual": None})
            continue
        matter_target_to_source[mid] = row["source_id"]
        got = client.request_json("GET", f"/api/v1/matters/{mid}")
        verified_matters += 1
        if row.get("number"):
            check("matter", row["source_id"], "number", row["number"], got.get("number"))
        check("matter", row["source_id"], "opened_on", row["opened_on"], got.get("opened_on"))
        check("matter", row["source_id"], "status", row.get("status", "open"), got.get("status"))
        if row.get("closed_on"):
            check("matter", row["source_id"], "closed_on", row["closed_on"], got.get("closed_on"))
        if row.get("custom_fields"):
            got_cf = {cf.get("key"): cf.get("value") for cf in (got.get("custom_fields") or [])}
            for k, v in row["custom_fields"].items():
                check("matter", row["source_id"], f"custom_fields.{k}", v, got_cf.get(k))
    record_counts["matters"] = {"expected": len(matters), "verified": verified_matters}

    # Matter parties
    parties = bundle.get("matter_parties") or []
    verified_parties = 0
    for row in parties:
        mid = tid("matters", row["matter_source_id"])
        cid = tid("contacts", row["contact_source_id"])
        listed = client.list_all("/api/v1/matter-parties", {"matter_id": mid})
        found = next((p for p in listed if str(p.get("contact_id")) == cid and p.get("role") == row["role"]), None)
        if found is None:
            mismatches.append({"kind": "matter_party", "source_id": row["source_id"], "field": "relationship", "expected": row["role"], "actual": None})
        else:
            verified_parties += 1
    record_counts["matter_parties"] = {"expected": len(parties), "verified": verified_parties}

    # Conflict records
    conflicts = bundle.get("conflict_records") or []
    all_conflicts = {str(c["id"]): c for c in client.list_all("/api/v1/conflict-records")}
    verified_conflicts = 0
    for row in conflicts:
        cr_id = tid("conflict_records", row["source_id"])
        got = all_conflicts.get(cr_id)
        if not got:
            mismatches.append({"kind": "conflict_record", "source_id": row["source_id"], "field": "target_id", "expected": "present", "actual": None})
            continue
        verified_conflicts += 1
        check("conflict_record", row["source_id"], "relationship", row["relationship"], got.get("relationship"))
        check("conflict_record", row["source_id"], "name", row["name"], got.get("name"))
    record_counts["conflict_records"] = {"expected": len(conflicts), "verified": verified_conflicts}

    # Time entries & expenses (dates + invoice links)
    expected_te_invoice: dict[str, str] = {}
    expected_ex_invoice: dict[str, str] = {}
    for inv in bundle.get("invoices") or []:
        inv_id = tid("invoices", inv["source_id"])
        for ln in inv.get("lines") or []:
            if ln.get("time_entry_source_id"):
                expected_te_invoice[ln["time_entry_source_id"]] = inv_id
            if ln.get("expense_source_id"):
                expected_ex_invoice[ln["expense_source_id"]] = inv_id

    time_entries = bundle.get("time_entries") or []
    verified_time = 0
    for row in time_entries:
        te_id = tid("time_entries", row["source_id"])
        got = client.request_json("GET", f"/api/v1/time-entries/{te_id}") if te_id else {}
        if got:
            verified_time += 1
            check("time_entry", row["source_id"], "worked_on", row["worked_on"], got.get("worked_on"))
            if row["source_id"] in expected_te_invoice:
                check("time_entry", row["source_id"], "invoice_id", expected_te_invoice[row["source_id"]], got.get("invoice_id"))
        else:
            mismatches.append({"kind": "time_entry", "source_id": row["source_id"], "field": "target_id", "expected": "present", "actual": None})
    record_counts["time_entries"] = {"expected": len(time_entries), "verified": verified_time}

    expenses = bundle.get("expenses") or []
    verified_expenses = 0
    for row in expenses:
        ex_id = tid("expenses", row["source_id"])
        got = client.request_json("GET", f"/api/v1/expenses/{ex_id}") if ex_id else {}
        if got:
            verified_expenses += 1
            check("expense", row["source_id"], "incurred_on", row["incurred_on"], got.get("incurred_on"))
            check("expense", row["source_id"], "amount_cents", row["amount_cents"], got.get("amount_cents"))
            if row["source_id"] in expected_ex_invoice:
                check("expense", row["source_id"], "invoice_id", expected_ex_invoice[row["source_id"]], got.get("invoice_id"))
        else:
            mismatches.append({"kind": "expense", "source_id": row["source_id"], "field": "target_id", "expected": "present", "actual": None})
    record_counts["expenses"] = {"expected": len(expenses), "verified": verified_expenses}

    # Compute expected post-replay invoice totals by invoice & matter
    applied_by_inv: dict[str, int] = {}
    paid_at_override_by_inv: dict[str, str] = {}
    for ta in bundle.get("trust_applications") or []:
        applied_by_inv[ta["invoice_source_id"]] = applied_by_inv.get(ta["invoice_source_id"], 0) + int(ta["amount_cents"])
        paid_at_override_by_inv[ta["invoice_source_id"]] = ta.get("paid_at") or ta["effective_on"]
    reversed_pays = {r["payment_source_id"] for r in (bundle.get("payment_reversals") or [])}
    for sp in bundle.get("payments") or []:
        if sp.get("invoice_source_id") and sp["source_id"] not in reversed_pays:
            applied_by_inv[sp["invoice_source_id"]] = applied_by_inv.get(sp["invoice_source_id"], 0) + int(sp["amount_cents"])

    invoices = bundle.get("invoices") or []
    verified_invoices = 0
    expected_inv_by_matter: dict[str, dict[str, int]] = {}
    actual_inv_by_matter: dict[str, dict[str, int]] = {}
    for row in invoices:
        inv_id = tid("invoices", row["source_id"])
        if not inv_id:
            mismatches.append({"kind": "invoice", "source_id": row["source_id"], "field": "target_id", "expected": "present", "actual": None})
            continue
        got = client.request_json("GET", f"/api/v1/invoices/{inv_id}")
        verified_invoices += 1
        check("invoice", row["source_id"], "number", row["number"], got.get("number"))
        check("invoice", row["source_id"], "issued_on", row["issued_on"], got.get("issued_on"))
        if row.get("due_on"):
            check("invoice", row["source_id"], "due_on", row["due_on"], got.get("due_on"))
        if row.get("sent_at"):
            check_ts("invoice", row["source_id"], "sent_at", row["sent_at"], got.get("sent_at"))
        if row.get("source_status"):
            check("invoice", row["source_id"], "source_status", row["source_status"], got.get("source_status"))
        extra_paid = applied_by_inv.get(row["source_id"], 0)
        exp_total = int(row["total_cents"])
        exp_paid = int(row["amount_paid_cents"]) + extra_paid
        exp_bal = int(row["balance_due_cents"]) - extra_paid
        check("invoice", row["source_id"], "total_cents", exp_total, got.get("total_cents"))
        check("invoice", row["source_id"], "amount_paid_cents", exp_paid, got.get("amount_paid_cents"))
        check("invoice", row["source_id"], "balance_due_cents", exp_bal, got.get("balance_due_cents"))
        exp_paid_at = row.get("paid_at") or (paid_at_override_by_inv.get(row["source_id"]) if exp_bal == 0 and extra_paid > 0 else None)
        if exp_paid_at:
            check_ts("invoice", row["source_id"], "paid_at", exp_paid_at, got.get("paid_at"))
        msid = row["matter_source_id"]
        eb = expected_inv_by_matter.setdefault(msid, {"total_cents": 0, "amount_paid_cents": 0, "balance_due_cents": 0})
        eb["total_cents"] += exp_total
        eb["amount_paid_cents"] += exp_paid
        eb["balance_due_cents"] += exp_bal
        ab = actual_inv_by_matter.setdefault(msid, {"total_cents": 0, "amount_paid_cents": 0, "balance_due_cents": 0})
        ab["total_cents"] += int(got.get("total_cents", 0))
        ab["amount_paid_cents"] += int(got.get("amount_paid_cents", 0))
        ab["balance_due_cents"] += int(got.get("balance_due_cents", 0))
    record_counts["invoices"] = {"expected": len(invoices), "verified": verified_invoices}

    # Payment totals in integer cents by matter
    expected_pay_by_matter: dict[str, dict[str, int]] = {}
    for inv in invoices:
        msid = inv["matter_source_id"]
        for lp in inv.get("payments") or []:
            bucket = expected_pay_by_matter.setdefault(msid, {"operating_cents": 0, "trust_cents": 0})
            bucket["operating_cents"] += int(lp["amount_cents"])
    for tp in bundle.get("trust_payments") or []:
        if tp["source_id"] not in reversed_pays:
            bucket = expected_pay_by_matter.setdefault(tp["matter_source_id"], {"operating_cents": 0, "trust_cents": 0})
            bucket["trust_cents"] += int(tp["amount_cents"])
    for ta in bundle.get("trust_applications") or []:
        inv_row = next(i for i in invoices if i["source_id"] == ta["invoice_source_id"])
        bucket = expected_pay_by_matter.setdefault(inv_row["matter_source_id"], {"operating_cents": 0, "trust_cents": 0})
        bucket["operating_cents"] += int(ta["amount_cents"])
    for sp in bundle.get("payments") or []:
        if sp["source_id"] not in reversed_pays:
            bucket = expected_pay_by_matter.setdefault(sp["matter_source_id"], {"operating_cents": 0, "trust_cents": 0})
            bucket["operating_cents"] += int(sp["amount_cents"])

    all_payments = client.list_all("/api/v1/payments")
    pays_by_id = {str(p["id"]): p for p in all_payments}
    # Verify readback of supplied payment dates, reference numbers, and invoice links.
    for inv in invoices:
        inv_id = tid("invoices", inv["source_id"])
        inv_pays = [p for p in all_payments if str(p.get("invoice_id", "")) == inv_id and p.get("method") != "internal_transfer"]
        for lp in inv.get("payments") or []:
            matched = next(
                (
                    p
                    for p in inv_pays
                    if int(p.get("amount_cents", 0)) == int(lp["amount_cents"])
                    and p.get("received_on") == lp["received_on"]
                    and (p.get("reference_number") or "") == (lp.get("reference_number") or "")
                ),
                None,
            )
            if matched is None:
                mismatches.append(
                    {
                        "kind": "invoice_payment",
                        "source_id": lp.get("source_id") or inv["source_id"],
                        "field": "readback",
                        "expected": {"received_on": lp["received_on"], "amount_cents": lp["amount_cents"], "reference_number": lp.get("reference_number")},
                        "actual": None,
                    }
                )
    for row in bundle.get("trust_payments") or []:
        pid = tid("trust_payments", row["source_id"])
        got = pays_by_id.get(pid)
        if not got:
            mismatches.append({"kind": "trust_payment_row", "source_id": row["source_id"], "field": "target_id", "expected": "present", "actual": None})
        else:
            check("trust_payment_row", row["source_id"], "received_on", row["received_on"], got.get("received_on"))
            if row.get("reference_number"):
                check("trust_payment_row", row["source_id"], "reference_number", row["reference_number"], got.get("reference_number"))
    for row in bundle.get("payments") or []:
        pid = tid("payments", row["source_id"])
        got = pays_by_id.get(pid)
        if not got:
            mismatches.append({"kind": "payment", "source_id": row["source_id"], "field": "target_id", "expected": "present", "actual": None})
        else:
            check("payment", row["source_id"], "received_on", row["received_on"], got.get("received_on"))
            if row.get("reference_number"):
                check("payment", row["source_id"], "reference_number", row["reference_number"], got.get("reference_number"))
    actual_pay_by_matter: dict[str, dict[str, int]] = {}
    for p in all_payments:
        if p.get("status") != "completed":
            continue
        msid = matter_target_to_source.get(str(p.get("matter_id", "")))
        if not msid:
            continue
        bucket = actual_pay_by_matter.setdefault(msid, {"operating_cents": 0, "trust_cents": 0})
        if p.get("destination") == "trust":
            bucket["trust_cents"] += int(p.get("amount_cents", 0))
        else:
            bucket["operating_cents"] += int(p.get("amount_cents", 0))
    for msid in sorted(set(expected_pay_by_matter) | set(actual_pay_by_matter)):
        exp_b = expected_pay_by_matter.get(msid, {"operating_cents": 0, "trust_cents": 0})
        act_b = actual_pay_by_matter.get(msid, {"operating_cents": 0, "trust_cents": 0})
        check("payment_totals", msid, "operating_cents", exp_b["operating_cents"], act_b["operating_cents"])
        check("payment_totals", msid, "trust_cents", exp_b["trust_cents"], act_b["trust_cents"])

    # Trust ledger entries, reversals, invoice links, effective dates & integer-cent balances
    all_ledger = client.list_all("/api/v1/trust-ledger")
    ledger_by_id = {str(e["id"]): e for e in all_ledger}
    if any(e.get("entry_type") == "adjustment" for e in all_ledger):
        mismatches.append({"kind": "trust_ledger", "source_id": "all", "field": "adjustment", "expected": 0, "actual": "unexpected adjustment entry"})

    trust_delta_by_matter: dict[str, int] = {}
    trust_delta_by_account: dict[str, int] = {}
    ta_target_to_source: dict[str, str] = {str(v["target_id"]): k for k, v in (state.get("trust_accounts") or {}).items()}
    entry_delta_by_source: dict[str, tuple[str, str, int]] = {}

    for row in bundle.get("trust_payments") or []:
        rec = (state.get("trust_payments") or {}).get(row["source_id"], {})
        te_id = str(rec.get("trust_entry_id", ""))
        got = ledger_by_id.get(te_id)
        if not got:
            mismatches.append({"kind": "trust_payment", "source_id": row["source_id"], "field": "trust_entry_id", "expected": "present", "actual": te_id})
            continue
        check("trust_payment", row["source_id"], "effective_on", row["received_on"], got.get("effective_on"))
        check("trust_payment", row["source_id"], "amount_cents", int(row["amount_cents"]), int(got.get("amount_cents", 0)))
        ta_sid = ta_target_to_source.get(str(got.get("trust_account_id")), str(got.get("trust_account_id")))
        delta = int(row["amount_cents"])
        trust_delta_by_matter[row["matter_source_id"]] = trust_delta_by_matter.get(row["matter_source_id"], 0) + delta
        trust_delta_by_account[ta_sid] = trust_delta_by_account.get(ta_sid, 0) + delta
        entry_delta_by_source[row["source_id"]] = (row["matter_source_id"], ta_sid, delta)

    for row in bundle.get("trust_applications") or []:
        rec = (state.get("trust_applications") or {}).get(row["source_id"], {})
        te_id = str(rec.get("trust_entry_id", ""))
        got = ledger_by_id.get(te_id)
        inv_id = tid("invoices", row["invoice_source_id"])
        inv_row = next(i for i in invoices if i["source_id"] == row["invoice_source_id"])
        if not got:
            mismatches.append({"kind": "trust_application", "source_id": row["source_id"], "field": "trust_entry_id", "expected": "present", "actual": te_id})
            continue
        check("trust_application", row["source_id"], "effective_on", row["effective_on"], got.get("effective_on"))
        check("trust_application", row["source_id"], "invoice_id", inv_id, got.get("invoice_id"))
        ta_sid = ta_target_to_source.get(str(got.get("trust_account_id")), str(got.get("trust_account_id")))
        delta = -int(row["amount_cents"])
        trust_delta_by_matter[inv_row["matter_source_id"]] = trust_delta_by_matter.get(inv_row["matter_source_id"], 0) + delta
        trust_delta_by_account[ta_sid] = trust_delta_by_account.get(ta_sid, 0) + delta
        entry_delta_by_source[row["source_id"]] = (inv_row["matter_source_id"], ta_sid, delta)

    for row in bundle.get("trust_ledger_entries") or []:
        te_id = tid("trust_ledger_entries", row["source_id"])
        got = ledger_by_id.get(te_id)
        if not got:
            mismatches.append({"kind": "trust_ledger_entry", "source_id": row["source_id"], "field": "target_id", "expected": "present", "actual": None})
            continue
        check("trust_ledger_entry", row["source_id"], "effective_on", row["effective_on"], got.get("effective_on"))
        if row.get("check_number"):
            check("trust_ledger_entry", row["source_id"], "check_number", row["check_number"], got.get("check_number"))
        if row.get("invoice_source_id"):
            check("trust_ledger_entry", row["source_id"], "invoice_id", tid("invoices", row["invoice_source_id"]), got.get("invoice_id"))
        ta_sid = ta_target_to_source.get(str(got.get("trust_account_id")), str(got.get("trust_account_id")))
        delta = int(row["amount_cents"]) if row["entry_type"] == "deposit" else -int(row["amount_cents"])
        trust_delta_by_matter[row["matter_source_id"]] = trust_delta_by_matter.get(row["matter_source_id"], 0) + delta
        trust_delta_by_account[ta_sid] = trust_delta_by_account.get(ta_sid, 0) + delta
        entry_delta_by_source[row["source_id"]] = (row["matter_source_id"], ta_sid, delta)

    for row in bundle.get("trust_reversals") or []:
        rec = (state.get("trust_reversals") or {}).get(row["source_id"], {})
        rev_id = str(rec.get("target_id", ""))
        got = ledger_by_id.get(rev_id)
        if not got:
            mismatches.append({"kind": "trust_reversal", "source_id": row["source_id"], "field": "target_id", "expected": "present", "actual": None})
            continue
        check("trust_reversal", row["source_id"], "effective_on", row["effective_on"], got.get("effective_on"))
        check("trust_reversal", row["source_id"], "reverses_entry_id", rec.get("reverses_entry_id"), got.get("reverses_entry_id"))
        if row["reverses_source_id"] in entry_delta_by_source:
            msid, ta_sid, orig_delta = entry_delta_by_source[row["reverses_source_id"]]
            trust_delta_by_matter[msid] = trust_delta_by_matter.get(msid, 0) - orig_delta
            trust_delta_by_account[ta_sid] = trust_delta_by_account.get(ta_sid, 0) - orig_delta

    # Verify trust balances by matter & account via /api/v1/trust/balances
    actual_trust_by_matter: dict[str, int] = {}
    actual_trust_by_account: dict[str, int] = {}
    for ta_sid, ta_rec in (state.get("trust_accounts") or {}).items():
        ta_id = str(ta_rec["target_id"])
        bal_rows = client.list_all("/api/v1/trust/balances", {"trust_account_id": ta_id})
        for br in bal_rows:
            scope = br.get("scope")
            cents = int(br.get("balance_cents", 0))
            if scope == "account":
                actual_trust_by_account[ta_sid] = cents
            elif scope == "matter":
                msid = matter_target_to_source.get(str(br.get("matter_id", "")))
                if msid:
                    actual_trust_by_matter[msid] = actual_trust_by_matter.get(msid, 0) + cents
    for msid in sorted(set(trust_delta_by_matter) | set(actual_trust_by_matter)):
        check("trust_balances_by_matter", msid, "balance_cents", trust_delta_by_matter.get(msid, 0), actual_trust_by_matter.get(msid, 0))
    for ta_sid in sorted(set(trust_delta_by_account) | set(actual_trust_by_account)):
        check("trust_balances_by_account", ta_sid, "balance_cents", trust_delta_by_account.get(ta_sid, 0), actual_trust_by_account.get(ta_sid, 0))
    expected_ledger_count = (
        len(bundle.get("trust_payments") or [])
        + len(bundle.get("trust_applications") or [])
        + len(bundle.get("trust_ledger_entries") or [])
        + len(bundle.get("trust_reversals") or [])
    )
    record_counts["trust_ledger"] = {"expected": expected_ledger_count, "verified": len(all_ledger)}
    check("trust_ledger", "total", "count", expected_ledger_count, len(all_ledger))

    # Notes (IMPORT-05 provenance readback)
    notes = bundle.get("notes") or []
    verified_notes = 0
    for row in notes:
        nid = tid("notes", row["source_id"])
        got = client.request_json("GET", f"/api/v1/notes/{nid}") if nid else {}
        if not got:
            mismatches.append({"kind": "note", "source_id": row["source_id"], "field": "target_id", "expected": "present", "actual": None})
            continue
        verified_notes += 1
        check("note", row["source_id"], "imported", True, got.get("imported"))
        if row.get("original_date"):
            check_ts("note", row["source_id"], "original_date", row["original_date"], got.get("original_date"))
        else:
            if "original_date" not in (got.get("missing_original_fields") or []):
                mismatches.append({"kind": "note", "source_id": row["source_id"], "field": "missing_original_fields", "expected": "contains original_date", "actual": got.get("missing_original_fields")})
        if row.get("source_author"):
            check("note", row["source_id"], "source_author", row["source_author"], got.get("source_author"))
        elif not row.get("original_author_id"):
            if "original_author" not in (got.get("missing_original_fields") or []):
                mismatches.append({"kind": "note", "source_id": row["source_id"], "field": "missing_original_fields", "expected": "contains original_author", "actual": got.get("missing_original_fields")})
        if not got.get("created_by"):
            mismatches.append({"kind": "note", "source_id": row["source_id"], "field": "created_by", "expected": "importing actor", "actual": got.get("created_by")})
    record_counts["notes"] = {"expected": len(notes), "verified": verified_notes}

    # Files (IMPORT-06 metadata + version SHA-256 + downloaded byte SHA-256)
    files = bundle.get("files") or []
    verified_files = 0
    file_hashes: dict[str, dict[str, Any]] = {}
    for row in files:
        fid = tid("files", row["source_id"])
        fp = safe_bundle_file(bundle_dir, row["file_path"])
        assert fp is not None
        expected_sha = sha256_bytes(fp.read_bytes())
        got = client.request_json("GET", f"/api/v1/files/{fid}") if fid else {}
        if not got:
            mismatches.append({"kind": "file", "source_id": row["source_id"], "field": "target_id", "expected": "present", "actual": None})
            continue
        verified_files += 1
        meta = got.get("import_metadata") or {}
        if row.get("source_date"):
            check_ts("file", row["source_id"], "import_metadata.source_date", row["source_date"], meta.get("source_date"))
        if row.get("category_id"):
            check("file", row["source_id"], "import_metadata.category_id", row["category_id"], meta.get("category_id"))
        if row.get("document_type"):
            check("file", row["source_id"], "import_metadata.document_type", row["document_type"], meta.get("document_type"))
        if row.get("summary"):
            check("file", row["source_id"], "import_metadata.summary", row["summary"], meta.get("summary"))
        expected_status = row.get("source_status", "available")
        check("file", row["source_id"], "import_metadata.source_status", expected_status, meta.get("source_status"))
        if row.get("source_unavailable_reason"):
            check("file", row["source_id"], "import_metadata.source_unavailable_reason", row["source_unavailable_reason"], meta.get("source_unavailable_reason"))
        versions = client.list_all(f"/api/v1/files/{fid}/versions")
        if not versions:
            mismatches.append({"kind": "file", "source_id": row["source_id"], "field": "versions", "expected": ">=1", "actual": 0})
            continue
        ver = versions[-1]
        ver_sha = ver.get("sha256")
        _, dl_bytes = client.request_raw("GET", f"/api/v1/files/{fid}/versions/{ver['id']}/download")
        dl_sha = sha256_bytes(dl_bytes)
        check("file", row["source_id"], "version.sha256", expected_sha, ver_sha)
        check("file", row["source_id"], "download.sha256", expected_sha, dl_sha)
        file_hashes[row["source_id"]] = {"expected_sha256": expected_sha, "version_sha256": ver_sha, "downloaded_sha256": dl_sha}
    record_counts["files"] = {"expected": len(files), "verified": verified_files}

    return {
        "ok": len(mismatches) == 0,
        "mismatch_count": len(mismatches),
        "mismatches": mismatches,
        "record_counts": record_counts,
        "invoice_totals_by_matter_cents": {"expected": expected_inv_by_matter, "actual": actual_inv_by_matter},
        "payment_totals_by_matter_cents": {"expected": expected_pay_by_matter, "actual": actual_pay_by_matter},
        "trust_balances_by_matter_cents": {"expected": trust_delta_by_matter, "actual": actual_trust_by_matter},
        "trust_balances_by_account_cents": {"expected": trust_delta_by_account, "actual": actual_trust_by_account},
        "file_hashes": file_hashes,
        "exceptions": {
            "unresolved_rows": list(bundle.get("unresolved_rows") or []),
            "unsupported_history": list(bundle.get("unsupported_history") or []),
            "unresolved_count": len(bundle.get("unresolved_rows") or []),
            "unsupported_count": len(bundle.get("unsupported_history") or []),
        },
    }


def write_report(path: pathlib.Path | None, report: dict[str, Any]) -> None:
    text = json.dumps(report, indent=2, sort_keys=True, ensure_ascii=False) + "\n"
    if path is not None:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(text.encode("utf-8"))
    else:
        sys.stdout.write(text)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Minimal local-only Togavsu API transfer and reconciliation utility.")
    parser.add_argument("command", choices=["dry-run", "apply", "reconcile"])
    parser.add_argument("--bundle", required=True, help="Path to explicitly mapped bundle JSON file.")
    parser.add_argument("--base-url", required=True, help="Base URL of local isolated Togavsu instance (loopback by default).")
    parser.add_argument("--token", default="", help="Bearer API token (prefer --token-env for interactive use).")
    parser.add_argument("--token-env", default="TOGAVSU_IMPORT_TOKEN", help="Environment variable holding bearer token.")
    parser.add_argument("--state", default="", help="Path to local idempotency mapping state JSON file.")
    parser.add_argument("--report", default="", help="Optional output path for structured JSON report (defaults to stdout).")
    parser.add_argument("--reuse-existing", action="store_true", help="Match existing target records by natural key when state file is empty.")
    parser.add_argument("--no-reconcile", action="store_true", help="Skip automatic post-apply readback reconciliation.")
    parser.add_argument("--allow-remote", action="store_true", help="Allow non-loopback target URL.")
    args = parser.parse_args(argv)

    try:
        check_local_url(args.base_url, args.allow_remote)
    except ValueError as exc:
        sys.stderr.write(str(exc) + "\n")
        return 2

    token = args.token or os.environ.get(args.token_env, "")
    bundle_path = pathlib.Path(args.bundle).resolve()
    bundle_dir = bundle_path.parent
    bundle = json.loads(bundle_path.read_text(encoding="utf-8"))
    state_path = pathlib.Path(args.state).resolve() if args.state else None
    report_path = pathlib.Path(args.report).resolve() if args.report else None
    state = load_state(state_path)

    if args.command == "dry-run":
        ro_client = ApiClient(args.base_url, token, read_only=True)
        target = fetch_target_snapshot(ro_client)
        validation = validate_bundle(bundle, bundle_dir, target, state, reuse_existing=args.reuse_existing)
        report = {
            "command": "dry-run",
            "bundle_id": bundle.get("bundle_id"),
            "api_writes": ro_client.write_count,
            "validation": validation,
        }
        write_report(report_path, report)
        return 0 if validation["ok"] else 2

    if args.command == "reconcile":
        ro_client = ApiClient(args.base_url, token, read_only=True)
        recon = reconcile_bundle(ro_client, bundle, bundle_dir, state)
        report = {
            "command": "reconcile",
            "bundle_id": bundle.get("bundle_id"),
            "api_writes": ro_client.write_count,
            "reconciliation": recon,
        }
        write_report(report_path, report)
        return 0 if recon["ok"] else 1

    # apply: validate with read-only client first, then apply in dependency order, then reconcile.
    ro_client = ApiClient(args.base_url, token, read_only=True)
    target = fetch_target_snapshot(ro_client)
    validation = validate_bundle(bundle, bundle_dir, target, state, reuse_existing=args.reuse_existing)
    if not validation["ok"]:
        report = {
            "command": "apply",
            "bundle_id": bundle.get("bundle_id"),
            "aborted": True,
            "api_writes": 0,
            "validation": validation,
        }
        write_report(report_path, report)
        return 2

    rw_client = ApiClient(args.base_url, token, read_only=False)
    applied = apply_bundle(rw_client, bundle, bundle_dir, state, state_path, reuse_existing=args.reuse_existing)
    recon = None
    if not args.no_reconcile:
        recon_client = ApiClient(args.base_url, token, read_only=True)
        recon = reconcile_bundle(recon_client, bundle, bundle_dir, state)
    report = {
        "command": "apply",
        "bundle_id": bundle.get("bundle_id"),
        "validation": validation,
        "apply": applied,
        "reconciliation": recon,
    }
    write_report(report_path, report)
    if recon is not None and not recon["ok"]:
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
