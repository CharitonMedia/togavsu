# Hosted demo that resets every hour (Dec 3 and Dec 4, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Chariton Media runs a free public demo of Togavsu on its own hosting machine, wiped and rebuilt every hour, with a fictional sample firm. It runs a separate core build selected by the Go build tag `demo`, so a firm's install never contains the demo's setup commands, sample firm or sign-in buttons. The sign-in screen offers one-click Admin, Attorney, Staff, Accountant and Client buttons for the sample accounts. Core PRD section 8.24 records the behavior and its acceptance criteria, DEMO-01 to DEMO-10.

## Record

- Dec 3, 2026, 1:14 AM CT: Patrick approved the Togavsu 1.0 alpha release plan ("approved.").
- Dec 3, 2026, 1:16 AM CT, Patrick on the website and demo: the website is "the bare minimum. I would like a free to play hosted test site that resets every hour." The demo was added to the alpha plan on the hosting machine.
- Dec 4, 2026, 3:58 PM CT: Patrick said "Yes" to moving the test-install setup code out of the core and into the demo build.
- Dec 4, 2026, 5:24 PM CT: Patrick said "Yes" to adding the demo's one-click role sign-in buttons to the build plan.
- Publishing the demo (DNS and opening it to the public) waits for Patrick's separate yes.
