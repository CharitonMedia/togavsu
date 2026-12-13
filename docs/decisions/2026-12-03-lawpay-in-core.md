# LawPay card payments in core (Dec 3, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

LawPay is the core's default card processor; a payment module the admin picks in Admin > Payments overrides it. LawPay in Togavsu works exactly the way the firm's current PMS (Nolan PMS Unified) handles LawPay, with the two additions approved below. Core PRD section 8.23 records the flow and section 8.7 lists the Payments-tab settings.

## Record

- Dec 3, 2026: Patrick approved the Togavsu 1.0 alpha release plan, whose code lane moves LawPay into core as the default processor with module override.
- Dec 3, 2026, Patrick on how payments work: "Togavsu send the person to pay. They pay lawpay. Lawpay tells us what they paid."
- Dec 3, 2026, Patrick on the scope: "We're not rebuilding LawPay from scratch. ... you put it in, you send it to LawPay. It's an iframe. They click go. No different than how we would handle Stripe. ... LawPay reports back to us, usually via webhook, what the result is."
- Dec 3, 2026, Patrick on matching the PMS: "if you're going to use what we're using, then you're going to use what we're using. You're not going to change it, because when you change it, you have problems."
- Dec 3, 2026, Patrick on refunds: staff do them in the LawPay console.
- Dec 3, 2026, 7:14 PM CT: Patrick told the build to record this decision in the core PRD and task list (this change).
- Dec 3, 2026, 8:52 PM CT, Patrick on No-Go: "That would be a conflict check no-go. The conflict check says there's an issue, and I say, stop. It's no-go."

- Dec 3, 2026, 7:29 PM CT: Patrick said "do it" when asked whether to add the webhook URL token and missed-charge email:
  - **Webhook URL token:** the LawPay webhook URL carries a secret token the admin enters on the Payments tab, sealed like the keys; Togavsu does not generate it. The tab shows the full URL to paste into LawPay. A missing or wrong token gets 401 and nothing is stored or changed; while no token is set, the webhook refuses every request. With the right token, section 8.23's PMS behavior applies. A live transaction read from LawPay is not approved.
  - **Missed-charge email:** if LawPay approves a trust deposit or operating fee but Togavsu fails to record it, Togavsu emails the admins and the matter's responsible attorney through system mail (core PRD section 8.8) with the client, matter, amount, account (trust or operating), LawPay transaction id and time, in addition to the existing log entry and the client's contact-the-firm message. The admin can add recipients on the Payments tab. There is no retry, recovery or exceptions queue.

Quotes are lightly trimmed (marked "...") and cleaned of profanity; the meaning is unchanged.
