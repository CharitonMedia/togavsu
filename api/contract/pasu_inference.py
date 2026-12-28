"""PASU-05 named inference routes and secret-free admin response shapes."""

from contract.schemas import _obj

_TEXT = {"type": "string", "minLength": 1}
_REV = {"type": "integer", "minimum": 1, "maximum": 9007199254740991}
_BOOL = {"type": "boolean"}
_STAMP = {"type": "string", "format": "date-time"}
_PROVIDER = {"type": "string", "enum": ["openai", "anthropic", "openai_compatible", "local", "harness"]}
_OPERATION = {"type": "string", "enum": ["chat", "bot_stage", "automation"]}
_KEY = _obj({"connection_id": _TEXT, "connection_revision": _REV, "model": _TEXT, "operation": _OPERATION}, ["connection_id", "connection_revision", "model", "operation"])
_CONDITIONS = _obj({
    "private_processing": _BOOL,
    "training": {"type": "string", "enum": ["allowed", "not_allowed", "unknown"]},
    "retention": {"type": "string", "enum": ["zero", "limited", "applies", "unknown"]},
    "retention_days": {"type": "integer", "minimum": 0},
    "exclusion": _BOOL,
}, ["private_processing", "training", "retention", "retention_days", "exclusion"])
_EVIDENCE = _obj({
    "route": _KEY, "endpoint_id": _TEXT, "account_id": _TEXT, "revision": _REV,
    "source": {"type": "string", "enum": ["admin"]}, "verifier": _TEXT, "reference_id": _TEXT,
    "checked_at": _STAMP, "effective_at": _STAMP, "expires_at": _STAMP, "conditions": _CONDITIONS,
}, ["route", "endpoint_id", "account_id", "revision", "reference_id", "effective_at", "expires_at", "conditions"])
_APPROVAL = _obj({
    "route": _KEY, "revision": _REV, "approved": _BOOL, "allow_general": _BOOL, "allow_protected": _BOOL, "evidence": _EVIDENCE,
}, ["route", "revision", "approved", "allow_general", "allow_protected"])
_CONNECTION = _obj({
    "id": _TEXT, "revision": _REV, "provider": _PROVIDER, "endpoint_id": _TEXT, "base_url": {"type": "string"}, "account_id": _TEXT,
    "mode": {"type": "string", "enum": ["api_key", "local", "sign_in"]}, "enabled": _BOOL, "has_credential": _BOOL, "allow_private_http": _BOOL,
}, ["id", "revision", "provider", "endpoint_id", "base_url", "account_id", "mode", "enabled", "has_credential"])
_RECEIPT = _obj({
    **_KEY["properties"],
    "provider": _PROVIDER, "endpoint_id": _TEXT, "account_id": _TEXT, "policy_revision": _REV,
    "approval_revision": _REV,
    "marker": {"type": "string", "enum": ["unknown", "local_private", "zdr_verified", "no_training_retention_applies", "other_approved_terms"]},
    "evidence_revision": _REV, "evidence_ref": _TEXT, "evidence_source": _TEXT,
    "evidence_checked_at": _STAMP, "evidence_expires_at": _STAMP, "retention_days": {"type": "integer", "minimum": 0},
    "any_model": _BOOL,
}, ["connection_id", "connection_revision", "model", "operation", "provider", "endpoint_id",
    "account_id", "policy_revision", "approval_revision", "marker"])
_CONFIG = {
    "revision": _REV,
    "connections": {"type": "array", "items": _CONNECTION},
    "approvals": {"type": "array", "items": _APPROVAL},
}
_LAST_CHECK = _obj({"connection_id": _TEXT, "revision": _REV, "ready": _BOOL, "checked_at": _STAMP},
    ["connection_id", "revision", "ready", "checked_at"])
_VIEW = _obj({**_CONFIG, "markers": {"type": "array", "items": _RECEIPT},
    "availability_checks": {"type": "array", "items": _LAST_CHECK},
}, ["revision", "connections", "approvals", "markers", "availability_checks"])
_WRITE = _obj({**_CONFIG, "expected_revision": _REV,
    "credentials": {"type": "object", "additionalProperties": {"type": "string", "writeOnly": True}, "writeOnly": True},
}, ["revision", "connections", "approvals", "expected_revision"])
_CHECK = _obj({"connection_id": _TEXT, "revision": _REV}, ["connection_id", "revision"])
_DISCOVERY = _obj({"connection_id": _TEXT, "revision": _REV, "models": {"type": "array", "items": _TEXT}, "checked_at": _STAMP, "ok": _BOOL}, ["connection_id", "revision", "models", "checked_at", "ok"])


def add_pasu_inference_routes(api) -> None:
    common = dict(tag="AI", features=["ai"], roles=["admin"], scopes=["ai:admin"])
    api.add("get", "/api/v1/ai/connections", operation_id="getPasuAiRegistry",
            summary="Get the named AI connection registry",
            description="Returns admin configuration, approved route markers and provenance, never credentials.",
            response_schema=_VIEW, writes=False, **common)
    api.add("put", "/api/v1/ai/connections", operation_id="putPasuAiConnections",
            summary="Update named AI connections",
            description="Atomically replaces the specified registry revision. New entities start at revision one; changes advance their current revision by one. Writes sealed credentials and admin audit metadata without echoing any key. A keyed replay rehydrates an unchanged current revision; if another edit superseded it, reload the current configuration instead.",
            body_schema=_WRITE, response_schema=_VIEW, events=["setting.updated"], **common)
    api.add("post", "/api/v1/ai/connections/check", operation_id="checkPasuAiConnection",
            summary="Check a named AI connection and discover models",
            description="Checks the stored connection revision and saves changed model availability metadata. Does not send prompts or change route approvals or model contract terms.",
            body_schema=_CHECK, response_schema=_DISCOVERY, events=["setting.updated"], **common)
