# Local API Import and Reconciliation Rehearsal Runbook

This runbook covers the local-only API transfer and reconciliation utility
([import_rehearsal.py](../../scripts/import_rehearsal.py)) and synthetic
rehearsal fixture ([bundle.json](../../scripts/fixtures/import_rehearsal/bundle.json)).

## Scope and boundaries

- **Local-only native API transfer:** `scripts/import_rehearsal.py` uses Python's
  standard library and Togavsu's supported native HTTP APIs only. It opens no
  database connection, installs no external packages, and performs no production
  deployment or release publication.
- **Separate local source adapter:** Source-specific schema discovery (read-only
  profiling), per-source field/custom-field mapping choices, the source-specific
  extraction adapter, and any private reconciliation reports stay strictly on
  the owner-controlled local machine. Never place private firm/client data,
  credentials, or live exports in repository fixtures or prompts.
- **No automatic mapping or generic migration engine:** Every target lookup,
  status mapping, and custom field definition in a source bundle must be chosen
  explicitly. Unknown fields, missing required inputs, duplicates, and ambiguous
  mappings fail closed during dry run.
- **Unsupported history stays in read-only lookup:** Unsupported activity,
  third-party module history, and legacy archives are never forced into core
  tables. Record them under `unsupported_history` so they appear in the
  reconciliation exception report and remain available through a separately
  controlled read-only lookup archive.
- **Real cutover is separately authorized:** This runbook covers isolated local
  rehearsal only. Do not run against production or transfer real data without
  separate owner authorization.

## Required API token scopes

Create a scoped API token (`POST /api/v1/api-tokens`) on the isolated local
Togavsu instance for an authorized admin user (required when setup items use
`settings:write`) with these scopes:

```text
conflicts:read conflicts:write
contacts:read contacts:write
expenses:read expenses:write
files:read files:write
invoices:read invoices:write invoices:send
matters:read matters:write
notes:read notes:write
payments:read payments:write
settings:read settings:write
time:read time:write
trust:read trust:write trust:withdraw
```

Export the token locally without committing it to disk:

```sh
export TOGAVSU_IMPORT_TOKEN="<local-rehearsal-token>"
```

## Isolated synthetic rehearsal procedure

`scripts/import_rehearsal.py` strictly enforces loopback-only target URLs
(`localhost`, `127.0.0.1`, `::1`).

### 1. No-write dry run

Validate the explicitly mapped bundle against the isolated target without
writing any rows:

```sh
python3 scripts/import_rehearsal.py dry-run \
  --bundle scripts/fixtures/import_rehearsal/bundle.json \
  --base-url http://127.0.0.1:8080 \
  --state /tmp/rehearsal-state.json \
  --report /tmp/rehearsal-dry-run.json
```

Confirm:

- Exit code is `0` (`validation.ok == true`) and `api_writes == 0`.
- `validation.findings` has zero `unknown_fields`, `missing_required`,
  `duplicates`, `ambiguous_mappings`, and `invalid_values`.
- `validation.exceptions` lists every `unresolved_rows` and
  `unsupported_history` item explicitly.

### 2. Dependency-ordered transfer and readback reconciliation

Run the transfer against the isolated local instance. The utility runs dry-run
validation first, writes records strictly in dependency order (setup references
-> contacts -> matters -> matter parties -> conflict records -> time entries ->
expenses -> historical invoices & linked payments -> trust payments ->
apply-trust settlements -> direct trust ledger entries -> trust reversals ->
standalone payments -> payment reversals -> notes -> staged file uploads &
publish), and immediately runs readback reconciliation:

```sh
python3 scripts/import_rehearsal.py apply \
  --bundle scripts/fixtures/import_rehearsal/bundle.json \
  --base-url http://127.0.0.1:8080 \
  --state /tmp/rehearsal-state.json \
  --report /tmp/rehearsal-apply.json
```

Confirm in `/tmp/rehearsal-apply.json`:

- `reconciliation.ok == true` (`mismatch_count == 0`).
- Readback verified supplied dates, identifiers, custom fields, relationships
  (including `related_party` conflict records, time/expense invoice links, trust
  transfer `invoice_id` links, and reversal `reverses_entry_id` links), note and
  file import provenance, and downloaded file SHA-256 hashes.
- Record counts and integer-cent totals for invoices, payments, and trust
  balances match by matter and by trust account with zero unexpected
  `adjustment` entries.
- `reconciliation.exceptions` lists all unresolved rows and unsupported history
  items with read-only lookup guidance.

### 3. Idempotent rerun verification

Rerun the exact same `apply` command against the completed rehearsal target:

```sh
python3 scripts/import_rehearsal.py apply \
  --bundle scripts/fixtures/import_rehearsal/bundle.json \
  --base-url http://127.0.0.1:8080 \
  --state /tmp/rehearsal-state.json \
  --report /tmp/rehearsal-rerun.json
```

Confirm:

- Every entity section reports `created == 0` and `reused == <expected>`.
- `reconciliation.ok == true` with identical record counts and integer-cent
  totals (no duplicate authoritative records or payments).

### 4. Standalone read-only reconciliation

To re-verify readback at any time with zero writes:

```sh
python3 scripts/import_rehearsal.py reconcile \
  --bundle scripts/fixtures/import_rehearsal/bundle.json \
  --base-url http://127.0.0.1:8080 \
  --state /tmp/rehearsal-state.json \
  --report /tmp/rehearsal-reconcile.json
```

## Adapting a private source locally (owner machine only)

1. Run read-only profiling against a local snapshot/export of the source system
   on the owner-controlled machine. Do not connect development or CI tooling to
   any live source database.
2. Explicitly choose per-source field mappings, supported invoice status
   mappings (`status` + `source_status`), and custom-field definitions. Route
   unmappable rows to `unresolved_rows` and out-of-scope records (email
   archives, third-party module data, legacy archives) to `unsupported_history`.
3. Have the separate local source-specific adapter emit the explicit bundle JSON
   plus local staged file copies outside the repository, then rehearse locally
   against an isolated instance using steps 1–4 above.
4. Keep all private bundles, local `state.json` files, and reconciliation
   reports on the owner-controlled machine outside git.
