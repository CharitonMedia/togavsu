// Package trust implements PRD sections 5 (Trust) and 8.4: trust accounts, the
// append-only trust ledger with reversals, cached balances per client per matter, per
// client and per account, below-zero flags with notifications and email, evergreen
// replenishment requests, monthly reconciliation, flat-fee application from trust and
// the trust reports.
//
// Rules that are not settings (PRD 8.7):
//   - The ledger is append-only. The service has no update or delete, and
//     InstallPrivileges takes UPDATE, DELETE and TRUNCATE on trust_ledger away from the
//     application role, so raw SQL cannot change a row either. A correction is a reversal.
//   - A debit that would take this client's matter balance below zero is refused inside
//     the posting transaction. Current available funds count only entries whose check or
//     slip date is today or earlier in the firm's time zone. A check or slip date after
//     today is refused, because Togavsu does not schedule trust entries. Restored records
//     can still leave a balance below zero; the rebuild then raises a flag, queues the
//     email to the admins, the responsible attorney and any extra recipients, and adds an
//     in-app notification for the admins and the responsible attorney.
//   - A new reversal stores entry_type reversal and names the original in reverses_id.
//     Older reversal rows that kept the original type stay as stored.
//   - Every read and write is checked in this service through domain.Policy (roles and
//     client scope), so HTTP, MCP, widgets and reports get one answer.
//
// Every write runs in one Postgres transaction with its audit rows (audit.WithTx on the
// same pool). Trust writes are serialized by locking the trust account rows, so two
// withdrawals cannot both read the same balance.
package trust
