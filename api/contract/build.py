"""Assemble, check, and write the Togavsu contract documents."""

from __future__ import annotations

import json
import re
from pathlib import Path

from contract.model import MALWARE_DELIVERY, PAYMENT_PROCESSOR, PAYMENT_REFUND, Contract
from contract.metadata import BACKGROUND_FILE_PUBLICATION, WEBHOOK_DELIVERY, MODULE_ID_PATTERN, MODULE_SENDER_DESCRIPTION
from contract.routes import add_routes
from contract.scopes import SCOPE_PATTERNS, SCOPES
from contract.seeds import DOC_CATEGORIES, LAWCRAFT_COMMIT, NAMING_TOKENS, PARTY_ROLES
from contract.settings import SETTINGS

ROOT = Path(__file__).resolve().parents[2]
OPENAPI_PATH = ROOT / "api" / "openapi" / "v1" / "openapi.json"
MCP_PATH = ROOT / "api" / "openapi" / "v1" / "mcp-tools.json"
COVERAGE_PATH = ROOT / "docs" / "api" / "coverage.md"
MARKETPLACE_PATH = ROOT / "api" / "openapi" / "marketplace" / "openapi.json"


def emitted_actions(source: str) -> set[str]:
    """Collect direct emits, action assignments/helpers and event constants.

    Constant values cover indirect emits. Historical adapter actions remain in
    build_spec's protocol aliases even if no current writer emits them.
    """
    action = r'"([a-z_]+(?:\.[a-z_]+)+)"'
    names = set(re.findall(r'\bAction:\s*' + action, source))
    # Trust's Event uses Name; settings and other named structs do not emit events.
    event_literals = re.findall(r'\bEvent\s*\{\s*\{?([^{}]*)', source)
    for literal in event_literals:
        names.update(re.findall(r'\bName:\s*' + action, literal))
    names.update(re.findall(r'\b(?:Action|action)\s*(?::=|=)\s*' + action, source))
    references = set()
    for call in re.findall(r'(?:\.(?:event|emit)|\bchangedFields)\([^;{}]*', source):
        names.update(re.findall(action, call))
        references.update(re.findall(r"\b[A-Za-z_]\w*\b", call))
    references.update(re.findall(r"\b(?:Action|action)\s*(?::|=)\s*([A-Za-z_]\w*)", source))
    for literal in event_literals:
        references.update(re.findall(r"\bName:\s*([A-Za-z_]\w*)", literal))
    for declaration in re.findall(r'\bconst\s+(?:\([^)]*\)|[^\n]+)', source):
        for name, value in re.findall(r'\b([A-Za-z_]\w*)(?:\s+string)?\s*=\s*' + action, declaration):
            if name in references:
                names.add(value)
    return names


def build_spec() -> dict:
    api = Contract()
    add_routes(api)
    spec = api.spec
    spec["x-togavsu-settings"] = [
        {key: value for key, value in item.items() if key != "help"} | {"help": item["help"]}
        for item in SETTINGS
    ]
    spec["x-togavsu-seeds"] = {
        "doc_categories": DOC_CATEGORIES,
        "party_roles": PARTY_ROLES,
        "naming_tokens": NAMING_TOKENS,
        "lawcraft_commit": LAWCRAFT_COMMIT,
        "default_folders": ["Correspondence", "Pleadings", "Discovery", "Evidence", "Client documents", "Billing", "Notes"],
    }
    spec["x-togavsu-scope-catalog"] = [{"scope": key, "description": value} for key, value in sorted(SCOPES.items())]
    spec["x-togavsu-scope-patterns"] = SCOPE_PATTERNS
    spec["webhooks"] = _webhooks()
    # One shared registry drives both core append refusal and contract namespaces.
    # Include emit sites, assignments, helpers and constants as well as operations (some internal
    # events, such as conflict.checked, have no operation event annotation).
    # Historical protocol aliases stay reserved even though current emits use
    # calendar_event.* and individual domain roots. Keep them in this one registry.
    names = {"core.*", "calendar.*", "trust.entry_reversed"} | set(spec["x-togavsu-event-scopes"])
    for item in spec["paths"].values():
        for op in item.values():
            if isinstance(op, dict):
                names.update(op.get("x-togavsu-events", []))
    for path in sorted((ROOT / "internal").rglob("*.go")):
        if not path.name.endswith("_test.go"):
            names.update(emitted_actions(path.read_text()))
    spec["x-togavsu-core-events"] = sorted(names)
    _check(spec)
    return spec


