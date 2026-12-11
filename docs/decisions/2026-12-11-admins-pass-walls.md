# Admins pass every matter wall (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

No matter wall keeps out an admin. A signed-in user who holds the admin role reads and changes every matter, walled ones included, on every surface: lists, search, widgets, reports, the API, MCP, files, Doc Tender, billing, trust, calendars, notices and mail. Any admin may change a matter's wall, whether the wall names them or not.

Walls still hold for every other role: attorney, staff, accountant and client. A module's own token has no user, so it stays outside every wall even when it carries the admin role. A module call made through an admin's context token runs as that admin. Mail that goes to a list with outside addresses, an outside calendar's firm feed and extra missed-charge addresses still name a walled matter by kind only, because the people reading them aren't admins. Doc Tender's review mail goes to the admins in full and to any other address by kind.

The rule lives in one place, `domain.PassesWalls`. `domain.Decide` and both wall readers apply it, so every check that asks whether a wall lets a person in gets the same answer.

## Acceptance

ADM-01 An admin who isn't on a matter's wall gets the matter on the matter read and list, search, widgets, reports, files, billing and trust, the calendar, and the API.
ADM-02 An attorney, staff member, accountant or client who isn't on the wall still gets not found on each of those surfaces.
ADM-03 Any admin can replace a matter's wall. No other role can.
ADM-04 Notices and staff mail about a walled matter reach every admin, along with the people on the wall.

## Scope

This change implements administrator access only. Additional cached-response authorization work is deferred by the product owner; existing idempotency behavior is unchanged.

## Record

- Dec 11, 2026, Patrick: "A.  An admin can't admin if they are walled out."
- Dec 11, 2026, Patrick: "The admin has full access to everything, period. That's the whole point of being the administrator."
