//go:build !linux

package harness

import "errors"

// Exec is only for the core image, which is Linux.
func Exec(_, _ []string) error { return errors.New("sign-in programs run on Linux") }

// ConfineSupported reports whether this machine can confine a program.
func ConfineSupported() error { return errors.New("sign-in programs run on Linux") }