def build_marketplace() -> dict:
    spec = {
        "openapi": "3.1.0",
        "jsonSchemaDialect": "https://json-schema.org/draft/2020-12/schema",
        "info": {
            "title": "Togavsu Marketplace API",
            "version": "1.0.0",
            "summary": "The read and operator contract for the separate marketplace service.",
            "description": (
                "The core browses and polls this service. The operator doesn't review modules; the signature "
                "identifies the publisher. The server below is a placeholder; the core reads the real host from its "
                "modules.marketplace_address setting. The core API's OpenAPI settings list names that key modules.marketplace_url."
            ),
        },
        "servers": [{"url": "https://marketplace.example.invalid", "description": "A placeholder, not a live host."}],
        "paths": {},
        "components": {
            "securitySchemes": {
                "bearerAuth": {"type": "http", "scheme": "bearer"}
            },
            "schemas": {
                "FlagRequest": {
                    "type": "object",
                    "additionalProperties": False,
                    "required": ["note"],
                    "properties": {
                        "note": {"type": "string", "minLength": 1, "description": "Shown on the listing and in the firm alert."},
                        "version": {"type": "string", "description": "Optional. Omit to flag the listing. Set to flag one version."},
                    },
                },
                "Listing": {
                    "type": "object",
                    "additionalProperties": False,
                    "required": ["id", "name", "author", "signing_key", "version", "permissions", "version_history", "price_note", "flagged", "pulled", "notice"],
                    "properties": {
                        "id": {"type": "string"},
                        "module_id": {"type": "string"},
                        "name": {"type": "string"},
                        "author": {"type": "string"},
                        "signing_key": {"type": "string", "minLength": 1},
                        "version": {"type": "string"},
                        "permissions": {"type": "array", "items": {"type": "string"}},
                        "network": {"type": "array", "items": {"type": "string"}, "description": "Internet destinations and their signed reasons."},
                        "version_history": {
                            "type": "array",
                            "items": {
                                "type": "object",
                                "additionalProperties": False,
                                "required": ["version", "released_at"],
                                "properties": {
                                    "version": {"type": "string"},
                                    "released_at": {"type": "string", "format": "date-time"},
                                },
                            },
                        },
                        "price_note": {"type": "string"},
                        "flagged": {"type": "boolean"},
                        "flag_note": {"type": "string"},
                        "pulled": {"type": "boolean"},
                        "notice": {"type": "string"},
                    },
                },
                "SignedPackage": {
                    "type": "object",
                    "additionalProperties": False,
                    "required": ["listing_id", "version", "immutable", "manifest", "digest", "signature", "key_id"],
                    "properties": {
                        "listing_id": {"type": "string", "minLength": 1},
                        "version": {"type": "string", "minLength": 1, "description": "The requested version. The marketplace doesn't substitute a later one."},
                        "immutable": {"const": True},
                        "manifest": {"type": "object", "description": "Signed module manifest. The core parses it only after the digest and signature verify."},
                        "digest": {"type": "string", "pattern": "^sha256:[a-f0-9]{64}$"},
                        "signature": {"type": "string", "minLength": 1},
                        "key_id": {"type": "string", "minLength": 1, "description": "Publisher key the core must already trust. A URL isn't a signer."},
                    },
                    "description": "One immutable signed package. The core verifies the digest, signature, and key before any migration or process starts. This response isn't an instruction to fetch or run a URL.",
                },
                "Alert": {
                    "type": "object",
                    "additionalProperties": False,
                    "required": ["module_id", "kind", "note"],
                    "properties": {
                        "id": {"type": "string"},
                        "created_at": {"type": "string", "format": "date-time"},
                        "module_id": {"type": "string"},
                        "version": {"type": "string"},
                        "kind": {"type": "string", "enum": ["flag", "pull", "malware", "restore"]},
                        "note": {"type": "string"},
                    },
                },
                "Report": {
                    "type": "object", "additionalProperties": False,
                    "required": ["module_id", "reason"],
                    "properties": {
                        "module_id": {"type": "string", "minLength": 1},
                        "version": {"type": "string"},
                        "reason": {"type": "string", "minLength": 1, "maxLength": 500},
                        "contact_email": {"type": "string"},
                        "source": {"type": "string"},
                    },
                },
                "ReportAnswer": {
                    "type": "object", "additionalProperties": False,
                    "required": ["status", "hidden"],
                    "properties": {
                        "status": {"type": "string", "enum": ["rescan_queued", "received_protected"]},
                        "hidden": {"type": "boolean"},
                        "message": {"type": "string"},
                    },
                },
                "Problem": {
                    "type": "object",
                    "additionalProperties": False,
                    "required": ["status", "code", "detail"],
                    "properties": {
                        "status": {"type": "integer"},
                        "code": {"type": "string"},
                        "detail": {"type": "string"},
                    },
                },
            },
        },
    }
    problem = {"application/problem+json": {"schema": {"$ref": "#/components/schemas/Problem"}}}

    def add(method: str, path: str, operation_id: str, summary: str, *, auth: bool, response: str, body: str | None = None) -> None:
        operation = {
            "operationId": operation_id,
            "summary": summary,
            "responses": {
                "200": {
                    "description": "Success.",
                    "content": {"application/json": {"schema": {"$ref": f"#/components/schemas/{response}"}}},
                },
                "404": {"description": "Not found.", "content": problem},
            },
            "security": [{"bearerAuth": []}] if auth else [],
        }
        if body:
            operation["requestBody"] = {
                "required": True,
                "content": {"application/json": {"schema": {"$ref": f"#/components/schemas/{body}"}}},
            }
        names = [part.strip("{}") for part in path.split("/") if part.startswith("{")]
        if names:
            operation["parameters"] = [
                {"name": name, "in": "path", "required": True, "schema": {"type": "string"}} for name in names
            ]
        spec["paths"].setdefault(path, {})[method] = operation

    add("get", "/v1/listings", "listListings", "Search listings. Pulled modules are omitted.", auth=False, response="Listing")
    spec["paths"]["/v1/listings"]["get"]["responses"]["200"]["content"]["application/json"]["schema"] = {
        "type": "object",
        "required": ["data"],
        "properties": {"data": {"type": "array", "items": {"$ref": "#/components/schemas/Listing"}}},
    }
    add("get", "/v1/listings/{listing_id}", "getListing", "One listing, including a flag note when flagged.", auth=False, response="Listing")
    add(
        "get",
        "/v1/listings/{listing_id}/versions/{version}/package",
        "getListingPackage",
        (
            "Signed package for one listing version. The core asks with the listing id and that version. "
            "A missing listing or version is not_found. A pulled listing or a yanked version is yanked and returns no bytes. "
            "A listing hidden after a report returns 410 under_review and no bytes. "
            "A digest mismatch, an invalid signature, or an untrusted key_id is a verification failure and returns no bytes. "
            "A network failure is unavailable. The body is the manifest, digest, signature, and key id. "
            "It is not a URL, and the core does not run it until those checks pass."
        ),
        auth=True,
        response="SignedPackage",
    )
    package = spec["paths"]["/v1/listings/{listing_id}/versions/{version}/package"]["get"]
    package["x-togavsu-verification"] = {
        "before_execution": ["digest", "signature", "trusted_key", "immutable_version"],
        "missing": "not_found",
        "yanked_or_pulled": "yanked",
        "hidden_after_report": "under_review",
        "digest_mismatch": "digest_mismatch",
        "signature_invalid": "signature_invalid",
        "untrusted_key": "untrusted_key",
        "network_failure": "unavailable",
        "artifact_url_is_install": False,
    }
    package["responses"]["410"] = {"description": "under_review after a report, or yanked after a pull.", "content": problem}
    add("post", "/v1/reports", "reportListing", "Report a module. Hides the listing and queues an automatic rescan, except during the 30-day clean-image protection when it stays listed. Firm reports use source firm.", auth=False, response="ReportAnswer", body="Report")
    report = spec["paths"]["/v1/reports"]["post"]
    report["responses"]["202"] = report["responses"].pop("200")
    report["responses"]["429"] = {"description": "rate_limited. One report per IP per module every report_window_days (including closed reports), plus reports_per_ip_per_day and the separate per-address report_requests_per_minute setting.", "content": problem}
    add("get", "/v1/alerts", "listAlerts", "Flag, pull, malware, and restore alerts for the module ids the core asks about.", auth=True, response="Alert")
    spec["paths"]["/v1/alerts"]["get"]["parameters"] = [
        {"name": "module_id", "in": "query", "required": False, "schema": {"type": "string"}},
        {"name": "since", "in": "query", "required": False, "schema": {"type": "string", "format": "date-time"}},
    ]
    spec["paths"]["/v1/alerts"]["get"]["responses"]["200"]["content"]["application/json"]["schema"] = {
        "type": "object",
        "required": ["data"],
        "properties": {"data": {"type": "array", "items": {"$ref": "#/components/schemas/Alert"}}},
    }
    add("get", "/v1/signing-keys", "listSigningKeys", "Publisher signing keys the core trusts from the marketplace.", auth=True, response="Listing")
    spec["paths"]["/v1/signing-keys"]["get"]["responses"]["200"]["content"]["application/json"]["schema"] = {
        "type": "object",
        "required": ["data"],
        "properties": {"data": {"type": "array", "items": {"type": "object", "required": ["author", "public_key_pem"], "properties": {"author": {"type": "string"}, "public_key_pem": {"type": "string"}}}}},
    }
    add(
        "post",
        "/v1/operator/listings/{listing_id}/flag",
        "flagListing",
        "Operator flag. Installs stay possible. The required note is shown on the listing. version flags one version; omit it to flag the listing.",
        auth=True,
        response="Listing",
        body="FlagRequest",
    )
    add(
        "post",
        "/v1/operator/listings/{listing_id}/pull",
        "pullListing",
        "Operator pull. The listing leaves search and can't be installed from the marketplace. A local file install still works.",
        auth=True,
        response="Listing",
    )
    return spec


