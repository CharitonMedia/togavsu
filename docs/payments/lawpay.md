# Built-in LawPay: PMS flow and integration contract

The owner's December 2026 decision makes the Nolan PMS flow the contract for built-in LawPay, with the approved Payments settings, webhook token and missed-charge email in core PRD sections 8.7 and 8.23. The historical LawPay portions of the combined LawPay/DocuSeal module plan are superseded; DocuSeal remains a separate signing integration. Administrative > Payments selects built-in `lawpay` or an enabled processor module override. Keys, account identifiers and the admin-entered webhook token are runtime settings, stored sealed and redacted in settings, audit and API output. The Payments tab shows the full tokenized webhook URL for the admin to paste into LawPay; Togavsu never generates the token.

## PMS files to Togavsu code

Reference paths are relative to the read-only PMS reference copy; they are not dependencies of this repository.

| PMS source | Togavsu implementation |
| --- | --- |
| `lib/lawpay.ts` | `internal/lawpay/adapters/lawpay.go`: Basic authentication, integer-cent charge/refund requests, transaction reads and provider errors; account selection in `internal/billing/lawpay.go` |
| `lib/portal/pay-session.ts` | `PaySession`, signing and verification in `internal/billing/lawpay.go`, using the existing application signing key |
| `app/api/portal/pay/init/route.ts` | `InitPortalPay` in `internal/billing/lawpay.go`; signed client/matter/trust-deposit session |
| `app/api/portal/pay/route.ts` | `PortalPay` and `recordChargedPayment`; synchronous trust charge and atomic payment/ledger writes |
| `app/api/portal/pay/client-error/route.ts` | `LogPaymentClientError`; best-effort `payment_error_log` documents |
| `app/api/lawpay/webhook/route.ts` | `LawPayWebhook` in `internal/billing/lawpay.go`, URL-token-gated receiver in `internal/core/lawpay.go` |
| `components/portal/PaymentForm.tsx`, `PayDialog.tsx` | Shared blank card/CVV Hosted Fields, billing inputs, div dialog and token submission in `internal/core/lawpay_pages.go` |
| `components/portal/PayDialogContext.tsx`, `app/portal/account/page.tsx` | Client-portal module owns account-page selection and dialog lifecycle; core supplies payability, `/portal/pay` and init/pay calls |
| `app/portal/pay/page.tsx` | Core `/portal/pay`; session obtained from authenticated init |
| `components/intake/StaffCardFields.tsx`, `app/phone-intake/new/page.tsx` | Core `/billing/take-payment` and Hosted Fields configuration; phone-intake module owns caller and booking orchestration |
| `app/api/staff-intake/route.ts`, `app/api/intake/payment/route.ts` | Core `CreateOperatingCharge` and existing-matter `RecordConsultPayment`; intake module retains its validation and conversion |
| `app/intake/intake-client.tsx`, `lib/post-payment.ts` | Module-owned intake workflow, contact/matter conversion, appointment, account and post-commit work |
| `lib/no-go.ts` | `internal/practice/no_go.go` and `conflicts.go`; billing refund and transactional identity lock wired by `internal/core/lawpay_no_go.go` |
| `lib/trust-mutations.ts`, `db/schema/trust-ledger.ts` | Existing append-only trust service, joined by billing's trust link |
| `db/schema/payments.ts` | Existing `billing.Payment` documents and core payment projection, including consultation, webhook and refund metadata |
| `db/schema/trust-replenishment-requests.ts` | Existing replenishment records, resolved at init and satisfied with the deposit |
| `db/schema/lawpay-webhook-log.ts` | `lawpay_webhook_log` documents in `core.billing_records` |
| `db/schema/firm-settings.ts` | Existing settings registry and Payments configuration, including fees, deposit limits, session length, webhook token and missed-charge recipients |

## Endpoints and payment flow

The API operations are described in the generated OpenAPI contract and exposed through MCP. Authenticated calls retain core role, matter-wall, CSRF and bearer/module-scope checks.

| Endpoint | Purpose |
| --- | --- |
| `POST /api/v1/portal/pay/init` | Initialize a trust-deposit session for the authenticated client's selected matter |
| `POST /api/v1/portal/pay` | Charge the tokenized card with the signed session and payer's edited amount |
| `POST /api/v1/portal/pay/client-error` | Client diagnostics; payments:write, 204 on success; unauthenticated or non-client callers refused |
| `POST /api/v1/operating/pay` | Server-priced standard/emergency consultation charge |
| `GET /api/v1/payments/hosted-fields` | Public-key, script and fee configuration; payments:read, including Client sessions and delegated client modules |
| `GET /api/v1/invoices/{invoice_id}/payability` | Core invoice payment availability |
| `GET /api/v1/matters/{matter_id}/payability` | Core matter payment availability |
| `POST /hooks/lawpay` | URL-token-gated JSON webhook receiver |

