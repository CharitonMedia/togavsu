package modules_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	e.rt.SetDeployFail(errors.New("synthetic: the image can't be pulled"))
	if err := uninstall(); err == nil {
		t.Fatal("a canceled uninstall went ahead")
	}
	e.rt.SetDeployFail(nil)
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

func TestPGPreparedUninstallRecoversAfterRestart(t *testing.T) {
	e := newEnv(t)
	e.installWithQuiesce()
	e.backups.ModuleData = []string{"matter-clock"}
	e.backups.During = func() {
		if e.count("SELECT COUNT(*) FROM core.modules WHERE id = 'matter-clock' AND uninstall_prepare LIKE 'stop:%'") != 1 {
			t.Error("stop intent was not durable before backup")
		}
	}
	e.backups.Fail = errors.New("synthetic backup failure")
	e.rt.SetDeployFail(errors.New("synthetic recovery interruption"))
	if _, err := e.svc.Uninstall(e.ctx, e.admin, "matter-clock", modules.UninstallInput{Data: "delete", Confirmation: "matter-clock"}); err == nil {
		t.Fatal("failed backup was accepted")
	}
	if e.count("SELECT COUNT(*) FROM core.modules WHERE id = 'matter-clock' AND uninstall_prepare LIKE 'stop:%'") != 1 || !e.schemaExists("matter-clock") {
		t.Fatal("recovery intent or schema was lost")
	}
	e.rt.SetDeployFail(nil)
	if err := e.svc.RecoverPreparedUninstalls(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.count("SELECT COUNT(*) FROM core.modules WHERE id = 'matter-clock' AND uninstall_prepare = '' AND enabled = 1") != 1 || !e.schemaExists("matter-clock") {
		t.Fatal("recovery did not preserve the enabled module")
	}
}

func TestPGStalledModulePreparationReleasesLeaseAndRetries(t *testing.T) {
	e := newEnv(t)
	e.installWithQuiesce()
	e.backups.During = func() { t.Error("backup started without a confirmed drain") }
	var resumeOK atomic.Bool
	var drainCalls, resumeCalls atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var call struct{ Action string }
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			return nil, err
		}
		limit := 3 * time.Minute
		if call.Action == modules.QuiesceActionResume {
			resumeCalls.Add(1)
			limit = 30 * time.Second
		} else {
			drainCalls.Add(1)
		}
		if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > limit {
			t.Errorf("%s request lacks a deadline within %v", call.Action, limit)
		}
		if _, release, err := e.rt.Lease(e.ctx); !errors.Is(err, modules.ErrSupervisorBusy) {
			if release != nil {
				release()
			}
			t.Errorf("%s ran without a lifecycle lease: %v", call.Action, err)
		}
		if call.Action == modules.QuiesceActionResume && resumeOK.Load() {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"quiet":false}`))}, nil
		}
		return nil, context.DeadlineExceeded
	})}
	svc := e.service(t, nil, func(d *modules.Deps) { d.HTTP = client })
	_, err := svc.Uninstall(e.ctx, e.admin, "matter-clock", modules.UninstallInput{Data: "delete", Confirmation: "matter-clock"})
	if err == nil || drainCalls.Load() != 1 || resumeCalls.Load() != 1 {
		t.Fatalf("stalled delete: %v, %d drain calls, %d resume calls", err, drainCalls.Load(), resumeCalls.Load())
	}
	if e.count("SELECT COUNT(*) FROM core.modules WHERE id = 'matter-clock' AND uninstall_prepare LIKE 'pause:%' AND enabled = 1") != 1 || !e.schemaExists("matter-clock") {
		t.Fatal("the preparation intent or module data was lost")
	}
	if _, release, err := e.rt.Lease(e.ctx); err != nil {
		t.Fatalf("lease held after failed recovery: %v", err)
	} else {
		release()
	}
	resumeOK.Store(true)
	if err := svc.RecoverPreparedUninstalls(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.count("SELECT COUNT(*) FROM core.modules WHERE id = 'matter-clock' AND uninstall_prepare = '' AND enabled = 1") != 1 {
		t.Fatal("a successful retry left the preparation intent behind")
	}
}

func TestPGDisableWithUnconfirmedDrainFencesDeletion(t *testing.T) {
	e := newEnv(t)
	e.installWithQuiesce()
	const id = "matter-clock"
	var drained atomic.Bool
	var asks atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var call struct{ Action string }
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			return nil, err
		}
		if call.Action != modules.QuiesceActionQuiesce {
			t.Errorf("unexpected action %s", call.Action)
		}
		asks.Add(1)
		if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 3*time.Minute {
			t.Error("disable drain lacks a bounded deadline")
		}
		if !drained.Load() {
			return nil, context.DeadlineExceeded
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"quiet":true}`))}, nil
	})}
	newService := func() *modules.Service {
		return e.service(t, nil, func(d *modules.Deps) { d.HTTP = client })
	}
	svc := newService()
	if v, err := svc.Disable(e.ctx, e.admin, id); err != nil || v.Status != modules.StatusDisabled {
		t.Fatalf("disable: %+v %v", v, err)
	}
	if asks.Load() != 1 || len(e.rt.Stopped()) != 1 || !e.schemaExists(id) {
		t.Fatal("disable did not attempt the drain and stop while retaining data")
	}
	if e.count(`SELECT COUNT(*) FROM core.api_tokens WHERE module_id = $1 AND revoked_at IS NULL`, id) != 0 ||
		e.count(`SELECT COUNT(*) FROM pg_roles r JOIN core.modules m ON r.rolname = m.db_role WHERE m.id = $1 AND NOT r.rolcanlogin`, id) != 1 {
		t.Fatal("disable left a token or database login usable")
	}

	svc = newService()
	if err := svc.RecoverPreparedUninstalls(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Disable(e.ctx, e.admin, id); err != nil {
		t.Fatalf("retry disable: %v", err)
	}
	if asks.Load() != 1 || e.count(`SELECT COUNT(*) FROM core.modules WHERE id = $1 AND enabled = 0 AND data_quiet_since = 0 AND uninstall_prepare = 'disable-unconfirmed'`, id) != 1 {
		t.Fatal("restart or repeated disable lost the unconfirmed drain")
	}
	e.backups.ModuleData = []string{id}
	bk, err := e.backups.Create(e.ctx, "manual")
	if err != nil {
		t.Fatal(err)
	}
	for _, backup := range []*string{nil, &bk.ID} {
		_, err := svc.Uninstall(e.ctx, e.admin, id, modules.UninstallInput{Data: "delete", Confirmation: id, BackupID: backup})
		if err == nil || !strings.Contains(err.Error(), "not been confirmed") {
			t.Fatalf("unsafe delete: %v", err)
		}
	}
	if len(e.backups.Made()) != 1 || !e.schemaExists(id) {
		t.Fatal("delete proceeded past the unconfirmed drain")
	}

	if _, err := svc.Enable(e.ctx, e.admin, id); err != nil {
		t.Fatal(err)
	}
	drained.Store(true)
	if _, err := svc.Disable(e.ctx, e.admin, id); err != nil {
		t.Fatal(err)
	}
	if e.count(`SELECT COUNT(*) FROM core.modules WHERE id = $1 AND enabled = 0 AND data_quiet_since > 0 AND uninstall_prepare = ''`, id) != 1 {
		t.Fatal("confirmed drain, lock and stop did not record a quiet point")
	}
	if _, err := svc.Uninstall(e.ctx, e.admin, id, modules.UninstallInput{Data: "delete", Confirmation: id, BackupID: &bk.ID}); err == nil {
		t.Fatal("the backup from before the confirmed quiet point was accepted")
	}
	if _, err := svc.Uninstall(e.ctx, e.admin, id, modules.UninstallInput{Data: "delete", Confirmation: id}); err != nil {
		t.Fatalf("delete with a fresh backup after confirmed drain: %v", err)
	}
	if e.schemaExists(id) || len(e.rt.DataRemoved()) != 1 {
		t.Fatal("the confirmed delete did not remove the module data")
	}
}

func TestPGDisableRecoversAnUnconfirmedStop(t *testing.T) {
	e := newEnv(t)
	e.installWithQuiesce()
	const id = "matter-clock"
	e.rt.StopFail = errors.New("synthetic lost container stop")
	if _, err := e.svc.Disable(e.ctx, e.admin, id); err == nil || !strings.Contains(err.Error(), "confirmed stopped") {
		t.Fatalf("ambiguous stop: %v", err)
	}
	if e.count(`SELECT COUNT(*) FROM core.modules WHERE id = $1 AND enabled = 0 AND data_quiet_since = 0 AND uninstall_prepare = 'disable-pending'`, id) != 1 {
		t.Fatal("ambiguous stop did not preserve the disable intent")
	}
	e.rt.StopFail = nil
	svc := e.service(t, nil)
	if err := svc.RecoverPreparedUninstalls(e.ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.rt.Stopped()) != 1 || e.count(`SELECT COUNT(*) FROM core.modules WHERE id = $1 AND enabled = 0 AND data_quiet_since = 0 AND uninstall_prepare = 'disable-unconfirmed'`, id) != 1 {
		t.Fatal("reconciliation lost the stop or claimed a quiet point")
	}
}