def render_coverage(spec: dict) -> str:
    lines = [
        "# API and MCP coverage",
        "",
        "Generated from `api/openapi/v1/openapi.json`. Each row is one operation and its MCP tool, roles, and scopes.",
        "docs/api/conventions.md describes where the running core differs from the OpenAPI document.",
        "",
        "| Feature | Method | Path | Operation | MCP | Roles | Scopes |",
        "| --- | --- | --- | --- | --- | --- | --- |",
    ]
    for path, item in spec["paths"].items():
        for method, operation in item.items():
            if method.startswith("x-"):
                continue
            mcp = operation["x-togavsu-mcp"]
            parity = mcp["parity"]
            tool = mcp.get("tool") or mcp.get("canonical") or parity
            access = operation["x-togavsu-access"]
            roles = ", ".join(access["roles"]) or "public"
            scopes = ", ".join(access["scopes"]) or "none"
            for view, extra in sorted(access.get("view_scopes", {}).items()):
                scopes += " (view=" + view + ": " + ", ".join(extra) + ")"
            features = ", ".join(operation["x-togavsu-features"])
            lines.append(
                f"| {features} | `{method.upper()}` | `{path}` | `{operation['operationId']}` | {parity}:{tool} | {roles} | {scopes} |"
            )
    lines.append("")
    lines.append(f"Operations: {sum(1 for item in spec['paths'].values() for method in item if not method.startswith('x-'))}.")
    lines.append("")
    return "\n".join(lines)


