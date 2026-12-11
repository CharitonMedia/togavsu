# Module contracts brokered by the core

A contract lets one module call another through the core. The admin approves the link between consumer and provider. Calls use module bearer scopes, the module API limits, and signed delivery, all described in [the module API](../api/modules.md).

A consumer reaches a provider only through the core and doesn't learn its address. `X-Togavsu-Sender` and its separate v2 signature bind the caller's module id; any identity inside the payload is untrusted.

Every provider must:

- Verify the timestamped v1 signature and the sender-bound v2 signature.
- Check the contract and operation headers.
- Deduplicate effects in durable storage.

## `processor.payment.v1`

This contract authorizes a card payment into the operating account for paid intake, before any core matter exists.

Setup:

- The consumer declares `consumes: processor.payment.v1` and requests `contracts:call` and `payments:write`.
- The provider declares `payment_processor` with `operating` and subscribes to `payment.processor_authorized`. It requests `contracts:provide` and `payments:write`, and it provides both `authorize` and `recover`.
- The admin approves those scopes and links the two modules.
- The consumer's current bearer token must also hold both of its scopes. Install approvals don't stand in for them.

### Authorize

Call `POST /api/v1/modules/contracts/processor.payment.v1/authorize` (on MCP: `callModuleContract`, path `contract: processor.payment.v1`, `operation: authorize`) with exactly:

```json
{"intent_id":"synthetic-intake-1","amount_cents":2500,"destination":"operating","payment_token":"synthetic-hosted-field-placeholder"}
```

- `intent_id` is an id the consumer makes and keeps: 1 to 200 characters, starting with a letter or digit, using only letters, digits, `.`, `_`, `:`, and `-`. Use one id for the whole paid intake attempt and every retry.
- `amount_cents` is a positive integer.
- `destination` is exactly `operating`. Trust payments before a matter exists aren't available.
- `payment_token` is an opaque token from the processor's hosted card fields. Never send card data to the core or to a module.

The provider answers HTTP 200 for a final result, or 202 for pending, with exactly these fields (`reference_number` and `decline_code` only when they apply):

```json
{"intent_id":"synthetic-intake-1","status":"approved","amount_cents":2500,"destination":"operating","reference_number":"synthetic-approval-1"}
```

The result must echo the intent, amount, and destination. `status` is one of:

| `status` | Rules | What the consumer does |
| --- | --- | --- |
| `approved` | Needs a nonempty `reference_number` of at most 200 characters, and no decline code. | The only status that lets paid intake go on to write records. |
| `declined` | No reference. May have a `decline_code` that follows the `intent_id` character and length rules. | Creates no intake matter, parties, or payment. |
| `pending` | Neither field. | Waits and recovers. It must not continue the paid intake writes. |

Unknown fields and results that don't match the request fail closed. The broker itself writes no core matter, contact, payment, or trust entry on any of these paths. Background receipts and broker calls record the module in the audit log with source `service`.

### Recover

Recover through the same URL with operation `recover` and exactly:

```json
{"intent_id":"synthetic-intake-1"}
```

The result has the same shape. An intent the core doesn't know is `not_found`.

### How the core keeps one charge per intent

On the first authorize, the core durably saves the consumer, the provider, a digest of the request, the amount, and the destination before it calls the provider. It never stores the hosted payment token. A unique saved claim lets only one first authorization through, across every core process. A repeat that arrives while that request is still running may get pending; recover it.

- A changed authorize body is `idempotency_conflict`, whatever `Idempotency-Key` says. That header doesn't define which payment this is.
- These two operations skip the generic HTTP response cache, even with that header. The header's 200-character limit still applies.
- Every retry checks the current bearer's scopes, the module approvals, and the provider link, then reads the latest saved receipt. A retry after recovery returns the approval. It can't replay an earlier pending answer, or an answer authorized before a scope or link was revoked.
- Every other contract keeps its usual HTTP idempotency behavior.

Approved and declined receipts never expire. A repeat of the intent replays the saved receipt with no provider request and can't charge twice. A late pending recovery can't overwrite a final approval or decline, and a token rotation leaves the consumer the same module.

A retry of an unclear or pending authorization calls only the provider's `recover`, never `authorize` again. A provider error or 404 leaves the intent pending. Recovering an approval has to work after a lost HTTP response and before the consumer has made any core record.

