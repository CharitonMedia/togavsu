# Collect a consultation card

Module pages keep an opaque origin. Their iframe and CSP sandbox never receive
`allow-same-origin`. LawPay Hosted Fields runs in a core-owned popup, opened from
a click on either a staff module page or a public `/p/<module>/` page. The popup
escapes the module sandbox through the existing `allow-popups-to-escape-sandbox`
permission. This works for public pages without introducing a second public shell.
The module loads only the core helper. It never loads LawPay's script.

Include `/payments/module-card.js`, or serve `modulekit.CardCaptureJS` as
`text/javascript` from your own module. Call directly from a click handler:

```js
const card = await TogavsuCard.collect({
  coreOrigin: 'https://firm.example',
  module: 'intake',
  purpose: 'standard_consultation', // or emergency_consultation
  context: viewerContextToken,    // staff: current frame context token
  // step: publicStepToken,       // public: X-Togavsu-Public-Step from the proxy
  // fill: {name, email, address, postal}, // optional: what the person already typed
});
// card contains only {token_id}. Submit it once through your intake payment API.
```

Refresh an expired staff context token with the existing frame context bridge.
Pass the core-issued public step token to the public page from the module's
proxied request header. Never use a module API token in browser code. A public
module must declare `getPaymentHostedFields` and `chargeOperatingFee` in
`public_operations`. All modules need approved `payments:read` and
`payments:write`. Public use also requires `public_pages:serve`.

The core validates the capability's module, enabled installation and current
approvals before rendering. Staff context requires an admin, attorney or staff
viewer. Public context requires a valid core-signed public step. Only built-in
LawPay and the two consultation purposes are supported. The current fee must be
on and set. The demo does not collect real cards.

The helper opens `/payments/card/<module>` with `request_id`, `purpose`, and
`context` or `step`. Treat these URLs as credentials. The core sends no-referrer
and no-store headers. Its CSP refuses framing and permits the configured HTTPS
Hosted Fields script and nested card fields. Credentials, account ids and the
LawPay secret key are never in this page.

The message format is strict, with no additional properties:

| Direction | Message |
| --- | --- |
| Popup to module | `{type: "togavsu:card.ready", request_id}` |
| Module to popup | `{type: "togavsu:card.collect", request_id, purpose}` with one transferred MessagePort |
| Module over the bound port | `{type: "togavsu:card.fill", request_id, name, email, address, postal}`, optional |
| Popup over the bound port | `{type: "togavsu:card.token", request_id, token_id}` |
| Popup over the bound port | `{type: "togavsu:card.cancel", request_id}` |
| Module over the bound port | `{type: "togavsu:card.received", request_id}` |

`request_id` is a fresh ASCII identifier of 16 to 128 characters using letters, digits,
underscore or hyphen. The helper uses 128 random bits from `crypto.getRandomValues`, which is available
in opaque origins without requiring `crypto.randomUUID`. The popup accepts only its
exact opener WindowProxy, browser origin `null`, matching request and purpose,
the exact three keys above, and exactly one transferred MessagePort. The helper accepts only its exact popup
WindowProxy, the configured core origin and matching request id. The helper
sends to the exact core origin. The ready message uses `*` because the receiving module has an opaque origin.
The helper transfers a fresh MessagePort only after validating that ready message.
The popup closes after the helper acknowledges receipt.
Token and cancel replies use that port, so navigation of the opener cannot deliver
a token to its next document. A sibling module,
parent shell, forged request, extra field or different origin is refused. No
card details are sent through this bridge. LawPay's additional token properties
are discarded. Closing, cancelling or blocking the popup rejects the helper
promise. After closing a configuration error page, show the rejection beside
the intake form and let the person try again.

Capture does not charge. Keep the returned single-use token in memory and send
it once to the intake payment action with the fee the client confirmed. The core
checks that expectation against its current setting before charging. A lost charge response must not trigger another tokenization or charge.

# Fees and receipts

Read `GET /api/v1/payments/consult-fees` with `settings:read` for every payment
method and channel. Declare `getConsultFees` in `public_operations` for public
steps. It returns `enabled`, nullable `standard_cents` and `emergency_cents`, and
`currency: "usd"`. Admins must enter whole-dollar fees of at least $1. The
settings form and API refuse blank and zero amounts and keep saved values. Turn
consultation fees off to stop charging. While off, consultation charges return
`consult_fee_off` before LawPay or a processor runs. A legacy blank fee saved
before validation existed is returned as null; charging it returns
`consult_fee_unset` and "Set the consultation fee in Admin > Payments."