Portal init accepts `{purpose:"trust_deposit",matter_id,amount_cents?,replenishment_request_id?}` with client context and `payments:write` plus `trust:write`. A signed session binds client, matter, destination, purpose, suggested amount, optional replenishment and issue time for the configured `lawpay.pay_session_minutes` (default 30 minutes). A named or active replenishment supplies the initial amount; the payer may edit it within `lawpay.min_deposit_cents` and `lawpay.max_deposit_cents` (defaults $1 and $50,000). Direct `invoice_pay` initialization is refused. Deposits go to trust; applying trust to an invoice remains a deliberate core action.

The payer types billing name, email, address, ZIP and expiry into initially empty inputs. Fresh provider-hosted card/CVV fields produce a token; core receives `{token_id,session_token,amount_cents}`, never card number or CVV. A successful synchronous charge writes the completed payment, linked trust deposit and named replenishment satisfaction together. A post-charge database failure rolls these records back, logs `PAY-DB-POST`, and returns `post_charge_write_failed` with the transaction id and instruction to contact the firm. It also attempts one system-mail message to every admin, the matter’s responsible attorney and `lawpay.missed_charge_email_extra`, with client, matter, amount, trust or operating account, LawPay transaction id and time. The extra recipients setting accepts addresses separated by commas, semicolons or whitespace. Mail failure is logged and does not replace the client’s charge error. There is no automatic retry or recovery worker.

Operating pay accepts `{token_id?,fee_type,matter_id?,contact_id?}`. The Hosted Fields token is required for a built-in LawPay charge; it can be omitted when this route names the selected processor module. Standard consultation uses `lawpay.consult_fee_cents` (default 17500); emergency consultation uses `lawpay.emergency_fee_cents` (default 50000). A supplied `amount_cents` is ignored. Staff must supply and validate an existing matter/client before charging, then core records the consultation payment. A failure to record this operating charge sends the same missed-charge email as a trust deposit. A client-context module supplies the existing client matter/contact and receives the transaction id, amount and status; intake conversion remains its responsibility. The module must surface a conversion failure with that transaction id and must not charge again automatically.

The generic `POST /api/v1/payments` path rejects caller-supplied `source:"lawpay"`, including case and whitespace variants. Only built-in charge recording and the No-Go refund path maintain LawPay rows. Generic status changes, reversals and refunds also refuse LawPay payments.

## Webhook behavior

The receiver first checks the query parameter `token` against the sealed `lawpay.webhook_token` setting with a constant-time comparison of SHA-256 digests. An unset, missing or wrong token receives 401 before any body read, logging or payment changes. Only `application/json` is accepted (parameters such as `charset=utf-8` are allowed); another content type receives 415. It reads at most 1 MiB through `http.MaxBytesReader`; oversized bodies receive 413 and unreadable bodies receive 400, with neither stored nor processed. Accepted requests receive 200, including malformed JSON and unknown transaction ids. Every accepted delivery first gets a fresh raw-payload log row, including duplicates. If that log cannot be stored, the payment is not changed.

Transaction id, event type and status are extracted from the PMS's candidate fields. Known payments are found by their stored LawPay transaction reference using the unique partial index in `internal/core/migrations/1800_lawpay.sql`. Only pending LawPay rows can receive the payload: a pending payment becomes completed for completed/authorized/settled, or failed for declined/failed/voided, in the PMS's accepted uppercase/lowercase forms. A still-pending delivery attaches its payload without advancing the status. Completed, failed and reversed payments remain entirely untouched. Unknown transactions remain log-only, including refunds made in the console. The webhook never calls LawPay or writes the trust ledger. Logging/update failures preserve the accepted request’s 200 response.

## Conflicts No-Go and refunds

Only an attorney can record No-Go. Before recording the decision or refunding, core requires a client email and configured system mail; otherwise it changes nothing and returns the reason. Core then selects the matter’s latest completed payment overall. It attempts a full refund only if that payment is a card-paid standard or emergency consultation charged through LawPay to operating; otherwise the sealed audit states why it was not refunded. An older consultation is never selected instead. For an eligible payment core first commits `refund_started_at` on the payment, then calls LawPay and records the external confirmation, and sends the PMS notice through system mail. No confirmed payment, non-card/pro-bono handling and refund failure are advisory errors. The PMS notice retains its refunded-in-full wording except for pro bono.

The refund happens outside the core transaction. On success, the payment is immediately reversed with reason `Conflict No-Go refund` and the LawPay refund id, before the client email is attempted.