An existing intent can't move to a different provider. Unlinking, disabling, revoking a required approval, or removing a declared operation blocks future calls, cached recovery included.

### What a processor module must do

The core doesn't supply a processor. A processor module must provide:

1. `authorize` and `recover` on its declared paths. It checks the real core signatures and keys its saved intent state to the verified sender plus `intent_id`, never to a consumer id the caller claims.
2. A processor-hosted card field flow and a charge adapter for the outside processor. It deduplicates authorization in durable storage and fixes the amount and destination before any money moves. One consumer's id can't replay another consumer's charge.
3. A saved record of each approval, decline, or pending result and its reference, readable after a lost response, a restart, or a retry. `recover` reads that record and reports a completed approval as `approved`. For a pending or unknown outcome it asks the outside processor; it doesn't start a charge or ask intake for a new one.
4. The exact response schema above. No card data, hosted tokens, credentials, provider addresses, or unrelated records go in responses or logs.
5. Support for the consumer recording the stored approval through the core `record` operation below. That operation never calls the provider.

The paid intake consumer must save its intent id and its progress after approval. It creates core records only after approval, and it recovers or retries record creation with stable core `Idempotency-Key` values. If a card was charged but nothing is recorded yet, it keeps that result and shows it; it never asks for payment again.

Module service principals get no general payment writes from this contract. Other `createMatter` callers go through the normal route untouched.

### Record the approved receipt

After approval, the consumer creates its matter or contact, then calls `POST /api/v1/modules/contracts/processor.payment.v1/record` (on MCP: `callModuleContract`, contract `processor.payment.v1`, operation `record`) with:

```json
{"intent_id":"synthetic-intake-1","matter_id":"019b6968-4600-7001-8000-000000000001","contact_id":"019b6968-4600-7001-8000-000000000002"}
```

`intent_id` and `contact_id` are required. `matter_id` is optional:

- With a `matter_id`, the matter must have been created by this consumer after approval, and the contact must be a party on it.
- Without one, the contact must have been created by this consumer after approval.

A receipt with no stored approval time uses the time of its approval audit entry. A receipt with neither fails closed.

The current consumer bearer needs `payments:write` as well as `contracts:call`, and both modules need their current approvals and link. This is a service operation; it takes no viewer or context token. Only this consumer's own stored, approved operating receipt allows the call.

- A pending or declined receipt is a conflict.
- An unknown intent, or another module's, is `not_found`.
- Amount, destination, provider, reference, status, and hosted tokens can't be sent in this request. Unknown fields fail.
- Recording into trust isn't available.

HTTP 200 returns the normal `Payment`. The core takes everything from the stored receipt: its amount, the operating destination, the provider as `source`, the reference, method `card`, and status `completed`. A payment with only a contact has a null `matter_id`.

One transaction commits the binding, the payment, the core row, a separate append-only `binding` audit entry naming the intent, payment, matter, and contact IDs, and the normal `payment.created` and `payment.completed` events. The actor is the consumer module, with source `service`. A row lock keeps two core processes from recording at once.

A repeat or recovery returns the same payment, with no provider request and no charge. A changed target is a conflict. The live link and scopes, and whether the matter and contact are visible, are checked again even on a repeat.

### Typed helpers and test fixtures

`modulekit.ProcessorPaymentRecord` and the public `modulekit.ID` support typed callers. In coretest, `c.RecordProcessorPayment(consumerID, request)` runs the real operation. `c.PushContractEvent(providerID, modulekit.BindingContractEvent{…})` pushes the binding envelope through the real queue, and consumer handlers read it with `coretest.ReadDelivery`.

`coretest.NewProcessor()` is a predictable in-process provider for module tests. Register `c.Serve(id, processor.Handler)`, install the manifest, and approve its link.

- `DeclineNext("card_declined")` scripts a decline with no charge.
- `LoseNextApprovalResponse()` records an approval and answers HTTP 503. The consumer has to recover.
- `Calls()` returns the verified operation, consumer, and intent of each call, without tokens.
- `Charges()` counts new approvals.

The helper checks the real broker signatures and uses no outside service. Its provider state lives in memory and is test data only; it doesn't replace the durable idempotency a production processor needs.

## Contract events

