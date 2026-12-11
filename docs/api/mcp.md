# The /mcp endpoint

`POST /mcp` speaks JSON-RPC 2.0. An agent uses it to call the same operations as the REST API under `/api/v1`, with the same credentials: a bearer token, or a session cookie with its CSRF token. Each tool call runs through the REST handler for that operation. Roles, scopes, walls, and redaction apply exactly as they do on REST.

Methods:

- `initialize` answers protocol version `2025-06-18` with a `tools` capability.
- `tools/list` lists the operations this install serves, one tool per OpenAPI `operationId`.
- `tools/call` runs one.
- `ping` answers `{}`. `notifications/initialized` answers HTTP 202 with no body.

A `tools/call` looks like this:

```json
{
  "jsonrpc": "2.0",
  "id": 1,
  "method": "tools/call",
  "params": {
    "name": "getMatter",
    "arguments": {
      "path": {"matter_id": "018f..."},
      "query": {"include": "matter-clock.targets"},
      "context_token": "signed-context"
    }
  }
}
```

`name` is the operation's `operationId`. The arguments:

| Argument | Use |
| --- | --- |
| `path` | Every path parameter. A missing one is error `-32602`. |
| `query` | Query parameters. Values that aren't strings are sent as JSON text. |
| `body` | The JSON request body. |
| `body_base64` | The request body as base64, for an operation that takes bytes. See [Raw files](#raw-files). |
| `idempotency_key` | Sent as `Idempotency-Key`. Refused on an operation that doesn't list it. |
| `headers` | Only the headers the operation declares. `Authorization` and `Host` are always refused. |
| `context_token` | Sent only as `X-Togavsu-Context-Token`, for a call made on a user's behalf. |

Role, bearer scopes, module approvals, walls, balances, and record ownership are read on the server, from the `/mcp` request's credentials and any signed context token. An argument such as `roles` is ignored.

The `/mcp` request's own `Authorization`, `Cookie`, `X-CSRF-Token`, `Idempotency-Key`, `X-Togavsu-Task-Authorization`, `X-Togavsu-Context-Token`, and `X-Togavsu-Public-Step` headers are passed through to the operation. A module running a background task sends its task authorization that way, as the `X-Togavsu-Task-Authorization` header on the `/mcp` request.

## Answers

A tool call that reaches its operation always comes back as a JSON-RPC `result`, even when the operation fails:

- `content`: one text item holding the operation's response body, or its bytes in base64 (see [Raw files](#raw-files)).
- `structuredContent`: the parsed body when it is JSON. A JSON array or plain value is wrapped as `{"result": ...}`.
- `isError`: `true` when the operation answered HTTP 400 or higher. Then `structuredContent` is the problem+json body.

JSON-RPC errors are only for the request itself: `-32600` for a malformed request, `-32601` for an unknown method, and `-32602` for bad arguments or an unknown tool. A missing or failed credential gets an HTTP problem+json error instead of a JSON-RPC answer. A request body over 4 MiB is refused.

Every method except `notifications/initialized` needs a session or a bearer token, `initialize` and `tools/list` included. A caller with neither can't reach setup, login, or any other public operation through `/mcp`; use their REST routes. The OpenAPI entry for `postMcp` still lists an anonymous option in its security and allows an anonymous call when the target operation has no security; its description says the running core refuses both.

## Raw files

`/mcp` moves file bytes as base64, as each operation's `transfer` object in the OpenAPI document says.

- **Bytes in.** An operation whose `transfer.arguments` lists `body_base64` takes its request body that way: `putFileChunk`, `createBackupUpload`, and `postInboundWebhook`. `/mcp` decodes it and sends the bytes as the operation's body. Bad base64 is error `-32602`, and so are `body_base64` on any other operation and `body_base64` sent with `body`.
- **Bytes out.** An answer the contract marks base64 comes back with `content` holding one text item, the bytes in base64. `structuredContent` holds `body_base64` (the same text), `media_type`, `bytes` (the count before encoding), and `content_range` for a 206. That covers `downloadFileVersion`, `downloadFileRendition`, `getInvoicePdf`, `createFileArchive`, `getHelpGuidePdf`, `downloadBackup`, the PDF from `getReconciliationReport`, and a binary answer from `postInboundWebhook`. A file download is base64 whatever media type the file was stored with, a file labeled `application/json` too. A JSON or text answer from `postInboundWebhook` or `getReconciliationReport`, and every error, comes back as described under Answers. For `getInvoicePdf`, `/mcp` asks for `application/pdf`.
- **Size.** One `/mcp` request is at most 4 MiB, so one `body_base64` part holds about 3 MiB of bytes. A `downloadBackup` answer holds at most 16 MiB of bytes, since it takes a `Range` header; a larger one is refused with `isError: true`, `status` 413, and code `response_too_large`, and its bytes are not returned. Other downloads have no range and come back whole. An answer whose bytes end short of what the operation promised is `isError: true`, `status` 502, code `response_incomplete`, with no bytes; call again.

`package_base64` for `installModule` and `updateModule` is still ignored: send a module package to the REST route. Their JSON `body` works through `/mcp`.

Sixteen payment, file, and AI-call operations also take a `task_authorization` argument; `api/openapi/v1/mcp-tools.json` lists it in each one's `transfer.arguments`. `/mcp` ignores that argument. Send the task authorization as the `X-Togavsu-Task-Authorization` header on the `/mcp` request.

Here is the OpenAPI shape for a chunk upload. `/mcp` reads `path`, `query`, `idempotency_key`, `headers`, `context_token`, and `body_base64` from it, and ignores `task_authorization`. A file chunk may be smaller than `chunk_size_bytes`, so over `/mcp` send 2 MiB chunks to stay under the 4 MiB request limit:

```json
{
  "jsonrpc": "2.0",
  "id": 2,
  "method": "tools/call",
  "params": {
    "name": "putFileChunk",
    "arguments": {
      "path": {"upload_id": "018f..."},
      "query": {},
      "idempotency_key": "chunk-0",
      "headers": {"Content-Range": "bytes 0-2097151/9000000"},
      "body_base64": "AAECAw==",
      "context_token": "signed-context",
      "task_authorization": "signed-task"
    }
  }
}
```

### Backup files

A backup archive is often larger than one call carries, so a bot moves it in parts. The bytes stay the encrypted archive; restoring still needs the backup passphrase.

To download, read the size from `getBackup` (`bytes`), then call `downloadBackup` once per range, with a `Range` header in `headers`. 8 MiB parts work well:

```json
{
  "jsonrpc": "2.0",
  "id": 3,
  "method": "tools/call",
  "params": {
    "name": "downloadBackup",
    "arguments": {
      "path": {"backup_id": "20261112T090000Z-0123456789abcdef"},
      "headers": {"Range": "bytes=0-8388607"}
    }
  }
}
```

Join the parts in order and compare their SHA-256 with `checksum` from `getBackup`. A range that starts at byte 0 also has the supervisor check the archive first. A range past the end is `range_not_satisfiable` (416). Each range is a `downloaded` row in the audit log. A supervisor older than the core ignores `Range` and sends the whole archive; the core then skips to the range and returns only its bytes, so the parts come back the same. A call with no `Range` for an archive over 16 MiB is refused as `response_too_large`, and it still writes its `downloaded` row.

To upload, call `createBackupUpload` once per part, 2 MiB parts or smaller. Each part has `Content-Range` in `headers` and its bytes in `body_base64`. Send `backup_id` in `query` with the first part, which starts at 0. Its answer holds `upload_token`. Send each later part with `upload_token` in `query`, starting at `next_offset`:

```json
{
  "jsonrpc": "2.0",
  "id": 4,
  "method": "tools/call",
  "params": {
    "name": "createBackupUpload",
    "arguments": {
      "query": {"upload_token": "9f2c..."},
      "headers": {"Content-Range": "bytes 2097152-4194303/9000000"},
      "body_base64": "AAECAw=="
    }
  }
}
```

A part that doesn't start at `next_offset` is `conflict` and writes nothing, so a part that failed can be sent again. The last part's answer has `complete: true` and `checksum`. Then call `createRestore` with `upload_token` and `passphrase`.

## Where the tool list comes from

`api/openapi/v1/openapi.json` gives every operation an `x-togavsu-mcp` object. Its `transfer.arguments` lists the argument keys in order, and `api/openapi/v1/mcp-tools.json` copies the same object. `parity` is one of:

| `parity` | Meaning |
| --- | --- |
| `required` | The tool name equals the `operationId`, and the tool is in `mcp-tools.json`. |
| `alias` | A browser path for a tool named in `canonical`. `/help/guide` aliases `getHelpGuide`, `/help/guide.pdf` aliases `getHelpGuidePdf`, `/api/v1/llms.txt` aliases `getLlmsTxt`, and `/api/v1/health` aliases `getHealthz`. |
| `transport` | Only `postMcp`, the `/mcp` endpoint itself. It isn't a tool. |

`tools/list` leaves out any tool whose route this install doesn't serve. `docs/api/coverage.md` is the full matrix of operations and tools. `sh api/check.sh` fails when these files are out of date. Regenerate them from the repository root with `PYTHONPATH=api python3 -m contract.build`.

## Bank reconciliation tools

The batch 3 PRD (section 7.10) names four trust tools, and they keep those names: `import_bank_statement`, `list_bank_lines`, `match_trust_entries` and `get_reconciliation_worksheet`. The other bank reconciliation operations use the usual names: `listBankStatements`, `previewBankStatement`, `listUnmatchedTrustEntries`, `getTrustMatch`, `unmatchTrustEntries` and `listTrustMatchSuggestions`. `import_bank_statement` takes the file in the body as `content_base64`. A caller outside the wall of any matter with money in the account gets `not_found` from every one of them, and nothing is stored.

Signing a reconciliation uses the fifth named tool, `sign_reconciliation`. It signs a reconciliation stored with `createTrustReconciliation`, so an agent saves the reconciliation first and signs its id. The caller needs a role in `trust.recon_signoff_roles`, and a reconciliation that doesn't balance needs `explanation`. `getReconciliationSignoff` reads the frozen figures, `reopenTrustReconciliation` is for admins and needs `reason`, and `getReconciliationReport` returns the saved PDF, or one section as CSV with `format=csv` and `section`. The same wall rule applies to all four.

## Module records and walls

Module record reads use the same scopes and service-layer walls as REST. A read of a walled record needs a context token for a user inside the wall; a module's own service call gets `not_found`. Events grant no extra access.
