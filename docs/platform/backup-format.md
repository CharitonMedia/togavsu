# Backup format TOGAVBK1

A backup archive is a tar file encrypted with AES-256-GCM under the firm's backup passphrase. A wrong passphrase or a single flipped ciphertext byte makes decryption fail.

Each archive carries the firm's field key, sealed with the backup passphrase, so a restore on another computer can open the encrypted fields: the mail server password, AI provider keys, storage backend credentials, module secrets, two-factor secrets, and the sealed identifiers in client records. See [Field key](#field-key).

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
- `field_key` in the manifest (optional): the firm's field key, sealed. See [Field key](#field-key).
- `modules/{module}/data.tar`: one module's data volume (`module_data` in the manifest: module, name, SHA-256, size). See [Module data](#module-data).
- `module_versions` and `modules_listed` in the manifest: the version of each module installed when the backup ran. A restore uses them to keep a module stopped when its installed version differs from the backup's, or when it was installed after the backup.
- `module_deployments` in the manifest: a SHA-256 fingerprint of the logins each listed module ran with, read from its container's `togavsu.module.deployment` label. Disabling and enabling a module gives it a new database password and core token without changing its version, so a restore uses this to tell when the restored records name logins the module no longer has.
- `modules_held` in the manifest: the modules a restore had left stopped when the backup ran, because their files and rows didn't match. A restore of this backup keeps them stopped.

### The file export

The supervisor reads `files/bytes.tar` from the core's `GET /internal/v1/file-bytes`, with its token, while the core runs. It is the files service's `ExportBytes` stream:

1. `files-manifest.json`: object id, kind, file, storage backend, key, size, and SHA-256 for each object.
2. `objects/{id}`: the checked plaintext of each file version and rendition, Markdown copies included, from every storage backend that has backups on.

Each version or rendition is copied once per archive; they never change. The core sends an `X-Togavsu-Export: complete` trailer after the last byte. The backup fails on a stream without that trailer, on a redirect, or on a body that isn't `application/x-tar`.

The safety backup a restore takes while the core is stopped has no `file_bytes`. It doesn't need them: a restore never deletes stored file bytes, and the files that rollback point names are still in storage. A carry-over that writes back a file version saved after the restored backup checks its bytes through the core first, and when they are gone takes them from the file export of another backup on this computer that holds them ([interfaces](interfaces.md), carry-over bring-back).

### Module data

A module that keeps files on disk names a folder in its manifest, `container.data_dir`. The supervisor mounts a named volume there, `{prefix}{module}_data`, labeled `togavsu.role=module-data` and `togavsu.module=<module>`. The prefix comes from `TOGAVSU_MODULE_VOLUME_PREFIX`; Compose sets it to the project name plus `_mod_`. The volume outlives the container, so an update or a restart keeps the data. Uninstalling with `data=delete` removes it; `data=keep` leaves it.

