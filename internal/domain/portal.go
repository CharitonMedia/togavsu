package domain

import "net/url"

// Client portal addresses (CORE-42). The core's own mail and every module that sends a
// client a link use these paths, so a link means the same page wherever it comes from.
// Each page needs the client to sign in; no address signs anyone in.

// PortalInvoicePath is the client portal page for one invoice.
func PortalInvoicePath(invoice ID) string {
	return "/portal/client-portal/invoices?invoice_id=" + url.QueryEscape(string(invoice))
}

// PortalPlanPath is the core page where a client reviews and authorizes a payment plan.
func PortalPlanPath(plan ID) string { return "/portal/plans/" + url.PathEscape(string(plan)) }

// PortalPlanMethodPath is the core page where a client changes a plan's card or bank account.
func PortalPlanMethodPath(plan ID) string { return PortalPlanPath(plan) + "/method" }

// PortalSignaturePath is the core page that opens signing for one signature request. It
// checks that the signed-in client is a signer on that request before it opens anything.
func PortalSignaturePath(request ID) string {
	return "/portal/signatures/" + url.PathEscape(string(request))
}

// PortalURL is path on the firm's public host, or "" when no host is set.
func PortalURL(host, path string) string {
	if host == "" {
		return ""
	}
	return "https://" + host + path
}
