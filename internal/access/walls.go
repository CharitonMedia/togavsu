package access

import (
	"context"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// Reader loads matter walls and whether a client user is a party on the matter.
// Days and Matters apply the client access window (CORE-11): a closed matter stays
// readable for Days() calendar days after closed_on; reopening restores access.
type Reader struct {
	Walls   repository.MatterWalls
	Parties repository.MatterParties
	Users   repository.Users
	Matters repository.Matters
	// Days returns client_access.days_after_close. Nil uses domain.ClientAccessDaysAfterClose.
	Days func(ctx context.Context) int
	Now  func() time.Time
}

// View implements domain.WallReader. A matter with any wall row is walled.
// An empty wall list is open to every role the policy allows. A wall always allows an
// admin (domain.PassesWalls), on the wall's list or not.
func (r Reader) View(ctx context.Context, p domain.Principal, matterID domain.ID) (domain.WallView, error) {
	if r.Walls == nil {
		return domain.WallView{}, domain.ErrWallReader
	}
	walls, err := r.Walls.List(ctx, repository.Filter{MatterID: matterID})
	if err != nil {
		return domain.WallView{}, err
	}
	view := domain.WallView{}
	for _, wall := range walls.Items {
		if wall.MatterID != matterID {
			continue
		}
		view.Walled = true
		if wall.UserID == p.UserID {
			view.Allows = true
		}
	}
	if view.Walled && domain.PassesWalls(p) {
		view.Allows = true
	}
	view.ClientMatter, err = r.clientMatter(ctx, p, matterID)
	if err != nil {
		return domain.WallView{}, err
	}
	return view, nil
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