Every backup, the safety backup before a restore included, copies each module volume into the archive. Before the pause, the supervisor asks the core to quiesce those modules (`POST /internal/v1/module-quiesce` with the supervisor token). The supervisor asks for each module in a separate call, all at once, and the core posts a signed `quiesce` call to that module's `container.quiesce` path; a module answers once it has stopped starting new writes and every write already started has finished, so a row the module committed is never copied without its file. The core reads the answer: `{"quiet":false}` to a quiesce, or `{"quiet":true}` to a resume for the same backup, counts as failed. The first round releases responsive modules while other modules finish. If a second round is needed, it releases the last first-round responder too, then asks again under a new hold ID. Second-round replies have up to one second to arrive together. If a reply is still pending, the supervisor lets early responders write again and marks their copies `not_quiet`. Each pending call keeps its own deadline. A backup makes at most two pause requests per module. The supervisor waits up to 3 minutes for each module (Patrick's decision, `docs/decisions/2026-12-11-module-backup-pause-limit.md`). A module that hasn't answered by then is copied as it is, its manifest entry says so in `not_quiet`, and the admins get one email for that backup. No line goes on the module's card for it, and the next backup asks it again and waits the same 3 minutes. A restore, an update, another backup, a backup delete, or an admin change to a module ends every wait still open at once, with the same result for those modules. A module that answers an error, or a call the core can't take, doesn't stop the backup: the module is paused and copied as before, and its manifest entry says why in `not_quiet`. A restore of that backup says so in the module's line and in a notice to the admins. Before it asks, the supervisor writes each module it is about to quiesce, with the backup's id, to `module-quiesce.state` in the backup folder and syncs it to disk; if that write fails, it doesn't ask, and the manifest says why. After the copy the supervisor asks the core to resume the modules in the background, and keeps asking each module until it answers that it writes again, since a quiet module holds its writes; the backup doesn't wait for it. A module drops off `module-quiesce.state` only once it has answered. The resume names the backup, and a module ignores a resume for a backup other than the one it is quiet for, so a late resume never lets writes run during a later backup's copy. At its start the supervisor reads `module-quiesce.state` and asks each module still listed to resume, naming the backup that quieted it, until it answers. A module that still hasn't answered after five resume tries is mailed to the admins once, naming the backup and the module, and the supervisor keeps asking. The pause-timeout notice and failed-resume alert have separate delivery records. An older record with a shared delivery flag can still send the failed-resume alert. While a module's latest resume failed, its card on the Administrative > Modules tab shows "Paused after a backup" with the module's last answer and a link to the Help topic on reconnecting it; the core keeps this in memory and clears it when a resume reaches the module. If the file can't be read, the supervisor instead resumes every module that declares a quiesce path, once the core answers and no backup has modules quiet; that call names no backup, so a module takes it whatever it is quiet for. The safety backup a restore takes skips both calls, since the modules and the core are stopped. The supervisor then pauses each such module's running container, takes the database snapshot that `pg_dump` reads from, copies each volume, and unpauses the modules before the dump starts. A module container that is restarting at that moment is stopped instead, and started again once the copy is done. The supervisor first leaves a marker naming that container, so a supervisor that stops before the copy ends starts it again at its next start. The module's files and its rows come from the same moment, and a paused module that holds a table lock can't stall the dump: taking the snapshot needs no table locks, and the dump starts only after the modules run again. The copy runs in a short-lived helper container with no network, mounting the volume at `/togavsu-data`. A volume that has gone missing fails the backup instead of being created empty. The helper uses `TOGAVSU_HELPER_IMAGE` when set and otherwise the supervisor's image. A volume that still holds files a failed restore moved aside into its `.togavsu-restore-` folder, because the swap and its putting back both failed, has those files put back before the copy, since a restore drops that folder. While the module runs, or if putting them back fails, the backup fails and names the module; the supervisor's next start puts them back too. Each copy goes through the same check a restore applies: an entry outside `togavsu-data/` fails the backup and names the module, and an entry a restore can't write back is left out, logged, and named in the module's `omitted` list in the manifest. That covers a named pipe, a hard link to anything but an earlier file in the copy, and anything written through a link. Symlinks are kept as symlinks wherever they point, an absolute one included, since a restore writes the link itself and never writes through it. A restore names the entries a copy left out in the module's line. A failed or empty copy fails the backup. The backup record lists the modules whose files it holds (`module_data`).

While a backup or restore runs, module installs, updates, starts, stops, and removals wait their turn: the supervisor answers them with `409 operation_in_progress`. An admin's stop or removal reports that. An install, update, or enable that has already committed its rows waits for the backup or restore to end, then starts the module's container, so the old container never keeps running on a schema the new version changed. A first install, an update, a disable, and an uninstall hold the module lock from their first change to their last (`POST /v1/modules/lease`): a first install from creating its schema to starting its container, so a backup never starts between an update's migration and its new container, or between an uninstall's removals. Each waits for a backup or restore under way to end before it starts. A disable whose container doesn't confirm it stopped answers 409 and says the module may still be running. The modules a backup copies are the modules installed when it starts. Every supervisor operation takes its locks through one function, in one order: the operation gate, then the module lock, then the backup store, then the scratch space for plaintext, then the backups' pin lists. A test checks that backups, restores, updates, backup deletes, retention, and the calls made under a lease never take them in another order.

If the supervisor stops partway through, its next start unpauses any paused module of this install, finishes or undoes any half-written module copy before starting that module, and removes this install's helpers. The helper that marks a module a restore stopped names that restore. A module stays stopped when that restore put the backup's database in place or isn't settled, and starts again when the journal shows the restore ended without its swap. A module a restore left stopped on purpose (see below) stays stopped. Each helper carries its volume's name, so another Togavsu stack on the same Docker engine is left alone.

