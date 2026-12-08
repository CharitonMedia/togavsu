# Timers work like the staff portal (Dec 8, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Togavsu timers work like Patrick's staff portal. This confirms the change to the core PRD timer rules that the Dec 8 page layouts record left open (docs/decisions/2026-12-08-page-layouts-and-redesigns.md):

- A timer can start before its matter is picked.
- Each person can run more than one timer at once, up to a firm setting, timers per person, which defaults to 3 as in the staff portal.
- Time still lands on a matter before it becomes a time entry.

Other details that PR 134 copies from the staff portal's time system, such as how a timer saved through the review form is stored, follow his instruction to "make it work like mine"; they are an implementation reading of that instruction, not details he named one by one. PR 134 carries the matching core PRD edits (the timers record, the Time and billing settings line and the top bar's Timers item).

## Record

- Dec 7, 2026, about 4:50 PM CT, Patrick: "The time doesn't work well - I would prefer that it use the same system as my staff portal."
- Dec 7, 2026, 11:26 PM CT, Patrick was asked: "Your staff portal lets a timer start before a matter is picked, and each person can run up to 3 at once (the 3 is a firm setting). Togavsu's plan said one timer per matter, matter required. The rebuild copies your portal; time still lands on a matter before it becomes an entry. Should Togavsu timers work like your staff portal?"
- Dec 8, 2026, 12:16 AM CT, Patrick answered: "1. Yes. Make it work like mine. The staff seems to like it."
