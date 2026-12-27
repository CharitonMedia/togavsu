# Time, billing, and trust

## Billing / Generate {#billing-worklist}
<!-- template: billing/worklist.html | path: /billing | where: Money > Billing / Generate | keywords: flat fee, apply flat fee, generate draft invoice -->
The Flat-fee matters table shows each matter's status: Needs fee amount, Awaiting trust funds, Ready to apply, or Collected. When a row reads Ready to apply, its Amount box starts at the fee and **Trust account** starts at the account holding the client's funds. Pick another account if the fee should come from there, then click **Apply flat fee** to move that amount from trust to operating. A row that reads Needs fee amount has **Set the flat fee**, which opens the matter's Flat fee field under Details.

The second table, Hourly and mixed matters with unbilled work, shows each matter's client and unbilled amount. Click **Generate draft invoice** on a row to draft one invoice. To draft several at once, tick the rows and click **Generate drafts for selected rows**. Each draft lands on Money > Invoices.

## Invoices {#billing-invoices}
<!-- template: billing/invoices.html | path: /billing/invoices | where: Money > Invoices | keywords: drafts, sent, paid, void, overdue -->
Each invoice on Money > Invoices shows its number, matter, date, status, total, and balance. Use the links at the top to show All, Drafts, Sent, Paid, or Void. Invoices past due sit in an Overdue box above the list with their due date and balance. The number next to Invoices in the sidebar counts drafts. Click an invoice to open it.

## Invoice {#billing-invoice}
<!-- template: billing/invoice.html | path: /billing/invoices/{invoice_id} | where: Money > Invoices > an invoice | keywords: approve, send, pdf, collections, apply trust, write off -->
The invoice page shows the lines, totals, payments, and balance due. **Download PDF** gets a copy at any time.

A draft goes out in two steps. Click **Approve** first. Then click **Send by email** to mail it, or **Mark sent (download)** to mark it sent and send it yourself.

When the client portal module is on, the email also links to the invoice in the client's portal. The client has to sign in to see it; the link never signs anyone in. Modules that text or email clients use the same link.

While it's a draft, **Edit draft** lets you add unbilled work on the matter, add a fee item or a line, remove lines, or set an adjustment. Click **Save draft**. Saving clears the approval; approve it again before you send it.

The Collections panel handles the balance with Apply trust, Apply late interest, and Write off.

- Apply trust moves money from a client's trust funds to the invoice. Each funding choice shows the client, trust account, matter, and available funds. When more than one account holds funds, pick the funding account; Togavsu never picks or switches accounts for you. The payment, receipt, and payment history keep the account you chose.
- Record outside payment logs a check, cash, card, ACH, or other payment you got outside Togavsu.
- Request replenishment asks a client to add money to trust.
- Apply late interest charges the firm's late interest for days past the grace period. It shows only when the firm turns late interest on.
- Write off takes an amount off the balance. It needs a reason.

To void an invoice, reverse any payments on it first; the [Payment](/help/topics/billing-payment) topic says how. Then click **Void this invoice** near the bottom of the page to open the form. Type a reason and click **Void invoice**. Its time and expenses go back to unbilled.

## Time Entries {#billing-time}
<!-- template: billing/time.html | path: /billing/time | where: Money > Time Entries | keywords: log time, timers, filters, unbilled wip, delete time, bulk entry, increments -->
Money > Time Entries shows the newest 500 time entries you can see, newest first. To find older ones, set the filters (staff, matter, From and To dates, billable, and status) and click **Apply**. **Clear** drops them. Unbilled WIP at the top is the value of the billable time in view that isn't on an invoice yet. The Total in view row under the table adds up the hours and value of every row shown.

Click **+ Log time** to add an entry. Pick the matter, who it's for, the date, and the activity. Type the hours, such as 1.5, and a description; clients read it on the invoice. Billable comes ticked. Click **Save entry**. Togavsu rounds up to the firm's billing increment, 6 minutes by default. At that setting, 0.15 hours bills as 0.2.

Click **Edit** on an unbilled row to change it in the table, then click **Save**. **Delete** asks you to confirm, then removes the entry; the audit log keeps a copy. A billed row shows Locked. It can change only after its invoice is voided.

