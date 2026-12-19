# Togavsu has no matter walls (Dec 19, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Matter walls are removed from the core and from every module. Every signed-in staff, attorney and admin user sees every matter on every surface: lists, search, widgets, reports, the API, MCP, files, Doc Tender, billing, trust, calendars, notices and mail.

Clients keep only what the client portal gives them: their own matters' shared items, and the client access window after a matter closes. The accountant role stays read-only financial. Admins alone change firm settings, users, roles and access; that is the only role difference among staff, attorneys and admins.

A new migration drops the `matter_walls` table. The core keeps no wall hooks. A firm that wants walls may add them only as a module it installs.

## Scope

This decision replaces the two Dec 11, 2026 wall decisions: admins pass every matter wall, and carry-over applies no matter walls. Backups, restores and carry-over stay admin-only.

## Runtime follow-up for SMS

Keep `sms.send.v1` signing links and scheduled signing reminders working for installed modules across the
core update, including consumers whose existing grant is `contracts:call`. Preserve the v1 request and
response envelopes and the existing link and scope requirements. The core broker must authorize each
automated send as the authenticated calling module before dispatch, using the approved contract link and
the core's policy for the requested matter and contact. Texting's bearer authorizes its provider reads
only. Keep contact membership, destination number, consent, opt-out and quiet hours checks.

Verify the update with an existing v1 consumer and provider, including a successful context-free signing
reminder and a denied call that never reaches texting. Use the existing CORE-42
`GET /api/v1/portal/links?kind=signature&id=...` route for the sign-in-required portal link. Land the
broker and compatibility work with the runtime removal.

## Record

- Dec 19, 2026, Patrick: "I want all the wall shit removed. Um, if a large firm wants to add a module that puts in walls, they're more than welcome. But I want this removed."
- Dec 19, 2026, Patrick: "how exactly are we supposed to wall matters off in a fucking 2-person office? We're a 1-person office since the main users are probably going to be solos."
