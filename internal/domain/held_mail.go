package domain

// HeldMailPrefix starts the last_error of system mail the email module may already
// have taken (CORE-05). While a mail carries it, its body and recipients stay as they
// were on the try that left it held: the module dedupes on the Idempotency-Key, and a
// changed body would make a resend look like a new request.
const HeldMailPrefix = "held: the email module may already have this mail"
