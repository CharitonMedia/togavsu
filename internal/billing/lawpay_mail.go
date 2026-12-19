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

// sendWalledMissedChargeEmail is sendMissedChargeEmail within the matter's wall. On a
// walled matter an admin or responsible attorney on the wall gets the client, matter,
// amount and transaction; everyone else, the extra addresses included, gets
// walledMissedText. A charge with no matter has no wall.
func (s *Service) sendWalledMissedChargeEmail(ctx context.Context, contact, matter domain.ID, amount domain.Cents, account, transaction string) {
	var inside func(domain.Principal) bool
	if !matter.IsZero() {
		walled := true
		if v, err := s.d.Walls.View(ctx, domain.Principal{}, matter); err == nil {
			walled = v.Walled
		}
		// Extra addresses have no authenticated user or roles.
		inside = func(user domain.Principal) bool {
			return !walled || domain.PassesWalls(user) || !user.UserID.IsZero() && s.autopayWallOK(ctx, user.UserID, matter)
		}
	}
	if err := s.missedChargeEmailTo(ctx, contact, matter, "", amount, account, transaction, inside); err != nil {
		log.Printf("LawPay missed-charge email for transaction %s failed: %v", transaction, err)
	}
}

// walledMissedText is the missed-charge email for a recipient outside a walled matter's
// wall: no matter, client, amount or transaction.
const walledMissedText = "LawPay approved a charge at %s that Togavsu could not record. The matter is walled, so this email doesn't name it. Ask someone on the matter's wall to compare the LawPay console with Togavsu before anything is recorded by hand."

func (s *Service) missedChargeEmail(ctx context.Context, contact, matter domain.ID, amount domain.Cents, account, transaction string) error {
	return s.missedChargeEmailReference(ctx, contact, matter, "", amount, account, transaction)
}

func (s *Service) missedChargeEmailReference(ctx context.Context, contact, matter domain.ID, reference string, amount domain.Cents, account, transaction string) error {
	return s.missedChargeEmailTo(ctx, contact, matter, reference, amount, account, transaction, nil)
}

// missedChargeEmailTo sends the missed-charge email. With inside set, an admin or
// responsible attorney gets the details only when inside(user) says so, and the extra
// addresses only when inside(domain.Principal{}) does; the rest get walledMissedText instead, which names no matter, client or transaction.
func (s *Service) missedChargeEmailTo(ctx context.Context, contact, matter domain.ID, reference string, amount domain.Cents, account, transaction string, inside func(domain.Principal) bool) error {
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
	var to, outside []string
	seen := map[string]bool{}
	add := func(addr string, in bool) {
		addr = strings.TrimSpace(addr)
		key := strings.ToLower(addr)
		if addr != "" && !seen[key] {
			seen[key] = true
			if in {
				to = append(to, addr)
			} else {
				outside = append(outside, addr)
			}
		}
	}
	for _, u := range users {
		roles, _ := domain.ParseRoles(u.Roles)
		if (domain.Principal{Roles: roles}).HasRole(domain.RoleAdmin) || u.ID == m.ResponsibleAttorneyID {
			add(u.Email, inside == nil || inside(domain.Principal{UserID: u.ID, Roles: roles}))
		} else if s.assignedStaffGets(ctx, m, u.ID, roles, u.Active) {
			add(u.Email, inside == nil || inside(domain.Principal{UserID: u.ID, Roles: roles}))
		}
	}
	for _, addr := range strings.FieldsFunc(s.setting(ctx, "lawpay.missed_charge_email_extra"), func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t' }) {
		add(addr, inside == nil || inside(domain.Principal{}))
	}
	if len(to) == 0 && len(outside) == 0 {
		return domain.Conflict("missed-charge recipients unavailable")
	}
	var outsideErr error
	if len(outside) > 0 {
		outsideErr = s.d.Mail.Send(ctx, Message{To: outside, Subject: "A LawPay charge needs attention", Text: fmt.Sprintf(walledMissedText, s.setting(ctx, "firm.name"))})
	}
	if len(to) == 0 {
		return outsideErr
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
	return errors.Join(outsideErr, s.d.Mail.Send(ctx, Message{To: to, Subject: subject, Text: fmt.Sprintf("%s\n\nClient: %s\n%sAmount: $%.2f USD (%d cents)\nAccount: %s\nLawPay transaction id: %s\nTime: %s\n", description, clientName, matterLine, float64(amount)/100, amount, account, transaction, s.now().UTC().Format(time.RFC3339))}))
}
