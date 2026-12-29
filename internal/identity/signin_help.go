package identity

import (
	"context"
	"errors"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// signInUnlocked is the sign_in outcome an admin's unlock records. failureLocked starts
// counting again after it, as it does after a sign-in, but it never reads as one.
const signInUnlocked = "unlocked"

// SignInState is what the admin's user page shows about one person's way in.
type SignInState struct {
	// LockedUntil is when the account unlocks by itself. Zero means it isn't locked.
	LockedUntil time.Time
	TwoFactor   bool
}

// SignInState reports whether userID is locked out and has two-factor on.
func (s *Service) SignInState(ctx context.Context, caller Caller, userID domain.ID) (SignInState, error) {
	if !caller.Principal.HasRole(domain.RoleAdmin) {
		return SignInState{}, domain.Forbidden("admin role is required")
	}
	until, err := s.lockedUntil(ctx, userID)
	if err != nil {
		return SignInState{}, err
	}
	on, err := s.TOTPConfirmed(ctx, userID)
	return SignInState{LockedUntil: until, TwoFactor: on}, err
}

// UnlockSignIn lifts a lockout before it ends by itself. The password, the second factor
// and the person's open sessions stay as they are.
func (s *Service) UnlockSignIn(ctx context.Context, caller Caller, confirm string, userID domain.ID, also func(context.Context, domain.User) error) error {
	return s.helpSignIn(ctx, caller, confirm, userID, func(ctx context.Context, user domain.User) error {
		if err := s.liftLock(ctx, caller.Principal, user, "user.unlocked"); err != nil {
			return err
		}
		return also(ctx, user)
	})
}

// GiveTemporaryPassword replaces the person's password with a random one, ends every
// session they have and lifts a lockout. The core holds them at a change-password page
// until they choose their own. The caller shows the returned password once; it is never
// audited, logged or mailed. Two-factor stays on.
func (s *Service) GiveTemporaryPassword(ctx context.Context, caller Caller, confirm string, userID domain.ID, also func(context.Context, domain.User) error) (string, error) {
	password, err := TemporaryPassword()
	if err != nil {
		return "", err
	}
	err = s.helpSignIn(ctx, caller, confirm, userID, func(ctx context.Context, user domain.User) error {
		if err := guardDemoButtonChange(ctx, s.users, user.ID); err != nil {
			return err
		}
		previous := ""
		if cred, err := s.passwords.GetByUser(ctx, user.ID); err == nil {
			previous = cred.Argon2Hash
		} else if !errors.Is(err, repository.ErrNotFound) {
			return err
		}
		hash, err := HashPassword(password)
		if err != nil {
			return err
		}
		if err := s.storePasswordAs(ctx, caller.Principal, user, hash, previous, "user.temporary_password"); err != nil {
			return err
		}
		old := boolText(user.MustChangePassword)
		if err := s.setMustChange(ctx, user, true); err != nil {
			return err
		}
		if err := s.record(ctx, caller.Principal, audit.Change{
			Entity: "user", EntityID: user.ID, Field: "must_change_password", Old: old, New: boolText(true), Reason: "user.temporary_password",
		}); err != nil {
			return err
		}
		if err := s.revokeOtherSessions(ctx, user.ID, "", caller.Principal); err != nil {
			return err
		}
		if err := s.liftLock(ctx, caller.Principal, user, "user.temporary_password"); err != nil {
			return err
		}
		return also(ctx, user)
	})
	if err != nil {
		return "", err
	}
	return password, nil
}

// RemoveTwoFactor turns two-factor off for someone who lost their authenticator and has
// no recovery code. The old secret is overwritten, unused recovery codes stop working,
// every session ends and a lockout is lifted. A role that requires two-factor makes them
// set it up again at their next sign-in.
func (s *Service) RemoveTwoFactor(ctx context.Context, caller Caller, confirm string, userID domain.ID, also func(context.Context, domain.User) error) error {
	return s.helpSignIn(ctx, caller, confirm, userID, func(ctx context.Context, user domain.User) error {
		if err := guardDemoTwoFactor(ctx, s.users, user.ID); err != nil {
			return err
		}
		row, err := s.totp.GetByUser(ctx, user.ID)
		if errors.Is(err, repository.ErrNotFound) || (err == nil && !row.Confirmed) {
			return domain.Conflict("two-factor isn't on for this user")
		}
		if err != nil {
			return err
		}
		// With passwordless sign-in on, the authenticator is all that proves who they are.
		if optional, err := s.PasswordOptional(ctx); err != nil {
			return err
		} else if optional {
			return domain.Conflict("Sign in without a password is on, so two-factor is this account's only proof. Turn that setting off on the Security tab first")
		}
		// The row keeps a secret nobody has seen, so a code from the lost authenticator
		// can't confirm it during a later enrollment.
		secret, err := newTOTPSecret()
		if err != nil {
			return err
		}
		var unused int64
		sealed, err := sealTOTP(s.key, secret, unused, false)
		if err != nil {
			return err
		}
		now := s.now().UTC()
		row.Ciphertext, row.Confirmed, row.UpdatedAt = sealed, false, now
		if err := s.totp.Update(ctx, row); err != nil {
			return err
		}
		if err := s.voidRecovery(ctx, user.ID, now); err != nil {
			return err
		}
		if err := s.record(ctx, caller.Principal, audit.Change{
			Entity: "user", EntityID: user.ID, Field: "two_factor", Old: "on", New: "off", Reason: "user.two_factor_removed",
		}); err != nil {
			return err
		}
		if err := s.revokeOtherSessions(ctx, user.ID, "", caller.Principal); err != nil {
			return err
		}
		if err := s.liftLock(ctx, caller.Principal, user, "user.two_factor_removed"); err != nil {
			return err
		}
		return also(ctx, user)
	})
}

// helpSignIn runs change on another person's account for an admin who is signed in on a
// browser and types their own password again. API tokens, modules and agents are refused:
// each of these steps opens somebody else's account. A wrong password counts toward the
// admin's own lockout. change runs in one transaction under the person's sign-in lock.
func (s *Service) helpSignIn(ctx context.Context, caller Caller, confirm string, userID domain.ID, change func(context.Context, domain.User) error) error {
	who := caller.Principal
	if !who.HasRole(domain.RoleAdmin) {
		return domain.Forbidden("admin role is required")
	}
	if who.Source != domain.SourceUI || who.SessionID.IsZero() {
		return domain.Forbidden("only an admin signed in to Togavsu can do this")
	}
	if userID == who.UserID {
		return domain.Invalid("user_id", "use My profile for your own sign-in")
	}
	if userID == domain.SystemUserID {
		return domain.Invalid("user_id", "the Togavsu system user can't sign in")
	}
	if err := s.CheckPassword(ctx, caller, confirm); err != nil {
		return err
	}
	return s.withUser(ctx, userID, func() error {
		return s.audit.Atomic(ctx, func(ctx context.Context) error {
			user, err := s.users.Get(ctx, userID)
			if errors.Is(err, repository.ErrNotFound) {
				return domain.NotFound("user")
			}
			if err != nil {
				return err
			}
			if !user.Active {
				return domain.Conflict("this user is deactivated; reactivate them first")
			}
			return change(ctx, user)
		})
	})
}

// liftLock records the unlock: failures before it no longer count.
func (s *Service) liftLock(ctx context.Context, who domain.Principal, user domain.User, reason string) error {
	return s.record(ctx, who, audit.Change{
		Entity: "user", EntityID: user.ID, Field: signInField, New: signInUnlocked, Reason: reason,
	})
}

func boolText(on bool) string {
	if on {
		return "true"
	}
	return "false"
}
