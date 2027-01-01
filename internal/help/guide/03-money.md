# Time, billing, and trust

## Billing / Generate {#billing-worklist}
<!-- template: billing/worklist.html | path: /billing | where: Money > Billing / Generate | roles: admin, attorney, staff, accountant | keywords: flat fee, apply flat fee, generate draft invoice, unbilled work, wip, bill clients, batch billing, bulk invoices, earned fee, ready to apply, awaiting trust funds, monthly billing | summary: See what's ready to bill, apply flat fees from trust, and draft invoices for unbilled work. -->
[Money > Billing / Generate](/billing) shows open matters that have something to bill. **Flat-fee matters** lists each flat fee and whether trust can pay it. **Hourly and mixed matters with unbilled work** lists what you can put on an invoice. Closed matters are left out. A matter with both a flat fee and hourly work can show in both tables.

Admins, attorneys, and staff can apply fees and draft invoices here. Accountants can look but not change anything.

### What do the flat fee statuses mean?
The **Flat-fee matters** table on Money > Billing / Generate gives each matter a status:

- **Needs fee amount**: the matter has no fee yet. Click **Set the flat fee** to open the matter's Flat fee field.
- **Awaiting trust funds**: no single trust account holds enough of one client's money to cover the fee. Money split between two accounts, or between two clients, doesn't count as enough.
- **Ready to apply**: one client's money in one trust account covers the fee.
- **Collected**: the trust ledger shows the fee was moved from trust to operating.

### Apply a flat fee from trust
On Money > Billing / Generate, find the matter in **Flat-fee matters**. It must read **Ready to apply**.

1. Check the amount. It starts at the fee, and it has to equal the matter's flat fee.
2. Check **Trust account**. Pick another account if the fee should come from there.
3. Click **Apply flat fee**.

Togavsu records the move from trust to operating right away. It doesn't move money at the bank; you do that yourself. If the fee isn't on an invoice yet, Togavsu makes one that is already approved, marked sent, and paid from trust. The client isn't emailed.

To undo it, reverse the entry in the [trust ledger](/trust/ledger).

### A flat fee paid in two halves
A matter has one flat fee, and Togavsu collects it from trust in one piece. It has no half at the start and half at signing.

1. Put the whole amount under **Flat fee** on the matter.
2. Post each half as a trust **Deposit** when it comes in. Until both are there, [Billing / Generate](/billing) says **Awaiting trust funds**.
3. When trust holds all of it and the fee is earned, the matter says **Ready to apply**. Click **Apply flat fee**.

If the first half is yours before the second one comes in, ask the attorney how to record it. Togavsu doesn't decide when a fee is earned. The attorney does, and **Apply flat fee** then moves it in the books.

### Why won't a flat fee apply?
On Money > Billing / Generate, **Apply flat fee** is refused when:

- The amount isn't the matter's flat fee.
- The client doesn't hold enough in the account you picked.
- The fee sits on a draft invoice. Approve and send that invoice first.
- The fee's invoice owes less than the fee. Open the invoice and use **Apply trust** there for what's left.
- Part of the fee was already applied on the matter's trust page. Finish it there.
- Your role can't apply it. Accountants can't.

### Generate draft invoices
On Money > Billing / Generate, use **Hourly and mixed matters with unbilled work**.

1. For one matter, click **Generate draft invoice** on its row.
2. For several, tick the rows and click **Generate drafts for selected rows**.

One draft opens right away. Several drafts land on [Money > Invoices](/billing/invoices). A draft holds the matter's billable time that isn't on an invoice yet, its billable expenses, and its flat fee if that hasn't been billed. On a flat-fee matter, time isn't billed. Timer drafts that still need review are left out.

Drafting locks that time and those expenses. They unlock if you remove them from the draft or void the invoice. Nothing goes to the client until you approve and send. If one ticked matter has nothing unbilled, no drafts are made.

## Invoices {#billing-invoices}
<!-- template: billing/invoices.html | path: /billing/invoices | where: Money > Invoices | roles: admin, attorney, staff, accountant | keywords: bills, drafts, sent, viewed, paid, void, overdue, past due, unpaid, who owes us, outstanding, balance due, find an invoice, bill list | summary: Find an invoice by status and see which ones are overdue. -->
[Money > Invoices](/billing/invoices) lists the newest invoices with number, matter, date, due date, status, total, and balance. Click an invoice to open it. The number next to Invoices in the sidebar counts drafts. An invoice brought over from an old system is marked **Imported**.

To make a new invoice, go to [Money > Billing / Generate](/billing).

### Filter invoices and find overdue ones
Use the links at the top of Money > Invoices to show **All**, **Drafts**, **Sent**, **Paid**, or **Void**. The list shows the newest invoices only, so for an older one, narrow it by status, or open the matter: its Time and billing tab shows that matter's newest 25. No page and no report lists every invoice of a year; **Payments received** and **AR aging** together show what was paid and what is still owed.

The **Overdue** box above the list shows invoices that were sent, still have a balance, and are past their due date, oldest first. Invoices on matters marked Zero fee are left out. For totals by age, run AR aging under [Reports](/billing/reports/ar-aging).

### What do the invoice statuses mean?
On Money > Invoices, each invoice has one status:

- **draft**: not sent. It may also say approved, which means it's ready to send.
- **sent**: emailed, or marked sent by hand.
- **viewed**: the client opened it in the client portal.
- **paid**: nothing is left to pay. A write-off can bring an invoice here too.
- **void**: canceled. It stays on the list, and its number isn't used again.

## Invoice {#billing-invoice}
<!-- template: billing/invoice.html | path: /billing/invoices/{invoice_id} | where: Money > Invoices > an invoice | roles: admin, attorney, staff, accountant | keywords: bill, approve, send, email invoice, pdf, edit draft, discount, credit, adjustment, collections, apply trust, record payment, check payment, write off, late fee, void, dispute, client paid by check, paid in cash | summary: Edit, approve, send, collect on, write off, or void one invoice. -->
The invoice page shows the lines, totals, payments, and balance due for one invoice. Open it from [Money > Invoices](/billing/invoices) or from the matter's Time and billing tab. **Download PDF** gets a copy at any time. An imported invoice has **Document of record** in its place when the old invoice's file was attached.

Admins, attorneys, and staff can edit, send, collect, write off, and void. Accountants can read the page and download the PDF. **Edit history** shows who changed what.

### Edit a draft invoice
Open the draft from Money > Invoices and use **Edit draft**. You can:

- Change a line's description or amount, or tick **Remove** to take it off. Removed time and expenses go back to unbilled.
- Add unbilled work on the matter, a fee item, or a line of your own.
- Set an adjustment, with a reason. Use a negative amount for a discount or credit.
- Change the issued date. The due date moves with it.

Click **Save draft**. Saving clears the approval, so approve the invoice again before you send it. Only adjustment lines can be negative, and the total can't be below zero. A sent invoice can't be edited.

### Show a courtesy discount on an invoice
Leave the work on the draft and take the money off with a line of its own, so the client sees both.

1. Open the draft and use **Edit draft**.
2. Under Add a line, pick the kind **Adjustment**. Type what the client should read, such as "Courtesy: half hour not charged", and the amount below zero, such as -125.00.
3. Click **Save draft**, then approve and send it.

The invoice prints the work at its full price, and your line under Adjustments. The separate Adjustment box, with its reason, prints only the word Adjustment and the amount. Unticking **Billable** on a time entry does something else: the time doesn't go on the invoice at all. **Write off** is for an invoice that was already sent; it lowers what is owed.

### Approve and send an invoice
A draft invoice goes out in two steps. Open it from Money > Invoices.

1. Click **Approve**. The invoice needs at least one line.
2. Click **Send by email** to mail the PDF, or **Mark sent (download)** to mark it sent and deliver it yourself.

The email goes to the primary email of each client on the matter. It holds your client message, the balance, the due date, and the PDF. When the client portal module is on, it also links to the invoice in the portal. The client has to sign in to see it.

Sending can't be undone, and the invoice can't be edited afterward. A copy of the PDF is kept in the matter's files. If the client turned on autopay, sending can also schedule a charge.

### Why won't my invoice send?
On the invoice page:

- **Approve** comes first. If you saved the draft after approving it, approve it again.
- **Send by email** needs a client on the matter with an email address. Add one to the contact, or use **Mark sent (download)**.
- Email has to be set up for the firm. An admin does that on the [Administrative page](/admin).
- If the mail server refuses the message, the invoice goes back to a draft so you can try again.