**Timers** at the top opens the Timers panel. A timer stopped through the API skips the save review and leaves a draft under Review timer entry. Fill in its activity and description and click **Save time entry**. Until you do, it stays marked "timer draft: needs review" and won't go on an invoice.

For several entries at once, open **Bulk entry**. It has five rows that take the time in minutes, and Togavsu skips blank ones. Click **Log all rows**. If one row fails, none of them save.

To arrange this screen, click **Customize** and use the buttons on each panel to move it or hide it.

## Log time {#billing-time-log}
<!-- template: billing/time_log.html | path: /billing/time/log | where: Header > New > Log time | keywords: log time, hours, logged for, description -->
**New** > Log time in the header opens the Log time panel on the right side of the screen you're on. It holds the same fields as **+ Log time** on Money > Time Entries: matter, Logged for, date, hours, activity, description, and Billable. Click **Save time entry**. Togavsu rounds the hours up to the firm's billing increment.

To arrange this screen, click **Customize** and use the buttons on each panel to move it or hide it.

## Timers {#billing-timers}
<!-- template: billing/timers.html | path: /billing/timers | where: Header > Timers | keywords: start timer, pause, reset, discard, stop and save -->
Click **Timers** in the header to open the Timers panel at the side of any screen. You can run as many timers at once as the firm's Timers per person setting allows, 3 by default. Once you reach it, save or discard a timer to add another.

To start one, pick the matter or leave it at No matter yet, and type what you're working on. Click **Add timer**. You can pick the matter later, before you save.

Each timer shows its clock, matter, and description. A change to the matter or description saves on its own. **Pause** stops the clock and keeps the time; **Resume** starts it again. **Reset** puts the clock back to 0:00. **Discard** throws the timer away and logs no time.

Click **Stop and save** to pause the timer and open its save review. The hours start at the timed amount rounded up to the firm's billing increment. Pick a matter and an activity if either is blank. Check the rest of the form; Billable comes ticked, except on a flat-fee matter. Click **Save time entry**. **Back to timer** closes the review without saving. A timer becomes a time entry only when you save it.

To arrange this screen, click **Customize** and use the buttons on each panel to move it or hide it.

## Time entry {#billing-time-entry}
<!-- template: billing/time_entry.html | path: /billing/time/{time_entry_id} | where: Money > Time Entries > an entry | keywords: edit time, activity type, billable -->
Click an entry's date on Money > Time Entries. Under **Edit time entry**, change the matter, date, minutes, rate, activity, description, or the billable box, then click **Save time entry**.

**Delete time entry** asks you to confirm, then removes the entry. The audit log keeps a copy.

Once an entry is on an invoice, it's marked billed and the form goes away. It can change or be deleted only after that invoice is voided.

To arrange this screen, click **Customize** and use the buttons on each panel to move it or hide it.

## Expenses {#billing-expenses}
<!-- template: billing/expenses.html | path: /billing/expenses | where: Money > Time Entries > Expenses | keywords: receipts, markup, expense types -->
Open the Expenses tab on Money > Time Entries and click **New expense**. Pick the matter, date, and type. Type the amount and a description. Billable starts ticked. Click **Record expense**.

To attach a receipt, open the expense after you record it and upload the receipt there.

**Bulk entry** works like the one for time. Click **Record all rows**.

Expense markup is the firm's choice, and it's off until an admin turns on **Mark up expenses** on Administrative > Time and billing. While it's on, the form and each bulk entry row have a **Markup %** box. Leave it blank to use the expense type's markup, or the firm's **Expense markup** percent when the type has none. Admins also get **Markup by expense type** on this screen: type a percent for each type and click **Save type markups**. **Add, rename, or remove expense types** opens the Activity, expense, and fee types screen.

An invoice line for an expense shows only the billed amount. To show the cost and markup percent on the line too, an admin turns on **Show expense markup on invoices**.

An install that marked up expenses before these settings existed starts with both of them off. To keep marking up new expenses, an admin turns on **Mark up expenses**. To keep showing the cost and markup on invoice lines, an admin also turns on **Show expense markup on invoices**.

