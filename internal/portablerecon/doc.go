// Package portablerecon reconciles a bounded set of already normalized trust
// effects for a portable migration preview. It compares those effects with a
// source statement or with control totals the caller supplies independently.
//
// The package does not post ledger entries, call a payment processor, read or
// write a database, apply migrations, or decide that a preview is approved.
// It does not invent transactions, currency, client or matter relationships,
// or an opening balance that the input omitted. A linked billing effect and
// trust effect count once, and only when the input carries verified linkage.
// Otherwise both stay staged.
//
// Amounts are signed minor units. Deposit amounts are credits, and withdrawal,
// transfer-to-operating, and refund amounts are debits, matching the trust
// ledger. A refund or reversal is verified only against an original named by
// source system, dataset, and ID, with the same account, currency, client, and
// matter, and only when that original is not itself staged and its effective
// date is not after the dependent effect. A reference cycle is not an original.
// If an original is blocked later, its dependents stay staged. Refunds and
// reversals that claim the same original are accepted or blocked together.
// Source effective dates are kept as given. import_at is the time of this
// import and is never used as an effective date.
package portablerecon
