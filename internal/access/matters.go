package access

import (
	"context"
	"errors"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// Reader loads whether a client user is a party on the matter.
// Days and Matters apply the client access window (CORE-11): a closed matter stays
// readable for Days() calendar days after closed_on; reopening restores access.
type Reader struct {
	Parties repository.MatterParties
	Users   repository.Users
	Matters repository.Matters
	// Days returns client_access.days_after_close. Nil uses domain.ClientAccessDaysAfterClose.
	Days func(ctx context.Context) int
	Now  func() time.Time
}

// View implements domain.MatterReader. Every firm user reaches every matter; only the
// client scope is resolved here. A matter that isn't there is not_found, the same answer
// as a missing record.
func (r Reader) View(ctx context.Context, p domain.Principal, matterID domain.ID) (domain.MatterView, error) {
	if r.Matters != nil {
		if _, err := r.Matters.Get(ctx, matterID); err != nil {
			if errors.Is(err, repository.ErrNotFound) {
				return domain.MatterView{}, domain.NotFound("matter")
			}
			return domain.MatterView{}, err
		}
	}
	client, err := r.clientMatter(ctx, p, matterID)
	if err != nil {
		return domain.MatterView{}, err
	}
	return domain.MatterView{ClientMatter: client}, nil
}

func (r Reader) clientMatter(ctx context.Context, p domain.Principal, matterID domain.ID) (bool, error) {
	if r.Users == nil || r.Parties == nil || p.UserID.IsZero() || !p.HasRole(domain.RoleClient) {
		return false, nil
	}
	user, err := r.Users.Get(ctx, p.UserID)
	if err != nil {
		return false, err
	}
	if user.ContactID.IsZero() {
		return false, nil
	}
	parties, err := r.Parties.List(ctx, repository.Filter{MatterID: matterID})
	if err != nil {
		return false, err
	}
	matched := false
	for _, party := range parties.Items {
		if party.MatterID == matterID && party.ContactID == user.ContactID && party.Role == "client" {
			matched = true
			break
		}
	}
	if !matched {
		return false, nil
	}
	return r.accessWindowOpen(ctx, matterID)
}

func (r Reader) accessWindowOpen(ctx context.Context, matterID domain.ID) (bool, error) {
	if r.Matters == nil {
		return true, nil
	}
	matter, err := r.Matters.Get(ctx, matterID)
	if err != nil {
		return false, err
	}
	days := domain.ClientAccessDaysAfterClose
	if r.Days != nil {
		days = r.Days(ctx)
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	return domain.ClientAccessActive(matter.Status, matter.ClosedOn, days, now().UTC()), nil
}