## Expense {#billing-expense}
<!-- template: billing/expense.html | path: /billing/expenses/{expense_id} | where: Money > Expenses > an expense | keywords: edit expense -->
Open an expense from Recent expenses. The **Edit expense** form holds the matter, date, amount, type, description, and billable box, plus a receipt you can pick from the matter's files. While expense markup is on, it also holds **Markup %**. Click **Save expense**. To add a new receipt, choose the file under Upload a receipt and click **Upload and attach**.

An expense recorded with a markup keeps it and bills with it, even after the firm turns markup off. The form then can't change that markup.

A billed expense can change only after its invoice is voided.

To arrange this screen, click **Customize** and use the buttons on each panel to move it or hide it.

## Activity, expense, and fee types {#billing-types}
<!-- template: billing/types.html | path: /billing/types | where: Administrative > Time and billing > Activity, expense, and fee types | keywords: activity types, expense types, fee items, flat fee catalog, default amount, add type, rename type, remove type, delete type, markup -->
Admins open this screen from **Activity, expense, and fee types** on Administrative > Time and billing. Time entries pick their activity from the first list, and expenses pick their type from the second. Draft invoices pick fee lines from the third, Fee items.

To add a type, type its name under the list and click **Add**. To rename one, change its name and click the list's Save button. To remove one, untick **Active** and save. It drops off the time and expense forms, and entries that already use it keep it. Tick it again to bring it back.

To delete a type for good, click **Delete** on its row. Togavsu deletes it only when no time entry, open timer, or expense uses it; otherwise it says how many do, and you untick **Active** instead.

While expense markup is on, the expense list also has a **Markup %** box for each type. A new expense of that type gets that markup. Leave it blank to use the firm's **Expense markup** setting.

A fee item has a name, a description, a default amount, and a practice area. To add one, fill in the boxes under Fee items and click **Add**. To change items, edit their rows and click **Save fee items**. If one row has a bad amount, nothing is saved. Fee items have no Delete. Untick **Active** to take one off new invoices; past invoices keep it as it was.

To arrange this screen, click **Customize** and use the buttons on each panel to move it or hide it.

## Payments {#billing-payments}
<!-- template: billing/payments.html | path: /billing/payments | where: Money > Payments | keywords: record payment, reverse, operating, trust -->
Money > Payments lists payments you can see. Each row shows the date received, matter, destination (operating or trust), funding account when the payment drew from trust, method, reference, status, amount, and invoice. Click a payment's date to open it. You can't record a payment on this page. Record an outside payment from the invoice's Collections panel.

A notice at the top lists any payment whose trust entry was reversed in the trust ledger while billing still counts it as paid. Open each one and click **Reverse** to finish it. Togavsu uses the reversal already in the ledger and posts no second one.

## Payment {#billing-payment}
<!-- template: billing/payment.html | path: /billing/payments/{payment_id} | where: Money > Payments > a payment | keywords: refund, reverse, pending payment, completed, failed, refund check number -->
Open a payment from Money > Payments or from its invoice. The page shows the payer, matter, amount, refunds, invoice, funding account when the payment drew from trust, and trust entry, and the date and reason if it was reversed. A button shows only when you can use it.

**Reverse** undoes a payment and keeps its row, with the status changed to reversed. Type a reason. The part not already refunded goes back on the invoice. A payment with a trust entry also gets a reversal entry in the trust ledger, for the entry's full amount, and you can give that entry a date.

**Refund** returns part or all of a payment. The amount starts at what is left. Pick **Already paid out** or **Pending**. A trust payment made by check needs the refund check's number once the refund is paid out. Finish a pending refund under Refunds, as completed or failed.

A pending payment has **Completed** and **Failed** buttons.

Refund a LawPay payment in the LawPay console. If it was a trust deposit, also reverse its entry in the trust ledger.

## Payment plans {#billing-plans}
<!-- path: /billing/plans/{id}, /billing/plans/{id}/edit, /billing/plans/{id}/phone, /billing/plans/{id}/take, /billing/take-payment | where: Matter screen > Billing > Payment plans | keywords: payment plan, installments, down payment, recurring, past due, authorize, phone enrollment, cancel plan -->
A payment plan lets a client pay a balance in equal installments that LawPay charges on a schedule. Plans need built-in LawPay, or a payment module that supports plans. Without one, the matter's Billing tab says so and has no button.