If the page says the mail server hasn't confirmed the invoice's email, autopay won't charge it yet. Click **Send by email** again, or **Mark sent (download)** if the client already has it.

### Fix a mistake on a sent invoice
You can't edit an invoice after it's sent. On the invoice page you have two choices:

- If the amount is too high, use **Write off** under Collections to lower the balance. It needs a reason.
- If the lines or details are wrong, void the invoice. Its time and expenses go back to unbilled. Correct them, draft a new invoice from [Money > Billing / Generate](/billing), and send that.

A client isn't emailed when you write off or void, so tell them yourself.

### Pay an invoice from trust
On a sent invoice with a balance, use **Apply trust** in the Collections panel.

1. Pick the funding account. Each choice shows the client, trust account, matter, and available funds.
2. Check the amount. It can't be more than the balance or the client's available funds.
3. Click **Apply trust**.

Togavsu posts a transfer to operating in the trust ledger and credits the invoice. It moves no money at the bank, and the client isn't emailed. When more than one account holds funds, you have to pick; Togavsu never picks for you. On a flat-fee matter, the fee is settled first.

To undo it, open the payment and click **Reverse payment**. If the page says no client on the matter holds trust funds, record a deposit first.

### Record a check, cash, or other outside payment
On a sent invoice with a balance, use **Record outside payment** in the Collections panel.

1. Pick who paid.
2. Type the amount. It can't be more than the balance.
3. Pick the method: check, cash, card, ACH, or other. Add a reference, such as the check number.
4. Set the date received and click **Record payment**.

This records money you already got, into operating. It doesn't charge anyone, and the client isn't emailed. Don't use it for money that belongs in trust; post a deposit in the [trust ledger](/trust/ledger). A matter's flat fee can't be paid this way, because it's collected from trust. To fix a mistake, open the payment and click **Reverse payment**.

### Ask for more trust money from an invoice
On a sent invoice with a balance, use **Request replenishment** in the Collections panel. Pick the client, type the amount and a message, and send the request.

The request shows on [Trust Replenishment](/trust/replenishment), and the lead attorney gets a notice under the bell. Togavsu doesn't email the client, so contact them yourself.

### Charge late interest on an invoice
**Apply late interest** shows in the invoice's Collections panel only when the firm turns on **Charge late interest** in [Administrative > Time and billing](/admin?tab=time_billing). It adds simple interest for the days past the due date and the **Grace period**, at the **Late interest rate**.

Each run replaces the interest from the last one, so running it twice on the same day doesn't charge twice. Togavsu never adds interest unless someone clicks the button.

### Write off part or all of a balance
On a sent invoice, use **Write off** in the Collections panel. Type the amount and a reason. The amount can't be more than the balance.

A write-off can't be undone from the invoice, so check the amount first. The balance goes down, and the invoice becomes paid if nothing is left. The client sees the lower balance in the portal but not your reason. If autopay had a charge scheduled, it moves to the new balance, or it's canceled if nothing is owed. The write-off shows on the Write-offs report.

### Void an invoice
You can't undo a void. On the invoice page:

1. Reverse any completed payment first, and finish any pending one. Open each from the Payments panel.
2. Click **Void this invoice** near the bottom to open the form.
3. Type a reason and click **Void invoice**.

The invoice's time and expenses go back to unbilled, so you can bill them again. The number isn't reused. Any autopay charge scheduled for it is canceled. The client isn't emailed.

### Messages, internal notes, and disputes
Open **Messages, notes and dispute** on the invoice page.

- **Client message** prints on the invoice.
- **Internal notes** are for the firm only.
- **Dispute** marks the invoice None, Disputed, or Resolved, with dispute notes.

Click **Save notes**. Clients see only the client message. They never see internal notes, the dispute, or a write-off reason. Marking a dispute doesn't stop autopay or late interest. You can't change notes on a void invoice.

## Time Entries {#billing-time}
<!-- template: billing/time.html | path: /billing/time | where: Money > Time Entries | roles: admin, attorney, staff, accountant | keywords: log time, timesheet, billable hours, timers, filters, unbilled wip, delete time, bulk entry, increments, rounding, hourly rate, nonbillable, no charge, edit time | summary: Log, find, edit, and delete time entries. -->
[Money > Time Entries](/billing/time) shows the newest 500 time entries you can see, newest first. **Unbilled WIP** at the top is the value of the billable time in view that isn't on an invoice yet. The Total in view row adds up the hours and value of every row shown. Click an entry's date to open it.

Admins, attorneys, and staff can log and change time. Accountants can only read it.

### Log time from the Time Entries page
On Money > Time Entries:

1. Click **+ Log time**.
2. Pick the matter, who the time is for, the date, and the activity. The date can be an earlier day.
3. Type the hours, such as 1.5, and a description. The client reads the description on the invoice.
4. Leave **Billable** ticked, or untick it for time you won't charge.
5. Click **Save entry**.

Closed matters aren't in the list. Togavsu rounds up to the firm's billing increment, 6 minutes by default, so 0.15 hours bills as 0.2. An admin changes that in [Administrative > Time and billing](/admin?tab=time_billing).

### Does a new rate change time that's already entered?
No. A time entry keeps the rate it had when it was made, and so does every invoice. A new rate counts for time entered from then on. To change older time that isn't billed yet, open each entry from [Time Entries](/billing/time) and change its **Rate**. Rates can't be set ahead for a later date, so change them on the day they start.

### Which hourly rate does a time entry use?
A new time entry uses the first of these that's set: the matter's rate, the person's own default rate, then the firm's **Default hourly rate** in [Administrative > Time and billing](/admin?tab=time_billing). To change the rate on one entry, click its date on Money > Time Entries and edit it there. You can't change the rate from the row in the table.

### Find older time entries
Money > Time Entries shows only the newest 500. For older ones, set the filters: staff, matter, From and To dates, billable, and status (unbilled or billed). Click **Apply**. **Clear** drops the filters. The totals at the top and bottom count only what the filters show.

### Edit or delete a time entry
On Money > Time Entries, click **Edit** on an unbilled row, change it, and click **Save**. **Delete** asks you to confirm, then removes the entry. You can't undo a delete, though the audit log keeps a copy.

A billed row shows **Locked** and links to its invoice. If the invoice is still a draft, remove the line from the draft. If it was sent, the time can change only after the invoice is voided.

### Log several time entries at once
On Money > Time Entries, open **Bulk entry**. It has five rows that take the time in minutes. Fill in the ones you need and click **Log all rows**. Blank rows are skipped. If one row has a mistake, none of them save.

### Why does an entry say it needs review?
Some timers are stopped by a module or an agent, not on the Timers panel. Those leave a draft on Money > Time Entries, marked "timer draft: needs review". It won't go on an invoice until someone checks it.

Open **Review timer entry**, fill in the activity and description, and click **Save time entry**.

## Log time {#billing-time-log}
<!-- template: billing/time_log.html | path: /billing/time/log | where: Header > New > Log time | roles: admin, attorney, staff | keywords: add time, record hours, enter time, quick time entry, billable hours, logged for, description, round up, new time entry, time from a matter | summary: Record hours from any screen without leaving it. -->
The Log time panel opens at the side of the screen you're on. Use it to record hours without going to Money > Time Entries. Accountants don't have it.

### Log time from any screen
1. Click **New** in the header, then **Log time**. On a matter, you can also click **Log time** on the matter itself.
2. Pick the matter, who the time is for, the date, and the activity.
3. Type the hours, such as 0.5, and a description. The client reads the description on the invoice.
4. Leave **Billable** ticked, or untick it for time you won't charge.
5. Click **Save time entry**.

Togavsu rounds the hours up to the firm's billing increment, 6 minutes by default. You can edit or delete the entry on [Money > Time Entries](/billing/time) until it's on an invoice.

## Timers {#billing-timers}
<!-- template: billing/timers.html | path: /billing/timers | where: Header > Timers | roles: admin, attorney, staff | keywords: start timer, stopwatch, track time, clock, pause, resume, reset, discard, stop and save, running timer, too many timers, timer limit | summary: Time your work as you do it and turn it into a time entry. -->
Click **Timers** in the header to open the Timers panel at the side of any screen. You see only your own timers. A timer becomes a time entry only when you save it. Accountants don't have timers.

### Start a timer
On the Timers panel:

1. Pick the matter, or leave it at No matter yet.
2. Type what you're working on.
3. Click **Add timer**.

A matter can have one timer of yours at a time. If you add one for a matter whose timer is paused, that timer starts again. You can have up to the number in **Timers per person**, 3 by default, and paused timers count. At the limit, save or discard one first. An admin changes the limit in [Administrative > Time and billing](/admin?tab=time_billing).

### Pause, reset, or discard a timer
Each timer on the Timers panel shows its clock, matter, and description. A change to the matter or description saves on its own.

- **Pause** stops the clock and keeps the time. **Resume** starts it again.
- **Reset** puts the clock back to 0:00.
- **Discard** throws the timer away and logs no time. You can't undo it.

### Turn a timer into a time entry
1. On the Timers panel, click **Stop and save**. The timer pauses and its review opens.
2. Check the matter, activity, date, and description. The hours start at the timed amount, rounded up to the firm's billing increment.
3. Check **Billable**. It comes ticked, except on a flat-fee matter.
4. Click **Save time entry**.

**Back to timer** closes the review without saving. The timer stays paused with its time.

## Time entry {#billing-time-entry}
<!-- template: billing/time_entry.html | path: /billing/time/{time_entry_id} | where: Money > Time Entries > an entry | roles: admin, attorney, staff, accountant | keywords: edit time, change rate, fix hours, wrong matter, move time, activity type, billable, delete time, billed, locked | summary: Change or delete one time entry, including its rate. -->
Click an entry's date on [Money > Time Entries](/billing/time) to open it. The page shows the entry, and **Edit history** shows who changed it.

### Change a time entry's matter, minutes, or rate
On the time entry's page, use **Edit time entry**. You can change the matter, date, minutes, rate, activity, description, and **Billable**. Click **Save time entry**. This is the only place to change the rate on one entry. Time here is in minutes, not hours.

### Delete a time entry, or change a billed one
On the time entry's page, **Delete time entry** asks you to confirm, then removes it. You can't undo it, though the audit log keeps a copy.

Once the entry is on an invoice, it's marked billed and the form goes away. Take it off the draft, or void the invoice if it was sent. Then you can change or delete it.

## Expenses {#billing-expenses}
<!-- template: billing/expenses.html | path: /billing/expenses | where: Money > Time Entries > Expenses | roles: admin, attorney, staff, accountant | keywords: costs, disbursements, filing fee, mileage, postage, receipts, reimbursement, advance costs, hard costs, markup, expense types, bulk entry | summary: Record costs on a matter so they can be billed. -->
[Expenses](/billing/expenses) holds the costs you paid on a matter, such as filing fees. Open it from the Expenses tab above Money > Time Entries. **Recent expenses** lists the newest ones. Admins, attorneys, and staff can record them; accountants can only read them.

### Record an expense
On the Expenses tab:

1. Click **New expense**.
2. Pick the matter, date, and type.
3. Type the amount and a description.
4. Leave **Billable** ticked if the client should pay it.
5. Click **Record expense**.

To attach a receipt, open the expense after you record it. For several at once, use **Bulk entry** and click **Record all rows**. If one row has a mistake, none of them save. Billable expenses go on the matter's next draft invoice.

### Remove an expense you recorded by mistake
Expenses can't be deleted, so take a mistake off the bill instead. Open the expense from Recent expenses on the Expenses tab, untick **Billable**, and click **Save expense**. It stays on the matter's record and won't go on an invoice.

### Mark up expenses
Markup is off until an admin turns on **Mark up expenses** in [Administrative > Time and billing](/admin?tab=time_billing). While it's on, the forms on the Expenses tab have a **Markup %** box. Leave it blank to use the expense type's markup, or the firm's **Expense markup** when the type has none.

Admins also see **Markup by expense type** on the Expenses tab. Type a percent for each type and click **Save type markups**.

An invoice line shows only the billed amount. To show the cost and the percent too, an admin turns on **Show expense markup on invoices**.

## Expense {#billing-expense}
<!-- template: billing/expense.html | path: /billing/expenses/{expense_id} | where: Money > Time Entries > Expenses > an expense | roles: admin, attorney, staff, accountant | keywords: edit expense, change cost, attach receipt, upload receipt, reimbursement, markup, billed, locked, wrong amount | summary: Change one expense or attach its receipt. -->
Open an expense from Recent expenses on the [Expenses tab](/billing/expenses). The page shows its details, its receipt, and its edit history.

### Attach a receipt to an expense
On the expense's page, choose the file under Upload a receipt and click **Upload and attach**. The file is saved with the matter's files. If the receipt is already in the matter's files, pick it in the form instead and click **Save expense**.

### Edit an expense
On the expense's page, use **Edit expense** to change the matter, date, amount, type, description, receipt, or **Billable**. Click **Save expense**.

An expense recorded with a markup keeps it, even after the firm turns markup off. The form can't change that markup then.

A billed expense is locked, receipt included. Take it off the draft invoice, or void the invoice if it was sent, and you can change it again.

## Activity, expense, and fee types {#billing-types}
<!-- template: billing/types.html | path: /billing/types | where: Administrative > Time and billing > Activity, expense, and fee types | roles: admin | keywords: activity codes, billing codes, expense categories, fee items, flat fee catalog, default amount, price list, add type, rename type, remove type, delete type, markup | summary: Set the lists people pick from for time, expenses, and fee lines. -->
Admins open this screen from **Activity, expense, and fee types** in [Administrative > Time and billing](/admin?tab=time_billing). Time entries pick their activity from the first list. Expenses pick their type from the second. Draft invoices pick fee lines from the third, Fee items.

### Add, rename, or remove an activity or expense type
On the Activity, expense, and fee types screen:

- To add one, type its name under the list and click **Add**.
- To rename one, change its name and click the list's save button.
- To take one off the forms, untick **Active** and save. Old entries keep it. Tick it again to bring it back.
- To delete one for good, click **Delete**. That works only when no time entry, open timer, or expense uses it.

While expense markup is on, each expense type also has a **Markup %** box. Leave it blank to use the firm's setting.

### Set up fee items for invoices
A fee item is a ready-made invoice line, such as a simple will at a set price. On the Activity, expense, and fee types screen, fill in the boxes under Fee items: name, description, default amount, and practice area. Click **Add**.

To change items, edit their rows and click **Save fee items**. If one row has a bad amount, nothing is saved. Fee items can't be deleted. Untick **Active** to take one off new invoices. Past invoices don't change.

## Payments {#billing-payments}
<!-- template: billing/payments.html | path: /billing/payments | where: Money > Payments | roles: admin, attorney, staff, accountant | keywords: record payment, receipts, money received, deposits, reverse, operating, trust, lawpay, credit card, client paid, find a payment, client paid by check, paid in cash | summary: Find any payment and see where the money went. -->
[Money > Payments](/billing/payments) lists the payments you can see. Each row shows the date received, matter, operating or trust, funding account if it drew from trust, method, reference, status, amount, and invoice. Click a payment's date to open it. **Invoice autopay** opens the list of clients with autopay.

### Where do I record a payment?
You can't record a payment on Money > Payments.

- For money paid on an invoice, open the invoice and use **Record outside payment** in its Collections panel.
- For money that belongs in trust, post a deposit in the [trust ledger](/trust/ledger).
- To use a client's trust money for an invoice, open the invoice and use **Apply trust**.
- A client's own deposits from the portal are recorded for you.

### What do the payment statuses mean?
On Money > Payments, each payment has a status:

- **pending**: started but not finished.
- **completed**: the money counts.
- **failed**: it didn't go through, and nothing was credited.
- **reversed**: it was undone. The row stays on the list.

### A payment was reversed in trust but still counts as paid
A notice at the top of Money > Payments lists any payment whose trust entry was reversed in the trust ledger while billing still counts it as paid. Open each one and click **Reverse payment** to finish it. Togavsu uses the reversal already in the ledger and posts no second one.

## Payment {#billing-payment}
<!-- template: billing/payment.html | path: /billing/payments/{payment_id} | where: Money > Payments > a payment | roles: admin, attorney, staff, accountant | keywords: refund, give money back, reverse, undo payment, bounced check, chargeback, pending payment, completed, failed, refund check number, lawpay refund | summary: See one payment, and reverse it, refund it, or finish a pending one. -->
Open a payment from [Money > Payments](/billing/payments) or from its invoice. The page shows the payer, matter, amount, refunds, invoice, and trust entry. If it was reversed, it shows the date and reason.

