# Known issues

Togavsu is in alpha. Test on sample data, keep backups and verify workflow results before using the software with live client work.

## Open issues confirmed during release qualification

| Module | Issue | Impact | Status |
| --- | --- | --- | --- |
| PDF | [Florida bundled court pack fails its integrity check](https://github.com/CharitonMedia/togavsu-pdf/issues/29) | The Florida pack is unavailable because its content does not match the bundled integrity manifest. Use manual filing preparation and verify applicable court rules independently; do not bypass the integrity check. | Open — under repair |
| Core setup | [Browser setup retry after password validation fails](https://github.com/CharitonMedia/togavsu/issues/495) | Setup may be interrupted when correcting a rejected password. Recover with the local setup-code command; use a fresh setup code and a password and backup passphrase of at least 12 characters. | Open — under repair |

This list records confirmed release issues, not a claim that all other functionality is defect-free. Additional issues are tracked in [Togavsu Issues](https://github.com/CharitonMedia/togavsu/issues) and in the applicable module's issue tracker.
