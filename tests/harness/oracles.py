"""Pure checks for PRD rules.

A green oracle is not product acceptance. The evidence gate refuses kind
"oracle". These functions exist so the positive and failure paths can run
before the Go services land.
"""

from __future__ import annotations

import re
from datetime import date, timedelta

MAX_SAVED_LAYOUTS = 10
CATEGORY_CONFIDENCE_THOUSANDTHS = 955
PERF_USERS = 50
PERF_MATTERS = 20_000
PERF_TIME_ENTRIES = 1_000_000
PERF_P95_MS = 300
ALLOWED_NAME_TOKENS = frozenset({
    "clientlast",
    "clientfirst",
    "matter#",
    "mattername",
    "what-it-is",
    "doc-date",
    "received-date",
    "category",
    "ext",
})
STATUS_TOKENS = frozenset({
    "status",
    "draft",
    "final",
    "executed",
    "filed",
    "received",
    "file-status",
    "doc-status",
    "matter-status",
})
LOCKED_FILE_FIELDS = frozenset({"name", "category", "matter", "grouping"})
ACCOUNTANT_READS = frozenset({
    "invoices",
    "payments",
    "trust_ledger",
    "trust_reconciliations",
    "billing_reports",
    "exports",
    "file:receipt",
    "file:invoice_pdf",
})
TOKEN_RE = re.compile(r"<([^>]+)>")
ENV_RE = re.compile(
    r"\bos\.(?:Getenv|LookupEnv|Environ|getenv|environ)\b|\bsyscall\.Getenv\b"
)
TUNABLE_RE = re.compile(r"settings\.(?:Get|Must)\(\"([^\"]+)\"\)")
PONYTAIL_RE = re.compile("pony" + "tail:", re.IGNORECASE)


class LedgerError(PermissionError):
    pass


class TrustLedger:
    """Append-only stand-in for the AC-006 rule. Not the product ledger."""

    def __init__(self):
        self.entries = []

    def post(self, entry: dict) -> dict:
        stored = dict(entry)
        stored["id"] = len(self.entries) + 1
        self.entries.append(stored)
        return dict(stored)

    def get(self, entry_id: int) -> dict:
        for entry in self.entries:
            if entry["id"] == entry_id:
                return dict(entry)
        raise KeyError(entry_id)

    def update(self, entry_id: int, **fields):
        raise LedgerError("ledger entries cannot be edited")

    def delete(self, entry_id: int):
        raise LedgerError("ledger entries cannot be deleted")

    def reverse(self, entry_id: int, user: str) -> dict:
        original = self.get(entry_id)
        snapshot = dict(original)
        reversal = self.post({
            "type": "reversal",
            "reverses": entry_id,
            "client": original["client"],
            "matter": original["matter"],
            "amount_cents": -original["amount_cents"],
            "user": user,
            "description": f"reversal of {entry_id}",
        })
        if self.get(entry_id) != snapshot:
            raise RuntimeError("reversal changed the original entry")
        return reversal


def withdraw_below_zero(ledger: TrustLedger, balance_cents: int, amount_cents: int, admins: list[str], attorney: str) -> dict:
    """Refuse a withdrawal that would take the client balance below zero."""
    if amount_cents <= 0:
        raise ValueError("withdrawal amount must be positive cents")
    if not admins or not attorney:
        raise ValueError("admins and the responsible attorney are required")
    new_balance = balance_cents - amount_cents
    if new_balance < 0:
        return {
            "posted": False,
            "blocked": True,
            "entry_id": None,
            "balance_cents": balance_cents,
            "flag": False,
            "emails": [],
        }
    entry = ledger.post({
        "type": "withdrawal",
        "client": "example",
        "matter": "2026-0001",
        "amount_cents": -amount_cents,
        "user": attorney,
        "description": "synthetic withdrawal",
    })
    return {
        "posted": True,
        "blocked": False,
        "entry_id": entry["id"],
        "balance_cents": new_balance,
        "flag": False,
        "emails": [],
    }


FIRM_ROLES = frozenset({"admin", "attorney", "staff"})


def matter_visible(roles: set[str] | frozenset[str], is_client_party: bool) -> bool:
    """Check firm roles and client-party membership. Closed-matter access windows are outside this oracle."""
    if set(roles) & FIRM_ROLES:
        return True
    if "client" in roles:
        return is_client_party
    return False


def accountant_allowed(method: str, resource: str) -> bool:
    if method.upper() != "GET":
        return False
    return resource in ACCOUNTANT_READS


def can_save_layout(existing_count: int) -> bool:
    if existing_count < 0:
        raise ValueError("layout count cannot be negative")
    return existing_count < MAX_SAVED_LAYOUTS


def perf_within_budget(p95_page_ms: int, p95_api_ms: int, users: int, matters: int, time_entries: int) -> bool:
    return (
        p95_page_ms < PERF_P95_MS
        and p95_api_ms < PERF_P95_MS
        and users >= PERF_USERS
        and matters >= PERF_MATTERS
        and time_entries >= PERF_TIME_ENTRIES
    )