Every contract event is `{"contract": "<name>", "event": "<type>", "event_id": "<uuid>", "occurred_at": "<RFC 3339>", "data": {...}}`. `event_id` is unique, and consumers dedupe on it permanently. A provider pushes a contract event through the core the same way core events are delivered, and the consumer's events endpoint receives it.

The envelope is the same for every contract. The manifests name the contract: the provider lists it under `provides` and the consumer under `consumes`, for example `documents.generate.v1`. Links follow the [module service contract](../api/modules.md#module-service-contracts) rules, including one provider per contract unless every linked provider declares `many: true`. The documents, email, client-portal, quickbooks, and lawpay-docuseal manifests declare no `provides` or `consumes`.

A provider of `documents.generate.v1` posts this to `POST /api/v1/modules/contracts/documents.generate.v1/events`:

```json
{"contract":"documents.generate.v1","event":"document.generated","event_id":"d210ad4a-3c92-4ed1-9684-8fb164155760","occurred_at":"2026-11-20T12:00:00Z","data":{"run_id":"d210ad4a-3c92-4ed1-9684-8fb164155761","matter_id":"d210ad4a-3c92-4ed1-9684-8fb164155762","template_id":"d210ad4a-3c92-4ed1-9684-8fb164155763","file_ids":["d210ad4a-3c92-4ed1-9684-8fb164155764"]}}
```

What the core checks:

- The provider has its own approved `contracts:provide` bearer and a matching `provides` declaration in its manifest.
- Body `contract` equals the contract in the route.
- `event` is a nonempty type outside every core event namespace. That includes `file.*`, `matter.*`, `contact.*`, `calendar.*`, `calendar_event.*`, `payment.*`, `session.*`, `custom_field.*`, `conflict.*`, `county.*`, `practice_area.*`, `referral_source.*`, and every namespace in the shared published `x-togavsu-core-events` registry.
- `event_id` is a UUID, `occurred_at` is RFC 3339, and `data` is a JSON object.
- Unknown outer fields fail. Duplicate top-level JSON keys answer 400 before anything is forwarded.

`data` belongs to the contract. It grants no access to core records.

Delivery:

- Every enabled consumer that declares the contract, holds an approved `contracts:call`, and is linked to this provider by the admin gets the envelope's original fields and values unchanged, with no core envelope around it.
- The usual durable signed retries apply. Dedupe is permanent per recipient and event id, in a `contract:` queue namespace kept apart from core event UUIDs. A core event and a contract event with the same wire id are both delivered.
- A replay inserts no rows and is audited as `consumers=0`. Forwarded wire ids don't change. The first accepted id keeps its original sender and payload across providers and contracts.
- `X-Togavsu-Sender` is the authenticated provider that pushed the event, saved in the queue. The v1 and sender-bound v2 signatures are the same as on every other delivery.
- Unlinking stops new pushes to that consumer. Retries already queued keep their original sender and body.

Check each delivery with `modulekit.VerifyWebhookSender` or `coretest.ReadDelivery`, then dedupe in durable storage.

### Targeted envelope

This envelope is also accepted and delivered unchanged:

```json
{"id":"synthetic-event-1","contract":"documents.generate.v1","consumer_id":"synthetic-consumer","occurred_at":"2026-11-20T12:00:00Z","action":"document.generated","payload":{"request_id":"synthetic-request-1","file_id":"synthetic-file-id"}}
```

`id`, `contract`, `consumer_id`, `occurred_at`, and `action` are required. `payload` is any JSON. It goes only to the named consumer, and that consumer has to be enabled, approved, and linked.

Actions keep their prefix rule: `<contract>.…`, with `document.generated` allowed only for `documents.generate.v1`. Actions also stay outside every core event namespace, even when the contract prefix matches. Dedupe is per recipient and `id`.

The two formats can't be mixed. Neither one uses a top-level `type`.

### Payment events and timeline appends

Contact-only payment and refund events follow the parent payment's contact walls on reads and on delivery.

Ordinary timeline appends under shared roots are classified by `record_type`. Every money and books entry follows the read rule of its own record's page, decided in one place in the core: `payment` and `processor_initialization` (`getPayment`), `payment_refund` (`listPaymentRefunds`), `payment_plan` (`getPaymentPlan`), `payment_plan_occurrence` (`listPaymentPlanOccurrences`), `invoice` (`getInvoice`), `expense` (`getExpense`), `time_entry` (`getTimeEntry`), `timer` (`getTimer`), `fee_agreement` (`getFeeAgreement`), `trust_entry` (`getTrustEntry`), `trust_replenishment` (`getTrustReplenishment`), and the other trust events by action: `trust.flag_*` (`getTrustFlag`), `trust.reconcil*` (`getTrustReconciliation`), `trust_account.*` (`getTrustAccount`), `trust.matched` and `trust.unmatched` (`getTrustMatch`), `trust.statement_imported` (`listUnmatchedTrustEntries`), and any other trust action (`listTrustEntry`). A match or statement import event has no matter, so it follows its account's bank reconciliation read: a reader outside the wall of any matter with money in that account sees neither. A timer entry opens only for the timer's owner, as `getTimer` does. The check is the page's own: its scopes for a token, its roles, its module delegation (a module's own token reaches only service operations, and the money and books ones only as the books reader with `books:read`), and then the page's service read, which applies matter walls through access `Decide`. A record its store no longer holds, read with no reader, falls back to `Decide` on its matter; a record the reader merely can't open never does. The check never changes a record: a client's timeline doesn't mark a sent invoice viewed. On the matter timeline (`GET /api/v1/matters/{matter_id}/timeline` and `listMatterTimeline`), a reader who couldn't open the page still sees that something happened: the entry reads "Billing activity", with its time and actor and no action, amount or record id. A client sees no such entry. On Activities and event reads the entry is left out. CORE-41 webhook deliveries keep their own `payments:read` and payment read checks. An appended `payment.future_event` on a `fee_agreement` follows ordinary matter visibility on Activities and on REST and MCP event reads, and subscribed modules can still receive it. Exact core actions such as `payment.created` stay reserved; modules can't append them. Binding contract envelopes can't use core roots either.

## Calendar occupancy, video, and navigation

The module API covers these in more depth: [calendar occupancy](../api/modules.md#calendar-occupancy-and-busy), [linked navigation](../api/modules.md#linked-navigation), and the module-bound [frame form CSRF](../api/modules.md#frame-form-csrf) token.

### Occupancy

On REST `GET /api/v1/calendar-events?view=occupancy` and MCP `listCalendarEvent`, a service principal with approved `calendar:read` also gets walled events that have no active attendee user. A deactivated attendee doesn't count as assigned. Reactivating one hides the walled event again on the next read.

`view=busy` keeps its filter to the requested user's events and leaves out unassigned walled events; only service occupancy includes them.

Each interval is exactly `starts_at`, `ends_at`, and `all_day`, with no event id, title, matter, kind, attendee, video, or wall data. The usual date range and paging limits apply. All other service reads and user detail reads keep the walls.

### Video

Calendar events take an optional `video` object:

- `requested`: boolean, required on create, optional on PATCH.
- `provider`: null, or a module id in manifest syntax (2 to 42 lowercase slug characters).
- `host_user_id`: null, or a core user.
- `provider_meeting_id`: null, or an opaque string of at most 200 characters.

The join link goes in `location`. Create and update follow the normal calendar write rules.

On PATCH, leaving `video` out keeps it, `null` clears it, and an object merges only the fields it sends, even under concurrent updates. Setting a field to null clears it; a null `requested` resets to false. A new or changed host must be active. A deactivated host that isn't being changed may stay.

Bad video fields, including a malformed or missing host or a newly assigned inactive one, answer `validation` naming the field, like any other calendar field. Calendar event deliveries to modules carry a record reference, not `video`; a module reads `video` with the event's other fields through `getCalendarEvent`.

### Navigation between modules

A module frame may open another enabled module's declared staff tab only when an admin-approved contract link connects the two, in either direction. The server resolves each request live. It passes only the query and message params the target declares in `tabs[].params`. A matter tab also gets `matter_id`, but only after checking that the viewer may read that matter.

Unlinked or disabled modules, client tabs, and every other cross-module surface are refused. [Linked navigation](../api/modules.md#linked-navigation) has the message and the bridge route.

Typed callers and tests against a real core can use the public `modulekit.CalendarVideo`, `CalendarVideoPatch`, `CalendarOccupancyBlock`, and `CalendarBusyBlock` types and `c.CalendarOccupancy`.