def render_mcp(spec: dict) -> dict:
    tools = []
    for path, item in spec["paths"].items():
        for method, operation in item.items():
            if method.startswith("x-"):
                continue
            mcp = operation["x-togavsu-mcp"]
            if mcp["parity"] != "required":
                continue
            access = operation["x-togavsu-access"]
            tool = {
                "name": operation["operationId"],
                "method": method.upper(),
                "path": path,
                "features": operation["x-togavsu-features"],
                "scopes": access["scopes"],
                "roles": access["roles"],
            }
            if access.get("view_scopes"):
                tool["view_scopes"] = access["view_scopes"]
            if access.get("module_delegation"):
                tool["module_delegation"] = access["module_delegation"]
            limit = next((parameter for parameter in operation.get("parameters") or [] if parameter.get("name") == "limit"), None)
            if limit and isinstance(limit.get("schema"), dict):
                tool["limit"] = dict(limit["schema"])
            if "transfer" in mcp:
                tool["transfer"] = mcp["transfer"]
            if "description" in mcp:
                tool["description"] = mcp["description"]
            payment_status = operation["x-togavsu-access"].get("payment_status")
            if payment_status:
                tool["payment_status"] = payment_status
            tools.append(tool)
    return {"transport": "POST /mcp", "csrf_header": "X-CSRF-Token", "tools": tools}


def dump(document: dict) -> str:
    return json.dumps(document, indent=2, ensure_ascii=False) + "\n"


