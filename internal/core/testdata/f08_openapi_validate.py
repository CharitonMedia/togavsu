#!/usr/bin/env python3
"""Validate one live HTTP body against the compiled OpenAPI document."""

from __future__ import annotations

import json
import sys
from pathlib import Path

from jsonschema import Draft202012Validator


def rewrite(node):
    if isinstance(node, dict):
        ref = node.get("$ref")
        if isinstance(ref, str) and ref.startswith("#/components/schemas/"):
            node["$ref"] = "#/$defs/" + ref.rsplit("/", 1)[1]
        elif isinstance(ref, str) and ref.startswith("#/components/responses/"):
            node["$ref"] = "#/$defs/response_" + ref.rsplit("/", 1)[1]
        for value in node.values():
            rewrite(value)
    elif isinstance(node, list):
        for value in node:
            rewrite(value)


def resolve_response(spec: dict, operation: dict, status: str) -> dict:
    responses = operation.get("responses") or {}
    raw = responses.get(status) or responses.get("default")
    if raw is None:
        raise SystemExit(f"operation has no {status} response")
    if "$ref" in raw:
        name = raw["$ref"].rsplit("/", 1)[1]
        raw = spec["components"]["responses"][name]
    return raw


def media_type_of(content_type: str) -> str:
    return content_type.split(";", 1)[0].strip()


def decode_body(media_type: str, raw: bytes):
    if media_type.endswith("json") or media_type.endswith("+json"):
        return json.loads(raw.decode("utf-8"))
    return raw.decode("utf-8")


def main() -> None:
    spec_path, method, path, status, content_type, body_path = sys.argv[1:7]
    spec = json.loads(Path(spec_path).read_text(encoding="utf-8"))
    raw_body = Path(body_path).read_bytes()
    path_item = spec["paths"][path]
    method_key = method.lower()
    operation = path_item.get(method_key)
    if operation is None and status == "405":
        for candidate in ("get", "post", "put", "patch", "delete", "head"):
            if candidate in path_item:
                operation = path_item[candidate]
                break
    if operation is None:
        raise SystemExit(f"operation has no {method} {path}")
    response = resolve_response(spec, operation, status)
    content = response.get("content") or {}
    media_type = media_type_of(content_type)
    media = content.get(media_type)
    if not media or "schema" not in media:
        declared = ", ".join(sorted(content)) or "(none)"
        raise SystemExit(
            f"no schema for {media_type} on {method} {path} {status}; declared: {declared}"
        )
    body = decode_body(media_type, raw_body)
    schemas = json.loads(json.dumps(spec["components"]["schemas"]))
    responses = json.loads(json.dumps(spec["components"].get("responses") or {}))
    defs = dict(schemas)
    for name, item in responses.items():
        defs["response_" + name] = item
    schema = json.loads(json.dumps(media["schema"]))
    rewrite(schema)
    rewrite(defs)
    validator = Draft202012Validator(
        {
            "$schema": "https://json-schema.org/draft/2020-12/schema",
            "$defs": defs,
            **schema,
        }
    )
    errors = sorted(validator.iter_errors(body), key=lambda err: list(err.path))
    if errors:
        for err in errors[:8]:
            loc = "/".join(str(part) for part in err.path) or "<root>"
            print(f"{loc}: {err.message}", file=sys.stderr)
        raise SystemExit(1)


if __name__ == "__main__":
    main()
