# Togavsu features PRD, batch 3

Approved scope for six features: payment plans and autopay, two-way calendar sync and trust reconciliation with bank import in the core, plus two-way texting, signing any document and conditional template sections in modules. Every decision below is final for this build. Where Patrick hasn't ruled, the PRD states a default and the reason for it.

## 1. What we're building

Three core features, two module upgrades, one new module, one new provider module and one provider upgrade. Court-rule deadline counting isn't in this batch.

- **Payment plans and autopay (core, section 5):** a plan on a matter with an optional down payment and installments weekly, every two weeks or monthly from a card or bank account the client authorizes, charged by LawPay on schedule. Clients can also turn on autopay for a matter's future invoices.
- **Two-way calendar sync (core, section 6):** Togavsu events write to Google Calendar and Microsoft 365 calendars, and changes made there come back into Togavsu.
- **Trust reconciliation with bank import (core, section 7):** import the trust bank statement, match it to the ledger, list deposits in transit and outstanding checks, and produce a signed three-way reconciliation report.
- **Texting (texting, new module, section 8):** two-way texts from a firm number, filed on the matter, with event reminders, invoice reminders that carry the pay link, and consent tracking. It does nothing alone; a provider module carries the messages.
- **Zoom texting (phone-zoom, upgrade, section 9):** Zoom Phone SMS as a texting provider.
- **Telnyx texting (texting-telnyx, new provider module, section 10):** a carrier-direct texting provider for firms that don't text through Zoom.
- **Signing any document (lawpay-docuseal, upgrade, section 11):** any matter file out for signature through the firm's DocuSeal, with several signers, signing order, reminders and signing links by email or text. Fee agreements keep working as they do today.
- **Conditional template sections (documents, upgrade, section 12):** if, else and repeat blocks in DOCX templates, one paragraph or table row per child or per party. This is the engine only. No template text is written or changed.

On Dec 9, 2026 Patrick answered the gap list's numbered picks: "1. Yes. 2. Erin likes it - Clients did. We should do it. 3. We have docuseal. That should be an easy extension. 4, I thought that was a base component of the calendar. Definitely necessary. 5. Court rules are set by the circuit and individual court and are not always actually published in Missouri. 6 & 7 - absolutely." Item 1 is payment plans and autopay. Item 2 is texting. Item 3 is signing any document. Item 4 is calendar sync, which goes into the core because he called it a base part of the calendar. Item 5, court-rule deadlines, stays out: Missouri circuits and courts set their own rules and many aren't published, so the software can't count them reliably. Items 6 and 7 are conditional templates and trust reconciliation.

Each feature copies how Nolan PMS Unified already does the same job wherever Unified does it, written clean on Togavsu's records. Built fresh means writing it clean; it doesn't mean throwing out a working idea. Where Unified never built the feature, the section says so and gives the default with its reason.

## 2. Fixed decisions

- **Order.** Core update 3 (section 4) and the three core features ship as one signed core update. The module lanes build beside it against coretest fixtures and finish against the released core. Section 13 has the order.
- **Core or module.** Payment plans, calendar sync and trust reconciliation are core, because each sits on records only the core holds (the LawPay connection, calendar events and the sealed trust ledger) and Patrick called calendar sync a base part of the calendar. Texting, signing and conditional templates are modules under every rule in core PRD sections 9 and 9.9.
- **Repos.** Core work lands in CharitonMedia/togavsu. Module work lands in CharitonMedia/togavsu-documents, togavsu-lawpay-docuseal, togavsu-client-portal and togavsu-phone-zoom. Two new repos are made from the batch 2 module repo layout and CI: CharitonMedia/togavsu-texting and CharitonMedia/togavsu-texting-telnyx. Images publish to ghcr.io/charitonmedia/togavsu-{id}.
- **Versions.** Each upgraded module takes the next minor version after the one on its main branch when its lane starts, because every change here is additive and old callers keep working. texting and texting-telnyx start at 1.0.0. Author Chariton Media. Price free, license "Same as Togavsu".
- **Public kit only.** Every module change is built only from the public kit (pkg/modulekit, cmd/togavsu-module, pkg/modulekit/coretest), the public API and the docs. A gap goes into docs/modules/CONTRIBUTOR-GAPS.md and gets fixed in the core, never worked around inside a module.
- **Self-contained modules.** No module reads core tables. Each keeps its own schema, mod_{id} with hyphens as underscores, links to core records by id, and stores every file as a core file record. Modules reach each other only through core-brokered service contracts (CORE-31), never by calling another module's address.
- **Access comes from the core.** Walls, roles and attorney-only rules are decided in the core's service layer for every page, API call, MCP tool, module call, sync push and text. Nothing in this batch sends a walled matter's details to someone outside the wall, inside Togavsu or out of it.
- **No legal rule is hard-coded.** Where a choice depends on a state's rules or a firm's practice (where installment money goes, whether a reconciliation can be signed with a difference, who signs off, whether consent must be recorded before a first text), it's a firm setting with a stated default, and the attorney or admin chooses. Patrick's words, Dec 7, 2026: "just leave it as an option - every state is different. We give the attorney options and choices."
- **Provider choice is a firm setting.** The texting carrier is picked on the texting module's settings page from the provider modules installed. Calendar accounts and the DocuSeal edition are admin settings.
- **The admin page holds everything a firm might change.** Every tunable in this batch is a setting in the core's settings registry (core features) or a module setting checked by settings.CheckModule (modules), with a label, help text and the default named here. Limits an outside service fixes stay constants.
- **Endpoints for agents.** Every action on every new screen is also an /api/v1 endpoint (core) or an /m/{id}/api/ endpoint (modules) and an MCP tool where the core's MCP covers that area. Core endpoints are added to the OpenAPI spec and docs/api. Modules serve /m/{id}/api/openapi.json and list their endpoints in their help guide.
- **Credentials at runtime only.** LawPay keys, Google service account keys, Microsoft app secrets, DocuSeal tokens, Zoom and Telnyx keys are entered by the firm admin at runtime and held in the core's sealed secret store or as secret settings. None appears in a table other than the secret store, a log, a page, an event or a response. The build creates no service credential and never touches client data.
- **Outside services are faked in every test.** No test, CI job or default setting reaches LawPay, Google, Microsoft, DocuSeal, Zoom, Telnyx or a bank. Each fake is built from the service's published API reference and serves only test hosts.
- **Money moves once.** Every charge is recorded once by its LawPay transaction id, under a unique key. Togavsu never retries a charge on its own. This copies Unified and the core's LawPay rule: "There is no automatic retry or recovery worker."
- **Time.** Every stored time is timestamptz. Provider timestamps pass through as ISO strings. Date-only values stay dates. "Today" is computed in the firm's time zone.
- **Release stays private.** Images and packages stay private and nothing is published until Patrick says so.

## 3. Sources and precedence

- **This PRD.** It wins over every other source on what it states.
- **Core PRD** (togavsu-core-prd.md), docs/payments/lawpay.md, docs/modules/CORE-CHANGES.md, MODULE-KIT.md and CONTRIBUTOR-GAPS.md on main.
- **Batch 1 and batch 2 PRDs** (togavsu-initial-modules-prd.md, togavsu-modules-batch2-prd.md) for every shared rule this PRD doesn't restate, and the batch 2 contract rules in togavsu-phone docs/contracts/README.md for every new contract.
- **Unified's working code** on Render-1 at /mnt/claude-workspace/nolan-pms/nolan-pms-unified, for the behavior each feature copies:
  - payments: the Hosted Fields pay page, the api.8am.com charge calls and the LawPay webhook log
  - calendar: src/lib/google-calendar (service account sign-in, the shared firm calendar, the write order and rollback rules, CALENDAR_WRITES_DISABLED)
  - texting: the Zoom webhook receiver (x-zm-signature check, inbox table, 15-second processor, matcher) and the Zoom Phone SMS plan behind the empty zoom_sms_messages table
  - signing: the DocuSeal send (X-Auth-Token, Client then Firm submitters, the link email, the X-Webhook-Token check)
  - trust: the immutable ledger triggers and the rule that a check entry needs its check number
  - templates: the {{token}} vocabulary and the DocForge engine call
- **DocForge** in CharitonMedia/togavsu-mo-estate-planning (engine and templates) as the reference for the template language in section 12. Its legal text is never copied into a public repo or a test.
- **Vendor API references:** 8am (LawPay) at api.8am.com, Google Calendar API v3, Microsoft Graph v1.0 calendar and subscription APIs, DocuSeal's API reference, Zoom Phone API and webhooks, Telnyx Messaging API v2.

Criterion ids: CU3 for core update 3, PLN for payment plans and autopay, CAL for calendar sync, TRC for trust reconciliation, MOD-TXT for texting, MOD-ZSM for Zoom texting, MOD-TEL for Telnyx, MOD-SIG for signing, MOD-TPL for conditional templates, MOD-CPT for the client portal changes. Shared and cross-feature criteria are B3-ALL and B3-INT.

## 4. Core update 3

### 4.1 Rules

Core update 3 is one signed core update built by the module-core lane, released and applied overnight by the supervisor like every core update. Every rule in batch 1 PRD section 4.1 holds: walls in the service layer, the append-only trust ledger, audit of every write and service call, API and MCP parity, settings in the registry, expand-only migrations, and old modules that keep working unchanged.

### 4.2 Additions

