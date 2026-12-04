package identity

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestTestInstallPasswordlessClientNetworks(t *testing.T) {
	for _, tc := range []struct {
		ip    string
		allow bool
	}{
		{"127.0.0.1", true}, {"127.12.3.4", true}, {"::1", true},
		{"10.20.30.40", true}, {"172.16.0.1", true}, {"172.31.255.254", true}, {"192.168.1.20", true},
		{"fc00::1", true}, {"fd12:3456::1", true}, {"fe80::1", true}, {"fe80::1%eth0", true}, {"169.254.1.2", true},
		{"100.64.0.1", true}, {"100.127.255.254", true}, {"::ffff:192.168.1.20", true},
		{"8.8.8.8", false}, {"2001:4860:4860::8888", false}, {"::ffff:8.8.8.8", false},
		{"172.15.255.255", false}, {"172.32.0.1", false}, {"100.63.255.255", false}, {"100.128.0.1", false},
		{"0.0.0.0", false}, {"::", false}, {"224.0.0.1", false}, {"ff02::1", false}, {"", false},
	} {
		t.Run(tc.ip, func(t *testing.T) {
			ctx := context.Background()
			b := newDefaultBox(t)
			if err := b.svc.SetupTestInstall(ctx, testInstallInput()); err != nil {
				t.Fatal(err)
			}
			ip, _ := netip.ParseAddr(tc.ip)
			for _, password := range []string{"", "wrong-password"} {
				got, err := b.svc.LoginFrom(ctx, testInstallInput().AdminEmail, password, ip)
				if tc.allow {
					if err != nil || got.Status != statusAuthenticated || got.SessionToken == "" || got.TOTPToken != "" || got.EnrollmentToken != "" {
						t.Fatalf("local email-only sign-in: %+v %v", got, err)
					}
					if !signInSkippedPassword(t, b.log, got.User.ID) {
						t.Fatal("missing password-skipped audit")
					}
				} else if codeOf(err) != domain.CodeUnauthenticated || !strings.Contains(err.Error(), "wrong email or password") || got.SessionToken != "" || got.TOTPToken != "" || got.EnrollmentToken != "" {
					t.Fatalf("public sign-in must fail ordinarily: %+v %v", got, err)
				}
			}
			if !tc.allow {
				u, err := b.svc.userByEmail(ctx, testInstallInput().AdminEmail)
				if err != nil || failedSignIns(t, b.log, u.ID) != 2 {
					t.Fatal("failed passwords must count toward lockout", err)
				}
			}
		})
	}
}

func TestPasswordOptionalPublicClientNormalAndTestInstalls(t *testing.T) {
	ctx := context.Background()
	b := newDefaultBox(t)
	if _, err := b.svc.Setup(ctx, SetupInput{FirmName: "Fictional", TimeZone: "UTC", AdminName: "Admin", AdminEmail: "admin@example.test", Password: "synthetic-password", BackupPassphrase: "synthetic-backup"}); err != nil {
		t.Fatal(err)
	}
	u, err := b.svc.userByEmail(ctx, "admin@example.test")
	if err != nil {
		t.Fatal(err)
	}
	admin := principalOf(u, []domain.Role{domain.RoleAdmin})
	if _, err := b.reg.Set(ctx, "security.password_optional", "true", admin); err != nil {
		t.Fatal(err)
	}
	public := netip.MustParseAddr("8.8.8.8")
	for _, password := range []string{"", "wrong-password"} {
		if got, err := b.svc.LoginFrom(ctx, u.Email, password, public); err != nil || got.SessionToken == "" {
			t.Fatal("non-test passwordless behavior changed", got, err)
		}
	}
	if _, err := b.reg.Set(ctx, "install.test_install", "true", admin); err != nil {
		t.Fatal(err)
	}
	got, err := b.svc.LoginFrom(ctx, u.Email, "synthetic-password", public)
	if err != nil || got.SessionToken == "" || signInSkippedPassword(t, b.log, u.ID) {
		t.Fatal("test install must still accept a real password from public clients", got, err)
	}
	if got, err := b.svc.Login(ctx, u.Email, ""); codeOf(err) != domain.CodeUnauthenticated || got.SessionToken != "" {
		t.Fatal("addressless service call skipped test password", got, err)
	}
}
