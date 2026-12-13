//go:build !demo

package identity

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// DemoSignIn exists only in the public demo build.
func (s *Service) DemoSignIn(context.Context, domain.Role) (LoginResult, error) {
	return LoginResult{}, domain.NotFound("demo sign-in")
}

func guardDemoSample(context.Context, repository.Users, domain.User) error { return nil }

func guardDemoTwoFactor(context.Context, repository.Users, domain.ID) error { return nil }

func guardDemoButtonChange(context.Context, repository.Users, domain.ID) error { return nil }

// DemoButtonAccount is always false outside the public demo build.
func (s *Service) DemoButtonAccount(context.Context, domain.ID) (bool, error) { return false, nil }