Disabling a data-bearing module waits up to three minutes for it to drain. The core revokes its API token, locks its database login and stops the container even when the module cannot confirm its drain. It records a quiet point only after all three steps are confirmed. An unconfirmed drain survives restarts and blocks delete-data, including when the admin names a backup. Enable the module and disable it again to establish a confirmed quiet point. Core lifecycle fencing and interrupted preparation recovery use a fixed 30-second attempt limit.

Uninstalling with `data=delete` stops the module's container before the backup it relies on, so every file the delete removes is in that backup. A backup named in the request, or the one the uninstall takes, counts only if the container is confirmed stopped. The core names that backup when it asks the supervisor to remove the volume, and the supervisor removes it only when that backup holds a whole, quiet copy of the module's files, whatever the module's current manifest says about `container.data_dir`. A copy marked `not_quiet`, a copy with an `omitted` list, and a backup taken before a restore that replaced the module's files don't count. It reads the archive back first, with the passphrase from the secret file, so a backup whose archive is gone or won't open doesn't count; otherwise it answers `409 backup_lacks_module_data`, the data is kept, and the core says so. The core asks for the same read-back before it stops, drops or removes anything, so a backup that fails it leaves the module whole. Under the lease, the core pins the backup (`uninstall:{module}`) and then reads the whole archive back (`GET /v1/backups/{id}/check`), every time it starts a delete, a retry included, for a module with files or without. A backup that fails the read-back stops the delete before anything is deleted against it: on a first try the core unpins it and asks for another backup, and on a retry it keeps the pin and says nothing more was deleted. Retention and backup delete leave a pinned backup until the uninstall finishes and unpins it. A pin left behind, because the core stopped before its unpin or a restore brought back a record from before the uninstall, goes the next time the core starts. The core saves the backup's id with the module before anything is deleted. If the uninstall stops before that, even because the request was canceled, the core unlocks the module's login and starts its container again; if it can't, it emails the admins. The volume goes before the module's tables: a volume that can't be removed keeps the tables too, and the uninstall says to try again. A retry with `data=delete` reuses the saved backup, so it finishes even after the volume is gone; a retry with `data=keep` is refused, since some data may already be gone. Removing the volume also removes the helper that marks a module a restore left stopped, since that helper mounts the volume; a module with no volume has its markers removed the same way. A container that can't be removed keeps its data, and the uninstall says to try again. An archive from before this field has no `module_data` and restores as it always did.

### Field key

The field key is the 32-byte key that seals the SMTP password, AI provider keys, storage backend credentials, module secrets, two-factor secrets, and sealed client identifiers. Install generates it into `/appsecrets/field_key`. It isn't in the database, so a dump alone can't open what it sealed on another computer.

Every backup carries the key as `field_key` in the manifest, never in plain form. It's sealed with AES-256-GCM under a key stretched from the backup passphrase with PBKDF2-HMAC-SHA256: `kdf` is `pbkdf2-sha256`, with `iterations` and its own random 16-byte `salt` (base64). The archive id is the additional data, and `sealed` holds base64 of the nonce and ciphertext. The key opens only with the passphrase and only for the archive it was written into, and it sits sealed inside the encrypted tar.

The supervisor reads the key from the core's database (`core.core_field_key`, below) or, when that row is absent, from its own `FIELD_KEY_FILE`. A backup fails when the key can't be read, instead of going out without it. A supervisor started without a field key writes archives without `field_key`.

On restore, the supervisor opens `field_key` with the passphrase at decrypt, before writers stop. A `field_key` that won't open fails the restore with `invalid_backup`. After the dump loads into the new database and before the swap, the supervisor makes the archive's key the restored firm's key on this installation:

- If the archive's key differs from this installation's key, the supervisor seals it with this installation's key (AES-256-GCM, additional data `togavsu/field-key/v1`, stored as `fieldkey:v1:` plus base64) into the one row of `core.core_field_key`, owned by the core's role. The installation key itself never changes.
- If the archive's key is this installation's own, the row is removed.
- If the archive has no `field_key`, a row from the dump that opens with this installation's key stays, and any other is removed.