def category_decided_by(
    rule_category: str | None,
    model_category: str | None,
    score_thousandths: int,
    active_categories: frozenset[str] | set[str],
    model_reachable: bool = True,
    threshold_thousandths: int = CATEGORY_CONFIDENCE_THOUSANDTHS,
) -> str:
    """PRD 8.21 step 4: which step settles the category.

    The two rules come first. The category model's pick stands when it is at
    least as sure as the setting and names an active category. Otherwise the
    categorizing model decides. No outcome sends the file to the review queue.
    """
    if rule_category:
        return "rule"
    if model_reachable and model_category in active_categories and score_thousandths >= threshold_thousandths:
        return "category_model"
    return "categorizing_model"


def naming_pattern_errors(pattern: str) -> list[str]:
    errors = []
    tokens = TOKEN_RE.findall(pattern)
    if not tokens:
        errors.append("pattern has no tokens")
    for token in tokens:
        key = token.strip().lower()
        if key in STATUS_TOKENS or key.startswith("status"):
            errors.append(f"status token <{token}> is refused")
            continue
        if key not in ALLOWED_NAME_TOKENS:
            errors.append(f"token <{token}> is not in the Doc Tender token list")
    return errors


def default_naming_pattern() -> str:
    return "<clientlast>-<matter#>-<what-it-is>-<doc-date>.<ext>"


def apply_reprocess(record: dict, model_output: dict, new_markdown: bytes) -> dict:
    locked = set(record.get("locked") or ())
    unknown = locked - LOCKED_FILE_FIELDS
    if unknown:
        raise ValueError(f"unknown locked field {sorted(unknown)}")
    updated = dict(record)
    for key, value in model_output.items():
        if key in locked:
            continue
        updated[key] = value
    for key in locked:
        updated[key] = record[key]
    versions = list(record.get("markdown_versions") or [])
    versions.append(new_markdown)
    updated["markdown_versions"] = versions
    return updated


def plan_doc_job(matter_status: str) -> dict:
    if matter_status == "closed":
        return {"model_call": False, "label": "Not processed (matter closed)"}
    return {"model_call": True, "label": "queued"}


def markdown_copy_name(original_name: str) -> str:
    if original_name.lower().endswith(".md"):
        return original_name
    base, dot, _ext = original_name.rpartition(".")
    if not dot:
        base = original_name
    return base + ".md"


def free_days(start: date, end: date, events: list[dict], half_days: bool = False) -> list:
    """Days with no court date, block, or all-day event. Does not copy events back."""
    if end < start:
        raise ValueError("end before start")
    busy = set()
    halves = {}
    for event in events:
        day = event["date"]
        kind = event.get("kind")
        if event.get("all_day") or kind in {"court date", "block"}:
            part = event.get("part")
            partial = part in {"morning", "afternoon"}
            if half_days and not event.get("all_day") and partial:
                halves.setdefault(day, set()).add(part)
            elif half_days and not event.get("all_day") and kind == "court date":
                halves.setdefault(day, set()).add(part or "full")
            else:
                busy.add(day)
    result = []
    day = start
    while day <= end:
        if day in busy:
            day += timedelta(days=1)
            continue
        if half_days and day in halves:
            parts = halves[day]
            if "full" in parts or {"morning", "afternoon"} <= parts:
                day += timedelta(days=1)
                continue
            if "morning" in parts:
                result.append((day, "afternoon"))
            elif "afternoon" in parts:
                result.append((day, "morning"))
            else:
                result.append(day)
        else:
            if day not in halves:
                result.append(day)
        day += timedelta(days=1)
    return result


def scan_env_and_tunables(files: dict[str, str], registry_keys: set[str]) -> list[str]:
    """Fixture scanner for the AC-030 rule. This is not the product CI check."""
    violations = []
    for path, text in files.items():
        parts = path.split("/")
        in_bootstrap = "bootstrap" in parts
        if not in_bootstrap and ENV_RE.search(text):
            violations.append(f"{path} reads an environment variable outside bootstrap")
        if in_bootstrap:
            continue
        for key in TUNABLE_RE.findall(text):
            if key not in registry_keys:
                violations.append(f"{path} uses tunable {key} that is not in the settings registry")
    return violations


def debt_marker_errors(text: str) -> list[str]:
    errors = []
    for line_no, line in enumerate(text.splitlines(), start=1):
        if PONYTAIL_RE.search(line) and "trigger:" not in line.lower():
            errors.append(f"line {line_no} has a ponytail marker and no upgrade trigger")
    return errors


def phase_report_errors(text: str) -> list[str]:
    errors = []
    lowered = text.lower()
    if "net line" not in lowered:
        errors.append("phase report has no simplification net line count")
    if "debt" not in lowered or "ledger" not in lowered:
        errors.append("phase report has no debt ledger count")
    return errors