Admins, attorneys, and staff can reverse and refund. A button shows only when you can use it, so accountants see none.

### Should I reverse a payment or refund it?
On the payment page, use **Reverse payment** when the payment was a mistake or never cleared, such as a bounced check. Use **Refund** when the payment was real and you're giving some or all of it back. Neither one sends money through the bank. They keep the books right for what you do at the bank or by check.

### Reverse a payment
You can't undo a reversal. If you reverse the wrong payment, record it again.

1. Open the payment from Money > Payments.
2. Under **Reverse**, type a reason.
3. If the payment has a trust entry, you can give the reversal a date. Blank means today.
4. Click **Reverse payment**.

What wasn't already refunded goes back on the invoice as owed. A payment with a trust entry also gets a reversal in the trust ledger, for the entry's full amount. The client isn't emailed.

A payment made from trust can't be reversed once a refund on it is completed. If a refund is pending, mark it **Failed** first.

### Refund a payment
On the payment page, use **Refund**.

1. Type the amount. It starts at what's left and can't be more.
2. Type a reason.
3. Pick **Already paid out**, or **Pending** if you haven't sent the money.
4. Add the reference. A trust payment refunded by check needs the refund check's number once it's paid out.
5. Click **Record refund**.

This records the refund. You send the money yourself. A refund of a trust deposit also posts a refund entry in the trust ledger. Finish a pending refund under Refunds with **Completed** or **Failed**. The client isn't emailed.

### Refund a LawPay payment
You can't refund a LawPay payment in Togavsu, so its payment page has no refund or reverse buttons. Refund it in the LawPay console. For a payment into operating, such as a consultation fee, the payment page then shows what LawPay gave back, usually within a minute. If it doesn't, open the payment and click **Check LawPay for a refund**. If it was a trust deposit, also reverse its entry in the [trust ledger](/trust/ledger), so the ledger matches the bank. A reversal is always for the whole entry.

### Finish a pending payment
A pending payment's page has **Completed** and **Failed** buttons. Click **Completed** once the money arrives, and it's credited. Click **Failed** if it didn't go through. Check the bank or the processor before you choose. A failed payment can't be changed back; record a new one.

## Client payments online {#billing-online-payments}
<!-- where: Client portal > Deposit to trust | roles: admin, attorney, staff | keywords: pay online, credit card, debit card, ach, echeck, bank account, lawpay, payment link, retainer, trust deposit, client can't pay, minimum deposit, card declined | summary: How clients pay by card or bank account in the portal, and what you do next. -->
Clients pay online through the client portal, by card or bank account. There's no payment link to send them: they sign in to the portal. The money goes into the matter's trust account. A client can't pay an invoice directly with a card there. They deposit to trust, and you apply that money to the invoice. A [payment plan](/help/topics/billing-plans) set to operating is the exception: its charges pay the invoice.

This needs LawPay or a payment module set up in [Administrative > Payments](/admin?tab=payments), and a client who can sign in to the portal.

### A client wants to pay online. What do I tell them?
Tell the client to:

1. Sign in to the client portal.
2. Choose **Deposit to trust** for the matter.
3. Check the amount. It starts at the amount you asked for, if there's an open replenishment request.
4. Enter a card or bank account and pay.

The charge happens right away. Togavsu records a trust deposit on the matter and marks that replenishment request satisfied. Card and bank numbers go to the processor, never to Togavsu.

To put the money toward an invoice, open the invoice and use **Apply trust** in its Collections panel.

### Limits on online deposits
A client's online deposit in the portal has to be between **Minimum deposit** and **Maximum deposit**, $1 and $50,000 by default. An admin changes them in [Administrative > Payments](/admin?tab=payments). The payment page works for 30 minutes. After that, the client opens it again. A client who comes from an invoice sees its number and its balance filled in. The money still goes into trust, so apply it to the invoice as above.

### The client was charged but the deposit isn't showing
If the processor takes the money but Togavsu can't record it, the client sees a message to contact the firm, with a transaction id. Togavsu emails the admins, the lead attorney, and the assigned staff.

Don't have the client pay again. Find the transaction in LawPay or with the payment module. If the deposit isn't on [Money > Payments](/billing/payments) or in the trust ledger, post it in the [trust ledger](/trust/ledger).

## Take consultation payment {#billing-consult-payment}
<!-- path: /billing/take-payment | where: Administrative > Payments > Take consultation payment | roles: admin, attorney, staff | keywords: consult fee, initial consultation, intake fee, charge a card, card over the phone, emergency consultation, new client fee, lawpay, take a card payment | summary: Charge a client's card for a consultation fee. -->
[Take consultation payment](/billing/take-payment) charges a client's card for a consultation. The fee goes to operating, not trust. Admins, attorneys, and staff can use it. Admins also have a link to it in Administrative > Payments.

### Charge a consultation fee
The card is charged as soon as you pay, so check the client and the fee first.

1. Open [Take consultation payment](/billing/take-payment).
2. Pick the matter and type the client's contact id. It's the last part of the address on the client's contact page.
3. Click **Continue to secure card fields**.
4. Pick the standard or emergency consultation.
5. Enter the card and click **Pay consultation fee**.

It takes cards only, not bank accounts. To give the money back, refund it in the LawPay console.

### Why can't I take a consultation payment?
[Take consultation payment](/billing/take-payment) works only when LawPay is the firm's payment processor, an operating account is set for it, and **Charge a consultation fee at intake** is on. An admin sets all three, and the standard and emergency fees, in [Administrative > Payments](/admin?tab=payments). The contact you enter must be a client on that matter.

## Payment plans {#billing-plans}
<!-- path: /billing/plans/{id}, /billing/plans/{id}/edit, /billing/plans/{id}/phone, /billing/plans/{id}/take | where: Matter screen > Time and billing > Payment plans | roles: admin, attorney, staff, accountant | keywords: installments, monthly payments, pay over time, down payment, recurring charge, past due, missed payment, declined card, authorize, phone enrollment, cancel plan, change card | summary: Let a client pay in installments that are charged on a schedule. -->
A payment plan lets a client pay in equal installments, charged on a schedule by LawPay. Plans live on the matter's Time and billing tab. They need LawPay, or a payment module that supports plans. Without one, the tab says so and has no button.

Admins, attorneys, and staff can offer and change plans. An accountant can read a plan from its link, but can't open the matter it's on. Nothing is charged until the client authorizes the plan.

### Offer a client a payment plan
1. Open the matter's Time and billing tab and click **New payment plan**.
2. Pick who pays. They need an email address.
3. Type the total and any down payment.
4. Pick how many installments, how often, and the first date, which is tomorrow or later.
5. Pick where the money goes, and add a note if you like.
6. Click **Show the schedule** and check every charge. Any leftover cents go on the down payment.
7. Send the plan.

Togavsu emails the payer the total, the schedule, and a link to the plan in the client portal. If you change a term after you see the schedule, click **Show the schedule** again.

### Should a payment plan pay trust or operating?
On the New payment plan form, trust is the usual choice. Each payment is a trust deposit on the matter, and you apply it to invoices yourself.

Operating shows only when an admin turned on **Plans can pay operating** in [Administrative > Payments](/admin?tab=payments) and the matter has invoices to pay. You tick the invoices, and each payment is applied to them, oldest first.

### How does the client agree to a payment plan?
The client opens the link in the plan email and signs in to the client portal. They read the schedule, enter a card or bank account, tick the box that authorizes the charges, and click **Authorize the plan**. The down payment is charged then, and the installments follow on their dates.

If the first installment date has passed, the client can't authorize. Open the plan from the matter, click **Change the plan**, and pick a later date.

Later, the client can change the card or bank account, or cancel the plan, on the same page.

### Enroll a client in a plan by phone
Open the plan from the matter's Time and billing tab while it's still offered.

1. Click **Enroll by phone**.
2. Read the authorization text to the client.
3. Enter the client's card or bank account.
4. Tick **The client authorized these charges by phone** only if they agreed.
5. Click **Set up the plan**.

The down payment is charged right away. The button shows only when **Staff can enroll by phone** is on in [Administrative > Payments](/admin?tab=payments).

### Change or withdraw a plan before it starts
While a payment plan is Offered, open it from the matter's Time and billing tab.

- **Change the plan** edits the terms and emails the client again. The client has to authorize the new terms.
- **Withdraw the plan** takes the offer back. Nothing is charged.