At startup the core uses the key in `core.core_field_key` when the row exists, and this installation's key otherwise. A row that won't open with this installation's key stops the core with an error, so the core never seals new secrets with the wrong key. The row goes into the loaded database before the swap, so the key moves with the data it opens: a rollback to the safety backup brings back the previous row with the previous database. The supervisor's own destination credentials stay sealed with the installation key and aren't in the archive.

Archives written before this change, and archives from a supervisor without a field key, have no `field_key` and restore as before. After loading one, and after adopting a key, the supervisor tries every sealed value in the loaded copy with the key the core will use. It checks each store on its own, because an older install may keep its secret settings in plain text while its other stores are sealed: secret settings, storage backend connection settings, module secrets, two-factor secrets, and the sealed identifiers in client records.

The restore record's `reenter` list names each secret setting that won't open (`Setting: <key>`; the core's restore API shows it as `Setting: <label> (<key>)`), each such storage backend and module by name, and the count of two-factor enrollments and client records that won't open. The list is saved with the swap's commit, so a restore that leaves the previous database live (failed, rolled back, or not confirmed) never shows one. The admin gets the same list in the restore notice, "Restore finished: enter these secrets again". The restore itself completes. Those secrets have to be entered again, and users counted under two-factor set it up again.

The format string stays `togavsu-backup-v1`. `field_key` is optional: an older supervisor ignores it and restores the archive as before, and this supervisor restores archives without it.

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
- A `module_data` entry with a bad module name, a name other than `modules/{module}/data.tar`, or a size or SHA-256 that differs from the manifest (caught at decrypt)

### After writers stop, before the database swap

The supervisor reads the whole file export. `files-manifest.json` must come first. Every `objects/<id>` entry must be listed in it exactly once, with the listed size and SHA-256, and every listed object must be there. A damaged or partial file set fails the restore with `invalid_backup` before the swap. The current database stays live. The checked export is then spooled to a scratch workspace.

### After the swap

The database is replaced. The supervisor puts each module's data back, as described below, and then restarts the core and sends `files/bytes.tar` to the core's `PUT /internal/v1/file-bytes`, retrying for up to three minutes while the core starts.

The core's `RestoreBytes` writes each object to the backend and key the restored database names, with that location's encryption. It checks the SHA-256 there against the `file_versions` or `file_renditions` row. An object that already reads back correctly is left alone. A file purged from the trash stays purged. Only the running core can write the bytes: it holds the storage backends' credentials and reads each object's location from the restored database.

The module data goes back right after the swap, before the core restarts, so a core that doesn't come back healthy leaves the restore open with the module files already in place. Every module with a data volume is stopped before the safety backup, so the safety backup holds each module's files as they were when the restore began. A running module with no data volume is stopped then too, since it writes to the database with its login, and gets no volume; its marker mounts nothing. It stays stopped through the core's restart and the file import, since a rollback to the safety backup would drop what it wrote. Once the restore has finished, it starts again if the backup had it running at the version installed now, and isn't named among the modules left stopped. Otherwise it stays stopped and its line says why: the backup didn't have it running, had another version running, had it running with other logins (or didn't record its logins), or is from an older supervisor that didn't list the running modules. For other logins the line says to disable and enable the module to reconnect it. A module with a data volume whose logins changed since the backup gets the same advice in its line. Every backup lists the version of each running module with no data volume in `module_versions`, beside the modules with one. When the file import fails and the rollback puts the previous database back, it starts again; when the rollback fails, it stays stopped. Each `modules/{module}/data.tar` was checked at decrypt and spooled to a scratch workspace before the swap, and the journal records that it's pending. The modules stay down until their volumes are back, so none runs against the restored rows with the files from before.

