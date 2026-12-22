package billing

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// sendMissedChargeEmail attempts one system-mail delivery after a charged payment
// could not be recorded. Failure remains diagnostic; there is no retry or queue.
func (s *Service) sendMissedChargeEmail(ctx context.Context, contact, matter domain.ID, amount domain.Cents, account, transaction string) {
	if err := s.missedChargeEmail(ctx, contact, matter, amount, account, transaction); err != nil {
		log.Printf("LawPay missed-charge email for transaction %s failed: %v", transaction, err)
	}
}

func (s *Service) missedChargeEmail(ctx context.Context, contact, matter domain.ID, amount domain.Cents, account, transaction string) error {
	return s.missedChargeEmailReference(ctx, contact, matter, "", amount, account, transaction)
}

// missedChargeEmailReference sends the missed-charge email to the admins, the matter's
// responsible attorney, assigned active staff and extra addresses, each with client, matter, amount and
// transaction.
func (s *Service) missedChargeEmailReference(ctx context.Context, contact, matter domain.ID, reference string, amount domain.Cents, account, transaction string) error {
	if s.d.Mail == nil || s.lawpay.Users == nil {
		return domain.Conflict("system mail or recipients unavailable")
	}
	clientName := "Intake " + reference
	if !contact.IsZero() {
		client, err := s.d.Practice.Contact(ctx, contact)
		if err != nil {
			return err
		}
		clientName = client.FullName + " (" + string(contact) + ")"
	}
	var m domain.Matter
	if !matter.IsZero() {
		var err error
		m, err = s.d.Practice.Matter(ctx, matter)
		if err != nil {
			return err
		}
	}
	users, err := s.lawpay.Users(ctx)
	if err != nil {
		return err
	}
	var to []string
	seen := map[string]bool{}
	add := func(addr string) {
		addr = strings.TrimSpace(addr)
		key := strings.ToLower(addr)
		if addr != "" && !seen[key] {
			seen[key] = true
			to = append(to, addr)
		}
	}
	for _, u := range users {
		roles, err := domain.ParseRoles(u.Roles)
		if err != nil || !activeBillingStaff(u, roles) {
			continue
		}
		if (domain.Principal{Roles: roles}).HasRole(domain.RoleAdmin) || u.ID == m.ResponsibleAttorneyID || s.assignedStaffGets(m, u.ID, roles, u.Active) {
			add(u.Email)
		}
	}
	extra := s.missedChargeExtraRecipients(ctx, to)
	if len(to) == 0 && len(extra) == 0 {
		return domain.Conflict("missed-charge recipients unavailable")
	}
	subject, description := "LawPay charge could not be recorded", "LawPay approved this charge, but Togavsu or a module could not record it, and nothing retries it. Before you record anything by hand, compare the transaction in the LawPay console with this client's payments in Togavsu, so the money isn't entered twice."
	if strings.Contains(account, "No-Go refund") {
		subject, description = "LawPay No-Go refund could not be recorded", "LawPay issued this No-Go refund, but Togavsu could not record its reversal. Togavsu still shows the payment as completed. Don't refund it again in LawPay."
	}
	// A charge taken before a matter exists has no matter line.
	matterLine := ""
	if !matter.IsZero() {
		matterLine = fmt.Sprintf("Matter: %s, %s (%s)\n", m.Number, m.Name, matter)
	} else if reference != "" {
		matterLine = "Intake reference: " + reference + "\n"
	}
	return s.sendChargeAlert(ctx, to, extra, Message{Subject: subject, Text: fmt.Sprintf("%s\n\nClient: %s\n%sAmount: $%.2f USD (%d cents)\nAccount: %s\nLawPay transaction id: %s\nTime: %s\n", description, clientName, matterLine, float64(amount)/100, amount, account, transaction, s.now().UTC().Format(time.RFC3339))})
}

func (s *Service) missedChargeExtraRecipients(ctx context.Context, required []string) []string {
	seen := make(map[string]bool, len(required))
	for _, addr := range required {
		seen[strings.ToLower(addr)] = true
	}
	var extra []string
	for _, addr := range strings.FieldsFunc(s.setting(ctx, "lawpay.missed_charge_email_extra"), func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t' }) {
		key := strings.ToLower(addr)
		if !seen[key] {
			seen[key] = true
			extra = append(extra, addr)
		}
	}
	return extra
}

// sendChargeAlert isolates required recipients from an SMTP rejection of an extra address.
func (s *Service) sendChargeAlert(ctx context.Context, required, extra []string, msg Message) error {
	if s.d.Mail == nil || len(required) == 0 && len(extra) == 0 {
		return domain.Conflict("system mail or recipients unavailable")
	}
	var err error
	if len(required) > 0 {
		msg.To = required
		err = s.d.Mail.Send(ctx, msg)
	}
	if len(extra) > 0 {
		msg.To = extra
		err = errors.Join(err, s.d.Mail.Send(ctx, msg))
	}
	return err
}

func activeBillingStaff(u domain.User, roles []domain.Role) bool {
	p := domain.Principal{Roles: roles}
	return u.Active && (p.HasRole(domain.RoleAdmin) || p.HasRole(domain.RoleAttorney) || p.HasRole(domain.RoleStaff))
}
