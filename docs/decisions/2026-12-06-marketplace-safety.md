# Marketplace safety (Dec 6, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Marketplace safety is automated. No person reviews or authorizes submissions, and the operator does not review, test or vouch for modules. An automated scan gates new versions and periodically rescans listed versions; passing is not a warranty. Core PRD sections 9 and 10 record the permissions, author requirements and marketplace behavior.

## Record

- Dec 6, 2026, 9:34 AM CT, Patrick: "I don't want to get into reviewing and having to authorize", while harmful modules such as spyware must still be excluded.
- Dec 6, 2026, 9:40 AM CT, Patrick approved building the five safety items: "Let's build 1-5." (automated scan gate with periodic rescans; declared network access shown at install and enforced by the core; author email verification plus a fee; signed packages verified; report button with fast takedown, bans for confirmed malware, operator emailed only on flags and reports).
- Dec 6, 2026, 9:41 AM CT, Patrick: "$20 for the fee." Built as a one-time author registration fee; the amount is a setting, and the period setting accepts only once, so the fee never renews. This supersedes the Nov 17, 2026 note that the marketplace has no Stripe, SMTP or fee setting.
- Dec 6, 2026, 6:54 PM CT, Patrick answered "yes" to these five details, put to him as written here: (1) modules signed before the network rule list no internet addresses, so a manifest without the network field counts as `*` and can still reach any public address, keeping them working; (2) the fee is $20 once per author and never renews; (3) existing authors count as email verified; (4) repeated failed author logins lock the account; (5) confirmed malware bans the author, pulls all their listings and revokes their keys and sessions.

Dec 6, 2026, 7:57 PM CT, network access for mail: the first rule refused all private addresses, which would have broken a firm's own IMAP and SMTP server. Patrick asked "why not just give them the addresses they need?" and answered "Yes" to building it that way: the modules Togavsu ships each list the fixed addresses they call, and the email module gets a mail server entry that reaches only the server the admin types into its settings, on mail ports, LAN included. The rule for a manifest without the network field is unchanged.

Dec 6, 2026, 8:43 PM CT, self-hosted servers: asked about the LawPay and DocuSeal module, whose DocuSeal address the firm enters, Patrick said "that needs to be fixed because is self-hosted" and "lawpay is a foundation module. It will ship." So the setting-bound entry also works on port 443 for an address the admin types in, LAN included, and the network rule must not break the LawPay and DocuSeal module.

Dec 6, 2026, 8:53 PM CT, malware rule: Patrick wrote "Malware: one scanner hit pulls the module and if verified bans the author automatically, no human check. You can lift a ban; the author's modules stay pulled if verified." Verification is automatic: the marketplace rescans the version after the scanner's next malware database update; the same malware again verifies it, and a clean rescan restores the module.

Dec 7, 2026, 1:09 AM CT, fee records: asked whether the $20 fee record may also keep which author paid, test or live mode, the record's own id and its date, besides the Stripe ids, amount, currency and status, Patrick answered "yes". None of these is card, key or secret data; the author link ties a payment to the author who made it. MKT-06 reads accordingly.