On the matter's Billing tab, click **New payment plan**. Pick who pays, the total, the down payment, how many installments, how often (every week, every two weeks, or every month) and the first installment date. Pick trust or operating; operating shows only when **Plans can pay operating** is on and the plan has invoices to pay. Click **Show the schedule** to see every charge before you save. The installments are equal, and any leftover cents go on the down payment. Click **Send the plan** to save it.

Togavsu emails the payer a link to the plan page in the client portal. While the plan is offered, you can click **Change the plan** or **Withdraw the plan** on its page.

The client reads the plan and the authorization text, enters a card or bank account in LawPay's secure fields, and ticks the box to authorize. LawPay charges the down payment and sets up the recurring charges. If LawPay doesn't return a recurring charge id, the plan becomes **Setup failed** and the missed-charge email goes out.

When **Staff can enroll by phone** is on, staff can click **Enroll by phone** on the plan page and enter the client's card or bank account while the client listens to the authorization text.

Togavsu checks LawPay for charged installments on the **Plan check interval** and whenever LawPay sends a notice. Each installment is recorded once, by its LawPay transaction id. A trust plan records a trust deposit. An operating plan records a payment applied to the plan's invoices, oldest first.

When an installment fails, the plan becomes **Past due**. The people picked in **Who hears about failed installments** get a notice and an email, and the client gets an email with a link to change the card or bank account. Togavsu never retries a charge. Staff can click **Take this payment** on a failed installment to charge it once by phone.

If LawPay doesn't clearly answer a client's card change, the plan stays as it was. The same people get a notice and an email saying the change may or may not have gone through. Check the recurring charge in LawPay. Togavsu doesn't try the change again.

Click **Cancel the plan** to stop the remaining charges. Closing a matter with a running plan shows a warning first, because LawPay keeps charging until the plan is cancelled.

An agent with `payments:write` can offer a plan through the API or MCP. Only the client on the portal page, or staff on the phone page, can authorize one.

You can arrange the New payment plan form, the plan page, Enroll by phone, and Take this payment. Click **Customize** and use the buttons on each panel to move it or hide it. Each screen keeps its setups, as the [Matter screen](/help/topics/practice-matter) topic describes.

### Plans on a payment module {#billing-plans-module}
<!-- path: /billing/plans/{id} | where: Matter screen > Billing > Payment plans | keywords: payment module, processor module, mark as checked, can't be reached -->
When **Payment processor** names a payment module that supports plans, a new plan is saved with that module and stays with it, even if the setting changes later. The plan page shows which module runs it.

The client reads the plan and the authorization text, ticks the box and clicks **Authorize the plan**. Togavsu then sends the client to the module's own page to enter a card or bank account. Card and bank details never reach Togavsu. The plan becomes **Active** once the module reports that it's set up. **Enroll by phone** works the same way: you go to the module's page while the client listens. To change the card, the client clicks **Change card** and goes to the module's page again.

The module charges the installments on its own dates and reports each one. Togavsu records each payment once and never asks the module to charge again. **Take this payment** isn't offered on these plans.

If the module can't say whether a plan was set up or a new card was saved, or doesn't know the plan when you cancel it, the plan page and the Billing tab say what to check. Check the plan with the module, then click **Mark as checked** on the plan page.

If the module couldn't say whether a plan was set up and then reports an installment on the schedule it set up for that plan, Togavsu starts the plan and counts the installment. That's the same before and after you click **Mark as checked**, unless you changed or withdrew the plan in between.

If you change or withdraw a plan while the client has the module's page open, Togavsu ends that page. If the module still reports that the client finished it, Togavsu doesn't start the plan on the old terms. If the module then charges installments on the old version's schedule, Togavsu doesn't count them toward the plan either. In both cases it records any money the module charged and flags the plan. Check with the module and cancel anything it set up for the old version, then click **Mark as checked**.

If the plan's module is turned off, removed or loses a permission it needs, the plan page and the Billing tab say the module can't be reached. Changes and cancel are refused until an admin fixes the module on the Modules tab. The plan keeps its status, because the module may still charge on its own dates.