Once the client authorizes a plan, its terms can't change. Cancel it and offer a new one.

### A payment plan installment failed
The plan becomes **Past due**. The client gets an email with a link to change their card or bank account. The people picked in **Who hears about failed installments** get a notice and an email.

Togavsu doesn't retry the charge. With LawPay, you can collect it once by phone:

1. Open the plan from the matter's Time and billing tab.
2. Click **Take this payment** on the failed installment.
3. Enter the client's card or bank account and confirm the charge.

The amount is charged right away, and the rest of the schedule stays the same. Check LawPay first. If LawPay collects the installment on its own too, that's recorded as a second payment.

### Cancel a running payment plan
You can't undo a cancel. Open the plan from the matter's Time and billing tab and click **Cancel the plan**.

Togavsu asks LawPay to stop the remaining charges. If LawPay doesn't confirm, the plan keeps running and the page says so; try again. Payments already made stay on the matter and aren't refunded. To start again, offer a new plan.

Closing a matter doesn't stop its plan. Togavsu warns you first, because the client keeps getting charged until you cancel it. You can't take the payer off the matter while the plan runs.

### What do the payment plan statuses mean?
On the plan's page and the matter's Time and billing tab:

- **Offered**: the client hasn't authorized it. Nothing is charged.
- **Active**: charges run on schedule.
- **Past due**: an installment failed and is still owed.
- **Completed**: every installment is paid.
- **Cancelled**: stopped after it started.
- **Withdrawn**: taken back before the client agreed.
- **Setup failed**: the down payment was charged, but no installments were set up. The lead attorney, assigned staff, and admins are emailed. Contact the client and agree what happens next.

### When does an installment show as paid?
Togavsu asks LawPay about installments every **Plan check interval**, 60 minutes by default, and whenever LawPay sends a notice. So a charge can take up to an hour to show on the plan's page. Each installment is recorded once and shows on [Money > Payments](/billing/payments).

### LawPay didn't clearly answer a card change
If LawPay doesn't clearly answer when a client changes the card on a payment plan, the plan stays as it was. The people who hear about failed installments get a notice and an email. Look at the recurring charge in LawPay to see which card it uses. Togavsu doesn't try the change again.

### Can an AI agent set up a payment plan?
An agent with `payments:write` can offer a payment plan through the API or MCP, and Togavsu emails it to the client. It can't authorize one, so nothing is charged yet. Only the client on the portal page, or staff with **Enroll by phone**, can do that.

## Payment plans on a payment module {#billing-plans-module}
<!-- path: /billing/plans/{id} | where: Matter screen > Time and billing > Payment plans | roles: admin, attorney, staff, accountant | keywords: payment module, processor module, not lawpay, stripe, mark as checked, can't be reached, plan needs checking, old version charged, module turned off, installments | summary: What's different when a payment module, not LawPay, runs a payment plan. -->
When **Payment processor** in [Administrative > Payments](/admin?tab=payments) names a payment module that supports plans, new plans run on that module. A plan stays with the module it started on, even if the setting changes later. The plan's page shows which one runs it.

### How a module's payment plan differs from a LawPay plan
On a payment plan run by a module:

- The client clicks **Authorize the plan** in the portal and then enters the card or bank account on the module's own page.
- **Enroll by phone** also takes you to the module's page while the client listens.
- The plan becomes **Active** when the module says it's set up.
- The module charges installments on its own dates and reports each one. Togavsu records each payment once.
- **Take this payment** isn't offered.
- To change the card, the client goes to the module's page again.

### A payment plan says to check with the module
Sometimes the module can't say whether a plan was set up, a new card was saved, or a plan was canceled. The plan's page and the matter's Time and billing tab say what to check.

1. Look at the plan in the payment module's own account.
2. Fix or cancel anything there that shouldn't run.
3. Open the plan in Togavsu and click **Mark as checked**.

If the module later reports an installment on the schedule it set up for that plan, Togavsu starts the plan and counts it, unless you changed or withdrew the plan in between.

### I changed a module's plan while the client was signing up
If you change or withdraw a module's payment plan while the client has the module's page open, Togavsu ends that page. If the module still finishes the old version or charges on it, Togavsu records the money but doesn't count it toward the plan, and it flags the plan.

Check with the module and cancel anything it set up for the old version. Then open the plan and click **Mark as checked**.

### The payment module can't be reached
If a payment plan's module is turned off, removed, or loses a permission it needs, the plan's page says the module can't be reached. You can't change or cancel the plan until an admin fixes the module in [Administrative > Modules](/admin?tab=modules). The module may still charge the client on its own dates. To stop charges sooner, cancel the plan in the module's own account.

## Invoice autopay {#billing-autopay}
<!-- path: /billing/autopay, /billing/autopay/{id} | where: Money > Payments > Invoice autopay | roles: admin, attorney, staff, accountant | keywords: automatic payment, auto pay, card on file, stored card, scheduled charge, autopay limit, over the limit, turn off autopay, mark as checked, charge failed, declined | summary: See which clients pay invoices automatically, check charges, and turn autopay off. -->
With autopay, a client's card or bank account is charged for each new invoice on a matter, up to a limit the client sets. [Money > Payments > Invoice autopay](/billing/autopay) lists each client, the matter, the limit, and whether it's on. Open one to see what the client agreed to and every charge.

Only the client can turn autopay on. Admins, attorneys, and staff can turn it off. Autopay works with LawPay, or with a payment module that supports it.

### How does a client turn on autopay?
The client does it when they make a trust deposit in the client portal. The payment page has a box to pay the matter's future invoices from the same card or bank account, and the client sets a limit per invoice. The limit starts at **Default autopay limit**, $5,000 by default. Staff can't turn it on for them.

To change the card or the limit, the client makes another deposit with the box ticked. The box shows only when **Offer invoice autopay** is on in [Administrative > Payments](/admin?tab=payments).

Togavsu keeps the words the client agreed to and the time. It never keeps the card or bank number.

### When does autopay charge an invoice?
Sending an invoice schedules its autopay charge. Invoices sent before the client turned autopay on aren't scheduled.

- If the balance is at or under the client's limit, one charge is set for the due date, or for tomorrow if that date is today or past. The invoice page shows the date and amount.
- If the balance is over the limit, nothing is scheduled. The client, the lead attorney, and assigned staff are emailed.

If the balance changes before the date, the charge changes with it. If the invoice is paid, voided, or written off, the charge is canceled.

### What happens after an autopay charge is paid?
The money from an autopay charge is recorded as a trust deposit on the matter. It doesn't pay the invoice by itself. Open the invoice and use **Apply trust** in its Collections panel.

To have Togavsu do that step, an admin turns on **Apply autopay to the invoice** in [Administrative > Payments](/admin?tab=payments). It's off by default.

### An autopay charge failed
The invoice stays open. The client, the lead attorney, and assigned staff are emailed. Togavsu doesn't try the charge again, but LawPay or the payment module may retry it on its own.

Before you take another payment for that invoice, make sure the client won't pay twice. Check the charge with the processor. You can stop a retry by opening the autopay from Money > Payments > Invoice autopay and clicking **Turn off autopay**.

### Turn off a client's autopay
Staff can't turn autopay back on, so be sure first.

1. Open [Invoice autopay](/billing/autopay) and click the client's autopay.
2. Click **Turn off autopay**.

Every charge still scheduled for it is canceled. The client can also turn it off in the portal.

If the processor doesn't confirm a cancel, autopay stays on and the page says to try again in a few minutes. If the page says a charge needs checking, do that first and click **Mark as checked**. To use autopay again, the client makes a new deposit in the portal with the box ticked.

### An autopay charge says to check it
LawPay or the payment module didn't clearly answer when Togavsu asked it to schedule or cancel a charge. The invoice gets no new autopay charge until someone checks.

1. Find the charge in LawPay or the module's account. Cancel it there if it shouldn't run.
2. If money was collected and isn't on [Money > Payments](/billing/payments), record it.
3. Open the autopay from Money > Payments > Invoice autopay.
4. Choose whether the processor collected the charge or confirmed it won't run, and click **Mark as checked**.

If it was collected, autopay never charges that invoice again, and you apply the payment yourself. If it won't run, autopay schedules the invoice again. A wrong answer here can charge a client twice.

### A module's autopay charge doesn't match
Sometimes a payment module reports a charge with a different amount or date, one Togavsu had canceled, or one already recorded somewhere else. New money is recorded as a trust deposit on the matter and isn't applied to the invoice. The lead attorney is emailed.