- **CORE-40 Contract docs.** The new contracts sms.provider.v1, sms.send.v1 and payment.plans.v1 are written once in docs/modules/contracts/ in the core repo, following the batch 2 contract rules word for word. Each module repo that provides or consumes one keeps an identical copy in its own docs/contracts/ and its CI fails when its copy differs from the core's. Reason: one source for each contract, and the batch 2 practice of copies in each repo stays.
- **CORE-41 Events for modules.** New core events, delivered on the existing module event bus with the existing scopes: payments.plan_offered, payments.plan_activated, payments.plan_occurrence_paid, payments.plan_occurrence_failed, payments.plan_completed, payments.plan_cancelled, payments.autopay_scheduled, payments.autopay_failed, invoices.sent, invoices.due_soon (daily, for each open invoice whose due date is in the next 14 days, so a module can pick its own reminder days), calendar.event_created, calendar.event_updated, calendar.event_deleted. Each event carries ids and amounts only, never card or bank details, and follows the wall rules for module event delivery.
- **CORE-42 Portal links for modules.** GET /api/v1/portal/links?kind=invoice|plan|payment_method&id=... returns the client portal address for that record, the same address the core's own invoice email uses. A module that texts or emails a client a link uses this address and never builds one. The address needs the client to sign in; no link in this batch signs anyone in. Reason: the portal grants access by one-time temporary password and "never a magic link" (client portal SPEC), and that rule stays.
- **CORE-43 Contact phone numbers for modules.** GET /api/v1/contacts/lookup-phone?e164=... with contacts:read returns every contact holding that number in E.164 form, with each contact's open and on-hold matters, so a texting module can apply the phone matcher rule without listing all contacts. Walls apply.
- **CORE-44 Matter files to text.** GET /api/v1/files/{id}/share-link with files:read and a new scope files:share returns a short-lived address (setting files.share_link_minutes, default 60) that serves one file's current version. The texting module uses it only to hand a provider an outbound picture or PDF. The address is never stored, logged or shown.
- **CORE-45 Calendar busy blocks for users.** Imported external events (section 6) count as busy in pkg/modulekit/calendar.go's CalendarBusyBlock answers and in the core's available dates, without their titles.
- **CORE-46 Settings tabs.** The Payments tab gains a Payment plans and autopay group; the Calendar tab gains Connected calendars; the Trust tab gains Bank import and reconciliation. Every setting in sections 5 to 7 lives in those groups.

Acceptance:

- **CU3-01** Each new contract file in the core matches the copy in every module repo that names it, and a test that edits one copy fails that repo's CI.
- **CU3-02** Each new core event reaches a fixture module holding the matching scope, and an event for a walled matter doesn't reach a module whose principal sits outside that wall.
- **CU3-03** The portal link for an invoice equals the address in the core's invoice email for that invoice, and opening it without a session shows the portal sign-in page.
- **CU3-04** Phone lookup on the synthetic firm returns Avery Sample with matter 2026-0001 for her number, and returns Avery Sample with no matter when 2026-0001 is walled and the caller sits outside the wall.
- **CU3-05** A file share link serves the file once within its time, returns 410 after the setting's minutes, and never appears in the audit log, process log or any response but the one that made it.

## 5. Core: payment plans and autopay

### 5.1 Purpose

A firm sets up a payment plan on a matter, the client authorizes a card or bank account once, and LawPay charges each installment on its date. A client can also turn on autopay so each new invoice on a matter is paid on its due date from the card they last paid with.

### 5.2 What Unified does and what carries over

Unified has no payment plans, autopay or saved cards. It has the parts this feature is built from, and they carry over unchanged:

- The AffiniPay Hosted Fields iframe tokenizes the card or bank account in the browser; Togavsu's server never sees a card number, expiry entered by the client or CVV.
- The server charges through api.8am.com with the firm's secret key, as the core's internal/lawpay adapter does today.
- The webhook at /hooks/lawpay is logged and gated by its URL token. It never writes money by itself.
- Refunds happen in the LawPay dashboard, except the No-Go consultation refund.
- No hand edits to a payment's status and no retry queue.

### 5.3 How LawPay runs the schedule

Default: LawPay holds the schedule and charges on its own dates; Togavsu records what LawPay charged. Reason: 8am's recurring charges and scheduled charges keep the card or bank token on LawPay's side, so Togavsu never stores a reusable payment method, and a missed night on the firm's server doesn't miss a payment. 8am's Card Vault would let Togavsu hold reusable payment methods, but it needs a partner OAuth application from 8am, so it isn't used.

The core's LawPay adapter (internal/lawpay/adapters/lawpay.go) adds these calls, with the same Basic auth, idempotency keys and error mapping as its charge call:

- **Charge with recurring:** the existing POST /v1/charges call with 8am's recurring element added.
- **CreateRecurring:** POST /v1/recurring/charges with description, account_id, amount, method (the one-time Hosted Fields token) and schedule (start, interval_unit DAY, WEEK or MONTH, interval_delay, max_occurrences, max_amount).
- **GetRecurring and ListOccurrences:** GET /v1/recurring/charges/{id} and its occurrences (id, amount, status, due_date, attempts and the transaction id once charged).
- **UpdateRecurringMethod:** PATCH /v1/recurring/charges/{id} with a new one-time token.
- **UpdateRecurringSchedule** and **CancelRecurring:** PATCH /v1/recurring/charges/{id} with the new schedule or the cancel status 8am documents.
- **ScheduleFromCharge:** POST /v1/charges/{chargeId}/schedule with amount and schedule, which charges the payment method of an earlier charge on a later date.
- **GetScheduled** and **CancelScheduled** for a charge made by ScheduleFromCharge.

8am won't start a recurring charge on the day it's made, so every first installment date is tomorrow or later in the firm's time zone.

The test fake (internal/lawpay fakes) implements each call with 8am's documented request and response shapes, a controllable clock, and switches that make an occurrence succeed, decline, or stay pending.

### 5.4 Setting up a plan

On a matter's Billing tab, an attorney, admin or staff user with billing write access clicks New payment plan and fills in:

- **Payer:** a contact on the matter with an email, default the primary client party.
- **Total:** the amount the plan collects, including any down payment.
- **Down payment:** optional, charged when the client authorizes.
- **Installments:** either the installment amount or the number of installments; the form fills in the other.
- **How often:** weekly, every two weeks or monthly (WEEK with delay 1, WEEK with delay 2, MONTH with delay 1).
- **First installment date:** tomorrow or later.
- **Where the money goes:** trust deposit on this matter, or operating payment applied to the invoices picked on the form. Operating shows only when the firm allows it (setting payments.plan_allow_operating, default off). Reason: Togavsu's portal rule today, carried from Unified, is that a client payment is a trust deposit on one matter and staff apply trust to an invoice on purpose. A firm whose state lets it take earned fees straight to operating turns the setting on, and the attorney picks per plan.
- **Note to the client:** optional, shown on the authorization page.

Installments are equal. When the total less the down payment doesn't divide evenly, the leftover cents are added to the down payment, and the form shows the result before saving. Reason: 8am's recurring charge sends one fixed amount, and an odd last installment would need a second schedule.

Saving makes the plan with status offered and sends the client an email through system mail with the portal link (CORE-42) to review and authorize it. When the texting module is installed and the client has a consenting number, the texting module may also text that link (section 8). A plan can be edited or withdrawn while it's offered. After it's active, the only changes are a new card or bank account (by the client) and cancel (by staff or the client).

### 5.5 Authorizing a plan

The client opens the plan in the portal at /portal/plans/{id}, a core page like /portal/pay, and sees:

- the matter, the payer's name, the total, the down payment and each installment date and amount
- where the money goes, in plain words ("Deposited to your trust account with the firm" or "Applied to invoice 1042")
- the firm's authorization text, a setting (payments.plan_authorization_text) with this default the firm can edit: "I authorize {firm_name} to charge the card or bank account below for the down payment and each installment shown, on the dates shown, until the plan total is paid or I cancel the plan. I can cancel future installments at any time from my client portal or by contacting the firm."
- Hosted Fields for a card or a bank account (ACH), the same fields the pay page loads, and an "I authorize these charges" checkbox.

Submitting does, in order:

1. With a down payment, charges it through the existing charge call with 8am's recurring element on the same request, so one Hosted Fields token pays the down payment and sets up the installments on the same card or bank account. The recurring element carries the schedule, max_occurrences equal to the installment count, and max_amount equal to the plan total less the down payment. 8am allows this only on a charge that captures at once, which is 8am's default and how the core charges today. An unclear outcome is payment_outcome_unknown under the pay page's rules, and nothing else happens.
2. With no down payment, creates the recurring charge with CreateRecurring and the token, with the same max_occurrences and max_amount.
3. Stores the plan as active with the recurring charge id, a frozen copy of the authorization text the client saw, the time, the client user and the client's IP address.

If 8am charges the down payment but returns no recurring charge id, the down payment stays recorded, the plan becomes setup_failed, and the client sees the firm's contact message; the responsible attorney and admins get the missed-charge email with both outcomes. Nothing is charged again.

Phone enrollment: staff can take the authorization on a call from the matter's plan page with Hosted Fields, the same way /billing/take-payment works, when payments.plan_allow_staff_enrollment is on (default on, because Unified's staff phone intake already takes card payments by phone). The stored authorization then reads "Authorized by phone, recorded by {staff name}" with the time.

### 5.6 Recording installments

Default: Togavsu reads each active plan's occurrences from LawPay on a schedule (payments.plan_poll_minutes, default 60) and whenever /hooks/lawpay receives an event naming the recurring charge. Reason: the webhook is gated only by its URL token, so the core's rule that a webhook only flips pending rows stays, and money is written only from what the 8am API returns.

- A paid occurrence writes one completed payment and, for trust plans, the linked trust deposit on the matter; for operating plans, the payment applied to the plan's invoices oldest first, with any excess shown to staff as unapplied. Each is keyed by the LawPay transaction id, so a second read writes nothing.
- A declined or failed occurrence marks the plan past_due, emails the client the portal link to update the card or bank account, and notifies the responsible attorney in the app and by email (payments.plan_failure_notify, default responsible attorney and admins). Togavsu never retries the charge. What 8am retries on its own side is recorded as it happens.
- When the client updates the payment method at /portal/plans/{id}/method, Togavsu sends the new token with UpdateRecurringMethod. A past due installment stays past due; staff can take it as a one-time payment from the plan page, and that payment counts toward the plan.
- When every installment is paid the plan is completed. The plan page shows paid, upcoming and failed installments with dates, amounts and LawPay transaction ids.

