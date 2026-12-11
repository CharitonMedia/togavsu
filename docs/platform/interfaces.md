# Interfaces the rest of the build implements

The supervisor listens on `http://supervisor:8081` inside the Compose network. It is not published on the host. Callers send `Authorization: Bearer <token>`. The token is the installer-generated file `/appsecrets/supervisor_token`. `/health` is open and returns `{"status":"ok"}`.

Core owns the public admin API (`/api/v1/backups`, `/api/v1/backup-destinations`, `/api/v1/restores`) and the audit log. Core checks the admin role, writes the audit event with actor and source, then calls the matching supervisor route. The supervisor records its own append-only ledger. That ledger is not the product audit log.

## Update

`POST /v1/updates` with `{"force":false}`.

Order when a newer release exists:

1. Refuse outside the update window unless `force` is true. The window is `updates.window_start` to `updates.window_end` (default 02:00 to 04:00) in the zone in `firm.time_zone`, or UTC when that's blank or not a zone name.
2. Refuse when `updates.paused` is `true`, unless `force` is true.
3. Read `TOGAVSU_RELEASE_INDEX`, a JSON document `{"image":"ghcr.io/charitonmedia/togavsu-core@sha256:<64 hex>","version":"1.2.3"}`. A tag without a digest is refused.
4. Verify that digest with `cosign verify --key $COSIGN_KEY` (plus `COSIGN_VERIFY_FLAGS`, limited to `--insecure-ignore-tlog=true`, `--allow-http-registry=true` and `--allow-insecure-registry=true`; any other flag stops the supervisor at start), pull that same digest, and migrate and start only that digest. A missing key, a failed verify, or a failed pull leaves the running core in place. A missing key is recorded as a refusal with reason `not_configured` and sends no admin notice; a failed verify or pull does.
5. Take a `pre-update` backup.
6. Run the new image as a one-shot container with command `migrate`. The image must exit 0 and print `migrated=true` when it applied a migration. A failed migration or health check stops the new container and leaves the running core in place. The pre-update backup is kept and is not replayed while that core is still accepting writes. An operator restore uses the quiesced restore path.
7. Start `togavsu-core-next`, wait until its Docker health check is `healthy`, and refuse a missing health check.
8. Point Caddy at `<container>:8080` and record the dial address in `/runtime/upstream`.
9. Stop the previous core. If that stop fails, the new core stays in service and the result includes `stop_error`.

The core image entrypoint is `deploy/core/entrypoint.sh`. Compose and every replacement or migration container the supervisor creates run as uid 65532 and use that entrypoint. Every core mounts the installer secret volume at `/appsecrets` read-only, the backup passphrase volume at `/backupkey` (the core writes `/backupkey/backup_passphrase` at first run), and its data volume (`supervisor.CoreBinds`). Only the `migrate` one-shot, the supervisor, and the update migrator container it starts mount `/adminsecrets`, read-only (`supervisor.MigrateBinds`); `/adminsecrets/admin_database_url` is the Postgres superuser URL that seals the append-only ledgers. A serving core never mounts it, and the entrypoint refuses to serve when `/adminsecrets/admin_database_url` or `/appsecrets/admin_database_url` exists. The core's shared Go bootstrap loader reads `TOGAVSU_DATABASE_URL`, `TOGAVSU_ENCRYPTION_KEY`, `TOGAVSU_DOMAIN`, and `TOGAVSU_SUPERVISOR_SECRET`, falling back to `database_url`, `field_key`, `domain`, and `supervisor_token` in `/appsecrets` when a value is absent. Direct `docker compose exec` commands use that same loader; the entrypoint guards the superuser URL. An explicit domain must agree with the installed domain. A 64-character hex field key is accepted and not rewritten. The supervisor passes `TOGAVSU_DOMAIN` only when its own environment has the same value. It does not put the database URL, field key, or supervisor secret in the container environment.

The core image serves the product on port 8080 and defines a Docker health check (`core healthcheck`).

## Modules

`POST /v1/modules/{name}/start` and `/stop`. `{name}` matches `[a-z0-9][a-z0-9-]{0,62}`. The supervisor starts or stops the container labeled `togavsu.module=<name>`. It does not create module containers; the modules assignment owns that. While a backup or restore runs, these routes and the module deploy and delete routes answer 409 `operation_in_progress`.

