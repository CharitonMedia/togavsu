# The /mcp endpoint

`POST /mcp` speaks JSON-RPC 2.0. An agent uses it to call the same operations as the REST API under `/api/v1`, with the same credentials: a bearer token, or a session cookie with its CSRF token. Each tool call runs through the REST handler for that operation. Roles, scopes, client scope, and redaction apply exactly as they do on REST.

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

Role, bearer scopes, module approvals, balances, and record ownership are read on the server, from the `/mcp` request's credentials and any signed context token. An argument such as `roles` is ignored.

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
- **Bytes out.** An answer the contract marks base64 comes back with `content` holding one text item, the bytes in base64. `structuredContent` holds `body_base64` (the same text), `media_type`, `bytes` (the count before encoding), and `content_range` for a byte range. That covers `downloadFileVersion`, `downloadFileRendition`, `getInvoicePdf`, `createFileArchive`, `getHelpGuidePdf`, `downloadBackup`, the PDF from `getReconciliationReport`, and a binary answer from `postInboundWebhook`. A file download is base64 whatever media type the file was stored with, a file labeled `application/json` too. A JSON or text answer from `postInboundWebhook` or `getReconciliationReport`, and every error, comes back as described under Answers. For `getInvoicePdf`, `/mcp` asks for `application/pdf`.
- **Size.** One `/mcp` request is at most 4 MiB, so one `body_base64` part holds about 3 MiB of bytes. Binary answers are limited to 16 MiB before encoding. A larger answer returns status 413 and code `response_too_large`. A transfer that ends before all its bytes arrive returns status 502 and code `response_incomplete`. Both errors set `isError: true` and return none of the file bytes. A share link works only once, so `downloadFileShareLink` checks the size of the version it would send in the same step that uses the link. A file over 16 MiB returns `response_too_large`, the link is not used, and it still works outside `/mcp`. The core opens the stored file only after the step that uses the link has finished, so a slow storage backend never holds the link. If the stored file is then missing or damaged, the link is used, the call fails, and the admins get a storage alert. The download goes in the audit log and on the case timeline only after the stored file opens, so a failed call logs no download.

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

### Downloading files in parts

`downloadFileVersion`, `downloadFileRendition`, `createFileArchive`, and `downloadBackup` accept a single `Range` in `headers`. Use `bytes=start-end` with both offsets included, or `bytes=start-` to read to the end. For example, `bytes=0-8388607` starts an 8 MiB download. Omit `Range` to fetch the whole file if it fits. The answer gives `total_bytes` for the whole file, `bytes` for this answer, and `content_range` for a part. A range that starts at or past the end returns status 416 and code `range_not_satisfiable`.

For `downloadFileVersion` and `downloadFileRendition`, each whole read of a stored file checks it against its SHA-256. When a ranged read matches in full, the core also takes a checksum of each 1 MiB piece of the file and keeps those checksums in memory until it restarts. The first range of a file without kept checksums reads and checks the whole file. After that, a range that doesn't start at byte 0 reads only the 1 MiB pieces that hold it. Each piece is checked against the checksum taken from the file when it last matched in full, before any of its bytes are sent, so a large file read in parts is not read again for every part. A range that starts at byte 0 reads and checks the whole file every time. A file or piece that fails its check is refused and raises a storage alert, and the next range reads and checks the whole file again. A file moved to another storage backend is checked again on its first range there.

For a ZIP, repeat the same request body with each range. Each call builds the ZIP again and returns the SHA-256 of the complete ZIP in `checksum`. Keep the parts only if their checksums match. Use version or rendition IDs in `entries` to keep the selection fixed. After joining the parts, compare the SHA-256 of the joined bytes with that checksum.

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