Configured fees apply to consultation charges through core LawPay and consultation
processor payments when they start. Trust deposits and other payments keep their
existing behavior. Manual and bulk entries keep entered amounts, including while
fees are off. Processor completion keeps the authorized amount. Only admin,
attorney and staff may mark pro bono. Do not substitute module fees for consultation
charges.

Charge with `POST /api/v1/operating/pay` (`chargeOperatingFee` over MCP):

```json
{
  "token_id": "single-use-hosted-fields-token",
  "fee_type": "standard_consultation",
  "expected_amount_cents": 17500,
  "intake_reference": "module-intake-reference"
}
```

The example amount must come from `getConsultFees` and be the price shown to and
confirmed by the client. Send `contact_id` or `intake_reference` for a pre-matter
charge. For an existing matter, send `matter_id` and its client `contact_id`.
`expected_amount_cents` is optional for every fee type and must be an integer
when supplied. Omitting it keeps the existing charge behavior. Modules taking
consultation fees should always send it for `standard_consultation` and
`emergency_consultation`, including their aliases `consult_standard` and
`consult_emergency`. This route currently supports only those two consultation
purposes. `amount_cents` remains ignored and cannot replace the
expectation. `TogavsuCard.collect` only collects a token; your payment action
builds this request. Keep the same `Idempotency-Key` and request body when
recovering a lost response. A completed replay returns the original response
unchanged, even if fees change or charging is turned off afterward.

Charge refusals:

- HTTP 400, validation error: a supplied `expected_amount_cents` is null or not an
  integer. Send the price the client confirmed.
- HTTP 409, `consult_fee_changed`: the expected price differs from the current
  fee. `details` contains the current integer `amount_cents` and boolean
  `enabled`. No LawPay call or write occurs, including no idempotency reservation.
  Show the current fee and ask the client to confirm before trying again.
- HTTP 422, `consult_fee_off`: charging is off and the amount still matches.
  Continue without a consultation charge or ask staff to review the setting.
- HTTP 422, `consult_fee_unset`: the fee has a legacy blank value. Ask an admin
  to set the consultation fee in Admin > Payments.
- HTTP 409, `idempotency_conflict`: a used key has a different request body,
  including a different `fee_type`. Recover the original result before starting
  a separate payment.

After making the contact, matter and client party, call
`POST /api/v1/operating/payments/<receipt_id>/attach` with
`{matter_id, contact_id}` and an `Idempotency-Key`. The core allows only the module
that created the approved operating receipt. It preserves the receipt id, amount
and gateway transaction, creates the same matter payment as a consultation on an
existing matter, and emits the usual payment events. Repeating an attachment
returns that payment; a different matter or contact returns 409. Public flows using
a step credential must list `attachOperatingIntakePayment` in `public_operations`. Role
and client-party checks still apply. This operation never calls LawPay.

# Test support

`c.LawPay.Configure()` points a `coretest.Core` at its local TLS LawPay stand-in.
The core trusts that server's certificate through its injected adapter. Set the
fee toggle and amounts through the admin API, just as an install does. Call
`c.LawPay.Decline()` or `c.LawPay.Approve()` to change the response; inspect
`c.LawPay.Charges()` for requests. Use
`c.LawPay.SetConsultFees(standardCents, emergencyCents, enabled)` to change the
admin settings after saving a module price, then submit that earlier price as
`expected_amount_cents` and assert HTTP 409 with no new charge or payment row. No real account or network service is used.

The browser regression uses the dashboard QC harness dependencies. Run:

```sh
TOGAVSU_UI_QC_NODE_MODULES=/path/to/node_modules CHROME=/path/to/chromium \
  go test -count=1 -timeout 0 ./internal/core -run TestModuleCardAccessAndBrowser -v
```

The core image cases in CI include this regression and require it to pass without
skips. Its local Hosted Fields script refuses an opaque origin, creates real nested
frames and returns a synthetic token. It tests staff and public module pages.
