# Modules invite new intake clients to the portal (Dec 9, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

A module with approved `client_access:write` may call `grantClientAccess` with its own service token, without a viewer. A public module page may call it through a core-signed public step only when the module also lists `grantClientAccess` in `public_operations`; approved `client_access:write` is still required. Mark only this operation `delegated_viewer_or_service_principal` in the API contract, preserving delegated staff calls.

The module grant is create-only: the contact must have no portal account, and core must verify that the same module's intake created the contact within the public step's workflow. This creation provenance is required for the service-token path too; a service token does not grant access to arbitrary contacts. For a public-step call, the contact must belong to that step's workflow, not another workflow of the same module. Core records and checks the module and workflow at contact creation; a submitted contact id, email, workflow id or module assertion is not proof. Preserve existing role, scope and matter-wall checks.

Core creates a client-only account, generates its temporary password, requires a password change at first sign-in, and sends the invitation through core system mail to the contact's primary email on file. Module calls use that stored email and ignore a request-body email override. The module never sees or sets a password or a sign-in link, including through the API, MCP, events or audit data. Keep the existing grant result (`user_id`, `created`, `email`, `mail_status`) without credentials; report core mail's `sent`, `failed` or `skipped` outcome honestly.

A module call for a contact with any existing portal account, active or inactive, is refused before account or password changes or mail. It cannot reset a password, revoke sessions, reactivate an account, or resend an invitation. Concurrent grants must not turn a losing create into a reset or create duplicate accounts. Staff calls, including delegated staff calls, keep today's grant and refresh behavior, email override, temporary-password handling and other client-access operations. This decision grants no service or public-step access to the reset, deactivate, reactivate or read operations.

Use the existing error codes: `scope_denied` (403) for missing approved `client_access:write` or an omitted `public_operations` entry; `not_found` (404) for a missing contact, a contact created by another module or outside the workflow, or a contact hidden by matter walls; `conflict` (409) for an eligible contact with an existing portal account or an email already in use; and `validation` (400) for missing or invalid required input, including no primary contact email on file. These refusals create no account, change no existing account, password or session, and send no invitation. The running client-access handler uses `validation`; the current contract lists the older name `validation_failed`, so document the running code for this operation when regenerating the contract. Credential failures retain the existing authentication errors. Existing staff error behavior is unchanged.

This is an implementation decision under Patrick's instruction below, alongside the consultation-fee and practice-area-directory decisions. The instruction does not name this operation or its safeguards; this decision supplies the portal invitation needed to return to the questionnaire after closing public intake. The implementation belongs to the new `intake-portal-invite` task, held for work by hand. This control record does not implement the invitation or claim product acceptance.

## Basis

The firm's existing intake creates the client's portal account and emails a temporary password and the appointment after both public intake and staff phone intake (`/work/zz-intake/ref/pms-intake-spec.md`, lines 50-57 and 105). In Togavsu, `grantClientAccess` in `api/contract/routes.py` is staff-only with delegated-viewer access; `internal/core/client_access.go` checks staff roles and refreshes an existing account's password. The Intake module's public intake runs through a core-signed public step with no staff viewer, so it cannot grant portal access. After closing the tab, a new client has no way back to the questionnaire.

## Record

- Dec 8, 2026, 2:35 PM CT, Patrick: "We need to have the intake module reviewed. It doesn't seem to work. Please have the reviewing agents compare it to my exisiting intake. And give the admin an ability to charge and set fees for consultations."