def write_outputs() -> dict:
    spec = build_spec()
    market = build_marketplace()
    OPENAPI_PATH.parent.mkdir(parents=True, exist_ok=True)
    MARKETPLACE_PATH.parent.mkdir(parents=True, exist_ok=True)
    COVERAGE_PATH.parent.mkdir(parents=True, exist_ok=True)
    OPENAPI_PATH.write_text(dump(spec), encoding="utf-8")
    MARKETPLACE_PATH.write_text(dump(market), encoding="utf-8")
    MCP_PATH.write_text(dump(render_mcp(spec)), encoding="utf-8")
    COVERAGE_PATH.write_text(render_coverage(spec), encoding="utf-8")
    return spec


def _webhooks() -> dict:
    return {
        "moduleEvent": {
            "post": {
                "operationId": "deliverModuleEvent",
                "summary": "Deliver a signed event to a subscribed module.",
                "description": (
                    "Before it serializes a WebhookEvent body, the core checks that the module is installed, "
                    "subscribed to the event type, approved for that event's read scope, and allowed through the matter wall. "
                    "A module that fails any check gets no POST, no record id, and no summary. "
                    "The core POSTs the event only after those checks, and only to an installed module whose manifest event_subscriptions include the event type. "
                    "An event with no read scope, such as conflict.checked, goes to no module. "
                    "X-Togavsu-Signature is t=<unix>,v1=<hex>, the HMAC-SHA256 of the decimal timestamp, a dot, and the raw body, keyed with the module's nonempty webhook secret. "
                    "X-Togavsu-Timestamp repeats the signed timestamp. Verify within five minutes and compare in constant time. "
                    "The kit also accepts the older sha256=<hex> raw-body HMAC and checks its unsigned X-Togavsu-Timestamp when present; that form has no replay protection. "
                    "Drop duplicate event ids in both forms. A plain SHA-256 of the body isn't accepted. "
                    + MODULE_SENDER_DESCRIPTION
                    + "X-Togavsu-Timestamp holds decimal Unix seconds. Retries run on api.webhook_attempts "
                    "over api.webhook_window_hours, 8 attempts over 24 hours by default. "
                    "A processor or refund grant arrives in the body's processor_authorization or refund_authorization field, with the opaque credential in X-Togavsu-Task-Authorization. "
                    "The running core never sends the task_authorization field that the WebhookEvent schema lists, and that schema has no refund_authorization field. "
                    "The module presents that credential on the later calls the grant names, with no iframe and no viewer context, and the core verifies it. "
                    "A claim object the caller sends isn't a grant. "
                    "An expired grant, a revoked grant, or a grant whose signature doesn't check is forbidden. "
                    "A revoked module bearer is unauthenticated. "
                    "A different module id is forbidden, and another matter, file, or version is not_found. "
                    "Calling an operation the grant doesn't name is forbidden; writing an ungranted field returns field_locked. "
                    "An attorney-only field stays not_found. Each operation still needs its approved scopes. "
                    "A grant gives no admin or firm-wide access. "
                    "file.background_authorized delivers background_file_authorization to the installed module that holds files:write. "
                    "That grant covers one matter the service principal can reach, the publication sequence, and an expiry. "
                    "payment.processor_authorized delivers processor_authorization the same way, to the registered processor only. "
                    "That grant binds the initialization, payment, matter, contact, amount, and destination, and "
                    "createPayment and updatePaymentStatus may use it with no iframe and no signed-in viewer. "
                    "An unregistered processor gets no grant. A missing, expired, or revoked grant is forbidden and writes no payment. "
                    "payment.refund_authorized delivers refund_authorization to the payment's source module the same way, for updatePaymentRefundStatus. "
                    "The running core issues no file.version_created grant, though the OpenAPI document describes one "
                    "for a malware scanner. The OpenAPI document names webhooks.retry_attempts and "
                    "webhooks.retry_window_hours as the retry settings; the core reads api.webhook_attempts and "
                    "api.webhook_window_hours. The OpenAPI document also says an attorney-only conflict record is never "
                    "serialized. The core makes no separate attorney-only check on delivery, and conflict.checked has no "
                    "read scope, so no module gets it."
                ),
                "x-togavsu-task-delivery": MALWARE_DELIVERY,
                "x-togavsu-processor-delivery": PAYMENT_PROCESSOR,
                "x-togavsu-task-deliveries": {
                    "malware_scan": MALWARE_DELIVERY,
                    "payment_processor": PAYMENT_PROCESSOR,
                    "payment_refund": PAYMENT_REFUND,
                    "background_file_publication": BACKGROUND_FILE_PUBLICATION,
                },
                "x-togavsu-delivery-authorization": WEBHOOK_DELIVERY,
                "parameters": [
                    {
                        "name": "X-Togavsu-Signature",
                        "in": "header",
                        "required": True,
                        "description": "The core sends t=<unix>,v1=<hex>, the HMAC-SHA256 of the timestamp, a dot, and the raw body, with a nonempty secret. Verify within five minutes and compare in constant time. The kit also accepts the older sha256=<hex> raw-body HMAC with an optional unsigned timestamp.",
                        "schema": {"type": "string", "pattern": "^t=-?[0-9]+,v1=[a-f0-9]{64}$"},
                    },
                    {
                        "name": "X-Togavsu-Timestamp",
                        "in": "header",
                        "required": True,
                        "schema": {"type": "string"},
                    },
                    {
                        "name": "X-Togavsu-Sender",
                        "in": "header",
                        "required": True,
                        "description": MODULE_SENDER_DESCRIPTION,
                        "schema": {"type": "string", "pattern": MODULE_ID_PATTERN},
                    },
                    {
                        "name": "X-Togavsu-Sender-Signature",
                        "in": "header",
                        "required": True,
                        "description": "Lowercase hex HMAC-SHA256 of v2.<unix>.<sender>.<raw body>, keyed with the recipient's webhook secret. Its timestamp matches the v1 signature and X-Togavsu-Timestamp.",
                        "schema": {"type": "string", "pattern": "^t=-?[0-9]+,v2=[a-f0-9]{64}$"},
                    },
                    {
                        "name": "X-Togavsu-Task-Authorization",
                        "in": "header",
                        "required": False,
                        "schema": {"type": "string"},
                        "description": "An opaque credential the core verifies. The grant object rides in the matching body field (processor_authorization or refund_authorization), and a caller can't send that object back as proof. Absent when the event carries no task grant.",
                    },
                ],
                "requestBody": {
                    "required": True,
                    "content": {"application/json": {"schema": {"$ref": "#/components/schemas/WebhookEvent"}}},
                },
                "responses": {
                    "2XX": {"description": "The module accepted the event."},
                    "default": {"description": "The core retries the delivery."},
                },
            }
        }
    }


