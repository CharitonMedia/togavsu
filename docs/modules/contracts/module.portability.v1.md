# module.portability.v1

Opt-in exporter and importer capability declarations for a module's own portable data.
`pkg/modulekit` parses a declaration and negotiates it against one archive request. This
file is the contract for that call. It is not a brokered service contract, it is not part
of the batch 3 broker table, and it does not change those broker rules.

A declaration does not authorize records or files. Matter walls and an administrator's
approval remain required before any read, export, import, or download. The kit does not
evaluate walls, grant scopes, read module storage, or write an archive.

## Opt-in

A module that does not put `portability.json` in its signed package is unchanged.
`ParsePortability` accepts empty input, whitespace, `null`, and `{}` as "no declaration"
and returns no error. A missing member, and a member that parses as no declaration,
install as an old package.

The declaration is that member, not a manifest field. The manifest parser still refuses
a `portability` key in `togavsu-module.yaml`, so a YAML value cannot take a second path
around these JSON rules. The member sits in the gzip tar the signature covers. The core
reads it only from package bytes whose signature and digest have been checked, using
`ParsePortability` and no other parser. `module_id` and `module_version` must equal the
module id and version in that signed manifest. A malformed member, a member that names
another module or version, or bytes whose digest is not the verified package's digest
is refused and is not treated as "no declaration". A declaration carried only on the
signed-file wrapper, outside the signed bytes, is not read.

Installed-module reads (`Installed` and `Get`) carry the parsed declaration for the
package that is installed. The public Module document does not. The declaration adds no
permission, starts no module code, and moves no records.

A module that opts in puts this JSON document in `portability.json`:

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

`enabled` is required, `true` or `false`. Unknown fields are refused. A duplicate key
at the declaration, a capability, or a schema is refused, and a key that differs only
by case from a known field is refused, so a second value cannot change the capability.
A module may declare one exporter, one importer, or both. Each capability names at least
one schema and the scopes `firm`, `matter`, or both.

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
at most the same count the portable archive reader allows in one core stream. The caller
filters and authorizes those ids before the call. The kit does not apply matter walls to
them, does not isolate a module runtime, and does not copy the ids into the outcome. The
callback, when there is one, sees the ids sorted. It runs in the caller's process.

`installation` is supplied by the caller from a trusted inventory: `enabled`, `disabled`,
or `retained`. The kit does not discover it. Empty or any other value is not enabled.
An opted-in declaration with a missing or unknown installation is `invalid_request`, and
the callback is not called. A module with no declaration stays valid: a missing
installation on that call is `undeclared`, not enabled. `disabled` and `retained` stay
explicit, including when the module declared nothing, and the callback is not called.

## Outcomes

These outcomes are internal. `internal` is always true. Core filters each one by the
requester's authorized modules and categories before it is shown, counted, or used to
decide the archive's aggregate completeness. A module the requester cannot see does not
become a visible gap, and a raw `partial` result is not itself the manifest completeness
flag. Match on `code` and `detail`, never on `message`. `authorizes_records` and
`authorizes_files` are always false. `requires_matter_walls` and
`requires_admin_approval` are always true. `coverage` is never `complete`.

| Code | Detail | Coverage | When |
| --- | --- | --- | --- |
| `ready` |  | `compatible` | Versions and scope match, and installation is `enabled`. Records were not read. |
| `unsupported` | `undeclared` | `partial` | The module did not declare this role. A missing declaration with no installation state uses this result, not `enabled`. |
| `unsupported` | `scope` | `partial` | The capability does not list the requested scope. |
| `unsupported` | `limitation` | `partial` | A requested entity is named in `limitations`. `gaps` lists those entities and any other requested entity the capability does not declare. |
| `unsupported` | `schema_missing` | `partial` | A requested entity is not declared. A core entity is not covered by a module declaration. |
| `disabled` | `module_disabled` | `partial` | The trusted inventory says the module is disabled. The callback is not called. |
| `disabled` | `module_retained` | `partial` | The trusted inventory says the data was kept after uninstall. Missing runtime is not an empty data set. The callback is not called. |
| `disabled` | `capability_disabled` | `partial` | The declaration set `enabled` to false. The callback is not called. |
| `version_incompatible` | `format` | `partial` | The archive format or format version is not `togavsu-portable-data` 1. |
| `version_incompatible` | `capability_version` | `partial` | Either side is not capability version 1. |
| `version_incompatible` | `schema_version` | `partial` | A declared entity's schema major version is not 1, or differs from the request. |
| `version_incompatible` | `schema_path` | `partial` | A declared entity was requested at a member other than its canonical path. |
| `cancelled` |  | `unverified` | The context was cancelled. The callback is not called, or its result is discarded. |
| `invalid_declaration` |  | `unverified` | A present declaration is not valid. |
| `invalid_request` |  | `unverified` | The request is not valid, or an opted-in declaration has a missing or unknown installation. |
| `validation_failed` |  | `unverified` | The callback returned an error that was not cancellation. The kit does not read that error and does not validate records. |