`GET /v1/modules/{name}/data?backup={id}` reads the named backup's copy of the module's data volume back and changes nothing. It answers 204 when the copy is there and opens, and 409 `backup_lacks_module_data` otherwise. The core calls it before an uninstall with `data=delete` stops, drops or removes anything.

`GET /v1/backups/{id}/check` opens the backup with the passphrase from the secret file and checks its manifest and every checksum, the copies of module files included, without changing anything. It answers 204 when a restore could use the backup, and 409 `backup_unreadable` when the backup is gone, comes from an upload or a destination, or doesn't open or pass its checks.

`PUT /v1/backups/{id}/pins/{holder}` pins a backup for `holder`, and `DELETE /v1/backups/{id}/pins/{holder}` drops that pin. Both answer 204, and pinning twice is one pin. A holder is lowercase letters, digits, and `. _ : -`; the core uses `uninstall:{module}`. Local and destination retention leave a pinned backup, `DELETE /v1/backups/{id}` answers 409 `backup_pinned` and names the holders, and `GET /v1/backups` lists each backup's `pins`. Both run under the module lock, the core's lease when it sends one.

`DELETE /v1/modules/{name}/data?backup={id}` removes the module's data volume (see [backup format](backup-format.md#module-data)). `backup` names the backup the delete relies on and is required. It answers 204, also when there is no volume; 409 `backup_lacks_module_data` when the named backup has no copy of the module's files, or its archive is gone or can't be read back; and 409 `volume_not_module_data` when a volume with that name lacks the module data labels. The core calls it when an admin uninstalls a module with `data=delete`.

`POST /v1/modules/lease` takes the module lock for a run of steps the core makes together: a first install's schema and new container, an update's migration and new container, a disable's stop, an uninstall's removals. It answers 200 with `{"lease": "<id>"}` and keeps the request open; the lock is held until the core closes it, so a core that stops lets go of it too. A module call that sends the id in the `X-Togavsu-Lease` header goes ahead under the lock. Any other module change, a backup, a restore, a backup delete, and a prune wait their turn. It answers 409 `operation_in_progress` while a backup, a restore, or another lease holds the modules, and the core tries again after a short pause. A core updated ahead of its supervisor works with a supervisor that has no lease route: the steps run without a lease, as before. An uninstall that deletes data needs the data route only for a module that keeps a data folder; on a supervisor without it, that module's data is kept and the admin is told to update.

## Backups and restores

| Method | Path | Behavior |
| --- | --- | --- |
| POST | `/v1/backups` | Body `{"reason":"manual"}`. Reasons: `nightly`, `pre-update`, `manual`, `safety`. |
| GET | `/v1/backups` | Local archive metadata. Record counts stay inside the encrypted archive. |
| GET | `/v1/backups/{id}` | One metadata record. |
| GET | `/v1/backups/{id}/archive` | Encrypted bytes after the sidecar checksum matches. |
| DELETE | `/v1/backups/{id}` | Removes the local archive and configured destination copies. |
| POST | `/v1/backup-destinations` | Adds a `path`, `s3`, or `sftp` destination. Secrets are not returned. |
| POST | `/v1/backup-destinations/{id}/test` | Writes and reads a probe object. |
| DELETE | `/v1/backup-destinations/{id}` | Forgets the destination. |
| POST | `/v1/restores` | Body `{"backup_id":"..."}` restores an archive already on the local volume. Body `{"backup_id":"...","destination_id":"..."}` first fetches `{id}.sha256` and `{id}.tgbk` from this installation's namespace on that destination (see below). Admission takes the operation gate before the passphrase is read or the archive is validated, and before an accepted id is published. A busy or shutting-down request does not publish an id. An invalid archive, and an archive that lists file versions, is rejected before writers stop. Module data volumes go back after the database swap. File bytes and remote storage objects are not restored yet. An accepted restore returns 202 with a unique operation id and continues on its own timeout after the caller disconnects. Intent is fsynced before writers are stopped and before the database rename. A second restore is rejected while that operation holds the gate. |
| POST | `/v1/restores/upload` | `multipart/form-data` with exactly two parts: `archive`, a file named `{id}.tgbk` (the bytes `GET /v1/backups/{id}/archive` returns), and `checksum`, the `{id}.sha256` sidecar (64 hex characters; a file name, when sent, must be `{id}.sha256` for the same id). Either order. Nothing is read until the gate is held. Then admission and the 202 response are the same as `POST /v1/restores`. |
| GET | `/v1/backup-destinations/{id}/backups` | Archives in this installation's namespace on that destination that have both `{id}.tgbk` and `{id}.sha256`: `id`, `created_at` (from the id), and `local` (already on the local volume). Other names are not listed. |
| GET | `/v1/restores/hold` | `{"hold": true}` while a restore's file bytes are not yet written through the restarted core (its journal record is not terminal and says the files are pending) or a failed file write is being rolled back; otherwise `{"hold": false}`. An unreadable journal answers `true`. The core asks at start and every second until `false`, and until then serves only its health check and the supervisor's file import. |
| GET | `/v1/restores/{id}` | One restore record: `id`, `backup_id`, `source` (`upload` or `destination:<id>` when the archive was imported for this restore), `status` (`accepted`, `running`, `completed`, or `failed`), and, when set, `error`, `recovery`, and `cleanup`. Memory, the journal, and the ledger return that same shape. A committed swap whose previous database is still present is `completed` with `cleanup` `pending`. It is not `failed` and it is not rolled back. A commit whose journal write failed is not reported as unchanged data. A confirmed rollback is recorded before the loaded database is removed. |
| POST | `/v1/test-restores` | Body `{"backup_id":"..."}`. Restores into a throwaway database and compares counts. |