After successful email, one core transaction clears the core-defined matter fields `intake_dob`, `opposing_party` and `situation_brief` to null and `intake_flags` to an empty list, deactivates the contact's core Client account when present, sets lifecycle status `conflict_no_go` and `intake_conflicts_result` to `no_go`, and writes and seals `core.conflict_audit_records`. Conflict No-Go is fixed and system-defined; the admin stage list does not control it, and the matter's stage is unchanged. Contacts, matter parties and admin custom fields are unchanged. Intake modules write the four core fields through the existing matter create/PATCH API; they are separate from `custom_fields`.

The dedicated conflict record retains the matter, client name and email, conflict type/reason/flag, deciding user, all eight timestamps, refund id/amount/error, deleted and retained field lists, account lock outcome, email delivery confirmation, login attempts and `sealed_at`. Intake-submitted time is matter creation; check-run and flag-surfaced times use the earliest conflict review, falling back to matter creation. Its body uses snake_case names. The general audit log references its id. The seal is separate from trust ledger sealing. The database seal validates intake-submitted, check-run, flag-surfaced, No-Go-decision, data-purge and email-sent timestamps and both field lists; it also requires account-locked time when a core Client user exists. With no core Client user it accepts `account_lock_outcome: "not locked"` and a null lock timestamp, with an advisory. A refund-issued timestamp or recorded refund error is required. Database triggers forbid deletion (including truncation), and after sealing permit only appended login attempts.

A committed sequence returns `no_go.success=true` and any advisory `errors[]`. Staff see those advisories on the decision and its saved conflict hit on later matter/API/MCP reads, with conflict reasons redacted for non-attorneys. Email failure stops the destructive work; a transaction or seal failure rolls back all intake fields, account lock, status, intake conflicts result, conflict record and seal. The result reports `success=false` and the error with the refund outcome, including an issued refund's id and amount. The external refund and immediate payment reversal stand, as does an email already sent. Recording No-Go again reuses that reversed payment’s refund id, full amount and original timestamp, even when an older completed consultation exists; it starts no second refund. If a refund succeeds but its reversal write fails, core logs `PAY-NOGO-WRITE`, shows the refund id and error to staff, and sends the missed-charge email naming it a No-Go refund to the same recipients. A later No-Go finding a refund-started mark without a reversal starts no refund and records `refund outcome unknown: check the LawPay console`. No retry or queue is created.

PMS `refunded` maps to core's `reversed` status, `refund_state=full`, refunded cents, timestamp and LawPay refund confirmation id, with `ReverseReason` set to `Conflict No-Go refund`. No-Go creates no trust entry or generic refund reservation.

**Refunds are done in the LawPay console.** The sole automatic exception is the No-Go full consultation-card refund. Built-in LawPay has no general refund UI, refund proposals, console-refund importer, reconciliation page, sweep or reopening action.

## Module calls

Client-portal reads core payability independently of signing, asks the client to select a matter, then opens `/portal/pay?matter_id=...&replenishment_request_id=...&return_to=...` or runs the same init/pay calls in its own blank Hosted Fields dialog. Return paths stay within the client-portal namespace. It reports browser diagnostics, displays provider/post-charge errors, and refreshes balance, ledger and replenishments after success. DocuSeal's optional signing tab and `signature_requests` view remain separate.

When a processor module override is selected, client-portal supplies the chosen positive amount at init, receives the selected processor id, then uses `POST /api/v1/payments/processor-initializations` to authorize the existing processor flow. Operating pay also returns the processor id and server-priced fee while an override is enabled; it does not charge LawPay. The initialization endpoint binds the client, matter, amount and destination and delivers the processor authorization; the selected processor records its charge using that grant. The core LawPay page does not embed another processor's form.

Online/phone intake modules fetch Hosted Fields configuration with `payments:read` and call operating pay with `payments:write` after their workflow, identity, tier and booking checks. These calls use the module token plus the client’s signed context token; a module token alone is refused. Existing-matter staff payments can use `/billing/take-payment?matter_id=...&contact_id=...`. Charge-only intake conversion remains module-owned; the returned transaction is not an approved broker receipt and does not authorize generic `createPayment` with `source:lawpay`. Built-in `RecordConsultPayment` is the recording continuation in core; no new module conversion endpoint is introduced here. Cash/check/pro-bono records use the existing non-LawPay payment path.

The client pay page requires `matters:read`; init and pay require `payments:write` plus `trust:write`, diagnostics and operating pay require `payments:write`, and Hosted Fields configuration requires `payments:read`. Client sessions and modules with the client context can use the pay APIs; generic payment and trust writes refuse them even when they hold those scopes. The public key appears only in the Hosted Fields configuration response, never pay init, HTML, settings or audit output. The full tokenized webhook URL appears only on the admin Payments tab. Conflict reasons are attorney-only on conflict checks, history, audit, timeline and MCP reads; other staff retain the refund outcome and errors.
