# Togavsu has no matter walls (Dec 19, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Matter walls are removed from the core and from every module. Every signed-in staff, attorney and admin user sees every matter on every surface: lists, search, widgets, reports, the API, MCP, files, Doc Tender, billing, trust, calendars, notices and mail.

Clients keep only what the client portal gives them: their own matters' shared items, and the client access window after a matter closes. The accountant role stays read-only financial. Admins alone change firm settings, users, roles and access; that is the only role difference among staff, attorneys and admins.

A new migration drops the `matter_walls` table. The core keeps no wall hooks. A firm that wants walls may add them only as a module it installs.

## Scope

This decision replaces the two Dec 11, 2026 wall decisions: admins pass every matter wall, and carry-over applies no matter walls. Backups, restores and carry-over stay admin-only.

## Record

- Dec 19, 2026, Patrick: "I want all the wall shit removed. Um, if a large firm wants to add a module that puts in walls, they're more than welcome. But I want this removed."
- Dec 19, 2026, Patrick: "how exactly are we supposed to wall matters off in a fucking 2-person office? We're a 1-person office since the main users are probably going to be solos."