Cancel: staff or the client cancels from the plan page. Togavsu calls CancelRecurring, and once LawPay confirms, the plan is cancelled. Past payments stay. A plan on a matter that closes keeps running until someone cancels it; closing the matter shows a warning that names the active plan.

### 5.7 Invoice autopay

Default: when a client pays on a matter in the portal, the pay page offers "Pay this matter's future invoices automatically from this card, up to $___ per invoice" (payments.autopay_enabled, default on; payments.autopay_default_cap_cents, default 500000). The client's checkbox, the cap and the frozen authorization text (payments.autopay_authorization_text, with a default worded like the plan text) are stored with that charge's id as the autopay source.

When the core sends an invoice on that matter (invoices.sent):

- If the balance due is at or under the cap, Togavsu calls ScheduleFromCharge with the source charge, the balance as the amount, a start on the due date (or tomorrow when the due date is today or past), and one occurrence. The invoice shows "Autopay on {date}".
- If the balance is over the cap, nothing is scheduled, and the client and responsible attorney get an email saying the invoice is over the autopay limit.
- If the invoice is paid, voided or its balance drops before the date, Togavsu cancels the scheduled charge or reschedules it for the new balance. A balance of zero cancels it.

The charge goes where portal payments go: a trust deposit on the matter. payments.autopay_apply_to_invoice (default off) makes the core apply that deposit to the invoice it was scheduled for right after recording it, as a trust-to-invoice application by the system, audited with the autopay id. Reason: default off keeps today's rule that applying trust to an invoice is a deliberate act; a firm that wants it automatic turns it on.

Results are recorded the same way as plan installments (5.6). A failed autopay charge emails the client and the attorney and stays failed; the invoice stays open. The client turns autopay off from the matter page in the portal, which cancels every pending scheduled charge for it. To change the card, the client pays any amount with the box ticked again, and that charge becomes the new source.

### 5.8 Another processor

When the firm has picked a processor module in place of built-in LawPay, plans and autopay show only if that module provides payment.plans.v1 (CORE-40). The contract has operations create_plan, update_method, cancel_plan, schedule_invoice and cancel_scheduled, and events plan.occurrence_paid and plan.occurrence_failed, with the same fields this section stores. No processor module other than built-in LawPay is built in this batch. Without a provider, the Billing tab says "Payment plans need LawPay or a payment module that supports plans."

### 5.9 Data

Expand-only core migration:

- **payment_plans:** id, matter_id, payer_contact_id, created_by, total_cents, down_payment_cents, installment_cents, installment_count, interval (week, two_weeks, month), first_on (date), destination (trust, operating), note, status (offered, active, past_due, completed, cancelled, setup_failed, withdrawn), processor, recurring_id, down_payment_id, authorization_text, authorized_at, authorized_by_user_id, authorized_kind (client_portal, staff_phone), authorized_ip, recorded_by, cancelled_at, cancelled_by, created_at, updated_at.
- **payment_plan_invoices:** plan_id, invoice_id, position.
- **payment_plan_occurrences:** plan_id, provider_occurrence_id (unique), due_on, amount_cents, status, attempts, lawpay_transaction_id (unique when set), payment_id, last_read_at.
- **invoice_autopay:** id, matter_id, contact_id, client_user_id, source_charge_id, cap_cents, authorization_text, authorized_at, authorized_ip, status (active, stopped), stopped_at, stopped_by.
- **invoice_autopay_charges:** autopay_id, invoice_id, scheduled_id, amount_cents, scheduled_for, status (scheduled, paid, failed, cancelled), lawpay_transaction_id (unique when set), payment_id.

No table holds a card number, bank account number, token or LawPay key.

### 5.10 Endpoints, MCP and permissions

/api/v1/payment-plans (list, create, get, update while offered, withdraw, cancel, take-installment), /api/v1/payment-plans/{id}/occurrences, /api/v1/invoice-autopay (list, get, stop), and the portal pages /portal/plans/{id} and /portal/plans/{id}/method. MCP tools list_payment_plans, get_payment_plan, create_payment_plan, cancel_payment_plan, list_invoice_autopay and stop_invoice_autopay. Creating and cancelling need payments:write; reading needs payments:read; walls apply. An agent can offer a plan but can't authorize one: authorization happens only on the client's portal page or the staff phone page with Hosted Fields.

### 5.11 Client portal (client-portal module)

The portal module adds, using the core's portal links and the existing payability read:

- A Payment plans card on the matter page that lists offered and active plans with the next date and amount, with Review and authorize or Update card linking to the core pages.
- The autopay state on the matter page ("Autopay is on, up to $5,000 per invoice") with Turn off autopay.
- The autopay checkbox appears on the core pay page itself, so the portal module adds no form for it.

Acceptance (MOD-CPT):

- **MOD-CPT-01** Avery Sample signed in sees the offered plan on 2026-0001 with its schedule, and the Review link opens the core plan page.
- **MOD-CPT-02** With autopay on, the matter page shows the cap and Turn off autopay; turning it off cancels the pending scheduled charge in the fake.
- **MOD-CPT-03** With the core's plans hidden (processor override without the contract), the portal shows no plan card and every other page still works.

### 5.12 Acceptance

- **PLN-01** Staff create a $1,200 trust plan on 2026-0001 with a $100 down payment and 11 monthly installments of $100 starting tomorrow; the client email goes out with the portal link and the plan is offered.
- **PLN-02** A plan of $1,000 with no down payment and 3 installments shows $333.33 installments and a $0.01 down payment before saving.
- **PLN-03** Authorizing sends one charge request to the fake that pays the down payment and creates one recurring charge with max_occurrences 11 and max_amount 110000; the plan stores the frozen authorization text, time, user and IP.
- **PLN-04** With the fake charging the down payment but returning no recurring charge id, the plan is setup_failed, the down payment is recorded once, the missed-charge email goes out, and no second charge is attempted.
- **PLN-05** The fake marks an occurrence paid; one poll writes one payment and one trust deposit; a second poll and a webhook nudge write nothing more.
- **PLN-06** A declined occurrence makes the plan past_due, emails the client and the attorney, and makes no charge call; after the client updates the card, the fake shows the new token on the recurring charge.
- **PLN-07** An operating plan is refused while payments.plan_allow_operating is off; with it on, a paid occurrence is applied to the plan's invoice.
- **PLN-08** Cancel calls the fake's cancel and leaves past payments in place; closing a matter with an active plan warns and names it.
- **PLN-09** Staff phone enrollment stores "Authorized by phone, recorded by" the staff user, and is refused while payments.plan_allow_staff_enrollment is off.
- **PLN-10** Autopay: paying a deposit with the box ticked and a $2,000 cap, then sending a $750 invoice, schedules one $750 charge from that charge on the due date; a $2,500 invoice schedules nothing and sends the over-limit email.
- **PLN-11** Paying the $750 invoice by hand before its date cancels the scheduled charge; a credit that lowers it to $500 reschedules it for $500.
- **PLN-12** With payments.autopay_apply_to_invoice on, a paid autopay charge is deposited to trust and applied to its invoice by the system, with both in the audit log; with it off, only the deposit is written.
- **PLN-13** No table, log, page, event or response in the run holds a card number, bank account number, Hosted Fields token or LawPay key.
- **PLN-14** Every plan and autopay action works through its API endpoint and MCP tool, and an agent token can't authorize a plan.

## 6. Core: two-way calendar sync

### 6.1 Purpose

Events made in Togavsu show up in the firm's Google or Microsoft 365 calendars, and moves, edits and new events made in those calendars come back into Togavsu. Togavsu's read-only iCal feeds stay for everyone else.

### 6.2 What Unified does and what carries over

Unified writes to one shared firm Google Calendar with a Google service account (JWT sign-in, calendar scope, GOOGLE_CALENDAR_ID). These carry over unchanged:

- **Sign-in:** a Google service account key, entered by the admin at runtime.
- **The shared firm calendar:** one external calendar every firm event goes to.
- **Write order and rollback:** on create, write to Google first, then the database, and delete the Google event if the database write fails; on update, change the database inside its transaction, then patch Google, and roll back the transaction if Google fails; on delete, delete from Google first, treating 404 and 410 as success, then delete locally.
- **The kill switch:** Unified's CALENDAR_WRITES_DISABLED becomes the setting calendar.sync_writes_paused (default off). While it's on, saves happen in Togavsu only, each changed event is marked "not sent", and turning the setting off sends them in the order they were changed.

What changes, and why:

