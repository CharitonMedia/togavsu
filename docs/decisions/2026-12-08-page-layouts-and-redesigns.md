# Page layouts on every page, the staff portal redesigns and expense markup (Dec 8, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Every staff page gets the layout controls the Home page has. A user can arrange, show and hide a page's panels and save named setups for each page. This overrides core PRD section 8.6, which limits user layouts to the Home screen; PR 133 carries the matching PRD edit.

The screen redesigns are approved to merge once their checks pass: contacts, the matter page, settings, the invoice PDF and time tracking, plus the arranged-panel layouts for documents, calendar, billing, admin and trust.

Time tracking uses the same system as Patrick's staff portal, as he asked. In that system (nolan-pms-unified, staff_timers and /api/timers) a timer's matter is optional and one person can run at most 3 timers. This overrides the core PRD "Time and expenses" timers line ("one running timer per user per matter") and the shell Timers line: a timer may start before its matter is picked, and a firm setting caps how many timers one person runs (default 3). A time entry still needs a matter. PR 134 carries the matching PRD edits.

The expense markup change in the time tracking work is not approved: no change folds a stored markup into older expenses, and existing expense records are left as they are.

Expense markup is the firm's option, not a rule the software imposes. Rules differ by state, so Togavsu gives the attorney the choice: markup is off by default (0 percent), the firm can turn it on or off and set the percent, including a different percent for each expense type, and nothing in the code forbids marking up any type of expense. This adds to the core PRD expenses line and the Time and billing settings line; the expense markup PR carries those edits.

## Record

- Dec 7, 2026, about 4:42 PM CT, Patrick: "Yes, but we seemed to have only established the user configurable layout on the home page - that needs to be the case on every page. If there is information that can be presented, the user should be able to configure it."
- Dec 7, 2026, right after, Patrick: "Make sure it it allows for trhe save of page set-ups. on each page."
- Dec 7, 2026, about 4:50 PM CT, Patrick: "The time doesn't work well - I would prefer that it use the same system as my staff portal."
- Dec 7, 2026, 10:00 PM CT, Patrick was asked: "Screen redesigns and page layouts: contacts, matter page, settings, invoice PDF, time tracking, and the arrange-panels layouts for documents, calendar, billing, admin and trust. Merge them all once they're green?" In the same message he was asked whether time tracking should fold the markup on existing expenses into their amounts, including billed ones, or apply it only going forward.
- Dec 7, 2026, 10:45 PM CT, Patrick answered: "1. Yes" and "2. I do not understand this. I think I disagree with the premise, making the execution void regardless". The redesigns and layouts are approved; the markup fold is not.
- Dec 7, 2026, 11:02 PM CT, Patrick: "Yes that blanket markup is you are describing is illegal. There are some things that can be marked up - sales of products for example - but a hired expense like a courier can not be."
- Dec 7, 2026, 11:04 PM CT, Patrick: "no see you made a rule where I gave you an explanation - just leave it as an option - every state is different. We give the attorney options and choices."
