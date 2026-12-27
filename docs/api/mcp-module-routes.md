# Module MCP route contract

This is the shared discovery and invocation contract for module tools on `POST /mcp`. Downstream repairs D02–D04 and F08 consume it. Counts of tools or reads are not part of the contract.

## Catalogs

Compare catalogs only on the same build, the same role, the same credential kind, and the same enabled modules.

- A signed-in person sees every mounted core tool, plus every module tool that person can run.
- A person's API token sees mounted core tools. Two core tools with `module_delegation: none` (`listPasuNoticeHistory`, `getPasuNoticeHistory`) appear only when the token holds their scopes. Module tools appear only when the token holds `modules:read`.
- A module token and a public page step see no module tools.
- `tools/list` does not invent tools from a hard-coded inventory. Core tools come from `api/openapi/v1/mcp-tools.json` and the routes this install serves. Module tools come from each enabled module's `/m/{module}/api/openapi.json`.

A catalog difference that remains after those matches is a defect. A catalog difference that comes from role, credential kind, or enabled modules is expected.

## Discovery

The core reads `/m/{module}/api/openapi.json` with no viewer session. An operation becomes the tool `{module}__{operationId}` when it has an `operationId` and takes the context token (`X-Togavsu-Context-Token`). Webhooks, device routes, file-upload-only forms, and `/api/openapi.json` itself are not tools.

The public module kit can serve that document from the same route table the module runs: `modulekit.NewAPI(moduleID)`, `Handle`, `HandleJSON`, and `Handler`. The generated document is OpenAPI 3.1 with an `info` object (`title`, `version`). `GET /api/openapi.json` is reserved for that discovery document. POST, PUT and PATCH operations declare a JSON `requestBody` so discovery and MCP invocation agree. A module that still serves its own document must list only routes it actually serves, and must declare `requestBody` on write operations.

## Invocation

A listed module tool is called as `/m/{module}` plus the OpenAPI path, with a context token the core issued for the caller. The call carries `tool_revision` from `tools/list`.

Outcomes:

| Outcome | How it appears |
| --- | --- |
| Successful read | HTTP 2xx from the module, `isError` false |
| Missing record | Module JSON `not_found`, or a mounted handler's `http.NotFound` (`404 page not found`). `/mcp` reports `not_found` |
| Missing prerequisite | Structured refusal before or from the module: `forbidden`, `unauthenticated`, `scope_denied`, `module_updated`, `marketplace_unconfigured`, validation, or a required argument refused by `/mcp` |
| Unsupported operation | JSON-RPC `unknown tool` when the name is not listed; JSON `code: unsupported_operation` when a listed name reaches a route the module does not serve |
| Unmatched core `/api/` route | HTTP 404 problem+json `not_found` (`operation not found`) |
| Wrong method on a mounted path | HTTP 405 with an `Allow` header |

The routing-miss signal is JSON whose `code` is `unsupported_operation`. The module kit emits that body only when no registered handler matched the path. A matched handler that calls `http.NotFound` is a missing record: `/mcp` reports `not_found`, not `unsupported_operation`. A mounted path requested with the wrong method keeps HTTP 405 and its `Allow` header.

## Ownership left for later repairs

- D02–D04 own remaining per-module route mismatches: operations a shipping module lists and does not serve, or serves under another path. This repair does not rename those module operations.
- F08 owns pagination and response-shape contracts on successful reads.
- The original master-report names for the 31 bare 404 reads are not in this repository. Recheck those names on the same fixtures D02–D04 use, with this contract: listed and served succeeds or returns a structured record error; listed and unserved is `unsupported_operation`; a missing prerequisite stays distinguishable from both.
