package main

import (
	"context"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestModuleProxyHasFixedProtocolPort(t *testing.T) {
	if moduleProxyListen != ":3128" {
		t.Fatalf("proxy listen %q", moduleProxyListen)
	}
	reg, err := settings.New(settings.NewMemory(), fixedProxyAudit{})
	if err != nil {
		t.Fatal(err)
	}
	principal := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	if _, err := reg.Get(context.Background(), "modules.egress_listen"); !errors.Is(err, settings.ErrUnknown) {
		t.Fatalf("proxy address still readable as setting: %v", err)
	}
	if _, err := reg.Set(context.Background(), "modules.egress_listen", ":9999", principal); !errors.Is(err, settings.ErrUnknown) {
		t.Fatalf("proxy address still editable: %v", err)
	}
}

type fixedProxyAudit struct{}

func (fixedProxyAudit) SettingChanged(context.Context, settings.Change) error { return nil }
