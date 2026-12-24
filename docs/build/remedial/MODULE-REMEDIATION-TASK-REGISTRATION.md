# Proposed module remediation task registration

Planning only. This PR adds six bounded module assignments to the existing public-module checkpoint task registry. It changes no module implementation, acceptance lock, controller routing, release artifact or product behavior.

The task IDs are:

- `b3-remedial-documents-generate` -> Documents provider for `documents.generate.v1`.
- `b3-remedial-workflows-documents` -> real Workflows consumer integration.
- `b3-remedial-pdf-redact` -> PDF provider for `pdf.redact.v1`.
- `b3-remedial-discovery-pdf` -> real Discovery consumer integration and derivative filing.
- `b3-remedial-email-originals` -> original MIME retention and single-switch filing.
- `b3-remedial-client-portal-share` -> Client Portal single-switch attachment behavior.

Each assignment has a separate owner-locked `task:<id>` contract. The existing module tasks and scopes are unchanged. These tasks are not dispatched until the registry lock and this registration PR are merged through normal branch protection.
- `b3-remedial-intake` -> Intake: safe cross-user workflow recovery after partial writes, pro_bono matter flag propagation, public contact-address write, and removal of the three resolved pending limitations.
