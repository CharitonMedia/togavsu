# Carry-over applies no matter walls (Dec 11, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Backups, restores and carry-over are admin-only. Carry-over is the work staff saved after the backup a restore went back to; an admin lists it, brings it back, leaves it out and deletes the list from the Backups admin page or through /api/v1/carryovers. Every one of those routes goes through backups.admin, which requires the admin role for a signed-in session and for an API token alike.

Carry-over applies no matter walls. The list shows the admin the work on every matter, walled ones included, with each matter's name, and the admin can bring any of it back, leave it out or delete the list. The core sends the supervisor no wall guard with a bring-back, a leave-out or a delete.

## Why

A restore already puts back every matter, walled ones included, and the admin runs it. Carry-over is the rest of that same restore, so it follows the same rule.

This file covers backups, restores and carry-over only. The rule in docs/architecture/contracts.md that a walled matter is hidden from an admin who is not on the wall is unchanged by it.

## Record

- Dec 11, 2026, Patrick: "The are no maters the ADMIN is walled off from."