Check the charge with the module. Then open the autopay from Money > Payments > Invoice autopay and click **Mark as checked**. If the wrong charge could still run, Togavsu first asks the module to cancel it. If the module doesn't confirm, the page says to try again later. If the module took money, autopay won't charge that invoice again; apply the deposit yourself.

### Autopay when a client leaves the matter
Autopay works only while the person who turned it on is a client on the matter. If you change their role or take them off, new invoices aren't scheduled.

If the processor collects a charge from them anyway, Togavsu records it once as a trust deposit in their name, doesn't apply it to an invoice, and emails the lead attorney. Decide whether the firm keeps the deposit or refunds it.

### What if we change payment processors?
An autopay stays with the processor it started on. If the client signed up with LawPay and the firm later picks a payment module, new invoices are still scheduled with LawPay. The same is true for one module and another.

If a payment module can't be reached, the autopay's page says so. Nothing new is scheduled, and autopay stays on while the module holds a charge, until the module is back.

If **Offer invoice autopay** is turned off, nothing new is scheduled, but charges already scheduled still run.

### Can an AI agent manage autopay?
Partly. An agent you've given access can read the invoice autopay list with `list_invoice_autopay` and turn one off with `stop_invoice_autopay`, which can't be undone. No agent or staff member can turn autopay on. Only the client can.

## Billing reports {#billing-report}
<!-- template: billing/report.html | path: /billing/reports/{report} | where: Money > Billing / Generate > Reports | roles: admin, attorney, staff, accountant | keywords: ar aging, accounts receivable, unbilled time, wip, time by user, productivity, billable hours report, payments received, revenue, income, write-offs, export csv | summary: Run reports on unpaid invoices, unbilled time, payments, and write-offs. -->
The Reports tab sits above every billing screen, such as [Money > Invoices](/billing/invoices). It has Unbilled time, Time by user, AR aging, Payments received, and Write-offs.

### Run or export a billing report
1. Open the Reports tab above any billing screen and pick a report.
2. For AR aging, pick an As of date. For the others, pick From and To dates.
3. Click **Run**.

The screen shows the first 50 rows. **Export CSV** downloads every row.

### What does each billing report show?
On the Reports tab:

- **Unbilled time**: billable time that isn't on an invoice yet.
- **Time by user**: hours and value for each person.
- **AR aging**: what clients owe on sent invoices.
- **Payments received**: completed payments, to operating and to trust.
- **Write-offs**: amounts taken off invoices, with the reasons.

### How does AR aging count unpaid invoices?
AR aging, on the Reports tab, sorts each unpaid balance by days past due: current, 1 to 30, 31 to 60, 61 to 90, and 91 or more. It counts what was owed on the As of date, so an invoice paid or written off after that date still shows as owed. Drafts, void invoices, and matters marked Zero fee are left out.

## Billing on the Administrative page {#billing-admin}
<!-- where: System > Administrative > Time and billing, Payments, and Migration import | roles: admin | keywords: billing settings, opening invoices, opening balances, balance forward, csv upload, commit after preview, starting invoice number, lawpay webhook, move from clio, mycase, import old invoices | summary: Where admins set billing rules and bring over open balances from an old system. -->
Only admins open the Administrative page. Three of its tabs hold the firm's billing setup:

- [Time and billing](/help/topics/admin-time_billing) sets the billing increment, the default hourly rate, expense markup, invoice numbers, payment terms, and late interest.
- [Payments](/help/topics/admin-payments) sets up LawPay or a payment module, plans, and autopay.
- [Migration import](/help/topics/admin-migration) brings over open balances from an old system, with Opening invoices or a CSV upload.

### Bring over one client's old balance
In [Administrative > Migration import](/admin?tab=migration), use **Opening invoices**. It makes a sent invoice with one Balance forward line. It doesn't email the client.

1. Set **Starting invoice number** on the Time and billing tab first. An old number at or above it is refused.
2. Pick the matter. Closed matters are listed too.
3. Fill in the old invoice number, invoice date, and amount due.
4. Add the due date, amount paid to date, message, old invoice file, contact email, or reference if you have them.
5. Click **Import opening invoice**.

A contact email must belong to a client on the matter. The client can see the old invoice's file in the portal.

### Import many old invoices from a CSV
In [Administrative > Migration import](/admin?tab=migration), use **CSV upload**. Each row is one opening invoice, with the columns the panel lists.

1. Set **Starting invoice number** on the Time and billing tab first.
2. Pick the file and click **Upload CSV**. This is a preview and writes nothing.
3. Fix any problems it lists.
4. Tick **Commit after preview** and upload the same file again.

The whole file goes in, or none of it does. A row whose reference was imported before is skipped. Check the preview well, because each invoice you import by mistake has to be voided by itself.

## Trust overview {#trust-ledger}
<!-- template: trust/ledger.html | path: /trust, /trust/ledger | where: Money > Trust > Trust Ledger | roles: admin, attorney, staff, accountant | keywords: iolta, retainer, client funds, escrow, deposit, withdrawal, transfer to operating, refund, adjustment, reversal, undo trust entry, overdraw, check number, post entry | summary: See every trust entry, post a new one, or reverse a wrong one. -->
The [trust ledger](/trust/ledger) lists every trust entry, newest first. **Older entries** shows earlier ones. No entry is ever edited or deleted. You fix a wrong one by reversing it.

The ledger is a record. Posting an entry moves no money at the bank and emails no client. Admins, attorneys, and staff can post and reverse. Accountants can only read.

The tabs above every trust page are Ledger, Balances, Replenishment, Flags, Reconciliation, Bank statements, and Trust notifications.

### Post a trust deposit or withdrawal
In the [trust ledger](/trust/ledger):

1. Open **New entry**.
2. Pick the account, matter, and type.
3. Type the amount and a description, and pick the method.
4. Set **Check or slip date**. It starts at today and can't be later than today.
5. Check everything, then click **Post entry**. You can't edit it afterward, only reverse it.

A withdrawal or refund by check needs the check number. A check deposit can have one too. The entry belongs to the matter's primary client. Post here only after the money has moved or is about to move at the bank.

### Which trust entry type do I use?
On the trust ledger's **New entry** form:

- **Deposit**: client money came in.
- **Withdrawal**: money was paid out for the client, such as a filing fee.
- **Transfer to operating**: earned money moves to the firm. To pay an invoice, use **Apply trust** on the invoice instead, so the invoice is credited too.
- **Refund**: unused money goes back to the client.
- **Adjustment**: a correction, as a credit or a debit.

### Fix a wrong trust entry
You can't edit or delete a trust entry. In the [trust ledger](/trust/ledger):

1. Find the entry, type a reason next to it, and click **Reverse**.
2. Post the correct entry with **New entry**.

A reversal cancels the whole entry and stays linked to it. An entry can be reversed once, and a reversal can't be reversed. Reversing a deposit is refused if the matter no longer has that much in trust.

An entry that belongs to a payment or a refund shows **Open payment** in place of Reverse. Reverse it on the payment's page, so billing and trust agree. A flat fee application and a LawPay deposit are reversed here.

### Why was my trust entry refused?
The trust ledger refuses an entry when:

- It would take more than the matter has in trust. The message says how much is available.
- A withdrawal or refund by check has no check number, or another method has one.
- The date is after today. Togavsu doesn't schedule trust entries.
- The trust account is inactive.
- The matter has no client.
- Your role can't post. Accountants can't.

One matter can never use another matter's money, even for the same client.

### Can I rearrange the trust and billing pages?
Yes. Click **Customize** on a trust, billing, payment plan, or autopay page, and use the buttons on each panel to move it or hide it. Each page keeps its own setups; the [Matter screen](/help/topics/practice-matter) topic covers how they work. Arranging a page never changes the ledger, its totals, or a match. If a panel this guide names is missing, someone may have hidden it.

## Trust Balances {#trust-balances}
<!-- template: trust/balances.html | path: /trust/balances | where: Money > Trust > Trust Balances | roles: admin, attorney, staff, accountant | keywords: client balance, matter balance, retainer left, how much in trust, iolta balance, client ledger, account, trust listing, download csv | summary: See how much each client has in trust on each matter. -->
[Trust Balances](/trust/balances) lists each client's balance on each matter, worked out from the trust ledger.

