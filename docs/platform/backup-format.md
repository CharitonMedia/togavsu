# Backup format TOGAVBK1

A backup archive is a tar file encrypted with AES-256-GCM under the firm's backup passphrase. A wrong passphrase or a single flipped ciphertext byte makes decryption fail.

The archive doesn't hold the field encryption key from the `appsecrets` volume. If the computer is lost, a restore on another computer can't open the encrypted fields (such as SSN and EIN numbers, two-factor secrets, LawPay keys, the mail server password, AI keys, storage logins, module secrets, and the stored backup passphrase). Moving to a new computer by backup and restore is untested.

## Encryption

The key is the passphrase stretched with PBKDF2-HMAC-SHA256 (200000 iterations) over a random 16-byte salt, giving a 32-byte AES key. A random 4-byte nonce prefix is drawn for each archive.

The file starts with a 33-byte header:

| Offset | Bytes | Value |
| --- | --- | --- |
| 0 | 8 | ASCII `TOGAVBK1` |
| 8 | 1 | Format version, `1` |
| 9 | 4 | PBKDF2 iteration count, big-endian (written as 200000; a reader accepts 10000 to 5000000) |
| 13 | 16 | Salt |
| 29 | 4 | Nonce prefix |

Chunks follow. Each is a 4-byte big-endian length, then that many bytes of AES-GCM output (ciphertext plus its 16-byte tag). A chunk holds at most 1 MiB of plaintext. Its 12-byte nonce is the 4-byte prefix followed by a big-endian 8-byte counter that starts at 1. A length of zero ends the file.

## Files on the backup volume

- `{id}.tgbk`: the encrypted archive
- `{id}.sha256`: hex digest of the encrypted bytes, checked before decrypting and after each copy to a destination
- `{id}.json`: metadata: id, time, reason, checksum, size, destination errors

The id is `YYYYMMDDTHHMMSSZ-` plus 16 hex characters.

Plaintext dumps and unpacked archives are written to a scratch directory outside the backup volume. At startup and during retention, leftover `staging-*` and `restore-*` directories are removed from the volume and from that scratch directory. A workspace the running process still has open is kept. Symlinks with those names aren't followed.

## Destinations

Each destination has its own installation namespace (`namespace` on the destination record). New archives and their `.sha256` sidecars are written only under that directory or key prefix. On a path destination, both files follow the staged steps in [path upload lifecycle](path-upload-lifecycle.md).

- A local receipt records the archive name after a successful copy.
- A missing destination directory before any upload is a finished failure.
- A timeout or a lost server answer stays an uncertain receipt until the object is seen.

Retention deletes a receipt's archive and its sidecar together, and counts the delete only after both succeed. It leaves alone every file in the configured root that it didn't write, including another firm's `.tgbk` files and checksums. A local delete keeps the metadata until every configured destination has removed that archive and its sidecar. Local retention removes only from the local volume and doesn't use that remote delete.

## Inside the tar

- `manifest.json`: `format` `togavsu-backup-v1`, record counts, the dump checksum, and logical file names.
- `db/dump.sql`: plain `pg_dump` output.
- `files/bytes.tar`: the core's file export (`file_bytes` in the manifest: name, SHA-256, size). See below.
- `files/{sha256}`: content-addressed blobs (`files` in the manifest). Current backups don't write them, and restore refuses an archive that lists them (see Restore).

Module data volumes aren't in the archive.

### The file export

The supervisor reads `files/bytes.tar` from the core's `GET /internal/v1/file-bytes`, with its token, while the core runs. It is the files service's `ExportBytes` stream:

1. `files-manifest.json`: object id, kind, file, storage backend, key, size, and SHA-256 for each object.
2. `objects/{id}`: the checked plaintext of each file version and rendition, Markdown copies included, from every storage backend that has backups on.

Each version or rendition is copied once per archive; they never change. The core sends an `X-Togavsu-Export: complete` trailer after the last byte. The backup fails on a stream without that trailer, on a redirect, or on a body that isn't `application/x-tar`.

