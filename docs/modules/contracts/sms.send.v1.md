# sms.send.v1

Text a client from the firm's texting module. Provided by texting; consumed by any module, in this batch
lawpay-docuseal for signing links. One provider per firm. Every send follows texting's consent, opt-out and
quiet hours rules, the same as a staff text.

## Operations the provider serves

- **send** `{ "contact_id": "...", "matter_id": "...", "body": "...", "kind": "link_notice" | "reminder" |
  "message", "link_kind": "invoice" | "plan" | "payment_method" | null, "link_id": string|null }` returns
  `{ "message_id": "...", "status": "queued" | "sent" }`. `link_kind` and `link_id` are optional and go
  together. With them, texting gets the client portal address from CORE-42 (GET /api/v1/portal/links) and puts it
  where `body` has `{link}`; a consumer never builds a portal address itself. `link_kind` with no `{link}` in
  `body` is `invalid_input`. `message_id` is texting's id for the message. The message is logged on the matter's
  conversation like any other. Errors add:
  - `no_consent`: require_consent is on and the number has no consent on record.
  - `opted_out`: the number has opted out and hasn't texted START since.
  - `no_number`: the contact has no mobile number, or texting has no firm number to send from.
  - `quiet_hours`: the send falls inside quiet hours. The error also carries `"message_id"` and `"send_at":
    "<RFC 3339>"`, the time the text will go. The text is already queued and goes then with no further call.
  - `texting_off`: texting is turned off or no provider is linked.

  `not_allowed` is returned when the context token's viewer can't see the matter, including a matter walled
  from them. A contact that isn't on the matter is `invalid_input`.

## Events

None.
