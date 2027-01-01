package billing

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// LawPayCheck is what LawPay answered about the saved settings. OK means it took the secret
// key and lists the operating account as one that isn't a trust account.
type LawPayCheck struct {
	OK                   bool   `json:"ok"`
	SecretKeyAccepted    bool   `json:"secret_key_accepted"`
	OperatingAccountName string `json:"operating_account_name"`
	Message              string `json:"message"`
}

// CheckLawPay reads the firm's accounts from LawPay and compares them with the Payments
// tab. It changes nothing and charges nothing. LawPay has no such read for the public key.
func (s *Service) CheckLawPay(ctx context.Context, p domain.Principal) (LawPayCheck, error) {
	if !p.HasRole(domain.RoleAdmin) {
		return LawPayCheck{}, domain.Forbidden("only an admin can check the LawPay settings")
	}
	if err := viewerless(p); err != nil {
		return LawPayCheck{}, err
	}
	st, err := s.lawPaySettings(ctx)
	if st.secret == "" && err != nil {
		return LawPayCheck{}, domain.Conflict("Save the LawPay secret key first.")
	}
	reader, ok := s.gateway(st).(adapters.AccountReader)
	if !ok {
		return LawPayCheck{}, domain.Conflict("The LawPay settings can't be checked here.")
	}
	accounts, err := reader.Accounts(ctx)
	if err != nil {
		log.Printf("lawpay check: %v", err)
		var refused *adapters.LawPayError
		if errors.As(err, &refused) && (refused.HTTPStatus == http.StatusUnauthorized || refused.HTTPStatus == http.StatusForbidden) {
			return LawPayCheck{Message: "LawPay refused the secret key. Copy it from LawPay again, save it, then check again."}, nil
		}
		return LawPayCheck{Message: "LawPay didn't give an answer Togavsu could use, so nothing is confirmed. Check again in a few minutes."}, nil
	}
	out := LawPayCheck{SecretKeyAccepted: true}
	say := func(text string) (LawPayCheck, error) {
		out.Message = "LawPay accepted the secret key. " + text
		return out, nil
	}
	lists := "LawPay lists no accounts that say whether they're trust accounts."
	if len(accounts) > 0 {
		names := make([]string, len(accounts))
		for i, a := range accounts {
			names[i] = accountName(a)
			if a.Trust {
				names[i] += " (trust)"
			}
		}
		lists = "LawPay lists " + strings.Join(names, ", ") + "."
	}
	if st.operating == "" {
		return say("LawPay operating account isn't saved yet. " + lists)
	}
	operating, found := findAccount(accounts, st.operating)
	if !found {
		return say("It doesn't list the account under LawPay operating account. " + lists)
	}
	out.OperatingAccountName = operating.Name
	if operating.Trust {
		return say(fmt.Sprintf("But %s, under LawPay operating account, is a trust account there. Togavsu won't charge a fee to it.", accountName(operating)))
	}
	if st.trust != "" {
		held, found := findAccount(accounts, st.trust)
		if !found {
			return say("It doesn't list the account under LawPay trust account. " + lists)
		}
		if !held.Trust {
			return say(fmt.Sprintf("But %s, under LawPay trust account, isn't a trust account there.", accountName(held)))
		}
	}
	out.OK = true
	return say(fmt.Sprintf("The operating account is %s, and LawPay says it isn't a trust account. Nothing was charged. This can't test the public key; the first card form does.", accountName(operating)))
}

func findAccount(accounts []adapters.Account, id string) (adapters.Account, bool) {
	for _, a := range accounts {
		if a.ID == id {
			return a, true
		}
	}
	return adapters.Account{}, false
}

func accountName(a adapters.Account) string {
	if name := strings.Join(strings.Fields(a.Name), " "); name != "" {
		return `"` + name + `"`
	}
	return "an account with no name"
}