### How much does a client have in trust?
1. Open [Money > Trust > Trust Balances](/trust/balances).
2. Pick one trust account or All accounts, and click **Run**.
3. Find the client and matter. If the list is long, use **More balances**.

Click the matter to open its trust page and see each entry. **Download CSV** gets the same list as a file. A client with two matters has two balances, and money on one can't pay for the other.

## Trust flags {#trust-flags}
<!-- template: trust/flags.html | path: /trust/flags | where: Money > Trust > Trust Ledger > Flags | roles: admin, attorney, staff, accountant | keywords: trust alerts, below zero, negative balance, overdrawn, shortage, overdraft, resolve, warning, restored backup | summary: See trust balances that fell below zero and need someone to look. -->
A trust flag means a balance is below zero. Open [Flags](/trust/flags) from the tabs above any trust page, or from Trust alerts on Home. The links at the top show Open, Resolved, or All. Each row shows when it was raised, the matter, the scope, the balance, and the status.

### What raises a trust flag?
Togavsu refuses a new entry that would take a matter below zero, so flags on the Flags tab are rare. One is raised when records restored from a backup leave a matter, a client, or an account below zero.

The flag emails the admins and the lead attorney, and anyone in **Extra trust flag recipients** in [Administrative > Trust](/admin?tab=trust). Those emails can't be turned off. The flag stays open until someone resolves it.

## Trust flag {#trust-flag}
<!-- template: trust/flag.html | path: /trust/flags/{trust_flag_id} | where: Money > Trust > Trust Ledger > Flags > a flag | roles: admin, attorney, staff, accountant | keywords: resolve flag, close alert, negative trust balance, below zero, resolution note, shortage, overdrawn | summary: Look at one trust flag and resolve it with a note. -->
This page shows one trust flag and the entry that raised it. Open it from [Flags](/trust/flags) above any trust page.

### Resolve a trust flag
1. Open the flag from the Flags tab above any trust page.
2. Find out why the balance is below zero, and fix it with a new entry in the [trust ledger](/trust/ledger).
3. Type a **Resolution note** that says what happened.
4. Click **Resolve flag**.

Admins, attorneys, and staff can resolve a flag. Resolving doesn't change the ledger or the balance; it only records that someone dealt with it. A resolved flag can't be reopened.

## Matter trust {#trust-matter}
<!-- template: trust/matter.html | path: /trust/matters/{matter_id} | where: Matter screen > Trust > Open trust ledger | roles: admin, attorney, staff, accountant | keywords: evergreen, minimum balance, retainer, flat fee, matter ledger, client ledger, trust statement, deposit to a matter, refund unused retainer, close out trust | summary: See and work with the trust money on one matter. -->
A matter's trust page shows the client, the balance, the evergreen minimum, and that matter's trust entries. On a flat-fee matter it also shows the fee and its status. Open it from the Trust tab of the matter with **Open trust ledger**.

Admins, attorneys, and staff can post here. Accountants can only read. The matter needs a primary client before you can post. Add one on the matter, or tick **Primary** on a client who's already there.

### Post a deposit, withdrawal, or refund on one matter
On the matter's trust page, use **Post to this matter**.

1. Pick the account and the type: deposit, withdrawal, transfer to operating, or refund.
2. Type the amount and a description, and pick the method.
3. For a withdrawal or refund by check, type the check number.
4. Click **Post entry**.

This records the entry. It moves no money at the bank and emails no client. You can't edit it afterward, only reverse it. An entry for more than the matter holds is refused. For an adjustment, use the [trust ledger](/trust/ledger).

### Apply a flat fee from the matter's trust page
When the flat fee reads Ready to apply, the matter's trust page shows an Apply flat fee panel.

1. Check the amount to move. It starts at the fee. This page only checks that the client has the money, so a wrong amount isn't caught.
2. Leave **Trust account** as it is, or pick one. If more than one account holds funds, you have to pick.
3. Click **Apply flat fee**.

The money is recorded as moved from trust to operating. If the fee is on a sent invoice, that invoice is credited. If not, it's credited when you send one. Move the money at the bank yourself. To undo it, reverse the entry in the [trust ledger](/trust/ledger).

### Set an evergreen minimum
An evergreen minimum is the lowest trust balance a matter should hold. On the matter's trust page, type the amount under **Evergreen minimum**, or 0 for none, and click **Save minimum**.

When a withdrawal or transfer takes the balance below it, Togavsu opens a request on [Trust Replenishment](/trust/replenishment) for the difference and tells the lead attorney. The client isn't emailed. A matter that doesn't set its own uses **Default evergreen minimum** in [Administrative > Trust](/admin?tab=trust). Type 0 to turn it off for one matter.

### Get a client's trust statement for one matter
On the matter's trust page, the Ledger panel lists every trust entry on that matter. Click **Download CSV** to get a copy. Each row has the date, type, method, description, amount, running balance, and check number.

### Give back unused trust money
On the matter's trust page, check the balance first. Leave enough for any invoice still owed.

1. Send the client the money by check or transfer.
2. Under **Post to this matter**, pick refund, type the amount, and add the check number if you paid by check.
3. Click **Post entry**.

If you refund a whole LawPay deposit in the LawPay console, reverse that deposit in the [trust ledger](/trust/ledger) instead. A matter with trust money left shows a warning when you close it.

## Trust Replenishment {#trust-replenishment}
<!-- template: trust/replenishment.html | path: /trust/replenishment | where: Money > Trust > Trust Replenishment | roles: admin, attorney, staff, accountant | keywords: evergreen, retainer request, low retainer, top up, ask for more money, trust request, minimum balance, satisfy, cancel | summary: Track requests for clients to add money to trust. -->
A replenishment request says a client should add money to trust. [Trust Replenishment](/trust/replenishment) lists the date requested, matter, client, amount, minimum, message, and status. Use **Active** or **All** at the top.

### Where do replenishment requests come from?
Requests on Trust Replenishment come from two places:

- Togavsu opens one when a withdrawal or transfer takes a matter below its evergreen minimum. It asks for the difference. A matter has one of these at a time.
- You open one from an invoice, with **Request replenishment** in its Collections panel.

### Does the client get told about a replenishment request?
Not by email. Togavsu tells the lead attorney with a notice under the bell, and the request shows on Trust Replenishment. When the client opens the deposit page in the client portal, the amount is filled in from the request. Call or write to the client to ask for the money.

### Close a replenishment request
On Trust Replenishment, click **Satisfied** when the money came in, or **Cancel** if you no longer need it. Admins, attorneys, and staff can do this. A closed request can't be reopened.

Some close on their own. An evergreen request closes when the balance is back to the minimum. Any request closes when the client pays it in the portal. One you opened from an invoice stays active if the client pays by check, so close it yourself.

## Trust reconciliation {#trust-reconciliation}
<!-- template: trust/reconciliation.html | path: /trust/reconciliation | where: Money > Trust > Trust Ledger > Reconciliation | roles: admin, attorney, staff, accountant | keywords: reconcile, monthly, statement balance, three-way, iolta audit, difference, bar audit, history, signed, draft, reminder | summary: Compare a statement balance to the ledger and see past reconciliations. -->
[Reconciliation](/trust/reconciliation) compares a bank statement balance to the trust ledger and lists every past reconciliation. Open it from the tabs above any trust page.

### How do I reconcile the trust account each month?
1. Open [Bank statements](/trust/bank) from the tabs above any trust page, and import the month's statement.
2. Open **Bank lines and matching** and match every bank line to a ledger entry.
3. Open **Worksheet**, check that the account is balanced, and click **Sign off**.

If you only want a quick check of the totals, use **Reconcile a statement** on the Reconciliation tab. That doesn't match or sign anything.

### Check a statement balance quickly
On the Reconciliation tab, use **Reconcile a statement**.

1. Pick the account.
2. Type the statement date and the statement balance.
3. Click **Reconcile**.

Togavsu saves a draft and shows the difference between the statement and the ledger. It counts every entry through the end of that date. A difference here can be normal, because checks may not have cleared yet. The worksheet sorts that out. Accountants can't run it.

### Find a past reconciliation
On the Reconciliation tab, the History panel lists each one with its statement date, account, statement balance, ledger total, client balances, differences, and sign-off. Pick an account and click **Run** to narrow it. **Download CSV** gets the list. Click the **Sign-off** column to open one, with its report if it was signed.

### Reminders to reconcile trust
From the **Reconciliation reminder day** on, the 5th by default, admins get a notice under the bell for each trust account whose last month isn't signed off. There's one notice per account per month. Signing off last month stops it. An admin changes the day in [Administrative > Trust](/admin?tab=trust).