For each module in the backup, the supervisor writes the backup's copy into a staging folder in the volume, then swaps it in place of the old files. Everything the restore keeps in the volume sits in one folder at its top, named `.togavsu-restore-` and a random part for each restore and holding a `sig` file with a fixed signature, so a module file with a similar name is never taken for it. The swap moves the old files aside, marks the volume once all of them are aside, and only then moves the backup's copy in. A copy of that folder that a backup caught is dropped instead of moved in. A copy that fails partway leaves the old files where they were. The helper that marks the module stopped for the copy also records that restore's folder name, so a later copy, or the supervisor's next start, settles only that folder and never one a module made. Before each step (prepare, write, swap, put back), the restore also saves the module's folder name and the step to its record in the restore journal on the supervisor's disk. At its next start the supervisor reads that record and settles every folder whose step didn't finish, even if the helper that named it is gone, then saves the step as settled. Before it settles a module's volume it ends every helper left on it: a copy still running is removed, and a marker is stopped and kept, so nothing writes into the folder while it is settled. A step that can't be saved doesn't run, and the module's files stay as they were. A swap that fails is put back at once; if that can't finish, the helper that names the folder stays for the next start. If the supervisor stops during the swap, its next start reads that mark before the module starts: without it, it moves the aside files back; with it, it removes the backup's files that were moved in, then moves the old ones back. A module with no volume yet gets one. A volume that has the module's volume name but not its `togavsu.role=module-data` and `togavsu.module` labels is never written, copied or deleted; the record names the module as not put back.

A restore loads the dump as the core's login, without owners or grants, so each module's schema and tables come back owned by the core. Before the core reports healthy, it gives every module's login back its schema, the objects in it, and its grants on core, so a module that starts again can read and write its tables.

Every module with a data volume that the restore stopped stays stopped after it, until an admin starts it, whatever the restore found, and so does each one a file rollback stopped. The restore marks them right after their files go back, and holds installs, starts and stops until the core is healthy and `files/bytes.tar` is written, so no admin start runs a module that writes rows a rollback to the safety backup would drop. A module whose mark doesn't save is still never started by the restore, and the supervisor's next start keeps it stopped. The record lists them all in `modules_stopped`. Every admin gets an email naming them with each module's line: "Restore finished: start these modules", or "Restore needs attention: module files" when a module's files didn't all go back as asked. A restore that fails before the swap starts the modules again with their files untouched.

Logins live outside the database a restore replaces. Before it reports healthy, the core sets each module's login to the restored record: a module the record has enabled signs in with the password that record holds, and any other module's login can't sign in. A restore onto another server brings a module's schema back without its login; the core makes the login again first, then sets it the same way.

A module's line also gives the reason to fix before it starts, when:

- its copy holds an entry outside `togavsu-data/` or one a restore can't write back. The database and the other modules still go back.
- the installed version differs from the backup's. The files go back; install the backup's version to run it.
- it was installed after the backup, so the restored database doesn't have it. Its files are kept as they were; install it again to use it.
- it was stopped this way when the backup was taken. The manifest lists those modules in `modules_held`, so the restore keeps them stopped with the backup's files.

A module a restore stopped stays stopped through supervisor restarts until an admin starts it, and the supervisor's restore record lists it in `modules_stopped`. A later restore keeps it stopped too. The admin's start removes the mark, so a backup taken after it doesn't record the module as stopped. The restore record's `module_data` lists one line per module: put back, put back and stopped with the reason, not put back with the reason, or kept as it was because the backup has no copy for it. A volume for a module the backup doesn't hold is left alone. An archive from before `modules_listed` gets no version check.

The core stays held until every module's data is back. One module that fails doesn't fail the restore or roll it back. The record names it, and every admin gets a "Restore needs attention: module files" email naming the safety backup, which holds that module's files from before the restore. If the supervisor restarts between the swap and the module data going back, the spool is gone; the record says the module files weren't put back and to restore again. A backup that lists its modules but holds no module files still records that its module work is pending, so a supervisor that restarts there keeps the modules the restore stopped stopped, since some may have been installed after the backup, and the record says so. A restore left open after the journal records the swap's commit still puts the module data back first. One left open before Togavsu can confirm the swap keeps those modules stopped, as it keeps the core, until the supervisor next starts; the record then says the module files weren't put back because the swap wasn't confirmed, and to restore again. A rollback after a module failed sends "Restore needs attention: rollback left module files out", since the rolled-back database may not match those modules' files.

### If the file write fails

1. The restore record is marked `failed` with error `files_not_restored`.
2. The supervisor restores the safety backup it took just before the swap, as a separate restore record (source `rollback:<restore id>`), through the same stop, swap, and restart steps. A module data volume the failed restore created has no copy in the safety backup, so the rollback removes it once the previous database is in, and that module's line says so. The failed restore saves each volume it creates to its journal record before the write that creates it, so the rollback knows them after a supervisor restart too. When Docker can't list the volumes, the restore saves every module it writes, and the rollback still removes only a volume the safety backup has no copy of.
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
