# Administrative settings page layout (Dec 7, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

The admin page at /admin lists its tabs in a left sidebar under five groups: Firm, Practice, Documents, Look and screens, and System. On a phone the list sits above the settings. Each setting is a labeled field with a one-line explanation. A setting whose value differs from its default also shows the default and a Reset to default button; a setting at its default shows neither. This replaces the wrapping row of tabs and the Name / Current value / Default table. Core PRD section 8.7 records the rule.

## Review notes (Dec 7, 2026)

Patrick's review of the first build added five rules, and a follow-up review added a sixth, kept here with the layout above:

1. One Save per tab. Each tab is one form with a single Save changes button at the bottom; there is no Save beside a field. Only settings whose value changed are saved. Every changed value is checked before any is written; if one is refused, nothing is saved and the reason shows next to that field. Reset to default stays a per-setting button.
2. Every input is the same width, in one column: labels on the left, inputs on the right on a desktop, stacked on a phone with no sideways scrolling. A number with a unit takes the same total width as a plain input.
3. Money settings (the registry's cents kind) show a $ sign and take a dollar amount, such as $ 0.00.
4. Labels are in sentence case ("Time increment"), with acronyms and names kept (API, AI, URL, PDF, SMTP, LawPay, Togavsu).
5. Labels are a few words. A longer label moves its detail into the explanation line; "Days a Payment Service Can Update a Pending Payment" is now "Pending payment window".
6. Units sit beside the box: % on percent settings, days on day settings, minutes or characters where they apply. The explanation line is one sentence of about 15 words or fewer; anything longer goes under Advanced. A format setting shows an example in its explanation and as the empty box's placeholder. A label that only reads inside its group keeps the group in messages, such as "per-minute limit for Read a note".

## Record

- Dec 7, 2026, 4:18 PM CT, Patrick on the settings page: "We are also going to have to make this more attractive."
- Dec 7, 2026, 4:36 PM CT: asked whether this redesign comes before or after the alpha, with the layout above as the proposal, Patrick answered "before".
