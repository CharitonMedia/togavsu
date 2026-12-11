package modules_test

import (
	"context"
	"errors"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// An uninstall whose request is canceled while its backup runs still puts the
// module back: the login it locked is unlocked and the container it stopped starts
// again. When that can't be done, the admins get an email saying so.
func TestPGCanceledUninstallPutsTheModuleBack(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	login := func() bool {
		var can bool
		if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT r.rolcanlogin FROM pg_roles r JOIN core.modules m ON m.db_role = r.rolname WHERE m.id = 'matter-clock'`).Scan(&can); err != nil {
			t.Fatal(err)
		}
		return can
	}
	uninstall := func() error {
		ctx, cancel := context.WithCancel(e.ctx)
		defer cancel()
		e.backups.During = cancel
		e.backups.Fail = context.Canceled
		defer func() { e.backups.During, e.backups.Fail = nil, nil }()
		_, err := e.svc.Uninstall(ctx, e.admin, "matter-clock", modules.UninstallInput{Data: "delete", Confirmation: "matter-clock"})
		return err
	}

	deploys := len(e.rt.Deployments())
	if err := uninstall(); err == nil {
		t.Fatal("a canceled uninstall went ahead")
	}
	if !login() || len(e.rt.Deployments()) != deploys+1 || !e.schemaExists("matter-clock") {
		t.Fatalf("the module wasn't put back: login %v, %d new deploys", login(), len(e.rt.Deployments())-deploys)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind = $1`, modules.AdminNoticeKind); n != 0 {
		t.Fatalf("%d notices for a module that was put back", n)
	}

	// The container won't start again: the admins hear about it.
	e.rt.DeployFail = errors.New("synthetic: the image can't be pulled")
	if err := uninstall(); err == nil {
		t.Fatal("a canceled uninstall went ahead")
	}
	e.rt.DeployFail = nil
	if !login() {
		t.Fatal("the login stayed locked")
	}
	if n := e.count(`SELECT COUNT(*) FROM core.mail_outbox WHERE kind = $1 AND record_id = 'matter-clock' AND body LIKE '%start its container%'`, modules.AdminNoticeKind); n == 0 {
		t.Fatal("no email told the admins the module couldn't be put back")
	}

	// Canceled between turning the login off and ending its sessions: the login
	// comes back though the lock itself failed.
	ctx, cancel := context.WithCancel(e.ctx)
	defer modules.SetAfterNoLogin(func(string) { cancel() })()
	if _, err := e.svc.Uninstall(ctx, e.admin, "matter-clock", modules.UninstallInput{Data: "delete", Confirmation: "matter-clock"}); err == nil {
		t.Fatal("an uninstall canceled inside the lock went ahead")
	}
	if !login() || !e.schemaExists("matter-clock") {
		t.Fatal("a cancel inside the lock left the login off")
	}
}