## Invoice autopay {#billing-autopay}
<!-- path: /billing/autopay, /billing/autopay/{id} | where: Money > Payments > Invoice autopay | keywords: autopay, automatic payment, scheduled charge, autopay limit, turn off autopay, over the limit -->
A client turns on autopay when they make a trust deposit in the portal. The pay page has a box to pay the matter's future invoices from the same card or bank account, up to a limit per invoice. The client sets the limit and sees the words they agree to. Togavsu keeps a copy of those words, the time, the address they paid from, and the processor's charge id. It never keeps the card or bank number.

Each time an invoice on that matter is sent, Togavsu checks the balance against the limit:
- At or under the limit, the processor schedules one charge for the balance on the due date, or tomorrow if the due date has passed. The invoice shows **Autopay on** and the date.
- Over the limit, nothing is scheduled. The client and the matter's lead attorney get an email saying the invoice is over the autopay limit.

If the invoice is paid, voided or written off before its date, the charge is cancelled. If its balance changes, the charge moves to the new balance. A paid charge is a trust deposit on the matter, recorded once. Apply it to the invoice from trust as usual, unless **Apply autopay to the invoice** is on. A failed charge stays failed. The client and the lead attorney get an email, the invoice stays open, and Togavsu doesn't try again. Autopay pays only while the person who turned it on is still a client on the matter. If you change their role on the matter, for example to witness, new invoices aren't scheduled on their autopay. If the processor collects a charge for them anyway, Togavsu records it once as a trust deposit in their name, doesn't apply it to the invoice, and emails the lead attorney to decide whether to keep or refund it.

Money > Payments > **Invoice autopay** lists each client's autopay with its limit. Open one to see what the client agreed to and every charge. **Turn off autopay** cancels every charge still scheduled for it. It also cancels a failed LawPay charge that LawPay may still try again; if LawPay doesn't confirm that cancel, autopay stays on and the page says to try again in a few minutes. If LawPay never gave a clear answer when Togavsu asked it to schedule a charge for this autopay, autopay stays on until someone checks that charge in LawPay, cancels it there if it's still scheduled, and clicks **Mark as checked** on it, since Togavsu has no record of that charge to cancel. The client can turn it off from the portal too. To change the card, the client pays any amount with the box ticked again, and that payment becomes the new source. Agents use `list_invoice_autopay` and `stop_invoice_autopay`. Only the client can turn autopay on.

Autopay works with LawPay, or with a payment module that supports plans and autopay. With a module, the client enters the card with the module, and each invoice charge is scheduled with the module that made the client's payment, even if the firm later picks another processor. If that module can't be reached, the autopay page says so, nothing new is scheduled, and while the module holds a charge, autopay stays on until it's back. If the module can't confirm a cancel, the charge shows what to check: check it with the module, then click **Mark as checked**. If LawPay or the module never gave a clear answer when Togavsu asked it to schedule a charge, the invoice gets no new autopay charge and the lead attorney gets an email. Check the processor and record any payment it made. Then click **Mark as checked** and choose what the processor did: it collected the charge, or it confirmed the charge won't run. If it collected the charge, autopay never charges that invoice again; apply the payment you recorded to the invoice. If it won't run, autopay schedules the invoice again. If the module reports a charge Togavsu doesn't hold as scheduled, such as one it cancelled or one for an autopay that was replaced, Togavsu records any money as a trust deposit on the matter, doesn't apply it to the invoice, and emails the lead attorney and admins. Check it with the module, then click **Mark as checked**. If the module reports a charge with an amount or date that doesn't match its schedule, Togavsu records any money as a trust deposit, doesn't apply it to the invoice, and holds the invoice. When you click **Mark as checked**, Togavsu first asks the module to cancel the old schedule; if the module doesn't confirm it won't run, the page says to try again later and nothing changes. If the module reported money for the charge, autopay never charges that invoice again; apply the deposit to the invoice yourself. The same goes for a charge the module reports paid with a transaction Togavsu already recorded on another matter or for another charge: Togavsu records nothing more for it and holds the invoice, and when you click **Mark as checked** it first asks the module to cancel the old schedule. If the module doesn't confirm, the page says to try again later, nothing changes, and turning autopay off still cancels that charge with the module. If turning autopay off can't get the module to confirm that cancel, autopay stays on and Togavsu asks the module again later. Once the module confirms, the charge still needs **Mark as checked**, and the invoice gets no new autopay charge until then; if the module reported money for the charge, autopay never charges that invoice again. If the client's account is turned off, or the client is taken off the matter, while the module's payment page is open, Togavsu records no new payment for them there; if the module already took the money, Togavsu records it once as a trust deposit on the matter in their name, doesn't apply it to an invoice, doesn't turn on autopay, and emails and notifies the lead attorney and admins. A client's one-time payment through the module works the same way, without the autopay part. Check it with the module and decide whether the firm keeps the deposit or refunds it. An autopay set up with LawPay stays with LawPay after the firm picks a module: new invoices are still scheduled there, and a charge moves when its invoice changes.

