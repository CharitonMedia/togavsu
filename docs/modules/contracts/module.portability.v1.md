# module.portability.v1

Opt-in exporter and importer capability declarations for a module's own portable data.
`pkg/modulekit` parses a declaration and negotiates it against one archive request. This
file is the contract for that call. It is not a brokered service contract, it is not part
of the batch 3 broker table, and it does not change those broker rules.

A declaration does not authorize records or files. Matter walls and an administrator's
approval remain required before any read, export, import, or download. The kit does not
evaluate walls, grant scopes, read module storage, or write an archive.

## Opt-in

A module that does not supply a declaration is unchanged. `ParsePortability` accepts empty
input, whitespace, `null`, and `{}` as "no declaration" and returns no error. The current
manifest parser still refuses a `portability` key in `togavsu-module.yaml`, so this slice
does not put the declaration in the signed package. Old packages keep installing.

A module that opts in passes this JSON document to `ParsePortability`:

```json
{
  "module_id": "matter-clock",
  "module_version": "1.0.0",
  "capabilities": [
    {
      "role": "exporter",
      "capability_version": 1,
      "enabled": true,
      "scopes": ["firm", "matter"],
      "schemas": [
        {"entity": "matter-clock.targets", "schema_version": 1}
      ],
      "limitations": ["matter-clock.drafts"]
    }
  ]
}
```

`enabled` is required, `true` or `false`. Unknown fields are refused. A module may declare
one exporter, one importer, or both. Each capability names at least one schema and the
scopes `firm`, `matter`, or both.

Entity names belong to the declaring module: `module-id.entity`. A core entity such as
`matters`, and another module's entity, are not valid in a declaration. The canonical
schema member is `modules/<module-id>/schemas/<entity>.schema.json`. A non-empty `path`
that differs from that member is refused. Limitations name entities this capability will
not validate, and a limitation cannot repeat a declared schema.

Capability version and schema version are integers of at least 1. This kit can mark only
version 1 ready. A declaration of version 2 is explicit; negotiation reports it as
version-incompatible rather than ignoring it.

## Request

`ValidatePortability` takes the declaration (nil when the module did not opt in), a
request, and an optional validator. The request names the module, the role, the capability
version, the archive format, the format version, the scope, and the entity schemas to
validate. Archive format `togavsu-portable-data` version `1` is the only format this
contract can mark ready.

A `firm` request has no matter ids. A `matter` request has one or more opaque matter ids,
at most the same count the portable archive reader allows in one core stream. The ids are
passed to the validator in sorted order. They are not copied into the outcome. Supplying
them does not show that the caller may read those matters.

`installation` is `enabled`, `disabled`, or `retained`. Empty means enabled. The kit does
not discover whether a module is installed, disabled, or retained after uninstall.

## Outcomes

Match on `code` and `detail`, never on `message`. `authorizes_records` and
`authorizes_files` are always false. `requires_matter_walls` and
`requires_admin_approval` are always true. `coverage` is never `complete`.

| Code | Detail | Coverage | When |
| --- | --- | --- | --- |
| `ready` |  | `compatible` | Versions and scope match and the validator was omitted. Records were not read. |
| `ready` |  | `validated` | The same match, and the validator returned no error. |
| `unsupported` | `undeclared` | `partial` | The module did not declare this role. |
| `unsupported` | `scope` | `partial` | The capability does not list the requested scope. |
| `unsupported` | `limitation` | `partial` | A requested entity is named in `limitations`. `gaps` lists those entities and any other requested entity the capability does not declare. |
| `unsupported` | `schema_missing` | `partial` | A requested entity is not declared. A core entity is not covered by a module declaration. |
| `unsupported` | `validator` | `partial` | The validator reported unsupported data inside an otherwise matching capability. |
| `disabled` | `module_disabled` | `partial` | The caller says the module is disabled. It is not called. |
| `disabled` | `module_retained` | `partial` | The caller says the data was kept after uninstall. Missing runtime is not an empty data set. |
| `disabled` | `capability_disabled` | `partial` | The declaration set `enabled` to false. |
| `disabled` | `validator` | `partial` | The validator reported the capability disabled. |
| `version_incompatible` | `format` | `partial` | The archive format or format version is not `togavsu-portable-data` 1. |
| `version_incompatible` | `capability_version` | `partial` | Either side is not capability version 1. |
| `version_incompatible` | `schema_version` | `partial` | A declared entity's schema major version is not 1, or differs from the request. |
| `version_incompatible` | `schema_path` | `partial` | A declared entity was requested at a member other than its canonical path. |
| `version_incompatible` | `validator` | `partial` | The validator reported a version mismatch. |
| `cancelled` |  | `unverified` | The context was cancelled. |
| `invalid_declaration` |  | `unverified` | A present declaration is not valid. |
| `invalid_request` |  | `unverified` | The request is not valid. |
| `validation_failed` |  | `unverified` | The validator rejected the synthetic record. |

