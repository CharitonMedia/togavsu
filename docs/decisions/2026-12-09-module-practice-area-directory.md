# Modules read the practice-area directory (Dec 9, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

A module with approved `settings:read` may call `listPracticeArea` and `getPracticeArea` with its own service token, without a viewer. A public module page may call these same operations through a core-signed public step only when the module also lists each called operation in `public_operations`; approved `settings:read` is still required. Mark only these two reads `delegated_viewer_or_service_principal` in the API contract, preserving delegated-viewer access.

For these service and public-step reads, each practice-area row returns only `id`, `name` and `active`, fields already present in the operation's response. There is no display-order field in the current contract, and this decision adds none. The public picker requests active areas and uses their core ids for `createMatter`. Do not return audit metadata, creator identities, matter types, stages, default folders or included extension data through this directory read. Existing viewer reads keep their current field set.

Practice-area writes and all other settings reads keep their current permissions and delegation. A module without approved `settings:read`, a public step whose module omits the called operation from `public_operations`, and practice-area writes using a service token or public step are refused. Declaring a write in `public_operations` or approving `settings:write` does not grant service access to it.

This is an implementation decision for PR 159 under Patrick's instruction below, alongside the consultation-fee decision of Dec 8. The instruction does not name the directory operations; this read access supplies the practice-area choice needed to make the existing intake flow work. It is part of the existing `intake-consult-fees` task, which stays held for work by hand in PR 159.

## Basis

The existing intake's public page offers practice-area cards (`/work/zz-intake/ref/pms-intake-spec.md`, line 32). Core's `createMatter` requires `practice_area_id`, but its current contract refuses both directory operations to a module service token or public step even with `settings:read`, with "operation does not allow a module service call". Intake records the blocked picker in `/work/zz-intake/intake-a/docs/CONTRIBUTOR-GAPS.md`, CORE-30 public practice-area directory. The module must read the choices through core's API, without copying core records or reading core tables.

## Record

- Dec 8, 2026, 2:35 PM CT, Patrick: "We need to have the intake module reviewed. It doesn't seem to work. Please have the reviewing agents compare it to my exisiting intake. And give the admin an ability to charge and set fees for consultations."