You can arrange the Invoice autopay list and each autopay's page. Click **Customize** and use the buttons on each panel to move it or hide it.

## Billing reports {#billing-report}
<!-- template: billing/report.html | path: /billing/reports/{report} | where: Money > Billing / Generate > Reports | keywords: unbilled time, time by user, ar aging, payments received, write-offs, csv -->
The Reports tab sits above every billing screen, Money > Invoices included. It opens on AR aging. The other reports are unbilled time, time by user, payments received, and write-offs.

For AR aging, pick an As of date. For the others, pick From and To dates. Click **Run**. The screen shows the first 50 rows by default. **Export CSV** downloads every row.

## Billing on the Administrative page {#billing-admin}
<!-- where: System > Administrative > Time and billing, Payments, and Migration import | keywords: opening invoices, balance forward, csv upload, commit after preview, starting invoice number, lawpay webhook -->
Only admins open the Administrative page. Three of its tabs hold the firm's billing setup.

[Time and billing](/help/topics/admin-time_billing) sets the time increment, the default hourly rate, expense markup, invoice numbering, payment terms, and late interest. [Payments](/help/topics/admin-payments) holds the LawPay settings, shows the webhook URL to paste into LawPay once a webhook token is set, and links to Take consultation payment.

[Migration import](/help/topics/admin-migration) has two panels for bringing open balances over from an old system:

- **Opening invoices** enters one client's open balance as a sent invoice with a Balance forward line. Pick the matter; closed matters are listed too, since an old balance can sit on one. Then fill in the old invoice number, the invoice date, and the amount due. The due date, amount paid to date, message, the old invoice's file, a contact email, and a reference from the old system are optional. Click **Import opening invoice**.
- **CSV upload** takes one opening invoice per row, with the columns the panel lists. The first upload shows a preview and writes nothing. Tick **Commit after preview** and upload the same file again to write it. The whole file goes in or none of it does. A row whose reference was imported before is skipped.

Set **Starting invoice number** on the Time and billing tab before you import. Imported invoices keep their old numbers, and an old number at or above the starting number is refused.

## Trust overview {#trust-ledger}
<!-- template: trust/ledger.html | path: /trust, /trust/ledger | where: Money > Trust > Trust Ledger | keywords: deposit, withdrawal, transfer, refund, adjustment, reversal, customize, panels, page setups -->
The trust ledger lists every trust entry, newest first. No entry is ever edited or deleted. Fix one by reversing it: type a reason next to the entry and click **Reverse**. That posts a new reversal entry that cancels the old one. The reversal keeps its own type, amount, and link to the original. An entry that belongs to a payment or a refund shows **Open payment** in place of Reverse. Reverse the [payment](/help/topics/billing-payment) there, so billing and trust stay the same. A flat fee application still reverses here, and so does a LawPay deposit, such as one the bank returned.

To post, open **New entry**. Pick the account, matter, and type. Type the amount and a description, and pick the method. Click **Post entry**. Attorneys, staff and admins post deposits, withdrawals, transfers to operating, refunds, and adjustments. An adjustment also needs a direction, credit or debit.

A withdrawal or refund paid by check needs the check number. A check deposit can have one too, and other methods can't. **Check or slip date** is the date on the check or deposit slip. It starts at today. A date after today is refused: Togavsu does not schedule trust entries, and a future receipt would otherwise sit in spendable funds before that date. Yesterday and today are allowed. The ledger and its CSV show both. Entries posted before Togavsu kept check numbers show them blank.

