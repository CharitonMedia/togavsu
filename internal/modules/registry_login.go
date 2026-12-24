package modules

import (
	"context"
	"errors"
	"log"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The settings of the one private registry a firm keeps its modules in.
const (
	registryHostKey     = "modules.registry_host"
	registryUsernameKey = "modules.registry_username"
	registryPasswordKey = "modules.registry_password"
)

// registryLogin is the saved login for image's registry, or nil when the image is kept on
// another registry or no full login is saved. A login that can't be read counts as none:
// the image may already be on the server, and if it isn't, the failed download sends the
// admin to these settings.
func (s *Service) registryLogin(ctx context.Context, image string) *domain.RegistryLogin {
	read := func(key string) string {
		v, err := s.d.Settings.Get(ctx, key)
		if err != nil {
			log.Printf("modules: %s wasn't read: %v", key, err)
			return ""
		}
		return v
	}
	l := domain.RegistryLogin{Host: read(registryHostKey)}
	if l.Host == "" || !l.For(image) {
		return nil
	}
	l.Username, l.Password = read(registryUsernameKey), read(registryPasswordKey)
	if l.Username == "" || l.Password == "" {
		return nil
	}
	return &l
}

// supervisorTakesLogin is ErrSupervisorTooOld when the running supervisor refuses a
// deployment with a registry login.
func (s *Service) supervisorTakesLogin(ctx context.Context) error {
	checker, ok := s.d.Runtime.(RegistryLoginCapability)
	if !ok {
		return ErrSupervisorTooOld
	}
	return checker.CheckRegistryLoginCapability(ctx)
}

// requireRegistryLogin refuses a module that needs the saved login while the supervisor
// can't take one, before anything about the running version changes.
func (s *Service) requireRegistryLogin(ctx context.Context, m Manifest) error {
	if s.d.Runtime == nil || s.registryLogin(ctx, m.Container.Image) == nil {
		return nil
	}
	err := s.supervisorTakesLogin(ctx)
	if errors.Is(err, ErrSupervisorTooOld) {
		return domain.Conflict(ErrSupervisorTooOld.Error())
	}
	return err
}

// deployLogin is the login to send with a deployment. The checks before a change have
// refused a supervisor that can't take one, so here one that can't only means putting
// back a version already on the server: it goes without.
func (s *Service) deployLogin(ctx context.Context, image string) (*domain.RegistryLogin, error) {
	login := s.registryLogin(ctx, image)
	if login == nil {
		return nil, nil
	}
	err := s.supervisorTakesLogin(ctx)
	if errors.Is(err, ErrSupervisorTooOld) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return login, nil
}