## Bank statements {#trust-bank}
<!-- template: trust/bank.html, trust/banklines.html, trust/bankimport.html | path: /trust/bank, /trust/bank/{trust_account_id}, /trust/bank/{trust_account_id}/import | where: Money > Trust > Trust Ledger > Bank statements | roles: admin, attorney, staff, accountant | keywords: add trust account, edit trust account, last four, iolta, inactive, ofx, qfx, qbo, csv, import, match, unmatch, bank line, card deposit, ach, unmatched | summary: Add trust accounts, import bank statements, and match bank lines to ledger entries. -->
[Bank statements](/trust/bank) lists each trust account with its last import, its unmatched bank lines, and links to **Bank lines and matching** and **Worksheet**. Open it from the tabs above any trust page.

Admins, attorneys, staff, and accountants can import statements and match lines. Only admins add or change trust accounts.

### Add or change a trust account
Only admins can do this, on the Bank statements tab.

1. Click **Add a trust account**.
2. Enter the bank, the account name, and the last four digits. Togavsu never stores the full number.
3. Leave **IOLTA** ticked if it is one.
4. Click **Add account**.

To change one, open its edit form under the list and click **Save account**. Untick **Active** to take an account off the posting forms. An account that still holds money can't be made inactive, and accounts can't be deleted.

### Import a bank statement
On the Bank statements tab, find the account.

1. Pick the statement file. OFX, QFX, QBO, and CSV files work.
2. Click **Import**.
3. The first time you import a CSV for an account, say which column holds the date, amount, and description. Togavsu remembers your choices.
4. If the file holds several statements, pick one.

Lines Togavsu already has are skipped, so importing the same file twice adds nothing. Importing never changes the ledger. Be sure you picked the right account and file, because there's no button to undo an import.

### Why won't my bank statement import?
On the Bank statements tab, an import is refused when:

- The account number in the file doesn't end in this account's last four digits. Check that you picked the right account.
- The file is empty, too large, or not OFX, QFX, QBO, or CSV.
- The file corrects lines from an earlier statement. Ask the bank for one without corrections.
- A CSV's columns don't match what you picked, such as the date format.

If your bank offers OFX or QFX, use that. It needs no column setup.

### Which bank lines match by themselves?
After each import, Togavsu matches a bank line when exactly one ledger entry has the same amount and direction, close enough in date. If both have a check number, the numbers have to agree. When more than one entry could fit, the line waits for you.

**Days apart for automatic matches** in [Administrative > Trust](/admin?tab=trust) sets how close the dates must be. It starts at 5. You can undo any match on the account's Bank lines and matching page.

### Match bank lines to ledger entries
Open **Bank lines and matching** from the Bank statements tab.

- **Suggested matches** often holds card and ACH deposits that reached the bank as one total. Click **Accept match** to take one.
- **Unmatched bank lines** shows each entry that could fit. Click **Match** next to the right one.
- **Match by hand**: tick the bank lines and ledger entries that go together, then click **Match**. The totals must be the same. You can also tick an entry and its reversal, with no bank line.

Click **Unmatch** to undo a match. Matching never changes a ledger entry. In a signed period, lines show **Signed** and can't be changed.

### A bank line has no ledger entry
The bank shows money that nobody recorded. Open **Bank lines and matching** from the Bank statements tab.

1. Click **Create ledger entry** on the bank line. The trust ledger's form opens, filled in from the line.
2. Pick the matter and fix the description.
3. Click **Post entry**. Togavsu matches it to the line.

Accountants can't post it, so ask an attorney or staff member. If you don't know whose money it is, find out before you post, because a posted entry can only be reversed. If the entry is already in the ledger, match it instead.

## Reconciliation worksheet {#trust-bank-worksheet}
<!-- template: trust/worksheet.html | path: /trust/bank/{trust_account_id}/worksheet | where: Money > Trust > Trust Ledger > Bank statements > Worksheet | roles: admin, attorney, staff, accountant | keywords: three-way reconciliation, outstanding checks, uncleared checks, deposits in transit, adjusted bank balance, not balanced, out of balance, client balances, difference | summary: Compare the bank, the ledger, and client balances on one date. -->
The worksheet compares three numbers on one date: the bank balance, the trust ledger, and the sum of client balances. Open [Bank statements](/trust/bank) from the tabs above any trust page and click **Worksheet** for the account.

### Run a three-way trust reconciliation
On the account's worksheet:

1. Set the statement end date.
2. Type the statement balance, or leave it blank to use the imported one.
3. Click **Show worksheet**.

The adjusted bank balance is the statement balance, plus deposits in transit, minus outstanding checks and withdrawals. It should equal the ledger balance and the total of client balances. The worksheet lists each item, so you can see what makes up the difference. Looking at it changes nothing until someone signs off.

### The trust worksheet says Not balanced or Not ready to sign
**Balanced** means the adjusted bank balance, the ledger, and the client balances all agree, and every imported bank line in the period is matched.

If the worksheet says **Not ready to sign**, some imported bank lines have no ledger entry. Match them, or create the entries, under Bank lines and matching.

If it says **Not balanced**, look for:

- A wrong statement date or balance.
- A deposit or check that's in the ledger twice, or was never recorded.
- An entry with a wrong amount or on the wrong trust account.
- A payment that was reversed at the bank but not in the ledger.

Fix a wrong ledger entry by reversing it in the [trust ledger](/trust/ledger) and posting the right one.

## Sign off a reconciliation {#trust-signoff}
<!-- template: trust/signoff.html, trust/worksheet.html | path: /trust/reconciliations/{reconciliation_id}, /trust/bank/{trust_account_id}/worksheet | where: Money > Trust > Trust Ledger > Bank statements > Worksheet > Sign off | roles: admin, attorney, staff, accountant | keywords: signed, approve reconciliation, reopen, report, pdf, csv, bar audit, trust audit, explanation, version, review required, lock period | summary: Sign a trust reconciliation, get its report, or reopen it. -->
Signing off a reconciliation keeps a copy of every figure and match for the period and saves a PDF report. After that, matches in the period can't change.

Attorneys, staff, and admins can sign by default. An admin changes that with **Who can sign reconciliations** in [Administrative > Trust](/admin?tab=trust), and can add accountants there. Only an admin can reopen a signed one.

### Sign off a trust reconciliation
1. Open [Bank statements](/trust/bank) from the tabs above any trust page and click **Worksheet**.
2. Set the date and click **Show worksheet**.
3. If it doesn't balance, write why in the box. The explanation prints on the report.
4. Click **Sign off** at the bottom.

You can't sign while an imported bank line in the period is unmatched. If **Allow signing when it doesn't balance** is off, you can't sign until it balances.

### Get the trust reconciliation report
Each signed reconciliation has its own page. Open it from the **Sign-off** column in the History panel on [Reconciliation](/trust/reconciliation). It shows who signed and when. **Download the report (PDF)** gets the report, and each section has a CSV link. Keep these for a trust audit. Earlier signed versions stay on the page too.

### Reopen a signed reconciliation
Only an admin can do this. Open the reconciliation from the Sign-off column on the [Reconciliation](/trust/reconciliation) tab, write a reason, and click **Reopen**.

If later ones for that account are signed, reopen those first. The signed version and its report stay. Matches in the period can change again until someone signs the new version.

### A signed reconciliation says Review required
Something in the trust ledger changed for a period that was already signed, such as an entry posted with an earlier date. The signed report doesn't change. Find the new entry in the [trust ledger](/trust/ledger). Then an admin reopens the reconciliation from its page, and someone checks the worksheet and signs again.

## Trust notifications {#trust-notifications}
<!-- template: trust/notifications.html | path: /trust/notifications | where: Money > Trust > Trust Ledger > Trust notifications | roles: admin, attorney, staff, accountant | keywords: alerts, notices, unread, mark read, bell, messages, clear notifications, trust alerts, replenishment notice | summary: Read your notices and clear the unread count. -->
[Trust notifications](/trust/notifications) lists your notices with the date and kind. Open it from the tabs above any trust page. You see only your own. The bell in the header opens your full list.

### Clear my trust notices
On the Trust notifications tab, click a notice to open its item and mark it read. **Mark all read** marks every one and clears the count on the bell in the header. Marking a notice read doesn't resolve a trust flag or close a replenishment request.
