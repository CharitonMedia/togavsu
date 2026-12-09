# Admins control consultation fees (Dec 8, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Admins set the standard and emergency consultation fee amounts and turn charging at intake on or off. Defaults stay as the approved core PRD says: $175 for a standard consultation, $500 for an emergency consultation, with charging on. Both fees use whole dollars, at least $1. Validation refuses a blank or zero fee with a plain message; to stop charging, the admin turns the switch off. When charging is off, consultation charges are refused with consult_fee_off and a plain message; staff can still record manual payments at the amount they enter. The intake module reads the fees from core and uses core's card window and receipt attach.

These are the implementation decisions for PR 159 under the instruction below. The quote does not specify amounts or a switch default; those preserve the approved PRD defaults. The card window and receipt attach are how the implementation uses core payments. Only firm staff (admin, attorney or staff) may mark a payment pro bono; a client cannot use that flag to bypass the server fee. Configured fees set the amount for consultation charges through core LawPay and for consultation processor payments when they start. Other payments, including deposits, are unchanged. Manual and bulk entries keep entered amounts, and processor completion keeps its authorized amount.

## Record

- Dec 8, 2026, 2:35 PM CT, Patrick: "We need to have the intake module reviewed. It doesn't seem to work. Please have the reviewing agents compare it to my exisiting intake. And give the admin an ability to charge and set fees for consultations."
