package trust

import (
	"context"
	"database/sql"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// RecordExists reports whether the trust record an event names is still stored, whoever
// reads it: kind is entry, replenishment, flag, reconciliation or account. The matter
// timeline uses it to tell a deleted record from one its reader can't open. A kind it
// doesn't know reads as present.
func (s *Service) RecordExists(ctx context.Context, kind string, id domain.ID) (bool, error) {
	var err error
	switch kind {
	case "entry":
		_, err = s.entry(ctx, id)
	case "replenishment":
		_, err = s.replenishment(ctx, id)
	case "flag":
		_, err = s.flag(ctx, id)
	case "reconciliation":
		_, err = s.reconciliation(ctx, id)
	case "account":
		_, err = s.account(ctx, id)
	default:
		return true, nil
	}
	if err == nil {
		return true, nil
	}
	if apiCode(err) == "not_found" {
		return false, nil
	}
	return false, err
}

// MatchEventReadable is the read a trust.matched or trust.unmatched event follows: the
// match group's account, seen whole as the bank reconciliation pages see it (walls on
// every matter with money in the account). A group's rows stay after an unmatch.
func (s *Service) MatchEventReadable(ctx context.Context, who domain.Principal, group domain.ID) error {
	account, err := s.matchAccount(ctx, group)
	if err != nil {
		return err
	}
	return s.reconRead(ctx, who, account)
}

// ImportEventReadable is the read a trust.statement_imported event follows: the import's
// account, seen whole as the bank reconciliation pages see it.
func (s *Service) ImportEventReadable(ctx context.Context, who domain.Principal, imp domain.ID) error {
	var account string
	err := s.q(ctx).QueryRowContext(ctx, `SELECT trust_account_id FROM bank_statement_imports WHERE id = $1`, string(imp)).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.NotFound("bank_statement_import")
	}
	if err != nil {
		return err
	}
	return s.reconRead(ctx, who, domain.ID(account))
}

// reconRead applies readBook's access checks without loading the book.
func (s *Service) reconRead(ctx context.Context, who domain.Principal, account domain.ID) error {
	if err := s.allow(ctx, who, domain.ResTrust, domain.ActionRead, ""); err != nil {
		return err
	}
	if clientOnly(who) {
		return domain.Forbidden("role does not allow this trust operation")
	}
	_, err := s.reconAccount(ctx, who, account)
	return err
}
