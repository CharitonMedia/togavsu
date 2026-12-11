# Admins pass every matter wall (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

No matter wall keeps out an admin. A signed-in user who holds the admin role reads and changes every matter, walled ones included, on every surface: lists, search, widgets, reports, the API, MCP, files, Doc Tender, billing, trust, calendars, notices and mail. Any admin may change a matter's wall, whether the wall names them or not. Backups, restores and carry-over are admin-only, so they list and bring back records on every matter.

Walls still hold for every other role: attorney, staff, accountant and client. A module's own token has no user, so it stays outside every wall even when it carries the admin role. A module call made through an admin's context token runs as that admin. Mail that goes to a list with outside addresses, an outside calendar's firm feed and extra missed-charge addresses still name a walled matter by kind only, because the people reading them aren't admins. Doc Tender's review mail goes to the admins in full and to any other address by kind.

The rule lives in one place, `domain.PassesWalls`. `domain.Decide` and both wall readers apply it, so every check that asks whether a wall lets a person in gets the same answer.

A saved answer to a repeated request (an Idempotency-Key replay) passes the same check before it goes out. `domain.Policy.ReplayBlocked` reads every record id the stored request and answer refer to (an `id`, `*_id` or `*_ids` field, a link's path, or a receipt kept as JSON text; an id typed into a note is not a reference) and asks `Decide` about each matter, about the matters a contact in it is a party to, the way a contact read does, and about the matter a payment, ledger row, calendar event or other matter record sits on now. Someone taken off a wall gets not found in place of the stored answer; an admin gets it.

## Acceptance

ADM-01 An admin who isn't on a matter's wall gets the matter on the matter read and list, search, widgets, reports, files, billing and trust, the calendar, and the API.
ADM-02 An attorney, staff member, accountant or client who isn't on the wall still gets not found on each of those surfaces.
ADM-03 Any admin can replace a matter's wall. No other role can.
ADM-04 Notices and staff mail about a walled matter reach every admin, along with the people on the wall.
ADM-05 A repeated request with the same Idempotency-Key replays its saved answer to an admin and a wall member, and returns not found to someone outside the wall.

## Record

- Dec 11, 2026, Patrick: "A.   An admin can't admin if they are walled out."
