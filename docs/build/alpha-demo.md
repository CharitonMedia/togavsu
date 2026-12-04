# Alpha public demo scope (PR 105)

The `alpha-demo` task builds the free hosted demo that resets every hour, on
batch2 with `alpha-lawpay-core` merged in. It is built manually in PR 105 and
held in the controller, so no controller lane starts for it.

Required behavior: core PRD section 8.24 and its acceptance criteria DEMO-01 to
DEMO-10 are the whole required behavior. This file does not restate or change
them. The approvals are recorded in docs/decisions/2026-12-04-hosted-demo.md.

Lead build instructions (how the work is checked, not product acceptance):

- The core and supervisor tests cover the release build without the demo code.
- The Core tests job also runs `scripts/ci/test-demo.sh`, which vets and builds
  every package with `-tags demo`, runs the demo-tagged tests against Postgres
  with no skips, and builds the demo core image with the `togavsu.demo=true`
  label.
- `docs/release/DEMO.md` stays in step with section 8.24.