An entry that would take this matter's balance below zero is refused. A restored balance below zero still raises a trust flag and emails the admins and the lead attorney.

The tabs above every trust page are Ledger, Balances, Replenishment, Flags, Reconciliation, Bank statements, and Trust notifications.

Every trust page can be rearranged: the ledger, Balances, Replenishment, Flags, a single flag, Reconciliation, a matter's trust page, Bank statements, an account's bank lines, a statement import, the worksheet, a saved reconciliation, and Trust notifications. Click **Customize** and use the buttons on each panel to move it or hide it. Each page keeps its setups; the [Matter screen](/help/topics/practice-matter) topic covers how they work. Arranging a page never changes the ledger, its totals, or any match.

## Trust Balances {#trust-balances}
<!-- template: trust/balances.html | path: /trust/balances | where: Money > Trust > Trust Balances | keywords: client balance, matter balance, account -->
Trust Balances lists each client's balance on each matter, worked out from the ledger. Pick one account or All accounts and click **Run**. **Download CSV** gets the same list. Click a matter to open its trust page.

## Trust flags {#trust-flags}
<!-- template: trust/flags.html | path: /trust/flags | where: Home > Trust alerts | keywords: below zero, resolve -->
Togavsu raises a flag when a restored balance is below zero. A live entry that would take the matter below zero is refused. The flag emails the admins and the lead attorney and stays open until someone at the firm resolves it with a note.

The links at the top show Open, Resolved, or All flags. Each row shows when it was raised, the matter, the scope, the balance, and the status. Click a flag to open it.

## Trust flag {#trust-flag}
<!-- template: trust/flag.html | path: /trust/flags/{trust_flag_id} | where: Trust alerts > a flag | keywords: resolve flag, note -->
This page shows one flag and the entry that raised it. To close an open flag, type a resolution note and click **Resolve flag**.

## Matter trust {#trust-matter}
<!-- template: trust/matter.html | path: /trust/matters/{matter_id} | where: Matter screen > Trust > Open trust ledger | keywords: evergreen, flat fee, matter ledger -->
A matter's trust page shows the client, the balance, the evergreen minimum, and, on a flat-fee matter, the fee and its status.

When the flat fee reads Ready to apply, the page shows an Apply flat fee box filled in with the fee. Change the amount if you need to. Leave **Trust account** on the one holding the client's funds, or pick an account. Then click **Apply flat fee** to move it from trust to operating.

Under Evergreen minimum, type the lowest balance the matter should hold, or 0 for none, and click **Save minimum**. A drop under that amount opens a replenishment request.

Post to this matter takes a deposit, withdrawal, transfer to operating, or refund for this matter alone. The same role and check number rules apply as on the ledger. The Ledger section lists this matter's entries. **Download client ledger CSV** gets a copy.

## Trust Replenishment {#trust-replenishment}
<!-- template: trust/replenishment.html | path: /trust/replenishment | where: Money > Trust > Trust Replenishment | keywords: evergreen, request, satisfy, cancel -->
A replenishment request asks a client to add money to trust. Togavsu opens one when a matter's balance drops below its evergreen minimum and the matter has no active request, and it tells the lead attorney. You can also request one from an invoice.

The list shows the date requested, matter, client, amount, minimum, message, and status. Use Active or All at the top. A request stays active until someone clicks **Satisfied** or **Cancel**. When the balance gets back to the minimum or above, Togavsu marks active evergreen requests satisfied on its own.

## Trust reconciliation {#trust-reconciliation}
<!-- template: trust/reconciliation.html | path: /trust/reconciliation | where: Money > Trust > Reconciliation | keywords: statement balance, monthly, difference -->
Do this each month when the bank statement comes. Pick the account, then type the statement date and the statement balance. Click **Reconcile**. Togavsu saves the result and shows the difference at the top of the page. The History list below gets a new row with the ledger total and the sum of client balances. The difference is the statement balance minus the ledger total. The totals count every entry through the end of the statement date in the firm's time zone.
The **Sign-off** column says whether each row is signed. Click it to open the reconciliation.

