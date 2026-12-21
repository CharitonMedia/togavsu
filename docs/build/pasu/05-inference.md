# PASU-05: Shared inference connections and admin model records

Status: implemented candidate under integration; exact hosted product acceptance pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-01; PASU-02 settings contract

## Scope
Expand existing Doc-Tender/core router and AI settings; named multi-instance connections, supported native provider login where verified, API keys and local/custom endpoints. Approved model discovery and account status, secret isolation, per-route admin privacy badges and evidence, no-training vs ZDR vs local vs unverified; fail closed before dispatch and fallback for restricted data. Existing AI callers use shared gateway. Direct API/local first; evaluate provider-native CLI/SDK sign-in with permitted use, isolated account/tool scope. No Tattletail automation or assumed subscription entitlement.


Every bot stage context load and dispatch must use the existing authorization and approved-route policy. A checkpoint may resume with another explicitly permitted model; recheck current scope/classification, privacy and tool grants on resume, with actual route receipts. Limit context to stage inputs/references; no bypass via an external ICM script, RAG or unapproved fallback.

## Setup workflow

Use the same separation as the OpenMausBot and T3 Code provider flows: add a named
provider connection once, get the model IDs the connection reports, and use that
list for model selection. In Pasu, the desktop admin board manages the firm's
approved models and the contract record for each model. Chat and Bots pick from
that list; a picker refresh on open is not a policy or record edit. Model discovery
reads only the connection's model list, without a prompt. The final local
authorization and credential reads use one database transaction that ends before
provider I/O. No general firm data-handling policy editor is in this delivery.

The model record describes the provider terms on file, not settings Pasu changes
at the provider. Only an explicit admin action changes the record, normally at
setup or when the contract changes. The firm event log attributes that action and
keeps old/new nonsecret record fields; never log keys or contract text.

## Acceptance criteria
Fake providers and approved synthetic route: multiple connections, status, cancellation, redacted logs, denied route/fallback, evidence expiry, admin authorization, no regressions in Doc-Tender/module AI routing. Do not mark unverified providers ZDR.


Synthetic two-model resume and route denial test: approved route succeeds using validated checkpoint, unknown or revoked route fails closed, receipts identify actual model, no content/secrets in metadata logs.

## Implementation boundary and evidence

- New Pasu callers share `App.callPasuInference`: each explicit primary or fallback attempt checks the current authenticated scope and grant supplied by its owning service, exact named route and its evidence, then prepares credentials against the same accepted policy revision. The one-shot transport establishes the vetted TCP / standard TLS connection, commits a content-free audit intent, and rechecks scope, evidence, and credentials on that same connection before writing request bytes. Hosted fake cases check no outbound call for denied or revoked routes and record the actual route used. The owning PASU-06/07 callers will take effect/state audit and checkpoint ownership. A Local private marker requires the explicit numeric private/loopback route; public HTTPS-compatible endpoints cannot use that marker regardless of their provider label. A timeout after a completed or possibly partial HTTP write is terminal: it is not proof the provider discarded the document or did not charge, and Pasu will not silently send the document to another provider. Only confirmed pre-write provider failure or an explicit retryable response can enter separately authorized fallback. The gateway persists a content-free outcome outside the caller’s transaction and distinguishes a completed request write from a transport failure with uncertain delivery. It records accepted replies in the existing AI call history. Fallback admin history preserves the distinct primary and selected route counters and estimated costs; aggregate values are unknown if an applicable attempt did not report usage or lacked configured pricing. Reported zero stays zero. Invalid counts or explicitly mismatched provider models cannot become successful billable records. No parallel invoice/usage ledger or database migration is introduced.
- Legacy Doc Tender, category and module AI configuration and automatic fallback paths are unchanged. The Pasu gateway reuses the existing text/vision wire formats without invoking legacy route selection, health fallback or module access. This is not a migration or claim of one universal runtime for existing installations. Existing module AI hosted regressions and a concurrent Pasu registry/legacy Doc Tender synthetic fixture are kept.
- Settings rows are reserved implementation state outside the generic settings API catalog, use the existing native field-key sealer, and are updated with optimistic registry revisions under the native transaction lock. Audit records the actor and sanitized connection/route approval deltas; it excludes endpoint URLs, account IDs, local evidence references and credentials. The shared idempotency cache stores only the committed revision; replay can rehydrate that current revision but does not disclose a superseded configuration. Separate named credential rows are bound to a connection revision and removed on disconnect or rotation. The existing backup field-key checker recognizes sealed rows; strict restore with Pasu-specific rows and a wrong-key negative remains to be confirmed during integrated acceptance.
- The admin AI tab provides explicit connect/save, model discovery/check, privacy-evidence attestation, route approval/revoke and disconnect on desktop. At the phone breakpoint, the tab shows read-only status and approvals, with a Manage on desktop note. This layout does not change API permissions or the separate Chat and Bots pickers. Discovery uses no prompt, does not grant permission or change a marker, and never runs merely from opening the page. It serializes same-process checks without holding a database connection across network I/O; keyed results replay only while the connection revision remains active. Implemented providers are the existing OpenAI and Anthropic API formats and approved OpenAI-compatible public/private endpoints. No provider-native login, token extraction, subscription entitlement, automatic privacy verification, or public gateway-vendor certificate is implemented.
- A resume validates the exact scoped checkpoint and pinned inputs through the owning service, then independently verifies the new route; the synthetic hosted fixture covers an alternate model, changed inputs, and revoked access. Single-dispatch transport performs the last route/credential and scope authorization immediately before handing the request to transport, blocks redirects and implicit proxy use, validates all discovered public peers before connecting, dials only those vetted IPs, uses ordinary HTTPS verification, and keeps local explicitly configured numeric private addresses separate. No provider error-body or credentials are returned. Synthetic tests use fake servers; no live provider or production activity is authorized by this PR.

## Validation

Go formatting and Git whitespace checks; static JavaScript and Python parse. Go/Postgres suites, exact REST/OpenAPI/MCP, mounted UI/console, backup/restore, independent review and approved end-to-end gate evidence must be recorded before marking ready. Confirm task/window versions and preserve accepted base settings. Do not merge a planning-only or partially verified candidate.
