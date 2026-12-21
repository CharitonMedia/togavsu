# Optional decision model (Patrick, 2026-12-20)

Laya is optional. The administrator chooses the categorizing model using the existing AI tab and task overrides, including approved local or remote providers. The optional internal decision endpoint is off by default. Preserve explicit firm settings, category rules, confidence checks, human locks, fallback, AI logging and review queue. No new provider or cross-firm service is introduced.

This draft implements the settings/default and Compose opt-in. Before marking ready:
- Align release requirements REL-01 and all release, installer, verify, signature, and local rehearsal scripts with an optional service whose release artifact contains no trained weights. The existing binary-distribution hold in PR #353 stays in place until independently cleared; do not release.
- Decide whether to retain a signed empty-runtime Laya image or remove it from standard release assets; verify upgrades, install signatures, and opt-in local training/documentation, including no accidental legacy-weight fetch or copy.
- Test clean default install without Laya, admin custom local/remote model choice via existing route, explicit Laya/compatible service opt-in, confidence fallback, custom categories, existing saved settings, and admin-only mutation across UI/API/MCP. Keep test data synthetic.
- Update the API contract, PRD, release acceptance and help together; run normal CI and independent checkpoint. No merging before #353 is complete and this PR is ready.

The default route is intentionally the existing categorizing-model path; this is not a second inference framework. Training files must remain within the firm's authorized data boundary.
