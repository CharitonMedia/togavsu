// Package portablemycase reads a MyCase export without guessing fields.
//
// MyCase documents two ways out of the product in "Migrating out of MyCase"
// (https://supportcenter.mycase.com/en/articles/9370346-migrating-out-of-mycase):
// a Contacts CSV, a Cases CSV, and a full backup ZIP. The article says the ZIP
// holds 16 files, then names 17 CSV areas: account activity, appointments,
// cases, clients, companies, documents, emails, expenses, flat fees, invoice
// discounts, invoices, locations, messages, tasks, text messages, time entries,
// and trust activity. It also says the backup omits document bytes, invoice and
// intake form PDFs, comments on tasks, and linked emails. It does not publish
// column headers, ZIP paths, or a native identifier column.
//
// The contact and case import templates
// (https://supportcenter.mycase.com/en/articles/9370354-importing-contacts-companies
// and https://supportcenter.mycase.com/en/articles/9370353-importing-cases)
// name some inbound columns. Those templates load data into MyCase. They are
// not the export files, so their headers are not mapped here.
//
// This repository has no MyCase export schema. The Open API is a separate
// surface and is not applied to CSV headers. This package therefore keeps
// every cell under its source header, preserves source text, and reports the
// missing column evidence. It does not write contacts, matters, files, or
// ledger entries.
package portablemycase