- **Reads.** Unified reads Google live on every page load and keeps no copy. Togavsu keeps the events in its own database and pulls changes on a schedule, because reminders, available dates, conflict warnings, walls and the agent API all run against local data. Google's syncToken and Microsoft Graph's delta query fetch only what changed (calendar.sync_poll_minutes, default 5, the same as the email module's mailbox sync). When the firm's public address is set and calendar.sync_push is on (default off), Togavsu also registers Google watch channels and Graph subscriptions so changes arrive within seconds; the poll keeps running behind them.
- **Microsoft 365.** Unified has no Outlook support. Togavsu adds it with an Entra app registration that has the application permission Calendars.ReadWrite, entered by the admin at runtime as tenant id, client id and client secret. Reason: it's the Microsoft equivalent of Unified's service account, one firm-level credential with no per-user sign-in.
- **Personal calendars.** Each user can also have their own Google or Microsoft calendar connected, so the events they attend show up where they look. Reason: Patrick's gap list item reads "two-way Google and Outlook calendar sync", and per-user calendars are how most firms use it.

### 6.3 Connecting calendars

On the admin Calendar tab, Connected calendars:

- **Google:** the service account key (secret). For Google Workspace, an optional admin email for domain-wide delegation, which lets Togavsu reach each user's calendar without sharing. Without delegation, each calendar must be shared with the service account's email with "Make changes to events", and the page shows that email to copy.
- **Microsoft 365:** tenant id, client id and client secret (secret).
- **Firm calendar:** pick one external calendar from either account (Unified's shared calendar), or none.
- **User calendars:** a table of users with each one's external calendar, chosen by the admin, or by the user on their profile when calendar.sync_users_choose is on (default on). With domain-wide delegation or Microsoft application access, the default for each user is their own primary calendar at their Togavsu email.
- A Test button for each calendar reads one event and writes and deletes one test event, and shows the result in plain words.

Personal Outlook.com and other non-work Microsoft accounts can't use application access, so they keep the read-only iCal feed, and the page says so.

### 6.4 What goes where

- The firm calendar gets every Togavsu event.
- A user's calendar gets the events they attend or own.
- What the outside copy holds is a setting, calendar.sync_detail: busy_only, title_and_matter (default) or full. title_and_matter sends the title, matter number, time, location and video link, and leaves out notes and attendees' private details. full adds the notes. Reason: Google and Microsoft sit outside the firm's walls and outside privilege review, and notes often hold work product.
- A walled matter's event goes to the firm calendar as "Busy" with its time only, and to a user's calendar with full detail only when that user is inside the wall; otherwise it's "Busy" there too. Reason: anyone who can read the shared calendar in Google sits outside Togavsu's walls.
- Each pushed event carries a private extended property (Google) or single-value extended property (Microsoft) holding the Togavsu event id, so Togavsu knows its own events when they come back.

### 6.5 Changes made outside Togavsu

- **A Togavsu event changed outside.** A new time, title or location on a pushed event comes back into Togavsu when its outside update time is newer than Togavsu's. The event's history records "Changed in Google Calendar by {email}" or "in Outlook". Notes and matter links are never changed from outside. When Togavsu and the outside copy both changed since the last sync, the later change wins and the history shows both.
- **A Togavsu event deleted outside.** Events whose kind is in calendar.sync_protected_kinds (default court date and deadline) are written back out, and the owner and responsible attorney get an in-app notice: "A court date was deleted in Google Calendar and Togavsu put it back." Other kinds are deleted in Togavsu and can be restored from the event's history. Reason: a court date that vanishes because someone cleaned up their phone calendar is a missed hearing.
- **Events made outside.** An event that exists only on a user's calendar comes into Togavsu as an external event owned by that user. Others see it as busy with no title. It counts in available dates and conflict warnings (CORE-45). On the firm calendar, an outside-only event comes in as a firm event of kind other with no matter, visible to staff, because everyone with the shared calendar can already see it.
- **Linking.** Staff can link an external event to a matter and give it a kind. It then becomes an ordinary Togavsu event, sent back out with its Togavsu id, and the outside copy follows calendar.sync_detail from then on.
- **Recurring events.** A recurring series made outside comes in as its individual events for the window calendar.sync_window_days (default 365 days ahead, 30 days back). Togavsu events don't recur, so nothing recurring is pushed.
- **Clients' events.** Client-visible events stay in the portal as today; sync never invites a client contact.

### 6.6 Data

Expand-only core migration:

- **calendar_accounts:** id, provider (google, microsoft), label, settings (non-secret), secret reference, delegated_admin, status, last_error, created_at.
- **calendar_links:** id, account_id, owner (firm or user_id), external_calendar_id, sync_token or delta_link, watch or subscription id and expiry, last_sync_at, last_error.
- **calendar_event_copies:** event_id, link_id, external_event_id, external_etag, external_updated_at, last_pushed_at, state (sent, not_sent, failed), last_error. Unique on link_id and external_event_id.
- **calendar_events** gains: origin (togavsu, external), external_owner_user_id, external_busy_only.

### 6.7 Endpoints, MCP and permissions

/api/v1/calendar/accounts (admin), /api/v1/calendar/links (admin, and the user's own), /api/v1/calendar/links/{id}/sync (sync now), /api/v1/calendar/events/{id}/link-matter, and the event list filter origin=external. MCP tools list_calendar_links, sync_calendar_link and link_external_event. Admin role for accounts; each user for their own link when calendar.sync_users_choose is on. Every push, pull and failure is in the audit log without event notes.

### 6.8 Acceptance

- **CAL-01** With the Google fake and a firm calendar set, creating an event in Togavsu writes Google first; with the database write made to fail, the Google event is deleted and nothing is saved.
- **CAL-02** With the Google fake failing a patch, the Togavsu update rolls back and the person sees the provider's message.
- **CAL-03** Deleting an event deletes it in Google first; a 404 or 410 from Google counts as success.
- **CAL-04** With calendar.sync_writes_paused on, saves succeed locally and are marked not sent; turning it off sends them in order.
- **CAL-05** A time change made in the Google fake comes into Togavsu on the next poll with a history entry naming Google and the email; notes are unchanged.
- **CAL-06** The same flow passes against the Microsoft Graph fake with delta links.
- **CAL-07** Deleting a court date in the fake puts it back on the next poll and notifies the owner and responsible attorney; deleting a client meeting deletes it in Togavsu, restorable from history.
- **CAL-08** An event made only on Riley Placeholder's Google calendar shows in Togavsu as busy to other users with no title, counts against Riley's available dates, and can be linked to 2026-0001 by Riley.
- **CAL-09** A walled matter's event shows as Busy with no title on the firm calendar and on the calendar of a user outside the wall, and in full on the calendar of a user inside it.
- **CAL-10** With calendar.sync_detail at title_and_matter, the fake receives no notes; at busy_only it receives no title; at full it receives the notes.
- **CAL-11** A recurring series in the fake comes in as individual events inside the window and none outside it.
- **CAL-12** No calendar table, log, page or response holds the service account key or client secret.
- **CAL-13** Every calendar sync action works through its API endpoint and MCP tool.

## 7. Core: trust reconciliation with bank import

### 7.1 Purpose

Each month the firm imports its trust bank statement, Togavsu matches it to the trust ledger, lists what the bank hasn't cleared yet, and produces a three-way reconciliation (adjusted bank balance, trust ledger total and the sum of client balances) that an attorney signs.

### 7.2 What exists and what carries over

Togavsu already records a reconciliation per trust account: statement date, statement balance, ledger total, client balance total and the difference, with a reminder on the day set by trust.reconciliation_reminder_day (default the 5th). That stays, and every new reconciliation still writes its row in trust_reconciliations through the existing Reconcile service, so reports and reminders keep working.

Unified has a sealed trust ledger and no reconciliation (its trust PRD lists reconciliation as out of scope). One Unified rule carries over: a trust entry paid by check needs its check number.

What's new: bank import, matching, the worksheet with deposits in transit and outstanding checks, sign-off and the report.

### 7.3 Check numbers and bank dates

The trust ledger stays sealed and unchanged. A new append-only table, trust_ledger_details (ledger_id unique, check_number, effective_on), is added to ledgerseal.Tables and written in the same transaction as each new ledger entry. Reason: the sealed table can't be altered by the application role, and a side table keeps every existing row and seal as they are.

- A new withdrawal or refund with method check requires a check number, as in Unified. A deposit with method check may carry one.
- effective_on is the date on the deposit slip or check, default today in the firm's time zone. Matching uses it.
- Entries made before this update have no details row; matching falls back to the entry's created date and the description.

### 7.4 Importing a statement

On the Trust page, each trust account gets Bank statements, with Import:

- **OFX, QFX and QBO files**, the downloads most banks offer. Each transaction's FITID is its unique id, and the statement's ledger balance and end date fill the worksheet.
- **CSV files**, with a column mapping saved per account: date, amount (or separate debit and credit columns), description, check number and bank reference. The first import asks for the mapping from the file's header row; later imports reuse it. A CSV line's id is a hash of the account, date, amount, description and its position among identical lines that day.
- A line already imported (same id) is skipped and counted on the result screen. The original file isn't kept; its SHA-256, name and line count are.
- Default: no bank feed service such as Plaid. Reason: a statement file keeps the firm's bank login and transaction history off a third party, which fits Togavsu's self-hosted design.

### 7.5 Matching

After each import, Togavsu matches automatically, then staff finish by hand.

- **Automatic one-to-one:** a bank line and an unmatched ledger entry on the same account with the same amount and direction, dates within trust.recon_match_days (default 5) of each other, and the same check number when both have one. When more than one entry fits, nothing is matched automatically and the line shows its candidates.
- **Suggested many-to-one:** a bank deposit equal to the sum of unmatched card or ACH deposits on one or more days, which is how LawPay settles a day's charges. Suggestions need one click to accept, because two different groupings can add to the same total.
- **By hand:** select any bank lines and any ledger entries whose totals are equal and click Match. Unmatch is allowed until the period is signed.
- **Bank-only lines** (a bank fee, interest, a deposit nobody recorded) show Create ledger entry, which opens the core's existing new-entry form filled with the date, amount, description and check number. The person picks the client and matter the same as for any entry. Togavsu doesn't decide who bears a bank fee.

Matches live in trust_matches, an append-only table: each match is a group id with its ledger ids and bank line ids, who matched it, when, and whether it was automatic; unmatching writes a new row that ends the group. Ledger rows are never changed.

### 7.6 The worksheet

Staff pick a trust account and a statement end date. Togavsu shows:

- **Bank side:** the statement ending balance (from the OFX file or typed in), plus deposits in transit (ledger deposits dated on or before the end date with no bank line on or before it), less outstanding checks and withdrawals (the same for money out), equals the adjusted bank balance.
- **Book side:** the trust ledger total for the account as of the end date.
- **Client side:** each client's and matter's balance as of the end date, and their sum.
- **Differences:** each pair of the three that don't agree, with the amount.
- **Unmatched bank lines** inside the period, with links to match them.

A reconciliation balances when all three agree to the cent.

### 7.7 Sign-off

- Who can sign: trust.recon_signoff_roles, default attorney and admin.
- Signing a reconciliation that doesn't balance: trust.recon_allow_unbalanced_signoff, default on with a required written explanation that prints on the report. Reason: the record should show what the books looked like and why; refusing to sign pushes people toward made-up entries. A firm that wants a hard stop turns it off.
- Signing writes the trust_reconciliations row and an append-only trust_reconciliation_signoffs row (reconciliation id, signer, time, explanation, and a frozen snapshot of every figure and every match group in the period). After that, matches in the period can't be changed.
- An admin can reopen a signed period with a reason. Reopening writes a new row; the signed version and its report stay. The next sign-off makes a new version.

### 7.8 The report

Each sign-off saves a PDF on the core's files as a trust record, visible to roles with trust:read: firm and account, period, the three balances, deposits in transit, outstanding checks, the client balance listing, differences and explanation, and the signer's name and time. CSV export of each section is on the same page. The report is made through the core's existing PDF rendering.

### 7.9 Data

Expand-only core migration: trust_ledger_details (sealed), bank_statement_imports (account, file name, SHA-256, format, line count, skipped count, imported by, at), bank_statement_lines (account, line id unique per account, posted_on, amount_cents, description, check_number, reference, import id), bank_csv_mappings (account, mapping), trust_matches (sealed), trust_reconciliation_signoffs (sealed). trust_reconciliations gains nothing; its row is written as today.

### 7.10 Endpoints, MCP and permissions

/api/v1/trust/accounts/{id}/statements (import, list), /api/v1/trust/accounts/{id}/bank-lines, /api/v1/trust/matches (create, unmatch), /api/v1/trust/match-suggestions, /api/v1/trust/accounts/{id}/worksheet?end=, /api/v1/trust/reconciliations/{id}/signoff, /reopen and /report. MCP tools import_bank_statement, list_bank_lines, match_trust_entries, get_reconciliation_worksheet and sign_reconciliation. Import and matching need trust:write; sign-off needs trust:write and a sign-off role; reading needs trust:read. The accountant role can import, match and read, and signs only if the firm adds it to trust.recon_signoff_roles. Walls follow the existing reconciliation rule: a person outside a wall can't import to, match on, see the worksheet of, sign or report on an account whose totals include that walled matter's money. Those requests answer not_found and store nothing. A person on every wall sees the whole account.

### 7.11 Acceptance

- **TRC-01** A new trust withdrawal by check without a check number is refused; with one, the details row is written in the same transaction, and the application role can't update or delete it.
- **TRC-02** A synthetic OFX file imports its lines and fills the statement balance and date; importing it again skips every line.
- **TRC-03** A synthetic CSV with separate debit and credit columns imports after mapping, and a second CSV for the same account reuses the mapping without asking.
- **TRC-04** A $1,500 bank deposit three days after a $1,500 ledger deposit matches automatically; with two $1,500 ledger deposits in the window, it doesn't, and both show as candidates.
- **TRC-05** Three card deposits of $100, $250 and $650 on one day and a $1,000 bank deposit the next day produce one suggestion that matches all four on one click.
- **TRC-06** On the synthetic account, a worksheet with one deposit in transit and one outstanding check balances all three sides; removing a ledger entry from the fixture shows the exact difference.
- **TRC-07** Signing an unbalanced reconciliation requires an explanation, and is refused when trust.recon_allow_unbalanced_signoff is off.
- **TRC-08** After sign-off, unmatching inside the period is refused; an admin reopen writes a new version and the first report still opens.
- **TRC-09** The saved PDF lists every client balance, deposit in transit and outstanding check from the worksheet, and its totals equal the worksheet's.
- **TRC-10** For an account holding a walled matter's money, a staff user outside the wall gets not_found on import, matching, the worksheet, sign-off and the report, and nothing is stored; a user on every wall gets the full worksheet.
- **TRC-11** The existing reconciliation reminder stops for an account once a reconciliation for last month is signed.
- **TRC-12** Every reconciliation action works through its API endpoint and MCP tool.

## 8. Texting (texting)

### 8.1 Purpose

Staff and clients text each other from a firm number, and every text lands on the right matter. Togavsu sends event and invoice reminders by text with the client's pay link, keeps each number's consent and opt-out, and gives other modules a way to text a client a link. Erin and clients asked for it.

### 8.2 What Unified does and what carries over

Unified never sent a text. It built the parts and planned the rest, and those carry over:

- **Zoom Phone as the carrier.** Unified's Zoom server-to-server app already holds the five SMS scopes, and its empty zoom_sms_messages table was the planned store. The Zoom provider is in phone-zoom (section 9).
- **The webhook receiver.** A signature check (Zoom's x-zm-signature HMAC), an inbox table that stores every delivery before processing, and a processor that works the inbox every 15 seconds. Each provider module keeps this shape.
- **The matcher.** The phone module's rule, from Unified: when exactly one contact holds the number and that contact has exactly one open or on-hold matter, the message goes to that matter; anything else goes to triage.

Unified's standing decision "SMS killed if per-message cost significant" is replaced by Patrick's Dec 9 answer: "We should do it." The admin page shows each month's message count and, when the provider reports it, the cost, so the firm sees what texting costs.

### 8.3 Shape

texting is a hub like the phone module: it does nothing alone, and a provider module carries the messages. Providers in this batch are phone-zoom (section 9) and texting-telnyx (section 10). phone-google doesn't provide texting, because Google Voice offers no business texting API. The firm picks which installed provider sends (module setting provider); inbound messages come in from every linked provider.

Contracts (CORE-40):

- **sms.provider.v1**, provided by each provider, consumed by texting. Operations: numbers (the firm numbers the provider can text from: provider_number_id, e164, label, provider_user_id or null for shared); send (provider_number_id, to_e164, body, media as core file share links from CORE-44) returning provider_message_id and status; media (an opaque media_ref) returning content_type and bytes_base64, with too_large and expired errors like phone.provider.v1's artifact. Events to texting: message.received (provider, provider_message_id, provider_number_id, from_e164, to_e164, body, media_refs, received_at) and message.status (provider_message_id, status queued, sent, delivered, failed or undelivered, error_code, error_text, cost and currency when known).
- **sms.send.v1**, provided by texting, consumed by any module. Operation send (contact_id, matter_id, body, kind link_notice or reminder or message, optional link_kind and link_id for CORE-42) returning message_id and status, with errors no_consent, opted_out, no_number, quiet_hours (with the time it will go) and texting_off.

### 8.4 Numbers and conversations

- The admin maps each provider number as shared (one inbox for the firm or a team) or assigned to a user. A user's assigned number sends as that user.
- A conversation is one firm number and one outside number. It links to one contact and one matter, chosen by the matcher or by staff. Later messages follow the conversation's link until someone changes it.
- Unmatched conversations go to triage with the candidate contacts and matters from CORE-43. Staff link a conversation, make a new contact from it (contacts:write), or mark it not client business, which keeps it out of every matter.

### 8.5 Screens

- **Texts inbox** (/m/texting/): conversations with unread counts, filters for mine, shared, triage and done, assign to a user, and mark done. A conversation opens as a thread with the compose box, saved snippets, and an attach picker.
- **Matter tab Texts:** every conversation linked to the matter, with compose to any contact on the matter who has a mobile number.
- **Contact page panel Texts:** the contact's conversations and consent state.
- **Home widget:** unread texts for me.
- **Admin:** provider, numbers, consent rules, quiet hours, reminders, snippets, the reminder and notice texts, and the monthly count and cost.

### 8.6 Consent and opt-out

- Each phone number has a consent state: none, opted_in or opted_out, with the source (staff recorded, intake form, inbound text, portal), who recorded it and when.
- require_consent (default on): an outbound text to a number with no consent is held, and staff see Record consent, which asks how the client agreed. Reason: carriers and federal rules on business texting expect consent on record before a firm starts a text thread. A firm that handles consent another way turns it off.
- inbound_counts_as_consent (default on): when a client texts the firm first, replies are allowed.
- STOP, STOPALL, UNSUBSCRIBE, CANCEL, END and QUIT (any case, alone in the message) set opted_out and send stop_reply once. START, UNSTOP and YES set opted_in and send start_reply. HELP sends help_reply. The three replies are settings with plain defaults naming the firm. An opted-out number can't be texted by anyone or any module until it texts START, and the compose box says why.
- Automated texts (reminders, link notices) also need consent under require_consent; staff texts are the only ones Record consent can release.

### 8.7 Quiet hours

quiet_hours_start and quiet_hours_end (default 8:00 PM to 8:00 AM, firm time zone). Automated texts due inside quiet hours wait until they end. A staff text inside quiet hours shows a warning and sends on confirm.

### 8.8 Reminders and notices

All of these are on by default only when the firm turns texting on, and each kind has its own on switch and message text in settings.

- **Event reminders:** for events on a client's matter whose kind is in reminder_event_kinds (default client meeting and court date) and that are client-visible, texted to the matter's primary client party at each offset in event_reminder_offsets (default 1 day and 2 hours before). Default text: "Reminder from {firm_name}: {event_label} on {date} at {time}{location_part}. Reply to this text with any questions." {event_label} is the event's client-facing title, never its internal title or notes. The module reads events with calendar:read and follows calendar.event_created, updated and deleted (CORE-41) to keep its schedule; a moved or deleted event moves or cancels its reminders.
- **Invoice notices and reminders:** a text when an invoice is sent (default off, because the email already goes), and reminders at invoice_reminder_offsets (default 3 days before the due date, on the due date, and 7 days after) while the balance is over zero. Each carries the portal link from CORE-42, the same address the invoice email carries. Default text: "{firm_name}: invoice {number} for {balance} is due {due_date}. You can pay in your client portal: {link}"
- **Payment plan notices:** on payments.plan_offered (the review link) and payments.plan_occurrence_failed (the update link), with the same consent and quiet-hour rules.
- **Signing links** from lawpay-docuseal through sms.send.v1 (section 11).

Every automated text is logged on its conversation like any other message, so staff see exactly what went out.

### 8.9 Pictures and files

- Inbound pictures and files are fetched through the provider's media operation and filed as core files on the conversation's matter (files:write), where Doc Tender names and files them. On an unmatched conversation they're held in the module's staging until the conversation is linked, then filed; staged media older than unmatched_media_days (default 30) is deleted, and the conversation shows "Picture expired" in its place.
- Outbound attachments come from the matter's files. attach_only_shared_files (default on) allows only files shared with the client. Each attachment goes to the provider as a CORE-44 share link. Files over the provider's size limit are refused with the limit in plain words.

### 8.10 Texts are not secure messages

Texts travel over the phone network and aren't encrypted. The compose box shows the setting secure_warning_text (default "Texts aren't private. Use the client portal for anything confidential.") and the matter's Texts tab links to the portal's secure messaging. The client portal's README line "There are no text messages" is changed to say texting is a separate module and portal messages stay the secure channel.

### 8.11 Records

- Each message is a timeline event on its matter (texting.message_in or texting.message_out, client_visible false) with the first 140 characters, so the matter's history is complete.
- Messages, conversations, consent and schedules live in mod_texting. Message bodies are kept until the matter is deleted under the core's retention rules; the module follows the core's matter delete and Release events like the batch 1 modules.

### 8.12 Data

mod_texting: numbers (provider, provider_number_id, e164, label, shared or user_id), conversations (number_id, outside_e164, contact_id, matter_id, state, assigned_user_id, last_message_at, unread counts), messages (conversation_id, direction, body, provider, provider_message_id unique per provider, status, error, sent_by user or module or reminder, cost, created_at), media (message_id, file_id or staged ref), consent (e164, state, source, recorded_by, at, history), reminder_schedule (kind, record id, offset, due_at, state), snippets, inbox (raw provider deliveries before processing, kept 30 days), monthly_usage.

### 8.13 Permissions, events and settings

Scopes: contacts:read, contacts:write (new contact from triage), matters:read, files:read, files:write, files:share (CORE-44), calendar:read, invoices:read, payments:read (the payment plan notices of 8.8; added Dec 11, 2026 by Patrick's decision in docs/decisions/2026-12-11-texting-payment-plan-notices.md), events:read, events:write, notifications:write, settings:read, contracts:call, contracts:provide. Events written: texting.message_in, texting.message_out. Settings: every value named in this section, with the defaults given. Endpoints for agents cover listing and reading conversations, sending a message, linking a conversation, recording consent, and every admin action; an agent's send follows the same consent, opt-out and quiet-hour rules as a person's.

### 8.14 Acceptance

- **MOD-TXT-01** A message.received from the fixture provider from Avery Sample's number links to 2026-0001 and writes one timeline event; the same event delivered twice writes one message.
- **MOD-TXT-02** A number held by two contacts, or by a contact with two open matters, goes to triage with the candidates listed; linking it sends later messages to that matter.
- **MOD-TXT-03** With require_consent on, a staff text to a number with no consent is held until Record consent; with inbound_counts_as_consent on, a reply to a client who texted first sends at once.
- **MOD-TXT-04** "stop" makes the number opted_out and sends stop_reply once; staff, reminders and sms.send.v1 are all refused until "START".
- **MOD-TXT-05** A court date reminder due at 9:00 PM waits until 8:00 AM; moving the event moves the reminder; deleting it cancels the reminder.
- **MOD-TXT-06** A reminder text uses the client-facing title and never the event's notes or internal title.
- **MOD-TXT-07** An invoice reminder carries the CORE-42 link for that invoice and stops once the balance is zero.
- **MOD-TXT-08** An inbound picture on a linked conversation becomes a core file on the matter; on an unmatched one it's staged and filed when the conversation is linked.
- **MOD-TXT-09** With attach_only_shared_files on, attaching an unshared file is refused.
- **MOD-TXT-10** A walled matter's conversation, its messages, its unread count and its files are invisible to a staff user outside the wall on every screen, widget, search and endpoint, and sms.send.v1 called with that user's context answers not_allowed.
- **MOD-TXT-11** The provider setting picks which provider sends; inbound from both fixture providers lands in one inbox.
- **MOD-TXT-12** The monthly count and cost on the admin page equal the fixture's message.status costs.
- **MOD-TXT-13** No module table, log, page or response holds a provider key or a CORE-44 share link.

## 9. Zoom texting (phone-zoom upgrade)

### 9.1 What changes

phone-zoom adds `provides: sms.provider.v1` and serves its operations and events, using the same Zoom server-to-server app the firm already configured for calls. Nothing about calls or meetings changes.

### 9.2 Behavior

- **Numbers:** the numbers operation lists the firm's Zoom Phone numbers that are SMS-enabled, with the Zoom user each is assigned to (mapped to a Togavsu user through the existing staff mapping) or shared for a call queue or shared line.
- **Send:** through Zoom Phone's SMS send API as the number's assigned user or shared line, with any media fetched from the share link and uploaded the way Zoom's API takes attachments.
- **Inbound and status:** Zoom's SMS webhook events (received and sent) arrive at the module's existing Zoom webhook endpoint, pass the same x-zm-signature check, land in the same inbox table, and the 15-second processor turns them into message.received and message.status events. This is Unified's receiver, unchanged, with SMS event types added.
- **Media:** the media operation fetches a Zoom attachment by its id with the app's token and returns the bytes.
- **Registration:** Zoom requires business texting registration (10DLC) in the firm's Zoom admin. When Zoom refuses a send for that reason, the status event carries Zoom's error, and texting shows "Zoom hasn't approved texting for this number yet" with no retry.
- **Scopes:** the Zoom setup checklist on the module's settings page lists the SMS scopes beside the call scopes, so the admin can confirm the Zoom app has them.

### 9.3 Acceptance

- **MOD-ZSM-01** Against the Zoom fake, numbers returns only SMS-enabled numbers with their mapped users.
- **MOD-ZSM-02** A signed inbound SMS webhook becomes one message.received event; a bad signature is refused and stored nowhere; the same webhook twice makes one event.
- **MOD-ZSM-03** send with a picture fetches the share link once and sends one message in the fake, and a status webhook becomes message.status delivered.
- **MOD-ZSM-04** A registration refusal from the fake becomes message.status failed with Zoom's error and no second send.
- **MOD-ZSM-05** Every existing phone-zoom criterion still passes.

## 10. Telnyx texting (texting-telnyx)

### 10.1 Purpose

A carrier-direct texting provider for firms that don't use Zoom Phone, or that want texting on a different number. Telnyx is the default carrier-direct choice. Reason: Telnyx sells business texting directly at published per-message prices, and signs its webhooks with Ed25519, so the module checks them with a public key and holds no shared secret for inbound.

### 10.2 Behavior

- **Settings:** API key (secret), messaging profile id, and the Telnyx webhook public key. The settings page shows the inbound webhook address to paste into the messaging profile.
- **Numbers:** the messaging profile's phone numbers from the Telnyx API.
- **Send:** POST /v2/messages with from, to, text and media_urls (the share links), plus the messaging profile id.
- **Inbound and status:** Telnyx webhooks message.received, message.sent and message.finalized arrive at /m/texting-telnyx/hooks/telnyx, are checked against the telnyx-signature-ed25519 and telnyx-timestamp headers (refused when the timestamp is more than 5 minutes off), stored in the module's inbox table, and processed every 15 seconds into message.received and message.status, with Telnyx's reported cost.
- **Media:** Telnyx media links expire, so the processor fetches each inbound file into its own staging when the webhook arrives and serves it to texting through the media operation, then deletes it once texting confirms it's filed or after 30 days.
- **Registration:** a 10DLC refusal from Telnyx is passed through in plain words, the same as Zoom's.

### 10.3 Manifest

id texting-telnyx, name "Telnyx texting", version 1.0.0, author Chariton Media, license "Same as Togavsu", price Included, network host api.telnyx.com, inbound webhook /hooks/telnyx, scopes contracts:provide, files:read, settings:read, provides sms.provider.v1.

### 10.4 Acceptance

- **MOD-TEL-01** Against the Telnyx fake, a correctly signed message.received becomes one message.received event; a wrong signature or a timestamp 6 minutes old is refused and stored nowhere.
- **MOD-TEL-02** send posts one message with the media link and the profile id, and message.finalized becomes message.status delivered with the fake's cost.
- **MOD-TEL-03** An inbound picture is fetched when the webhook arrives and served through media after the fake's link has expired.
- **MOD-TEL-04** No table, log, page or response holds the API key.

## 11. Signing any document (lawpay-docuseal upgrade)

### 11.1 Purpose

Staff send any document on a matter for signature through the firm's own DocuSeal, to one or several signers, in order or all at once, with links by email or text, automatic reminders, and the signed copy filed back on the matter. Patrick: "We have docuseal. That should be an easy extension."

### 11.2 What exists and what carries over

lawpay-docuseal sends fee agreements today: the client signs in the portal, the firm countersigns, and the executed PDF is filed. Unified's DocuSeal send carries over unchanged: the X-Auth-Token header, submitters in order (client, then firm), the link email the firm sends through its own mail, and the webhook checked with X-Webhook-Token in constant time. Unified never saved the executed PDF; Togavsu already does, and that stays.

The fee agreement flow doesn't change. Every new path below is in addition to it.

### 11.3 Which DocuSeal the firm has

DocuSeal's free self-hosted edition sends only from templates saved in DocuSeal. Sending an uploaded PDF or DOCX with fields placed by the sender needs DocuSeal Pro or DocuSeal's cloud service. Default: the module works with both, and the admin sets docuseal_edition (free, default, or pro). Reason: DocuSeal's API reports no edition, and testing for one would leave a template behind in the firm's DocuSeal.

- **Both editions: send a DocuSeal template.** The module lists the templates in the firm's DocuSeal (GET /templates). The admin maps each one for use in Togavsu: a name, the practice areas it shows for, each DocuSeal role to a signer type (client, another contact on the matter, or a firm user), and any DocuSeal field to a matter value from the documents module's vocabulary (client_full_name, matter_number and the rest) so it arrives filled in. Staff pick a mapped template on a matter and send it through POST /submissions.
- **Pro only: send any matter file.** Staff pick a PDF or DOCX on the matter (a DOCX is sent as its PDF from the core's conversion) and place fields on the field placement screen. The module sends it through POST /submissions/pdf with the fields' areas. A file that already carries DocuSeal text tags ({{Signature;role=Client}} style) can skip placement; the module sends it as-is and DocuSeal reads the tags.
- On the free edition, Send any file shows "Sending any file needs DocuSeal Pro. You can send a DocuSeal template instead." and the template picker.

### 11.4 Field placement screen

Pages render as images from the core's PDF rendition, one under another. Staff add signers first, each with a color, then drag fields onto the pages: signature, initials, date signed, text, checkbox and name. Each field belongs to one signer, can be required or optional, and keeps its page and position as fractions of the page so DocuSeal places it the same way. Placements can be saved as a layout on the file, so sending a new version of the same document reuses them.

### 11.5 Sending

- **Signers:** any mix of contacts on the matter and firm users, each with a role label. A contact needs an email, or a mobile number when the link goes by text.
- **Order:** in order (each signer gets the link after the one before signs) or all at once. Default for any document: all at once, matching DocuSeal's default; the fee agreement keeps client then firm.
- **How the link goes:** by email from the firm's mail, as Unified sends it; by text through sms.send.v1 when the texting module is installed and the signer has consent; and to the portal's Sign tab for clients with portal access, as fee agreements do now. Staff tick any of the three per signer. DocuSeal's own emails stay off (send_email false), so every message comes from the firm.
- **Message:** subject and body for the email, with a default per firm in settings, and the matter's client-facing title in place of internal names.
- **Expiry:** expire_days (default 30) sets DocuSeal's expire_at.
- **Reminders:** Togavsu sends them itself, by the same ways the link went: reminder_every_days (default 3) and reminder_max (default 3), stopping when that signer signs, the request is voided, or it expires. Reason: DocuSeal's automatic reminders are a Pro feature, and the firm's own mail and texting keep every message in the firm's name on both editions.
- **Signing in the portal:** a client with portal access signs inside the portal's Sign tab, using the same signature_requests view the portal reads now, which the module now fills for any document, one row per signer.

### 11.6 After signing

- Each signer's completion, from the DocuSeal webhook, updates the request and writes a timeline event on the matter.
- When everyone has signed, the module downloads the executed PDF and DocuSeal's audit trail and files both on the matter as core files, the PDF marked executed and linked to the original file, the audit trail as its companion. Doc Tender names them.
- Declined or expired: the request shows who declined or that it expired, the sender gets an in-app notice, and nothing is filed.
- Void: staff void an open request with a reason; the module archives the submission in DocuSeal and the links stop working.
- Resend: staff resend to one signer, which sends a fresh email or text with the same link.

### 11.7 signature.request.v1

The module now provides signature.request.v1 for any document, exactly as written in togavsu-intake's docs/contracts/signature.request.v1.md (create, status, void, resend and its events). If the contract is already provided on main when the lane starts, the lane extends that code; otherwise it builds it. This batch adds optional fields, which the batch 2 contract rules allow without a new version: on each signer, deliver_by (a list of email, text and portal) and phone_e164; on create, docuseal_template_id (send a mapped template instead of file_id), fields (placements as on the screen), expire_days and reminders (every_days, max). An older consumer that sends none of them gets the old behavior.

### 11.8 Data

mod_lawpay_docuseal gains: template_maps (DocuSeal template id, name, practice areas, role map, field map), field_layouts (file id, version id, signers, fields), signature_requests gains signer rows (one per signer with role, contact or user, deliver_by, order, status, signed_at, DocuSeal submitter id), reminder_schedule, and audit_file_id and executed_file_id on the request. Existing rows become requests with two signers, client and firm, so the fee agreement pages read the same.

### 11.9 Permissions, events and settings

New scopes: editor:run (optional, for DOCX to PDF and page images; without it only PDFs can be sent), contracts:call (for sms.send.v1, optional). Settings: docuseal_edition, expire_days, reminder_every_days, reminder_max, the default email subject and body, default_order. Events written: signature.sent, signature.signer_signed, signature.completed, signature.declined, signature.voided, signature.expired on the matter timeline. Endpoints for agents cover listing DocuSeal templates, mapping them, sending a template or file, saving a layout, status, void and resend.

### 11.10 Acceptance

- **MOD-SIG-01** With docuseal_edition free, a mapped DocuSeal template sends to Avery Sample and Riley Placeholder with client_full_name prefilled "Avery Sample", and Send any file shows the Pro message.
- **MOD-SIG-02** With docuseal_edition pro, a PDF on 2026-0001 with fields placed for two contacts and a firm user sends through the fake's /submissions/pdf with each field on the right page and position.
- **MOD-SIG-03** A DOCX is sent as its converted PDF; with editor:run declined, DOCX files can't be picked and PDFs still send.
- **MOD-SIG-04** In order, the second signer gets the link only after the first signs in the fake; all at once, everyone gets it at the send.
- **MOD-SIG-05** A signer set to text gets the link through the texting fixture's sms.send.v1; an opted-out signer's text is refused, the sender sees why, and the email still goes.
- **MOD-SIG-06** Reminders go every 3 days, at most 3, and stop for a signer once the fake reports them signed.
- **MOD-SIG-07** On completion the executed PDF and audit trail are filed on the matter, linked to the original, and one signature.completed event is written; the same webhook twice files nothing more.
- **MOD-SIG-08** Void archives the submission in the fake; decline and expiry file nothing and notify the sender.
- **MOD-SIG-09** A client with portal access sees one Sign row for their own signer slot on a three-signer request.
- **MOD-SIG-10** A consumer calling signature.request.v1 with only the original fields gets the original behavior; with the new optional fields it gets text delivery and reminders.
- **MOD-SIG-11** Every fee agreement criterion from the module's earlier versions still passes.
- **MOD-SIG-12** A walled matter's requests, files and events are invisible to a staff user outside the wall, and create with that user's context answers not_allowed.

## 12. Conditional template sections (documents upgrade)

### 12.1 Purpose

A firm's DOCX templates can include or leave out sections on a condition, pick between wordings, and repeat a paragraph or table row once per child, per party or per any list. This section builds the engine only. It writes and changes no template text; every template stays the firm's own work.

### 12.2 The reference: DocForge

The template language is the one DocForge uses for Patrick's estate plan templates in CharitonMedia/togavsu-mo-estate-planning: Jinja2 3.1.2 with StrictUndefined, trim_blocks, lstrip_blocks and keep_trailing_newline, and DocForge's own filters in engine/filters.py. The documents module implements that language in Go inside its own code. Reason: no Go library matches Jinja2's truthiness, its undefined handling and DocForge's filter overrides exactly, and a firm that learns the syntax from one Togavsu module should find it the same in the other. mo-estate-planning keeps its own Python engine; nothing here changes it.

### 12.3 The language

Everything DocForge's 109 templates use, and nothing else:

- **Output:** {{ expression }}. Existing {{name}} tokens are expressions naming a variable, so every 1.x template keeps working unchanged.
- **Blocks:** {% if %}, {% elif %}, {% else %}, {% endif %}; {% for x in list %} and {% endfor %} with loop.index, loop.index0, loop.first, loop.last and loop.length; {% set name = expression %}; {# comments #}; whitespace control with {%- and -%}.
- **Expressions:** strings, integers, decimals, true, false, none (and True, False, None), lists; names, dotted attributes and [index] access with negative indexes and slices; == != < > <= >= in, not in, and, or, not; is defined, is not defined, is none; ~ for joining text; + - * / // %; inline a if condition else b; method calls .split(), .strip(), .upper(), .lower(), .title(), .capitalize(), .replace(), .startswith(), .endswith(); and "%02d"|format(n) style formatting.
- **Truthiness:** Python's, as Jinja2 uses it. Empty text, zero, none, an empty list and false are false; everything else is true.
- **Filters:** default (DocForge's none-aware version: it also replaces none, and with true as its second argument replaces any false value), length, count, upper, lower, capitalize, title, trim, join, first, last, int, float, string, list, round, abs, replace, map(attribute=...), selectattr and rejectattr with the tests the templates use, format, plus DocForge's format_date (long, short and year, from an ISO date), ordinal (First to Twentieth, then 21st, 22nd and so on), ternary and title_case, each behaving exactly as engine/filters.py does.
- **pronoun:** matches DocForge exactly for "Male" and "Female" (he, him, his, himself; she, her, her, herself). For any other non-empty value it returns they, them, their or themselves. Reason: DocForge's fallback was written for an intake that only records those two values, and a general firm's contacts don't; the conformance suite tests only the two values both engines share.
- **Undefined:** using a name nothing defines stops generation with the template's name, the name and the paragraph's opening words, the same as StrictUndefined. default() and is defined still work on an undefined name, as in Jinja2.
- **Anything else** (macros, includes, extends, filters not listed, call blocks) is refused when the template is uploaded, naming the tag and where it is.

### 12.4 How it fits a DOCX

DocForge renders plain text and converts it to Word afterward. The documents module renders inside the DOCX, so these rules settle how tags meet Word's structure:

- A tag split across runs is joined first, the way 1.x joins tokens. The rendered text takes the formatting of the run where the tag or expression began.
- A paragraph that holds only block tags ({% if %}, {% for %}, {% endif %} and the rest, with nothing else but spaces) is a control paragraph and is removed from the output. This is trim_blocks for Word.
- An if or for block may span any number of whole paragraphs, tables and pictures between its control paragraphs. Inline if blocks inside one paragraph work as text.
- A paragraph whose content was only expressions that all rendered empty is removed. A paragraph that was already empty in the template stays, so the firm's spacing survives.
- **Table rows:** a row whose cells hold only a {% for %} or {% endfor %} tag is a control row and is removed; the rows between them repeat once per item. if and endif rows work the same way.
- **Numbering:** paragraphs keep their Word list and heading styles, so Word renumbers sections that are left out or repeated. Cross-references aren't renumbered; Word updates fields when the document opens, and the module sets the update-fields-on-open flag when a template has any.
- Headers, footers, footnotes and endnotes render the same way. A block can't cross from the body into a header.
- Slots ({{slot:name}}) are filled first, as in 1.x, and the component's tags render with the template's values.

### 12.5 What templates can use

The values the engine gets for a matter:

- Every 1.x token name, unchanged (matter_number, client_full_name, today_long and the rest).
- Records as objects: matter (number, name, case_number, court, county, client_position, practice_area, opened_on, custom fields as matter.custom.key), client (the chosen client party: full_name, first_name, last_name, also_known_as, address lines, city, state, zip, email, phone, gender and pronouns when the contact has them, birth_date, custom), parties (every party on the matter, each with role, role_label and the same contact fields), parties_by_role (the same list keyed by role, for example parties_by_role.child), firm, attorney, today (ISO date) and served_party.
- answers: values from the template's own questions (12.6).

Dates are ISO strings so format_date works on them. Lists are lists so for and length work. A contact field the viewer can't read under walls or attorney-only rules is undefined, which stops generation and names it, so nothing hidden is printed.

### 12.6 Template questions

A template or package can carry its own questions, built with pkg/modulekit/forms (text, long text, number, money, date, yes or no, choice, and a repeating group of those for things like a list of children not entered as parties). Each question has a name used in the template as answers.name, a label, help text, required or not, and an optional condition from the forms kit's conditions. The assemble page shows the questions after the token inputs. Answers are used for that run and never stored, the same rule 1.x has for typed values.

Any name the template uses that isn't a known value or a question becomes a text input on the assemble page, as manual tokens do in 1.x.

### 12.7 Preview and checks

- Upload and save check the template's syntax and refuse it with every error listed.
- The template page lists every name and question it uses, the blocks it contains, and where each one is.
- Test with matter: staff pick a matter and answers, and the module renders a preview DOCX that isn't filed, so they can see which sections appear.

### 12.8 Conformance

The lane builds a conformance suite of synthetic templates (no DocForge or firm legal text) covering every feature in 12.3, renders each through Python Jinja2 3.1.2 with DocForge's settings and filters to produce expected text, checks those expected files into the repo, and requires the Go engine's text output to match byte for byte. A second set of DOCX fixtures covers each rule in 12.4.

### 12.9 Acceptance

- **MOD-TPL-01** Every conformance template's Go output equals Jinja2 3.1.2's output byte for byte.
- **MOD-TPL-02** Every documents 1.x criterion still passes with the new engine, and a 1.x template generates the same DOCX as before.
- **MOD-TPL-03** An if block spanning three paragraphs and a table appears when its condition is true and leaves no empty paragraph when false.
- **MOD-TPL-04** A for block over parties_by_role.child writes one paragraph per child in order, with loop.last controlling "and" before the last name.
- **MOD-TPL-05** A table with a for control row writes one row per party and removes the control rows.
- **MOD-TPL-06** A tag split across four runs renders in the first run's formatting.
- **MOD-TPL-07** A paragraph that was empty in the template stays; a paragraph of only an empty expression is removed.
- **MOD-TPL-08** An undefined name stops generation, names the template, the name and the paragraph, and publishes nothing; default() on the same name renders the fallback.
- **MOD-TPL-09** A template using {% macro %} is refused at upload with the tag and its paragraph named.
- **MOD-TPL-10** A template question "children" as a repeating group renders one paragraph per entry, and the typed names appear in no table, log or event.
- **MOD-TPL-11** A contact field the viewer isn't allowed to read is undefined, and generation stops naming it.
- **MOD-TPL-12** Test with matter returns a preview DOCX and files nothing.
- **MOD-TPL-13** Paragraphs left out of a numbered list keep no numbering of their own, and the numbers LawCraft shows for the output run without gaps.

## 13. Build plan

### 13.1 Order

1. **Control change (integration lead):** this PRD on main beside the core PRD, the two new repos (togavsu-texting, togavsu-texting-telnyx) made from the batch 2 module repo layout, and the controller plan with the lanes below.
2. **In parallel:**
   - **module-core lane:** core update 3 (section 4), then payment plans and autopay (section 5), calendar sync (section 6) and trust reconciliation (section 7), released as one signed core update. Done when CU3, PLN, CAL and TRC criteria pass. The three features can run as sub-agents inside the lane once section 4 is merged.
   - **documents lane:** section 12. It doesn't wait on the core.
   - **texting lane:** section 8, against a signed fixture provider built from the contract files.
   - **phone-zoom lane:** section 9.
   - **texting-telnyx lane:** section 10.
   - **lawpay-docuseal lane:** section 11, against a texting fixture for sms.send.v1.
   - **client-portal lane:** section 5.11 and the README line in 8.10, against coretest fixtures of the plan and autopay endpoints until the core update is released.
3. **Integrate (integration lead):** every module on the released core, the cross-feature criteria in section 14, guide pages for each feature, and a fresh-install check.
4. **Sign and release, kept private.**

### 13.2 How it runs

The build runs the way batch 2 runs: the integration lead launches lanes on GitHub-hosted runners through the Lane agent workflow, GitHub is the canonical source, and docs/build/WORKFLOW.md is the procedure, with one change: the builder is Claude Code on Patrick's Max plan, and neither Codex nor Cursor is used. Module repositories without a lane workflow are built by Claude Code sessions run by the integration lead. The integration lead updates WORKFLOW.md to say so in the control change. Lane agents use sub-agents wherever their work splits. Nothing builds, tests or installs on Patrick's machines; Render-1 holds only the control checkout and launches cloud jobs. The build sets no time limit or timeout Patrick hasn't approved.

### 13.3 Tests

The core features have unit tests and Postgres acceptance tests in the core's test kit with the synthetic firm (Example Law LLC, Jordan Testwell, matter 2026-0001 Sample v. Placeholder, client Avery Sample, staff Riley Placeholder, Testcounty). Every module has unit tests and one Postgres acceptance suite on pkg/modulekit/coretest that builds and signs the package with a generated test key, installs it on the composed core, and drives every criterion with users of every role, a walled matter, and context and agent tokens. Failure paths are part of each criterion. LawPay, Google, Microsoft, DocuSeal, Zoom, Telnyx and bank files are fakes and synthetic fixtures only, and test helpers refuse any other host. No test uses a current client's matter or any real record.

### 13.4 Review gate

Every PR gets the Codex checkpoint, the Opus review run by the Claude Code GitHub Action, at its exact base and head SHAs; a missing, failed or stale review blocks the merge. Review findings are fixed by the lane, not passed to Patrick. Fix passes: limit passes to fix the same issue to 3, then raise it with Patrick. Green PRs (every required check passing, every thread resolved) are merged with a merge commit without waiting on Patrick. When automation stops for any reason, the build controller emails Patrick at the stall-alert address naming the issue, the attempts and what's blocking, and work that doesn't depend on it keeps going.

### 13.5 Reporter

After each stage a reporter agent posts on the tracking issue and the controller emails Patrick: what merged, the criteria that passed, anything that failed and how it was fixed. Releases and publishing still wait for Patrick's word.

## 14. Acceptance

The build is done when all of this is true and working in production:

- Core update 3 with payment plans and autopay, calendar sync and trust reconciliation is merged, released as a signed core update and applied, and passes CU3, PLN, CAL and TRC.
- documents, lawpay-docuseal, client-portal and phone-zoom pass their new criteria and every criterion from their earlier versions.
- texting and texting-telnyx pass every MOD-TXT and MOD-TEL criterion.
- Each module is signed, released as a private draft, installs from its local signed file onto a fresh install of the updated core, and uninstalls, with no core restart.

Shared criteria:

- **B3-ALL-01** Every module from batches 1, 2 and 3 installs together on one core; disabling or removing texting, texting-telnyx or lawpay-docuseal leaves the others and the core working, and anything that used it says so in plain words.
- **B3-ALL-02** Every action on every new screen has an API endpoint, and each module serves its OpenAPI document; every new core action is in the core's OpenAPI spec and MCP.
- **B3-ALL-03** Every feature's guide pages appear in help and search, under the module's heading for modules.
- **B3-ALL-04** No table, log, page, event or response holds a password, token, API key, secret, card number, bank account number or plain SSN in any test run.
- **B3-ALL-05** A staff user outside a wall gets nothing from a walled matter from any feature in this batch: no plan, installment, calendar title, text, conversation, signature request, generated value or reconciliation total that includes it.
- **B3-ALL-06** Every setting named in this PRD exists with the default named here, shows on the admin page or the module's settings page with help text, and changes behavior as described.

Cross-feature criteria, with the real modules in place of fixtures:

- **B3-INT-01** A payment plan offered on 2026-0001 texts Avery Sample the review link through texting and the Telnyx fake; she authorizes in the portal; the first installment paid in the LawPay fake shows on the plan, in trust and on the next reconciliation worksheet as a deposit to match.
- **B3-INT-02** An engagement letter generated from a conditional template with two signers goes out for signature through lawpay-docuseal with the client's link by text and the co-signer's by email; the executed PDF and audit trail land on the matter.
- **B3-INT-03** A court date made in Togavsu reaches the Google fake's firm calendar, a texting reminder is scheduled for it, moving it in the Google fake moves both, and deleting it in the fake puts it back and keeps the reminder.
- **B3-INT-04** An invoice sent on a matter with autopay on schedules the charge, texts the invoice notice with its portal link when that notice is on, and once the charge is paid the invoice reminder texts stop.