def _check(spec: dict) -> None:
    schemas = spec["components"]["schemas"]
    missing = []

    def walk(node):
        if isinstance(node, dict):
            ref = node.get("$ref")
            if isinstance(ref, str) and ref.startswith("#/components/schemas/"):
                name = ref.rsplit("/", 1)[1]
                if name not in schemas:
                    missing.append(name)
            for value in node.values():
                walk(value)
        elif isinstance(node, list):
            for value in node:
                walk(value)

    walk(spec)
    if missing:
        raise SystemExit(f"missing schemas: {sorted(set(missing))}")
    used = set()
    for item in spec["paths"].values():
        for method, operation in item.items():
            if method.startswith("x-"):
                continue
            access = operation["x-togavsu-access"]
            conditional = [scope for scopes in access.get("view_scopes", {}).values() for scope in scopes]
            for scope in access["scopes"] + conditional:
                used.add(scope)
                if scope not in SCOPES:
                    raise SystemExit(f"scope {scope} is not in the catalog")
            mcp = operation["x-togavsu-mcp"]
            if mcp["parity"] == "required" and mcp["tool"] != operation["operationId"]:
                raise SystemExit(f"mcp tool mismatch on {operation['operationId']}")
            if mcp["parity"] == "alias":
                canonical = mcp["canonical"]
                if canonical not in _operation_ids(spec):
                    raise SystemExit(f"alias {operation['operationId']} missing {canonical}")
    unused = sorted(set(SCOPES) - used)
    # Module-token install scopes with no dedicated HTTP operation yet (CORE-05, CORE-32, CORE-34).
    # public_pages:serve gates /p/{id}/; banner:show gates the staff banner slot.
    unused = [s for s in unused if s not in {"mail:system", "public_pages:serve", "banner:show", "webhooks:authorization"}]
    if unused:
        raise SystemExit(f"unused scopes: {unused}")


def _operation_ids(spec: dict) -> set[str]:
    found = set()
    for item in spec["paths"].values():
        for method, operation in item.items():
            if method.startswith("x-") or not isinstance(operation, dict):
                continue
            found.add(operation["operationId"])
    return found


if __name__ == "__main__":
    spec = write_outputs()
    count = sum(1 for item in spec["paths"].values() for method in item if not method.startswith("x-"))
    print(f"wrote {OPENAPI_PATH} operations={count}")