## Bank statements {#trust-bank}
<!-- template: trust/bank.html, trust/banklines.html, trust/bankimport.html | path: /trust/bank, /trust/bank/{trust_account_id}, /trust/bank/{trust_account_id}/import | where: Money > Trust > Bank statements | keywords: add trust account, edit trust account, last four, IOLTA, inactive, OFX, QFX, CSV, import, match, unmatch, bank line, card deposit, ACH -->
Bank statements lists each trust account. Click an account to import its statement and match bank lines to ledger entries.

An admin adds trust accounts here. Click **Add a trust account**, then enter the bank, the account name, and the last four digits. Togavsu never stores the full number. IOLTA starts ticked. To change an account, open **Edit** under the list and click **Save account**. Untick **Active** to take an account off the posting forms. An account that still holds money can't be made inactive.

To import, pick an OFX, QFX, or CSV file and click **Import**. Togavsu skips lines it already has, so importing the same file twice adds nothing. The first time you import a CSV for an account, Togavsu asks which column holds the date, the amount, and the description. Pick them and click **Import**. Togavsu saves your choices for that account and uses them next time.

After each import, Togavsu matches a bank line to a ledger entry when the amounts are the same and the dates are close enough. **Days apart for automatic matches** on the Trust tab of the Administrative page sets how close, and starts at 5. A check also needs the same check number. When more than one entry fits, the line waits with each candidate and a **Match** button.

Card and ACH deposits often reach the bank as one total for several payments. Togavsu suggests those matches. Click **Accept match** to take one.

To match by hand, tick the bank lines and ledger entries that go together and click **Match**. The totals must be the same. Click **Unmatch** to undo a match. Matching never changes a ledger entry.

A bank line with no ledger entry has a **Create ledger entry** link. It opens the new entry form on the ledger, filled in from the bank line. Post the entry and Togavsu matches it to the line.

You can arrange Bank statements, an account's bank lines, and the import page with **Customize**. To arrange the import page, click **Customize** after an import.

## Reconciliation worksheet {#trust-bank-worksheet}
<!-- template: trust/worksheet.html | path: /trust/bank/{trust_account_id}/worksheet | where: Money > Trust > Bank statements > Worksheet | keywords: three-way, outstanding checks, deposits in transit, adjusted bank balance -->
The worksheet compares the bank balance, the ledger, and the sum of client balances on one date. Type the end date, and the statement balance if no imported statement ends that day, and click **Show worksheet**.

It lists outstanding checks, deposits in transit, and bank lines with no ledger entry, then the adjusted bank balance, the ledger balance, and each client's balance. Any difference shows at the bottom. The account is balanced when all three agree.

You can arrange the worksheet with **Customize**.

## Sign off a reconciliation {#trust-signoff}
<!-- template: trust/signoff.html, trust/worksheet.html | path: /trust/reconciliations/{reconciliation_id}, /trust/bank/{trust_account_id}/worksheet | where: Money > Trust > Bank statements > Worksheet > Sign off | keywords: sign off, signed, reopen, report, PDF, CSV, explanation, version -->
When the worksheet is right, click **Sign off** at the bottom of it. Togavsu saves the reconciliation, keeps a copy of every figure and every match in the period, and saves the report as a PDF with the trust records. After that, matches in the period can't change. On the Bank statements tab, bank lines and matches in a signed period show **Signed** instead of Match, Unmatch or Create ledger entry.

Attorneys, staff and admins can sign. **Who can sign reconciliations** on the Trust tab of the Administrative page changes that. If it doesn't balance, write why in the box before you sign. The explanation prints on the report. A firm can turn off **Allow signing when it doesn't balance** to refuse sign-off until it balances.

Each signed reconciliation has its own page. It shows who signed and when, a link to the PDF report, and a CSV link for each section of the report. The monthly reminder to reconcile stops once last month is signed.

An admin can click **Reopen** on that page and write a reason. The signed version and its report stay. Togavsu starts a new version for the same date, and matches can change again until someone signs it.

You can arrange a reconciliation's page with **Customize**.

## Trust notifications {#trust-notifications}
<!-- template: trust/notifications.html | path: /trust/notifications | where: Header > Bell > All notifications | keywords: unread, mark read -->
This page lists your notifications with the date and kind. Click one to open its item and mark it read. **Mark all read** clears the count on the bell in the header. You can arrange this page with **Customize**.
