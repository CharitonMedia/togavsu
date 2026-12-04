package supervisor

import (
	"context"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/demo"
)

var ErrPublicDemo = errors.New(demo.Unavailable)

// DemoCheck reads the core's immutable image marker, never a runtime setting.
type DemoCheck func(context.Context) (bool, error)

// PublicDemoCore lets the regular supervisor protect a demo core image. Include
// stopped cores: quiescing a demo must not enable backups or update checks.
func PublicDemoCore(ctx context.Context, runtime interface {
	ListAllCores(context.Context) ([]ContainerInfo, error)
}) (bool, error) {
	if demo.Enabled {
		return true, nil
	}
	cores, err := runtime.ListAllCores(ctx)
	if err != nil {
		return false, err
	}
	for _, core := range cores {
		if core.Labels["togavsu.demo"] == "true" {
			return true, nil
		}
	}
	return false, nil
}

// refusePublicDemo stops supervisor work on a demo core. When the image label
// can't be read, openOnError decides: a firm's backups and scheduled work go
// ahead rather than skip a night on a passing Docker error, while an update
// waits for a clear answer.
func refusePublicDemo(ctx context.Context, check DemoCheck, openOnError bool) error {
	if demo.Enabled {
		return ErrPublicDemo
	}
	if check == nil {
		return nil
	}
	on, err := check(ctx)
	if err != nil {
		if openOnError {
			return nil
		}
		return err
	}
	if on {
		return ErrPublicDemo
	}
	return nil
}
