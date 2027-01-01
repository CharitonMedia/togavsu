# Connections

Pasu uses services outside Togavsu while it answers: CourtListener, OpenCase, PACER, any MCP server, and any web service with an OpenAPI 3 description in JSON.

- **Setting up:** Administrative > Connections (`web/static/connections.js`, `internal/core/pasu_connect.go`). An administrator adds a service, chooses its tools one by one or as a group, and says who may use it. Of a firm's own server nothing is on until then, and a tool that appears later or describes itself differently is off.
- **Speaking to a service:** `internal/pasuconnect`. MCP in both forms: each request by itself (2026-07-28), and a handshake first (2025-11-25 and earlier). Sign-in by OAuth with PKCE, with the service's own metadata, registration, the `resource` value and a check of `iss`. PACER through its own sign-in and case search; no dockets and no documents.
- **The network:** every request goes through `Wire`. An address is looked up once and only those peers are dialed. No redirects and no proxy. The internet needs https. An address on the firm's own network works when an administrator gave it, and may never turn into a public one, or the other way round. This machine, Togavsu's own containers and link-local addresses are refused.
- **Secrets:** sealed settings rows under `pasu.private.connect.`, as the other secrets are. No answer, log line, audit row or error holds a key. There is no migration.
- **In a chat:** the model writes a ```` ```lookup ```` block, so every model can do it, with or without tools of its own (`internal/core/pasu_chat_lookups.go`). Togavsu runs it, gives back the result inside a fence marked as untrusted, and asks again, up to six rounds.
- **Asking first:** a tool that can change something, one that costs money, and any use from a chat that can hold a client's information (the same test that decides which model may answer), unless the administrator allowed that connection. The card is an offer (`use_connection`). A yes starts the next reply, which marks the offer as started before it sends, so nothing goes out twice.
- **On record:** the steps stay in the chat. The newest 300 uses of a connection, with their words, are in its own sealed row for administrators. The audit log holds changes to connections, without addresses or keys.
- **Privacy summaries:** `Cards()` holds them, with the policy's address, its own date and the day it was read. They say where a policy is silent, and never that a firm may use the service. Read them again when a policy changes, and change `ReadOn` with it.

Not in this version: regular jobs of bots don't use connections, each firm has one account at a service, and OpenAPI descriptions in YAML aren't read.

Tests: `internal/pasuconnect`, `TestPGPasuConnections` (core), and `TestConnectionsInBrowser` with `qc/connections.mjs`. `internal/testkit/connections.go` plays all of the services. The real CourtListener, OpenCase and PACER need an account, so nobody has tried them through Togavsu yet.