The first matching rule wins, so the same inputs always produce the same outcome:

1. An already cancelled context.
2. An invalid request.
3. A present declaration that is not valid, including when the caller also says the module is retained or disabled.
4. A disabled or retained installation, even when the module declared no capability or declared a different version.
5. A capability with `enabled: false`, even when its version does not match.
6. No declared capability for the role.
7. Archive format, then capability version.
8. Scope.
9. Schema version, then schema path.
10. A limitation, then a missing schema.
11. The context ending before or during the validator. Cancellation wins over a validator error.
12. The validator result.

`gaps` lists entity names in sorted order. The outcome does not add entities the request
did not name, and it does not include matter ids, record fields, or validator text.

A nil validator is schema negotiation only. Its ready coverage is `compatible`. A
non-nil validator runs only after the outcome would be `ready`. `ValidatePortability`
passes it the normalized declaration, the matching capability, and the request, and the
validator must return when its context ends. A validator error other than
`unsupported`, `disabled`, or `version_incompatible` becomes `validation_failed`. The
outcome message is the kit's own sentence, not the validator's text.

## Record check

`ValidatePortabilityRecord` checks one synthetic JSON line: UTF-8, at most 1 MiB, one
JSON object, unique top-level keys, and a nonempty string `id`. That is the same
structural rule the portable archive reader uses for a core record line. It does not
apply JSON Schema keywords, scan for credentials, or accept the record into an archive.
Extra fields are ignored and are not copied into the outcome. A cancelled context returns
before the line is read.

## What this call does not do

- It does not make a module able to read or write core records, another module's schema, or files.
- It does not satisfy a matter wall, an attorney-only field rule, quarantine, or an administrator's approval.
- It does not prove provenance, enumerate retained rows, or decide that coverage is complete.
- It does not publish, download, or import anything.
- `compatible` and `validated` mean only that this call's declaration check finished. Core still has to verify the rows it would include and block publication on an integrity failure.

Disabled, retained, unsupported, and version-incompatible results use coverage `partial`.
Cancelled, invalid, and failed validation use `unverified` so they are not a usable partial
archive.

## Owed by the core

These are proposals for the integration lead. This slice does not wire them.

- **Registry.** Accept an optional `portability` declaration without refusing packages that omit it. Keep unknown-field refusal for every other new key. Do not treat the declaration as a permission or as proof of rows.
- **Dispatch.** Call `ValidatePortability` before any module HTTP call. Do not call the module for `unsupported`, `disabled`, `version_incompatible`, `invalid_declaration`, or `invalid_request`. Pass `disabled` or `retained` from core's own installation and schema inventory, including data kept by Uninstall → Keep data.
- **Service authorization.** Keep the module service principal outside matter walls. Apply the requester's current role, walls, contact, and field rules to every row, nested value, and file reference. A ready outcome adds no scope.
- **Storage and provenance.** Keep reading retained schemas through the existing offline plain-read boundary or a core-owned verified projection. Bind provenance in core-owned storage. A module-supplied declaration or value is not provenance. Do not inspect arbitrary volume contents.
- **Import approval.** An importer capability does not approve a preview or post financial records. Administrator approval of the exact reconciled preview remains required, and matter walls still apply to the staged rows.
- **Archive coverage.** Record the outcome's code, detail, and gaps on the module entry. Any applicable `partial` or `unverified` result keeps the manifest from claiming `complete`. A missing capability does not turn retained data into an empty stream.
