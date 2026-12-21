# PASU-05: Shared inference connections and admin model records

Status: implemented candidate under integration; exact hosted product acceptance pending.

Target: build/pasu in Togavsu core.

## Dependencies
PASU-01; PASU-02 settings contract

## Scope
Expand existing Doc-Tender/core router and AI settings; named multi-instance connections, supported native provider login where verified, API keys and local/custom endpoints. Approved model discovery and account status, secret isolation, per-route admin privacy badges and evidence, no-training vs ZDR vs local vs unverified; fail closed before dispatch and fallback for restricted data. Existing AI callers use shared gateway. Direct API/local first; evaluate provider-native CLI/SDK sign-in with permitted use, isolated account/tool scope. No Tattletail automation or assumed subscription entitlement.


Every bot stage context load and dispatch must use the existing authorization and approved-route policy. A checkpoint may resume with another explicitly permitted model; recheck current scope/classification, privacy and tool grants on resume, with actual route receipts. Limit context to stage inputs/references; no bypass via an external ICM script, RAG or unapproved fallback.

## Firm-hosted provider setup and model selection

One Pasu server owns connection records, credentials, provider status and the
firm's approved model inventory. Desktop browsers administer this shared
setup; staff do not install or authenticate providers on their workstations.
A private model server on the firm's network is an endpoint the Pasu host
connects to, not the browser's localhost.

On the desktop admin board: choose the provider type, give the connection a
display name and stable identity, then show only that provider's setup needs.
A private local endpoint takes an address and only needs a key if the endpoint
requires one. An API provider uses its write-only key. An approved native
adapter uses the provider's sign-in on the Pasu host, never extracted browser
credentials. Show the next useful action and a clear Ready or Needs setup
state. Document unsupported native adapters as unsupported rather than
inventing account support or quietly choosing paid API access. Support native
adapters only where verified and permitted; don't copy upstream installers or
add an unrequested auth integration in this pass.

The server catalogs selectable models by connection ID, connection revision
and provider model ID. Keep discovery, administrator approvals and a chat or
bot's current selection separate. The catalog path is metadata only and
publishes no keys, raw provider replies, or matter content. The picker starts
with the last known catalog and refreshes availability once on open, without
periodic polling. Coalesce duplicate requests for the same connection revision
and discard results for an old revision. A transient catalog error is not
confirmation that a model disappeared. Retain a saved model that is now known
unavailable, label it clearly, and do not send a turn on it. On send, validate
the chosen connection and model against current local authorization, approvals
and availability. Keep the draft on rejection; never silently switch, probe
every provider on Send, or make a billable test call to populate the picker.

Finish local authorization and credential reads in a short transaction, with
the current surface checked after any wait for scope authorization. Do not
start provider I/O inside a caller-owned database transaction; commit owning
state first, then start the turn. Do not keep a database connection or registry
lock while waiting on a provider. A model's contract record describes the
terms on file, not settings changed at the provider or a general firm policy.
Only explicit admin edits can change that record. The existing append-only
firm event log records the actor and old/new nonsecret terms. Checking models
or a sign-in status never changes the contract record or approves a model.

**Responsibility:** PASU-05 owns server-side setup, model inventory and access
checks. The existing PASU-06 and PASU-07 PRs consume that service for the Chat
prompt and bot-header pickers; do not add their UI or a firm policy editor to
this PR. Preserve legacy Doc Tender/module routing, no main merge or deploy
in this draft, and verify through the existing hosted synthetic checks.

**Implementation references (pinned):**