Join the parts in order and compare their SHA-256 with `checksum` from `getBackup`. A range that starts at byte 0 also has the supervisor check the archive first. Each range writes a `downloaded` row in the audit log. An older supervisor ignores `Range` and sends the whole archive. The core then saves one copy, checks its size and SHA-256 against `getBackup`, and answers that range and the later ones from the copy. A finished backup never changes, so the saved copy is locked read-only. When the copy matches in full, the core also takes a checksum of each 1 MiB piece and keeps those checksums in memory. Each later range reads only the pieces that hold it, and each piece is checked against the checksum taken from the copy when it last matched in full, before any of its bytes are sent. Before it uses the copy again, it checks its size against `getBackup`. It checks the SHA-256 of the whole copy again if the copy changed on disk, the core restarted, or the range starts at byte 0. A copy that doesn't match, or has a piece that doesn't match, is deleted, and the core reads the archive from the supervisor again. It deletes the copy after it sends a range that reaches the end of the archive. Sending a range never changes the copy's file time; the core notes the last use in a separate file beside it, so a change to the copy on disk always shows. A copy left unused is deleted after the hours in **Unfinished upload cleanup**. If the older supervisor sends less than the whole archive, the call fails with `response_incomplete`.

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
      "idempotency_key": "backup-part-2",
      "headers": {"Content-Range": "bytes 2097152-4194303/9000000"},
      "body_base64": "AAECAw=="
    }
  }
}
```

Give each part a separate `idempotency_key`. Retry with the same key, bytes, range, and query to get the original answer, including for the first and last parts. Reusing the key with a different request returns `idempotency_conflict`. Retries of the same last part sent at once take turns: one publishes the archive, and the others wait and get its answer. A part sent out of order returns `conflict` with the saved offset.

If the last part fails while the archive is being published, send the same last part again. A core restart can also resume from the saved offset. Each part that moves the saved offset writes a `received` row in the audit log, once, even if the request fails after its bytes are saved. The core saves the offset together with a note that the row is still due, so if it stops before the row is written, the next request on that upload, or cleanup, writes it. A retry of a part already saved writes no row. The audit log records the intent before publication, then records the rename failure or the completed upload. The archive takes its finished name, ending in `.uploaded.tgbk`, only after the completed upload is in the audit log. Until then it waits under a name ending in `.publishing.tgbk`, which restore refuses. If the core stops after the audit row is saved and before the rename, restore or the hourly cleanup finishes the rename. One with no completed upload in the audit log is deleted with other unfinished uploads after the hours in **Unfinished upload cleanup**. A whole archive sent over REST in one request, without `Content-Range`, is never deleted while its bytes are still arriving, even if they pause longer than those hours. With or without an `Idempotency-Key`, the core keeps one copy of it on disk: a keyed request saves the bytes in the uploads folder while it checks the key, and that file becomes the upload by a rename, so a restore upload needs room for one archive, not two. The same holds for any part that starts at byte 0. A keyed retry whose key already has a stored answer saves nothing to disk. The core hashes its bytes as they arrive and compares them with the first request. The same request gets the stored answer, including the original `upload_token`; a different one gets `idempotency_conflict`. So a retry after a lost answer works even when the volume has room for only the one archive. If a keyed first part or whole archive fails after its bytes are saved, and its answer was never stored, the core deletes those bytes before it answers. The caller never got that `upload_token`, so a retry with the same key starts a new upload and has room for it. If the core can't delete them, cleanup does after the hours in **Unfinished upload cleanup**. A retry that gets the stored answer records no intent. The last part's successful answer has `complete: true` and `checksum`. After that, call `createRestore` with `upload_token` and `passphrase`.

## Where the tool list comes from

`api/openapi/v1/openapi.json` gives every operation an `x-togavsu-mcp` object. Its `transfer.arguments` lists the argument keys in order, and `api/openapi/v1/mcp-tools.json` copies the same object. `parity` is one of:

| `parity` | Meaning |
| --- | --- |
| `required` | The tool name equals the `operationId`, and the tool is in `mcp-tools.json`. |
| `alias` | A browser path for a tool named in `canonical`. `/help/guide` aliases `getHelpGuide`, `/help/guide.pdf` aliases `getHelpGuidePdf`, `/api/v1/llms.txt` aliases `getLlmsTxt`, and `/api/v1/health` aliases `getHealthz`. |
| `transport` | Only `postMcp`, the `/mcp` endpoint itself. It isn't a tool. |

`tools/list` leaves out any tool whose route this install doesn't serve. `docs/api/coverage.md` is the full matrix of operations and tools. `sh api/check.sh` fails when these files are out of date. Regenerate them from the repository root with `PYTHONPATH=api python3 -m contract.build`.

## Bank reconciliation tools

The batch 3 PRD (section 7.10) names four trust tools, and they keep those names: `import_bank_statement`, `list_bank_lines`, `match_trust_entries` and `get_reconciliation_worksheet`. The other bank reconciliation operations use the usual names: `listBankStatements`, `previewBankStatement`, `listUnmatchedTrustEntries`, `getTrustMatch`, `unmatchTrustEntries` and `listTrustMatchSuggestions`. `import_bank_statement` takes the file in the body as `content_base64`.

Signing a reconciliation uses the fifth named tool, `sign_reconciliation`. It signs a reconciliation stored with `createTrustReconciliation`, so an agent saves the reconciliation first and signs its id. The caller needs a role in `trust.recon_signoff_roles`, and a reconciliation that doesn't balance needs `explanation`. `getReconciliationSignoff` reads the frozen figures, `reopenTrustReconciliation` is for admins and needs `reason`, and `getReconciliationReport` returns the saved PDF, or one section as CSV with `format=csv` and `section`.

## Module records

Module record reads use the same scopes and service-layer access rules as REST. Events grant no extra access.

## Module tools

The shared route, discovery and invocation contract is in [mcp-module-routes.md](mcp-module-routes.md). `tools/list` also lists every action of each enabled module, to a caller who can run them: a person signed in, or a person's API token with `modules:read`. A module's own token and a public page step see none, and calling a module tool by name gets them the same `unknown tool` error as a name that doesn't exist. The core reads the module's `/m/{module}/api/openapi.json` and lists each operation that has an `operationId` and takes the context token. The context token is a security scheme of `type: apiKey`, `in: header`, named `X-Togavsu-Context-Token`, under any scheme name; a scheme named `contextToken` that the document doesn't declare counts too. Its name is `{module}__{operationId}`, as in `email__listUnfiledEmail`, with any character other than a letter, digit, `_` or `-` turned into `_`. If two operations come out with the same name, neither is listed. A webhook, a device route and a file-upload-only form aren't listed.

A module tool takes `path`, `query`, `body`, `matter_id` and `tool_revision`, and `idempotency_key` and `headers` where the operation takes them. Copy `tool_revision` from the tool's `inputSchema` in `tools/list`. It covers the tool's method and route, the schemas of its path and query values and how each is sent (its `style` and `explode`, or JSON `content`), its body and how each form field is sent, and whether it needs an idempotency key. It changes when an update changes any of these, even under the same name. A call with an older `tool_revision` answers `module_updated` (status 409), and nothing reaches the module. A call without one is refused. A call whose `tool_revision` still matches goes to the module's current container, even after an update, because the tool it calls hasn't changed. A JSON `body` of `null` is sent to the module as `null`; leave `body` out to send no body. A call that leaves out a query value the module's document marks required is refused before it reaches the module. A query array or object the document sends joined in one value (`explode: false`, or `spaceDelimited` or `pipeDelimited` with `explode` left out) is refused if one of its items holds that style's separator, because the module couldn't tell it from two items. The separator is a comma for `form`, a space for `spaceDelimited` and a pipe for `pipeDelimited`, so a comma inside a `pipeDelimited` or `spaceDelimited` item goes through. Two query arguments that would send the same name, such as an exploded object's `folder` field beside a `folder` parameter, are refused too, because the module would read them as one value. Module tools are for staff: a person whose only role is client sees none of them in `tools/list` and can't call one, signed in or with a token. A call asks for the media types the operation's success responses declare, in its `Accept` header, or `application/json` when they declare none. On a call, the core first issues a context token through `POST /api/v1/modules/{module_id}/context-tokens` with your credentials. A bearer token needs `modules:read` there, and a `matter_id` your role or client scope doesn't reach answers `not_found` before the module hears anything. The core then calls the module's route under `/m/{module}` with that token alone, so the module checks your role as it does on the screen. Neither that call nor the read of the module's document carries your session, its CSRF token or your bearer token. A module call counts once against `security.api_rate_per_minute`. If an update starts after the core checks the call's `tool_revision` and before it sends the call, the call answers `module_updated` (status 409) and nothing reaches the module, so list the tools again and call again. An update or a disable never waits for calls already on their way: a call the module hasn't started to answer is cut off before the container changes, so it never reaches the new one. If none of it had reached the module, it answers `module_updated` (status 409); otherwise it answers `module_answer_cut_off` with `"outcome": "unknown"`, because the module may or may not have done the work. A JSON answer comes back as text and in `structuredContent`; a plain text answer comes back as text and as `structuredContent.text`; any other answer comes back in `structuredContent.body_base64`, up to 16 MiB. A routing miss is JSON whose `code` is `unsupported_operation`. A mounted handler that answers `http.NotFound` is a missing record and `/mcp` reports `not_found`. A listed route the module does not serve stays distinct from that missing record and from a missing-prerequisite refusal. Each answer carries the module's HTTP status in `_meta.http_status`. When the module answers with an `ETag` or `Last-Modified` header, the answer also carries it in `_meta.headers`, such as `{"ETag": "\"v7\""}`, and as a last text item `{"headers": {...}}` for a client that hides `_meta`, so a later call can send it back as `If-Match` or `If-Unmodified-Since` in its `headers`. No other answer header comes back this way, and a module screen opened in the browser still gets neither header. A redirect is never a success: the call answers `module_redirect` with the `status` and `location` the module sent, and for an operation that isn't a `GET`, `"outcome": "unknown"`, because the module may or may not have done the work first. The list follows installs, updates and removals, and a disabled module's tools are gone. The core keeps no copy of a module's tools once it is disabled, removed or deployed again; the next list drops them.

Each tool's `inputSchema` carries what the module's document says: the path values it needs with their types, its query parameters with their types, and the body's schema, listed under `required` when the module's document marks the body required. A body the document declares as `application/json`, or as another type ending in `+json` such as `application/merge-patch+json` or `application/json-patch+json`, is a JSON body. It goes as `application/json` when the document declares that type; otherwise it goes as the first declared JSON type in sorted order, in the call's `Content-Type`, and that type counts toward `tool_revision`. The module's shared schemas sit under `$defs` at the root of `inputSchema`, where the `#/$defs/...` references point. A reference to a part of a shared schema, such as `#/components/schemas/Note/properties/tag`, keeps that part, as `#/$defs/Note/properties/tag`. A body the document gives as a `#/components/requestBodies/...` reference is read the same way. If a module's whole tool list would come to more than 16 MiB, the module lists no tools; the core stops reading the document as soon as the list passes that size. The whole `tools/list` answer keeps within 16 MiB too, counting the core tools, the commas between tools and the JSON-RPC envelope. A module whose tools would pass that is left out of the list. Lists that start while a module's document is being read share that one read. Array and object query values go to the module the way its document's `style` and `explode` say, as OpenAPI 3.1 writes them. With neither set (`style: form`, `explode: true`), each array item goes as its own `name=value` and each object field as its own `field=value`. With `explode: false`, `form` sends `name=a,b` for an array and `name=k1,v1,k2,v2` for an object. `spaceDelimited` sends `name=a%20b` and `name=k1%20v1%20k2%20v2`; `pipeDelimited` sends `name=a%7Cb` and `name=k1%7Cv1%7Ck2%7Cv2`. Both take `explode: false` unless the document says otherwise. With `explode: true`, `spaceDelimited` and `pipeDelimited` send arrays and objects the way `form` does, one `name=value` per item and one `field=value` per object field, since no separator is used. `deepObject` sends an object as `name[k1]=v1&name[k2]=v2`, whatever `explode` says; an array sent to a `deepObject` parameter is refused before the module. An object's fields always go in sorted order, and a plain string, number or boolean goes as `name=value` in every style. Every space in a query value goes as `%20`. A query parameter the document declares with `content` of `application/json`, or another type ending in `+json`, lists that schema. Its value goes as one query value holding the value's compact JSON, with numbers as written. A JSON `null` goes as `null`, so a required one may be null; only leaving it out is refused. An operation with a query parameter whose `content` is another type, or more than one type, isn't listed. A form body's fields go the way the document's `encoding` for that field says: with none, or `style: form` and `explode: true`, each array item goes as its own `name=value` and each property of an object field goes as its own `property=value`; with `explode: false`, an array's items, or an object's properties and values in turn, go as one comma-joined value, and a call whose item holds a comma is refused, because the module couldn't tell it from two items. A call whose object property would send the same name as another field, such as a `note` property beside a `note` field, is refused before the module, because the module would read them as one value. An operation whose form `encoding` gives another `style`, a `contentType`, `headers` or `allowReserved: true` isn't listed. A path value is one string, number or boolean, sent as it is. An operation with a path value the document sends another way than style `simple`, or whose schema may be an array or an object, isn't listed. A path value can't hold `/`, `\`, `?` or `#`, or be `.` or `..`, because the module would get a different route. An operation that takes an `Idempotency-Key` header also takes `idempotency_key`, which the core passes to the module; an `Idempotency-Key` header on your `/mcp` request goes along too, for those operations only. When the module's document marks that header required, `idempotency_key` is listed under `required`, and a call that sends no key, as the argument or the header, is refused before the module hears anything. A blank or whitespace-only key counts as no key. An operation that declares the conditional headers `If-Match` or `If-Unmodified-Since`, or, on an operation that isn't a `GET`, `If-None-Match` or `If-Modified-Since`, takes them in a `headers` object, listed under `required` when the module's document marks one required. A header value is trimmed of spaces before it is checked or sent, as HTTP trims it, so a blank or whitespace-only value counts as no header: it isn't sent, and a required one such as `If-Match` is missing and refused before the module hears anything. No other header goes to the module this way: a header the operation doesn't take, or a value with a line break or other control character, is refused before the module hears anything. An operation whose document marks another header required, which a call couldn't send, isn't listed; `Accept`, `Content-Type`, `Authorization` and `X-Togavsu-Context-Token` don't count, because the core sets them or OpenAPI ignores them. If the module's connection drops after it took the call, before or partway through its answer, the call answers `module_answer_cut_off` with `"outcome": "unknown"`: the work may or may not be done. That holds too when the core's transport sent the call again on a new connection, as it may for a call with an idempotency key, and the module then refused the connection or answered the second try with anything but success, such as a `412` once the first try changed the `ETag`, since the first try may have reached the module. Check before you repeat it, or repeat it with the same `idempotency_key`. A firm can also turn on `modules.tool_call_limit`; then a module call that runs past `modules.tool_call_seconds` (60 unless the firm changes it) gets the same `module_answer_cut_off` answer. It's off unless the firm turns it on. A module answer over 16 MiB answers `response_too_large`. For an operation that isn't a `GET`, that answer also says `"outcome": "unknown"`, because the module took the call and may have done the work. Numbers pass through as written, so a long id or amount reaches the module, and comes back, without rounding. The same goes for numbers in the module's document, such as an `enum` value or a `maximum`: `inputSchema` lists them as written, and `tool_revision` changes when one of them does. A module that doesn't send its document within `modules.tool_list_seconds` is left out of that list and that call, and read again next time.