The first matching rule wins, so the same inputs always produce the same outcome:

1. An already cancelled context.
2. A request that is not structurally valid, or an installation value other than `enabled`, `disabled`, or `retained`.
3. A present declaration that is not valid, including when the caller also says the module is retained or disabled.
4. An opted-in declaration whose installation was left empty. This does not become `enabled`.
5. A disabled or retained installation, even when the module declared no capability or declared a different version.
6. A capability with `enabled: false`, even when its version does not match.
7. No declared capability for the role.
8. Archive format, then capability version.
9. Scope.
10. Schema version, then schema path.
11. A limitation, then a missing schema.
12. The context ending before or during the callback. Cancellation wins over a callback error.
13. A callback error, reported as `validation_failed` without the callback's text.

`gaps` lists entity names in sorted order. The outcome does not add entities the request
did not name, and it does not include matter ids or callback text.

A nil callback is negotiation only. Its ready coverage is `compatible`. A callback runs
only after the outcome would be `ready`, which requires installation `enabled`. It must
return when its context ends. Record structure stays with the portable archive reader.
This callback is not a runtime boundary and does not isolate the module.

## What this call does not do

- It does not make a module able to read or write core records, another module's schema, or files.
- It does not satisfy a matter wall, an attorney-only field rule, quarantine, or an administrator's approval.
- It does not prove provenance, enumerate retained rows, or decide that archive coverage is complete.
- It does not publish, download, or import anything.
- It does not isolate the module process. The caller authorizes matter ids before passing them.
- `compatible` means the declaration check finished. Core still verifies the rows it would include and blocks publication on an integrity failure.

Disabled, retained, unsupported, and version-incompatible results use coverage `partial`.
Cancelled, invalid, and failed validation use `unverified` so they are not a usable partial
archive.

## Owed by the core

The registry line is what this slice wires. The rest are still proposals for the integration lead.

- **Registry.** The optional declaration is the signed member `portability.json`. Packages that omit it still install. A `portability` key in the manifest stays an unknown field. The core parses the member with `ParsePortability` and requires `module_id` and `module_version` to match the signed manifest. A malformed member, a mismatch, or a digest that is not the verified package is refused. `Installed` and `Get` expose the parsed declaration. It is not a permission, not a public Module field, and not proof of rows. Dispatch below is still open.
- **Dispatch.** Call `ValidatePortability` before any module HTTP call. Pass `enabled`, `disabled`, or `retained` from core's own installation and schema inventory, including data kept by Uninstall → Keep data. Do not pass an empty installation for an opted-in module, and do not call the module unless the outcome is `ready`. Do not call it for `unsupported`, `disabled`, `version_incompatible`, `invalid_declaration`, or `invalid_request`.
- **Service authorization.** Keep the module service principal outside matter walls. Apply the requester's current role, walls, contact, and field rules to every row, nested value, and file reference. A ready outcome adds no scope.
- **Storage and provenance.** Keep reading retained schemas through the existing offline plain-read boundary or a core-owned verified projection. Bind provenance in core-owned storage. A module-supplied declaration or value is not provenance. Do not inspect arbitrary volume contents.
- **Import approval.** An importer capability does not approve a preview or post financial records. Administrator approval of the exact reconciled preview remains required, and matter walls still apply to the staged rows.
- **Archive coverage.** Keep the raw outcome internal until the requester's authorized modules and categories are applied, including to aggregate completeness. Record only the filtered code, detail, and gaps. Any applicable `partial` or `unverified` result keeps the manifest from claiming `complete`. A missing capability does not turn retained data into an empty stream, and a hidden module does not appear in the visible manifest.
