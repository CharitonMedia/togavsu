# LawPay card payments in core (Dec 3, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

LawPay is the core's default card processor; a payment module the admin picks in Admin > Payments overrides it. LawPay in Togavsu works exactly the way the firm's current PMS (Nolan PMS Unified) handles LawPay, with nothing added. Core PRD section 8.23 records the flow.

## Record

- Dec 3, 2026: Patrick approved the Togavsu 1.0 alpha release plan, whose code lane moves LawPay into core as the default processor with module override.
- Dec 3, 2026, Patrick on how payments work: "Togavsu send the person to pay. They pay lawpay. Lawpay tells us what they paid."
- Dec 3, 2026, Patrick on the scope: "We're not rebuilding LawPay from scratch. ... you put it in, you send it to LawPay. It's an iframe. They click go. No different than how we would handle Stripe. ... LawPay reports back to us, usually via webhook, what the result is."
- Dec 3, 2026, Patrick on matching the PMS: "if you're going to use what we're using, then you're going to use what we're using. You're not going to change it, because when you change it, you have problems."
- Dec 3, 2026, Patrick on refunds: staff do them in the LawPay console.
- Dec 3, 2026, 7:14 PM CT: Patrick told the build to record this decision in the core PRD and task list (this change).

Quotes are lightly trimmed (marked "...") and cleaned of profanity; the meaning is unchanged.