A missing passphrase returns `409 passphrase_required`. Copy failures keep the local archive and append an admin notice to `/var/lib/togavsu/mail-outbox.jsonl`. Core system mail drains that file.

Upload and destination restores import the archive before admission finishes, under the same gate. The import writes `{id}.tgbk` to the backup volume under a publication intent, stops at `RESTORE_MAX_BYTES` (default 64 GiB; an upload body may carry 64 KiB more for multipart framing) with `413 too_large`, compares the SHA-256 of the received bytes with the sidecar (`422 invalid_backup` on a mismatch or a sidecar that is not a digest), and decrypts it through the same manifest, id, and dump checksum checks a local restore runs (`400 decrypt_failed` on a wrong passphrase). Only then are the sidecar and the `.json` record published, with `source` set. Any failure, and a crash on the next recovery pass, removes the partial archive; writers are not stopped. A name that is not a canonical backup id, or an upload file name with a directory part or `..`, is `422 invalid_backup` and, for a destination, is refused before any remote call. A missing remote archive or sidecar, or an unknown destination, is `404 not_found`. An id already on the local volume is `409 backup_exists` and is not overwritten; restore it by `backup_id`. An imported archive stays on the local volume and follows local retention by its original creation time. It is not copied to destinations and no destination receipt is created for it. For disaster recovery on a new installation, add the destination with the old installation's `namespace` so its archives are visible. S3 and SFTP fetches must finish within the 2 minute destination I/O timeout (`PONYTAIL-DEBT.md` platform ceiling 13).

Schedule: the nightly backup is due once per firm-local day at `backups.nightly_time`. Only a ledger `backup` event with reason `nightly` marks that day done; a manual, pre-update, or safety backup does not. The update check is due once per day inside the window; an applied or refused update, or a check that finds nothing newer, marks it done. A failed nightly backup or update check appends a `scheduled` ledger event (`task`, `status` `failed`, `attempt`, `retry_after`, scrubbed `error`) and is retried after 15 minutes, then 30, 60, 120, and every 4 hours, counted per firm-local day. The first failure of a day appends an admin notice (`Nightly backup failed` or `Scheduled update check failed`) to the outbox; later retries that day are in the ledger only. A failed nightly backup is always notified. An update check that fails only because updates are not configured (no `TOGAVSU_RELEASE_INDEX`, or no `COSIGN_KEY`) is recorded and backed off the same way and sends no notice, because signed releases are pending under AC-016. A busy gate or shutdown is not counted as an attempt.

Destination kinds:

- `path`: absolute directory, including a mounted SMB or NFS path. Copies go in a generated `namespace` directory under that path. Checksum is verified after the copy. The archive and the `.sha256` sidecar share one staged lifecycle: temp, no-xattr publication copy, anchor, quarantine rename, final object, and receipt. Each identity is journaled before its payload bytes. Shares that reject user xattrs or hardlinks stay supported, and the token prefix is not part of the published bytes. [Path upload lifecycle](path-upload-lifecycle.md) is the state table.
- `s3`: path-style AWS Signature Version 4. Fields: `endpoint`, `region`, `bucket`, `prefix`, `access_key`, `secret_key`, `retention_days`. The installation `namespace` is appended to `prefix`. `secret_key` is sealed with the installer field key before `destinations.json` is written (`destseal:v1:`). The plaintext credential and the key are not stored. A record that still has a plaintext secret is rewritten on the next open when that key is available. Compose sets `FIELD_KEY_FILE` to `/appsecrets/field_key`.
- `sftp`: OpenSSH `sftp` in batch mode with `StrictHostKeyChecking=yes`. The destination argument is a single `user@host` operand after `--`. Fields: `host`, `port`, `user`, `identity_file`, `known_hosts`, `remote_path`, `retention_days`. The installation `namespace` is a directory under `remote_path`. `identity_file` is a path to a key file. The file contents are not copied into the destination record.

Retention deletes only names in this installation's receipt file. Archives already stored in the shared directory, bucket prefix, or remote directory stay there.

## Schedule settings

Before each scheduling decision, the supervisor reads these keys from `core.settings` with `psql` over `DATABASE_URL`. The first read that works saves, as settings, every environment value below that differs from the setting's default. It saves over a key's row only when that row is still the one the core wrote at install, unchanged since; it adds a row where the key has none. Then it adds the row `supervisor.install_values_saved` so it never does that again, and it writes nothing while the table is still empty. After that, a key with no row has the setting's default: saving the default value removes the row. Until that first save works, a key with no row keeps its environment value. A saved value that doesn't parse, or a zone that won't load, keeps the value already in use. Times of day are in `firm.time_zone`; a blank zone is UTC. If the read fails, the supervisor keeps the last values it read.

| Setting | Install value | Env default |
| --- | --- | --- |
| `firm.time_zone` | `FIRM_TIMEZONE` | UTC |
| `updates.window_start` / `updates.window_end` | `UPDATE_WINDOW_START` / `UPDATE_WINDOW_END` | `02:00` / `04:00` |
| `updates.paused` | `UPDATES_PAUSED` | `false` |
| `backups.nightly_time` | `BACKUP_TIME` | `01:00` |
| `backups.local_retention_days` | `BACKUP_RETENTION_DAYS` | `30` |
| `backups.test_restore_day` | `TEST_RESTORE_DAY` | `1` |
| `backups.log_retention_days` | `LOG_RETENTION_DAYS` | `400`; removes files in `LOG_DIR` only |

`RESTORE_MAX_BYTES` (default `68719476736`, 64 GiB) isn't a setting. It bounds an uploaded or destination-fetched restore archive.

Database URL, admin URL, field key, domain, and the supervisor token stay in Docker secrets. They are not settings. The supervisor reads the field key from `FIELD_KEY` or `FIELD_KEY_FILE`. It uses it to seal destination credentials and, on backup and restore, to read and write the firm's field key in `core.core_field_key` ([backup format](backup-format.md#field-key)). The core reads `core.core_field_key` at startup and uses the key there when the row exists. A 64-character hex field key and standard base64 of the same 32 bytes are both accepted. The secret file is not rewritten.

## Core migrate contract

The core image command `migrate` runs under `deploy/core/entrypoint.sh` like the serving core. It reads the application database URL through the shared bootstrap loader, falling back to `/appsecrets/database_url`, and `TOGAVSU_ADMIN_DATABASE_URL`, which the entrypoint exports from `/adminsecrets/admin_database_url` for `migrate` only and exits 2 without; the supervisor passes neither URL in the migrate container's environment. It applies embedded goose migrations as `togavsu_app`, seals the append-only ledgers with the superuser, verifies the seal, and prints `migrated=true` or `migrated=false`. A changed checksum on an applied migration exits non-zero. The supervisor keeps the old core. Automatic replay of the pre-update backup is pending: the shipped rollback returns `ErrPreserveWrites` so a live core is not pointed at a restored older snapshot. An operator can restore that backup through the quiesced restore path.