The safety backup a restore takes while the core is stopped has no `file_bytes`. It doesn't need them: a restore never deletes stored file bytes, and the files that rollback point names are still in storage.

## Uploaded and fetched archives

An archive uploaded for a restore, or fetched from a destination, is written as `{id}.tgbk` under a publication intent: a record saved before the first byte, as a new backup also does. Its sidecar and its `.json` record (with `source`) are published only after the received bytes match the supplied `.sha256` sidecar and the archive decrypts and passes the manifest checks below. A failed check removes the archive. If the supervisor stops first, it removes the files at the next startup or retention run. An existing id is never overwritten.

## Restore

### Before writers stop

Restore refuses an archive with any of these, before writers stop and before the database is replaced:

- A path that escapes the staging directory
- An entry that isn't a regular file
- A dump whose checksum doesn't match the manifest
- A manifest that lists `files` blobs
- A `file_bytes` export when no core file import is wired
- A `file_bytes` export whose size or SHA-256 differs from the manifest (caught at decrypt)

### After writers stop, before the database swap

The supervisor reads the whole file export. `files-manifest.json` must come first. Every `objects/<id>` entry must be listed in it exactly once, with the listed size and SHA-256, and every listed object must be there. A damaged or partial file set fails the restore with `invalid_backup` before the swap. The current database stays live. The checked export is then spooled to a scratch workspace.

### After the swap

The database is replaced and the core restarts. The supervisor sends `files/bytes.tar` to the core's `PUT /internal/v1/file-bytes`, retrying for up to three minutes while the core starts.

The core's `RestoreBytes` writes each object to the backend and key the restored database names, with that location's encryption. It checks the SHA-256 there against the `file_versions` or `file_renditions` row. An object that already reads back correctly is left alone. A file purged from the trash stays purged. Only the running core can write the bytes: it holds the storage backends' credentials and reads each object's location from the restored database.

### If the file write fails

1. The restore record is marked `failed` with error `files_not_restored`.
2. The supervisor restores the safety backup it took just before the swap, as its own restore record (source `rollback:<restore id>`), through the same stop, swap, and restart steps.
3. When that rollback finishes, the original record's error becomes `files_rolled_back`. The previous database is live over the files it names, and the admin gets a "Restore rolled back" email.

If the rollback also fails, the error stays `files_not_restored`, the hold lifts, and the restored database stays live. The admin gets one "Restore needs attention" email saying the files weren't restored and the rollback failed.

### The restore hold

No user write is lost to a rollback, because the restored core is held until the file import succeeds or the rollback ends. A core started with a supervisor answers every request with 503 `restore_in_progress`, except `GET /api/v1/health` and the supervisor's `PUT /internal/v1/file-bytes`, and starts no background worker. It asks the supervisor's `GET /v1/restores/hold` every second and stays held until the answer is `{"hold": false}`: no restore with file bytes pending and no file rollback running. If the supervisor doesn't answer, the core stays held.

## Core routes

The core serves `/api/v1/backups`, `/api/v1/backup-destinations`, `/api/v1/backup-uploads`, and `/api/v1/restores`. They need the admin role, or the `backups:admin` scope for tokens and `/mcp`. Every write is in the audit log.

A restore needs the installation's backup passphrase. The core writes the `backups.passphrase` setting to `BACKUP_PASSPHRASE_FILE` once setup is done, and again before each backup or restore it asks for.

An uploaded archive stays on the core volume until a restore uses it.

- If the supervisor already holds one with the same SHA-256 (downloaded from this installation), it's restored by its own id.
- Any other is sent, with its computed `.sha256` sidecar, to the supervisor's `POST /v1/restores/upload` under the `backup_id` it was uploaded with (its file name), because the manifest inside names that id. Without a `backup_id` the restore is refused.

## Monthly test restore

Once a month the supervisor loads the dump into a scratch `togavsu_check_<hex>` database through the admin database connection and compares the record counts with the manifest. Any failure, whether a count mismatch or an archive that won't decrypt or load, is queued for admin email as "Test restore failed". A passing test sends nothing.