- OpenMausBot: [cached versus live model refresh and selection](https://github.com/milind-soni/OpenMausBot/blob/a227aaf37b518e173c0a81a146ed89b6ae01c901/src/components/ModelPicker.tsx#L326-L354) and [provider-instance setup and authentication](https://github.com/milind-soni/OpenMausBot/blob/a227aaf37b518e173c0a81a146ed89b6ae01c901/server/routes/instances.ts#L491-L529). Use its server ownership and provider-specific next-action pattern.
- T3 Code: [provider setup flow](https://github.com/pingdotgg/t3code/blob/adc4877315ccc6fa61d583e9e1b9775843a85ef9/apps/web/src/components/settings/AddProviderInstanceDialog.tsx), [catalog-only picker refresh](https://github.com/pingdotgg/t3code/blob/adc4877315ccc6fa61d583e9e1b9775843a85ef9/apps/web/src/components/chat/ProviderModelPicker.tsx#L145-L161), [selection identity](https://github.com/pingdotgg/t3code/blob/adc4877315ccc6fa61d583e9e1b9775843a85ef9/packages/contracts/src/modelSelection.ts#L8-L13), and [exact selection sent with the turn](https://github.com/pingdotgg/t3code/blob/adc4877315ccc6fa61d583e9e1b9775843a85ef9/apps/web/src/components/chat/useComposerSend.ts#L1726-L1750). Borrow these patterns, not a workstation-local deployment or unrelated features.

## Acceptance criteria
Fake providers and approved synthetic route: multiple connections, status, cancellation, redacted logs, denied route/fallback, evidence expiry, admin authorization, no regressions in Doc-Tender/module AI routing. Do not mark unverified providers ZDR.


Synthetic two-model resume and route denial test: approved route succeeds using validated checkpoint, unknown or revoked route fails closed, receipts identify actual model, no content/secrets in metadata logs.

## Implementation boundary and evidence

- New Pasu callers share `App.callPasuInference`: each explicit primary or fallback attempt checks the current authenticated scope and grant supplied by its owning service, exact named route and its evidence, then prepares credentials against the same accepted policy revision. The one-shot transport establishes the vetted TCP / standard TLS connection, commits a content-free audit intent, and rechecks scope, evidence, and credentials on that same connection before writing request bytes. Hosted fake cases check no outbound call for denied or revoked routes and record the actual route used. The owning PASU-06/07 callers will take effect/state audit and checkpoint ownership. Every Pasu model endpoint requires verified HTTPS, including local discovery and inference. A Local private marker requires an explicit private IP or an existing Tailscale HTTPS node name that resolves only to vetted tailnet addresses. The normal server trust store validates the certificate; Pasu creates no proxy, certificate, or insecure exception. Public HTTPS-compatible endpoints cannot use the Local marker regardless of their provider label. A timeout after a completed or possibly partial HTTP write is terminal: it is not proof the provider discarded the document or did not charge, and Pasu will not silently send the document to another provider. Only confirmed pre-write provider failure or an explicit retryable response can enter separately authorized fallback. The gateway persists a content-free outcome outside the caller’s transaction and distinguishes a completed request write from a transport failure with uncertain delivery. It records accepted replies in the existing AI call history. Fallback admin history preserves the distinct primary and selected route counters and estimated costs; aggregate values are unknown if an applicable attempt did not report usage or lacked configured pricing. Reported zero stays zero. Invalid counts or explicitly mismatched provider models cannot become successful billable records. No parallel invoice/usage ledger or database migration is introduced.
- Legacy Doc Tender, category and module AI configuration and automatic fallback paths are unchanged. The Pasu gateway reuses the existing text/vision wire formats without invoking legacy route selection, health fallback or module access. This is not a migration or claim of one universal runtime for existing installations. Existing module AI hosted regressions and a concurrent Pasu registry/legacy Doc Tender synthetic fixture are kept.
- Settings rows are reserved implementation state outside the generic settings API catalog, use the existing native field-key sealer, and are updated with optimistic registry revisions under the native transaction lock. Audit records the actor and sanitized connection/route approval deltas; it excludes endpoint URLs, account IDs, local evidence references and credentials. The shared idempotency cache stores only the committed revision; replay can rehydrate that current revision but does not disclose a superseded configuration. Separate named credential rows are bound to a connection revision and removed on disconnect or rotation. The existing backup field-key checker recognizes sealed rows; strict restore with Pasu-specific rows and a wrong-key negative remains to be confirmed during integrated acceptance.
- The admin AI tab provides explicit connect/save, model discovery/check, privacy-evidence attestation, route approval/revoke and disconnect on desktop. At the phone breakpoint, the tab shows read-only status and approvals, with a Manage on desktop note. This layout does not change API permissions or the separate Chat and Bots pickers. Discovery uses no prompt, does not grant permission or change a marker, and never runs merely from opening the page. It serializes same-process checks without holding a database connection across network I/O; keyed results replay only while the connection revision remains active. Implemented providers are the existing OpenAI and Anthropic API formats and approved OpenAI-compatible public/private endpoints. No provider-native login, token extraction, subscription entitlement, automatic privacy verification, or public gateway-vendor certificate is implemented.
- A resume validates the exact scoped checkpoint and pinned inputs through the owning service, then independently verifies the new route; the synthetic hosted fixture covers an alternate model, changed inputs, and revoked access. Single-dispatch transport performs the last route/credential and scope authorization immediately before handing the request to transport, blocks redirects and implicit proxy use, validates all discovered public peers before connecting, dials only those vetted IPs, uses ordinary HTTPS verification, and keeps explicit private-address and Tailscale HTTPS local connections separate. No provider error-body or credentials are returned. Synthetic tests use fake servers; no live provider or production activity is authorized by this PR.

## Validation

Go formatting and Git whitespace checks; static JavaScript and Python parse. Go/Postgres suites, exact REST/OpenAPI/MCP, mounted UI/console, backup/restore, independent review and approved end-to-end gate evidence must be recorded before marking ready. Confirm task/window versions and preserve accepted base settings. Do not merge a planning-only or partially verified candidate.

Installer handoff: [Pasu HTTPS setup for one computer or a small office](../../release/PASU-HTTPS.md) includes local and hosted paths, certificate checks, and an IT-assistant prompt. Model connections stay optional and are configured after the firm installation.
