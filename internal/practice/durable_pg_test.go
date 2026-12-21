package practice

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// practiceDB returns a migrated database for t, or nil when no test Postgres is set.
func practiceDB(t *testing.T) *sql.DB {
	t.Helper()
	raw := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if raw == "" {
		return nil
	}
	ctx := context.Background()
	admin, err := db.OpenPostgres(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	sum := sha256.Sum256([]byte("practice/" + t.Name()))
	name := "p" + hex.EncodeToString(sum[:8])
	if _, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin, err := db.OpenPostgres(raw, "")
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.ExecContext(context.Background(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name)
		_, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name)
	})
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	plain, err := db.OpenPostgres(u.String(), "")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := db.Embedded()
	if err != nil {
		t.Fatal(err)
	}

	// Gather every migration before applying the ordered set, as the composed core does.
	for _, name := range []string{"1550_event_module.sql", "1801_matter_intake.sql"} {
		raw, err := os.ReadFile("../core/migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		release, err := db.LoadFS(fstest.MapFS{name: {Data: raw}})
		if err != nil {
			t.Fatal(err)
		}
		ms = append(ms, release...)
	}

	if err := db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}

	_ = plain.Close()
	out, err := db.OpenPostgres(u.String(), "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	if err := audit.InstallPrivileges(ctx, out); err != nil {
		t.Fatal(err)
	}
	return out
}

func requirePG(t *testing.T) *sql.DB {
	t.Helper()
	pool := practiceDB(t)
	if pool == nil {
		if os.Getenv("CI") != "" {
			t.Fatal("TOGAVSU_TEST_DATABASE_URL is required in CI")
		}
		t.Skip("TOGAVSU_TEST_DATABASE_URL is not set")
	}
	return pool
}

func count(t *testing.T, pool *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestDurableSurvivesRestart writes through the service, reopens the store from
// Postgres and finds the same matters, contacts, history and closes.
func TestDurableSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(1), domain.RoleAdmin, domain.RoleAttorney)
	staff := person(tid(2), domain.RoleStaff)
	putUser(t, store.Memory, admin, "Avery Admin")
	putUser(t, store.Memory, staff, "Sam Staff")
	area := makeArea(t, svc, admin, "Probate")
	m, err := makeMatterErr(svc, admin, area, "Durable matter")
	if err != nil {
		t.Fatal(err)
	}
	before := len(store.Audits())
	if before == 0 {
		t.Fatal("no audit rows")
	}
	if n := count(t, pool, `SELECT count(*) FROM audit_log`); n != before {
		t.Fatalf("audit_log has %d rows, practice has %d", n, before)
	}

	// The old process can write a wall row after migration 2440 has run.
	if _, err := pool.ExecContext(ctx, `INSERT INTO practice_records (kind, id, seq, body)
 SELECT 'wall', $1, COALESCE(MAX(seq), 0) + 1, '{}' FROM practice_records`, string(m.ID)); err != nil {
		t.Fatal(err)
	}
	again, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := again.Matter(ctx, m.ID)
	if err != nil || got.Number != m.Number || got.Name != "Durable matter" {
		t.Fatal(err, got)
	}
	if len(again.Audits()) != before {
		t.Fatalf("history %d after restart, %d before", len(again.Audits()), before)
	}
	svc2, err := NewWithSettings(again)
	if err != nil {
		t.Fatal(err)
	}
	putUser(t, again.Memory, staff, "Sam Staff")
	if _, err := svc2.GetMatter(ctx, staff, m.ID); err != nil {
		t.Fatal("staff lost the matter after restart", err)
	}
	list, err := svc2.ListMatters(ctx, staff, "", "")
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, v := range list {
		listed = listed || v.Matter.ID == m.ID
	}
	if !listed {
		t.Fatal("matter not listed to staff after restart")
	}
}

// TestDurableFailedCommitLeavesNoTrace: an audit append that fails rolls back the
// practice rows written with it, and Memory reloads so the write is not served.
func TestDurableFailedCommitLeavesNoTrace(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 15, 15, 0, 0, 0, time.UTC)
	entry := domain.AuditEntry{Meta: domain.Meta{ID: tid(50), CreatedAt: now, UpdatedAt: now, CreatedBy: tid(1)},
		ActorID: tid(1), Role: "admin", Source: "ui", Entity: "matter", EntityID: tid(51), Field: "name", NewValue: "x"}
	if err := store.AppendAudit(ctx, []storedAudit{{Entry: entry, MatterID: tid(51)}}, nil); err != nil {
		t.Fatal(err)
	}
	// The same ledger id again violates the audit_log primary key.
	contact := domain.Contact{Meta: domain.Meta{ID: tid(52), CreatedAt: now, UpdatedAt: now, CreatedBy: tid(1)}, Kind: "person", FullName: "Rolled Back"}
	if err := store.InsertContact(ctx, contact); err != nil {
		t.Fatal(err)
	}
	err = store.AppendAudit(ctx, []storedAudit{{Entry: entry, MatterID: tid(51)}, {Entry: domain.AuditEntry{Meta: domain.Meta{ID: tid(53)}}}}, nil)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "duplicate") {
		t.Fatalf("want duplicate key, got %v", err)
	}
	if n := len(store.Audits()); n != 1 {
		t.Fatalf("memory serves %d audit rows after a failed commit", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM practice_records WHERE kind = 'audit'`); n != 1 {
		t.Fatalf("%d stored audit documents", n)
	}
	if _, err := store.Contact(ctx, contact.ID); err != nil {
		t.Fatal("committed contact lost on reload", err)
	}
	// The writer role that practice appends through cannot remove ledger rows. The
	// non-superuser owner case is internal/audit TestApplicationRoleCannotChangeAuditRows.
	if err := audit.RawAsWriter(ctx, pool, `DELETE FROM audit_log`); err == nil {
		t.Fatal("writer role deleted audit_log rows")
	}
}

// failAudit makes every audit_log insert whose new value or reason carries FAIL-AUDIT
// raise, so a service mutation fails at its ledger append after its business rows.
func failAudit(t *testing.T, pool *sql.DB) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{
		`CREATE FUNCTION fail_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		 BEGIN RAISE EXCEPTION 'synthetic audit failure'; END $$`,
		`CREATE TRIGGER fail_audit BEFORE INSERT ON audit_log FOR EACH ROW
		 WHEN (NEW.new_value LIKE '%FAIL-AUDIT%' OR NEW.reason LIKE '%FAIL-AUDIT%')
		 EXECUTE FUNCTION fail_audit()`,
	} {
		if _, err := pool.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
}

// TestFailedReloadStopsServing: when a commit fails and Postgres cannot be reached to
// reload, the core stops rather than keep serving a write that was never stored.
func TestFailedReloadStopsServing(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	var stopped error
	prev := stopUnstored
	stopUnstored = func(err error) { stopped = err }
	t.Cleanup(func() { stopUnstored = prev })
	_ = pool.Close()
	now := time.Date(2026, 6, 15, 15, 0, 0, 0, time.UTC)
	contact := domain.Contact{Meta: domain.Meta{ID: tid(60), CreatedAt: now, UpdatedAt: now, CreatedBy: tid(1)}, Kind: "person", FullName: "Never Stored"}
	if err := store.InsertContact(ctx, contact); err == nil {
		t.Fatal("insert succeeded with Postgres closed")
	}
	if stopped == nil || !strings.Contains(stopped.Error(), "cannot be reloaded") {
		t.Fatalf("core kept serving after a failed reload: %v", stopped)
	}
}

func TestTransactRefreshesMemoryAfterCommitError(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(1), domain.RoleAdmin, domain.RoleAttorney)
	putUser(t, store.Memory, admin, "Avery Admin")
	area := makeArea(t, svc, admin, "Probate")
	matter, err := makeMatterErr(svc, admin, area, "Before refresh")
	if err != nil {
		t.Fatal(err)
	}
	const committedName = "Already committed"
	for _, query := range []string{
		`CREATE FUNCTION fail_practice_commit() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'synthetic deferred failure'; END $$`,
		`CREATE CONSTRAINT TRIGGER fail_practice_commit AFTER INSERT OR UPDATE ON practice_records
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.kind = 'matter' AND NEW.body::jsonb ->> 'Name' = 'Attempted update')
			EXECUTE FUNCTION fail_practice_commit()`,
	} {
		if _, err := pool.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	type waitingWrite struct {
		tx  *sql.Tx
		err error
	}
	pending := make(chan waitingWrite, 1)
	result := make(chan error, 1)
	go func() {
		result <- store.Transact(ctx, svc, func(ctx context.Context, local *Service) error {
			audit.OnFinish(ctx, audit.Tx(ctx, pool), func(after context.Context) {
				writer, err := pool.BeginTx(after, nil)
				if err == nil {
					err = lockPracticeCommit(after, writer)
				}
				if err == nil {
					_, err = writer.ExecContext(after, `UPDATE practice_records SET body =
						jsonb_set(body::jsonb, '{Name}', to_jsonb($1::text))::text WHERE kind = 'matter' AND id = $2`,
						committedName, matter.ID)
				}
				pending <- waitingWrite{tx: writer, err: err}
			})
			_, err := local.UpdateMatter(ctx, admin, matter.ID, MatterInput{
				Name: "Attempted update", PracticeAreaID: area, BillingType: BillingHourly,
			})
			return err
		})
	}()

	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var writer waitingWrite
	select {
	case writer = <-pending:
	case err := <-result:
		t.Fatalf("transaction returned before the simulated writer started: %v", err)
	case <-waitCtx.Done():
		t.Fatal(waitCtx.Err())
	}
	if writer.tx != nil {
		defer writer.tx.Rollback()
	}
	if writer.err != nil {
		t.Fatal(writer.err)
	}
	type openedStore struct {
		store *Durable
		err   error
	}
	startup := make(chan openedStore, 1)
	go func() {
		restarted, err := OpenDurable(waitCtx, pool, nil)
		startup <- openedStore{store: restarted, err: err}
	}()

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting int
		if err := pool.QueryRowContext(waitCtx, `SELECT count(*) FROM pg_locks WHERE database = (SELECT oid FROM pg_database WHERE datname = current_database())
			AND locktype = 'advisory' AND NOT granted`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= 2 {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("recovery returned while the simulated writer was uncommitted: %v", err)
		case early := <-startup:
			t.Fatalf("startup returned before the writer committed: %v", early.err)
		case <-waitCtx.Done():
			t.Fatal(waitCtx.Err())
		case <-ticker.C:
		}
	}
	if err := writer.tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !audit.CommitOutcomeUnknown(err) {
			t.Fatalf("expected an error from the commit attempt, got %v", err)
		}
	case <-waitCtx.Done():
		t.Fatal(waitCtx.Err())
	}
	current, err := store.Matter(ctx, matter.ID)
	if err != nil || current.Name != committedName {
		t.Fatalf("live matter name after commit error = %q, error %v", current.Name, err)
	}
	select {
	case opened := <-startup:
		if opened.err != nil {
			t.Fatal(opened.err)
		}
		restarted, err := opened.store.Matter(ctx, matter.ID)
		if err != nil || restarted.Name != committedName {
			t.Fatalf("restarted matter = %q, error %v", restarted.Name, err)
		}
	case <-waitCtx.Done():
		t.Fatal(waitCtx.Err())
	}
}

func TestJoinedCommitFailureRestoresContact(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	contact := domain.Contact{Meta: domain.Meta{ID: tid(70)}, Kind: "person", FullName: "Stored contact"}
	if err := store.InsertContact(ctx, contact); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE FUNCTION fail_joined_commit() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'synthetic joined commit failure'; END $$`,
		`CREATE CONSTRAINT TRIGGER fail_joined_commit AFTER UPDATE ON practice_records
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.kind = 'contact')
			EXECUTE FUNCTION fail_joined_commit()`,
	} {
		if _, err := pool.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	attempted := contact
	attempted.FullName = "Attempted update"
	err = audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		return store.UpdateContact(txCtx, attempted)
	})
	if !audit.CommitOutcomeUnknown(err) {
		t.Fatalf("expected a deferred commit error, got %v", err)
	}
	got, err := store.Contact(ctx, contact.ID)
	if err != nil || got.FullName != contact.FullName {
		t.Fatalf("contact after failed outer commit = %q, error %v", got.FullName, err)
	}
}

func TestStartupWaitsForJoinedPracticeWrite(t *testing.T) {
	pool := requirePG(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	contact := domain.Contact{Meta: domain.Meta{ID: tid(71)}, Kind: "person", FullName: "Joined contact"}
	type openedStore struct {
		store *Durable
		err   error
	}
	startup := make(chan openedStore, 1)
	other := make(chan error, 1)
	waitingForLock := func(mode string) (bool, error) {
		var waiting bool
		err := pool.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks
			WHERE database = (SELECT oid FROM pg_database WHERE datname = current_database())
			AND locktype = 'advisory' AND mode = $1 AND NOT granted)`, mode).Scan(&waiting)
		return waiting, err
	}
	err = audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		if err := store.InsertContact(txCtx, contact); err != nil {
			return err
		}
		go func() {
			restarted, err := OpenDurable(ctx, pool, nil)
			startup <- openedStore{store: restarted, err: err}
		}()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for _, mode := range []string{"ExclusiveLock", "ShareLock"} {
			for {
				waiting, err := waitingForLock(mode)
				if err != nil {
					return err
				}
				if waiting {
					break
				}
				select {
				case <-startup:
					t.Fatal("startup finished before the joined write committed")
				case <-ctx.Done():
					return ctx.Err()
				case <-ticker.C:
				}
			}
			if mode == "ExclusiveLock" {
				go func() {
					other <- audit.WithTx(ctx, pool, func(otherCtx context.Context) error {
						row := domain.Contact{Meta: domain.Meta{ID: tid(72)}, Kind: "person", FullName: "Second writer"}
						return store.InsertContact(otherCtx, row)
					})
				}()
			}
		}
		contact.FullName = "Joined contact updated"
		return store.UpdateContact(txCtx, contact)
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case opened := <-startup:
		if opened.err != nil {
			t.Fatal(opened.err)
		}
		got, err := opened.store.Contact(ctx, contact.ID)
		if err != nil || got.FullName != contact.FullName {
			t.Fatalf("startup contact = %q, error %v", got.FullName, err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-other:
		// The joined commit may have reached PostgreSQL before its finish
		// callback clears the reservation in this process.
		var conflict *domain.APIError
		if err != nil && (!errors.As(err, &conflict) || conflict.HTTPStatus() != http.StatusConflict) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestJoinedCommitRecoveryReloadsCommittedEdit(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	old := domain.Contact{Meta: domain.Meta{ID: tid(73)}, Kind: "person", FullName: "Old contact"}
	if err := store.InsertContact(ctx, old); err != nil {
		t.Fatal(err)
	}
	updated := old
	updated.FullName = "Committed joined contact"
	var xid string
	if err := audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		if err := store.UpdateContact(txCtx, updated); err != nil {
			return err
		}
		xid = store.pending[0].xid
		// Simulate an independent transaction publishing its committed view
		// while the joined edit is still uncommitted.
		return store.Memory.UpdateContact(ctx, old)
	}); err != nil {
		t.Fatal(err)
	}
	restored, err := store.Contact(ctx, old.ID)
	if err != nil || restored.FullName != updated.FullName {
		t.Fatalf("the transaction finish callback did not restore the contact: %+v, %v", restored, err)
	}
	store.wmu.Lock()
	err = store.recoverCommit(ctx, false, nil, xid)
	store.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.Contact(ctx, old.ID)
	if err != nil || got.FullName != updated.FullName {
		t.Fatalf("contact recovered after lost commit acknowledgement = %q, error %v", got.FullName, err)
	}
}

func TestPendingClientGrantDoesNotAuthorizeOutsideItsTransaction(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	matter, err := store.InsertMatter(ctx, domain.Matter{Meta: domain.Meta{ID: tid(91)}, Name: "Synthetic matter", Status: StatusOpen}, func([]string) (string, error) {
		return "TEST-91", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	party := domain.MatterParty{Meta: domain.Meta{ID: tid(92)}, MatterID: matter.ID, ContactID: tid(93), Role: "client", Notes: "legacy\x00note"}
	if err := store.InsertContact(ctx, domain.Contact{Meta: domain.Meta{ID: party.ContactID}, Kind: KindPerson, FullName: "Synthetic client"}); err != nil {
		t.Fatal(err)
	}
	client := person(tid(94), domain.RoleClient)
	store.users = func(_ context.Context, id domain.ID) (domain.User, error) {
		return domain.User{Meta: domain.Meta{ID: id}, ContactID: party.ContactID, Active: true}, nil
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	email := domain.ContactEmail{Meta: domain.Meta{ID: tid(95)}, ContactID: party.ContactID, Email: "client@example.test", Primary: true}
	if err := store.InsertEmail(ctx, email); err != nil {
		t.Fatal(err)
	}
	address := domain.ContactAddress{Meta: domain.Meta{ID: tid(96)}, ContactID: party.ContactID, Primary: true, Line1: "Committed address"}
	if err := store.InsertAddress(ctx, address); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("roll back synthetic grant")
	err = audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		if err := store.InsertParty(txCtx, party); err != nil {
			return err
		}
		store.wmu.Lock()
		err := store.recoverCommit(ctx, false, nil, "")
		store.wmu.Unlock()
		if err != nil {
			return err
		}
		inside, err := store.clientMatterAccess(txCtx, party.ContactID, matter.ID, 30, time.Now())
		if err != nil || !inside[matter.ID] {
			t.Fatalf("joined transaction could not see its client grant: %v, %v", inside, err)
		}
		rows, _, err := svc.ListMattersPage(txCtx, client, MatterQuery{Bare: true})
		if err != nil || len(rows) != 1 || rows[0].Matter.ID != matter.ID {
			t.Fatalf("joined grant not visible through the client list: %+v, %v", rows, err)
		}
		if readable, err := svc.IsClientContact(ctx, party.ContactID); err != nil || readable {
			t.Fatalf("books contact authorization used a pending grant: %t, %v", readable, err)
		}
		staff := person(tid(97), domain.RoleStaff)
		if err := svc.AssertReadableClientParty(ctx, staff, party.ContactID); !isCode(err, domain.CodeNotFound) {
			t.Fatalf("portal invitation used a pending party: %v", err)
		}
		parties, err := svc.SMSParties(txCtx, staff, matter.ID, party.ContactID)
		if err != nil || len(parties) != 0 {
			t.Fatalf("SMS used a pending party: %+v, %v", parties, err)
		}
		projection, isClient, err := svc.BooksContactAndClientStatus(txCtx, party.ContactID)
		if err != nil || isClient || projection.Email != email.Email {
			t.Fatalf("books used a pending grant or email: %+v, %t, %v", projection, isClient, err)
		}
		outside, err := store.clientMatterAccess(ctx, party.ContactID, "", 30, time.Now())
		if err != nil || outside[matter.ID] {
			t.Fatalf("open grant was visible outside the transaction: %v, %v", outside, err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if err := store.InsertParty(ctx, party); err != nil {
		t.Fatal(err)
	}
	committed, err := store.clientMatterAccess(ctx, party.ContactID, matter.ID, 30, time.Now())
	if err != nil || !committed[matter.ID] {
		t.Fatalf("committed grant was not visible: %v, %v", committed, err)
	}
	err = audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		changedParty := party
		changedParty.Role = "witness"
		if err := store.UpdateParty(txCtx, changedParty); err != nil {
			return err
		}
		for _, filter := range []struct{ matter, contact domain.ID }{
			{matter.ID, ""},
			{"", party.ContactID},
		} {
			parties, err := store.CommittedParties(txCtx, filter.matter, filter.contact)
			if err != nil || len(parties) != 1 || parties[0].Role != "client" {
				t.Fatalf("committed wildcard lookup lost the client: %+v, %v", parties, err)
			}
		}
		renamed := matter
		renamed.Name = "Pending name"
		if err := store.UpdateMatter(txCtx, renamed); err != nil {
			return err
		}
		changedEmail := email
		changedEmail.Email = "pending@example.test"
		if err := store.UpdateEmail(txCtx, changedEmail); err != nil {
			return err
		}
		if _, err := svc.GetMatter(txCtx, client, matter.ID); !isCode(err, domain.CodeNotFound) {
			t.Fatalf("joined revocation not enforced by GetMatter: %v", err)
		}
		pickers, err := svc.PickerMatters(ctx, client)
		if err != nil || len(pickers.Readable.Choices) != 1 || pickers.Readable.Choices[0].Label != matterLabel(matter) {
			t.Fatalf("picker did not use the committed matter label: %+v, %v", pickers, err)
		}
		changedAddress := address
		changedAddress.Line1 = "Pending address"
		if err := store.UpdateAddress(txCtx, changedAddress); err != nil {
			return err
		}
		joinedParties, err := store.LedgerParties(txCtx, matter.ID, party.ContactID)
		if err != nil || len(joinedParties) != 1 || joinedParties[0].Role != "witness" {
			t.Fatalf("joined ledger validation missed its party change: %+v, %v", joinedParties, err)
		}
		committedParties, err := store.LedgerParties(ctx, matter.ID, party.ContactID)
		if err != nil || len(committedParties) != 1 || committedParties[0].Role != "client" {
			t.Fatalf("independent ledger validation saw a pending party change: %+v, %v", committedParties, err)
		}
		renamedContact, err := store.Contact(txCtx, party.ContactID)
		if err != nil {
			return err
		}
		renamedContact.FullName = "Pending contact name"
		if err := store.UpdateContact(txCtx, renamedContact); err != nil {
			return err
		}
		portalName, err := svc.ContactDisplayName(ctx, party.ContactID)
		if err != nil || portalName != "Synthetic client" {
			t.Fatalf("portal invitation did not use the committed name: %q, %v", portalName, err)
		}
		portalEmail, err := svc.PrimaryContactEmail(ctx, party.ContactID)
		if err != nil || portalEmail != email.Email {
			t.Fatalf("portal invitation did not use the committed email: %q, %v", portalEmail, err)
		}
		booksContact, err := svc.BooksContact(ctx, party.ContactID)
		if err != nil || booksContact.Email != email.Email || booksContact.BillingAddress == nil ||
			booksContact.BillingAddress.Line1 != address.Line1 {
			t.Fatalf("books contact showed pending contact details: %+v, %v", booksContact, err)
		}
		booksMatter, err := svc.BooksMatter(ctx, client, matter.ID)
		if err != nil || booksMatter.Name != matter.Name || booksMatter.ClientContactID != string(party.ContactID) {
			t.Fatalf("books matter showed a pending party or name: %+v, %v", booksMatter, err)
		}
		recipients, err := store.BillingClients(ctx, matter.ID)
		if err != nil {
			return err
		}
		if len(recipients) != 1 || len(recipients[0].Emails) != 1 || recipients[0].Emails[0].Email != email.Email ||
			len(recipients[0].Addresses) != 1 || recipients[0].Addresses[0].Line1 != address.Line1 {
			t.Fatalf("pending party or email escaped the billing recipient snapshot: %+v", recipients)
		}
		billingMatter, err := store.Matter(ctx, matter.ID)
		if err != nil || billingMatter.Name != matter.Name {
			t.Fatalf("shared matter lookup returned a pending edit: %+v, %v", billingMatter, err)
		}
		view := store.committedClientViews(party.ContactID, matter.ID, 30, time.Now())[matter.ID]
		if view.Matter.Name != matter.Name || len(view.Parties) != 1 || view.Parties[0].Role != "client" {
			t.Fatalf("client view mixed pending data with the committed grant: %+v", view)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
}

func TestJoinedInvoiceMirrorReconcilesAfterSavepointRollback(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	invoice := domain.Invoice{Meta: domain.Meta{ID: tid(107)}, Number: "SAVEPOINT"}
	err = audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		conn := audit.Conn(txCtx, pool)
		if _, err := conn.ExecContext(txCtx, "SAVEPOINT invoice_mirror"); err != nil {
			return err
		}
		if err := store.PutInvoice(txCtx, invoice); err != nil {
			return err
		}
		if _, err := conn.ExecContext(txCtx, "ROLLBACK TO SAVEPOINT invoice_mirror"); err != nil {
			return err
		}
		store.wmu.Lock()
		recoveryErr := store.recoverCommit(ctx, false, nil, "")
		store.wmu.Unlock()
		if recoveryErr != nil {
			return recoveryErr
		}
		for _, current := range store.Invoices() {
			if current.ID == invoice.ID {
				t.Fatal("independent recovery replayed an invoice after savepoint rollback")
			}
		}
		if _, err := conn.ExecContext(txCtx, "SAVEPOINT failed_write"); err != nil {
			return err
		}
		unitCtx, done := store.Begin(txCtx)
		for _, current := range store.Invoices() {
			if current.ID == invoice.ID {
				t.Fatal("recovery replayed a rolled-back invoice before the outer transaction finished")
			}
		}
		if err := store.InTx(unitCtx, func(ctx context.Context) error {
			_, err := audit.Conn(ctx, pool).ExecContext(ctx, "SELECT 1 / 0")
			return err
		}); err != nil {
			return done(err)
		}
		if err := done(nil); err == nil {
			t.Fatal("expected the joined statement to fail")
		}
		if _, err := conn.ExecContext(txCtx, "ROLLBACK TO SAVEPOINT failed_write"); err != nil {
			return err
		}
		_, done = store.Begin(txCtx)
		if err := done(nil); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, current := range store.Invoices() {
		if current.ID == invoice.ID {
			t.Fatal("acknowledged outer commit published an invoice rolled back to a savepoint")
		}
	}
}

func TestIdemClaimDoesNotReplayRolledBackSavepoint(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	const key = "savepoint-replay"
	rec := idemRecord{Actor: tid(9), Op: "test-savepoint", Body: []byte(`{"ok":true}`)}
	if err := audit.WithTx(ctx, pool, func(ctx context.Context) error {
		conn := audit.Conn(ctx, pool)
		if _, err := conn.ExecContext(ctx, "SAVEPOINT original_claim"); err != nil {
			return err
		}
		if _, replay, err := store.IdemClaim(ctx, key, rec); err != nil || replay {
			t.Fatalf("first claim replayed = %t, error = %v", replay, err)
		}
		if err := store.IdemComplete(ctx, key, rec); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "ROLLBACK TO SAVEPOINT original_claim"); err != nil {
			return err
		}
		if _, replay, err := store.IdemClaim(ctx, key, rec); err != nil || replay {
			t.Fatalf("claim after rollback replayed = %t, error = %v", replay, err)
		}
		return store.IdemComplete(ctx, key, rec)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDirectSaveHitUsesRunAfterSavepointRollback(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, second := Hit{ID: tid(111)}, Hit{ID: tid(112)}
	run := ConflictRun{ID: tid(113), Hits: []Hit{first, second}}
	if err := store.AppendRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	err = audit.WithTx(ctx, pool, func(ctx context.Context) error {
		conn := audit.Conn(ctx, pool)
		if _, err := conn.ExecContext(ctx, "SAVEPOINT decision"); err != nil {
			return err
		}
		first.Decision = DecisionClear
		if err := store.SaveHit(ctx, first); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "ROLLBACK TO SAVEPOINT decision"); err != nil {
			return err
		}
		second.Decision = DecisionEscalate
		return store.SaveHit(ctx, second)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, gotFirst, foundFirst := store.FindHit(first.ID)
	_, gotSecond, foundSecond := store.FindHit(second.ID)
	if !foundFirst || gotFirst.Decision != "" || !foundSecond || gotSecond.Decision != DecisionEscalate {
		t.Fatalf("committed decisions after savepoint rollback: %q and %q", gotFirst.Decision, gotSecond.Decision)
	}
}

func TestSealedNoGoHitIsPublishedAfterCommit(t *testing.T) {
	ctx := context.Background()
	store, err := OpenDurable(ctx, requirePG(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	hit := Hit{ID: tid(108), Decision: DecisionNoGo}
	run := ConflictRun{ID: tid(109), Hits: []Hit{hit}}
	if err := store.AppendRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	unitCtx, done := store.Begin(ctx)
	hit.NoGo = &NoGoResult{Success: true, AuditRecordID: tid(110)}
	if err := store.stageSealedNoGo(unitCtx, run, hit); err != nil {
		t.Fatal(done(err))
	}
	if err := store.InTx(unitCtx, func(context.Context) error {
		_, before, ok := store.FindHit(hit.ID)
		if !ok || before.NoGo != nil {
			return errors.New("No-Go success was published before the seal")
		}
		return nil
	}); err != nil {
		t.Fatal(done(err))
	}
	if err := done(nil); err != nil {
		t.Fatal(err)
	}
	_, after, ok := store.FindHit(hit.ID)
	if !ok || after.NoGo == nil || !after.NoGo.Success || after.NoGo.AuditRecordID != hit.NoGo.AuditRecordID {
		t.Fatalf("committed No-Go outcome was not published: %+v", after.NoGo)
	}
}

func TestCommitRecoverySkipsResolvedPendingWrite(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(9), domain.RoleAdmin)
	putUser(t, store.Memory, admin, "Recovery Admin")
	contact, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, FullName: "Original contact"})
	if err != nil {
		t.Fatal(err)
	}
	var pending pendingPracticeWrite
	if err := audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		if _, err := svc.UpdateContact(txCtx, admin, contact.ID, ContactInput{Kind: KindPerson, FullName: "Earlier edit"}); err != nil {
			return err
		}
		if len(store.pending) != 1 {
			t.Fatalf("expected one tracked outer transaction, got %d", len(store.pending))
		}
		pending = store.pending[0]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const newer = "Newer committed edit"
	if _, err := svc.UpdateContact(ctx, admin, contact.ID, ContactInput{Kind: KindPerson, FullName: newer}); err != nil {
		t.Fatal(err)
	}
	store.wmu.Lock()
	// Simulate the completed outer transaction whose finish callback has
	// not acquired the mutation lock yet.
	store.pending = append(store.pending, pending)
	err = store.recoverCommit(ctx, false, nil, "")
	store.wmu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	current, err := svc.GetContact(ctx, admin, contact.ID)
	if err != nil || current.FullName != newer {
		t.Fatalf("recovered name = %q, error %v", current.FullName, err)
	}
}

func TestPendingAuditReplayPreservesStoredOrder(t *testing.T) {
	snapshot := NewMemory()
	older := storedAudit{Entry: domain.AuditEntry{Meta: domain.Meta{ID: tid(10)}}}
	newer := storedAudit{Entry: domain.AuditEntry{Meta: domain.Meta{ID: tid(11)}}}
	snapshot.audits = append(snapshot.audits, newer)
	body, err := json.Marshal(older)
	if err != nil {
		t.Fatal(err)
	}
	pending := []pendingPracticeWrite{{records: []pendingPracticeRecord{{
		kind: "audit", id: string(older.Entry.ID), body: body, seq: 1,
	}}}}
	seq := map[[2]string]int64{{"audit", string(newer.Entry.ID)}: 2}
	if err := overlayPending(snapshot, pending, seq); err != nil {
		t.Fatal(err)
	}
	got := snapshot.Audits()
	if len(got) != 2 || got[0].Entry.ID != older.Entry.ID || got[1].Entry.ID != newer.Entry.ID {
		t.Fatalf("audit records are out of persisted order: %+v", got)
	}
}

func TestPendingRunReplayPreservesStoredOrder(t *testing.T) {
	snapshot := NewMemory()
	older := ConflictRun{ID: tid(10)}
	newer := ConflictRun{ID: tid(11)}
	snapshot.runs = append(snapshot.runs, newer)
	body, err := json.Marshal(older)
	if err != nil {
		t.Fatal(err)
	}
	pending := []pendingPracticeWrite{{records: []pendingPracticeRecord{{
		kind: "run", id: string(older.ID), body: body, seq: 1,
	}}}}
	seq := map[[2]string]int64{{"run", string(newer.ID)}: 2}
	if err := overlayPending(snapshot, pending, seq); err != nil {
		t.Fatal(err)
	}
	if got := snapshot.runs; len(got) != 2 || got[0].ID != older.ID || got[1].ID != newer.ID {
		t.Fatalf("conflict runs are out of persisted order: %+v", got)
	}
}

// TestServiceMutationIsOneTransaction: when the audit append of a service mutation fails,
// none of that mutation's rows persist, in Memory, in Postgres or after a restart. Before
// the unit of work, UpdateMatter and CloseMatter committed the matter row, the close record
// and the audit rows separately, so a ledger failure left an unaudited change.
func TestServiceMutationIsOneTransaction(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(1), domain.RoleAdmin, domain.RoleAttorney)
	putUser(t, store.Memory, admin, "Avery Admin")
	area := makeArea(t, svc, admin, "Probate")
	m, err := makeMatterErr(svc, admin, area, "Unit matter")
	if err != nil {
		t.Fatal(err)
	}
	failAudit(t, pool)
	ledger := count(t, pool, `SELECT count(*) FROM audit_log`)
	docs := count(t, pool, `SELECT count(*) FROM practice_records`)
	audits := len(store.Audits())

	_, err = svc.UpdateMatter(ctx, admin, m.ID, MatterInput{Name: "FAIL-AUDIT rename", PracticeAreaID: area, BillingType: BillingHourly})
	if err == nil || !strings.Contains(err.Error(), "synthetic audit failure") {
		t.Fatalf("want the audit failure, got %v", err)
	}
	_, _, err = svc.CloseMatter(ctx, admin, m.ID, CloseInput{Reason: "FAIL-AUDIT close", Acknowledge: true, IdempotencyKey: "close-1"})
	if err == nil || !strings.Contains(err.Error(), "synthetic audit failure") {
		t.Fatalf("want the audit failure, got %v", err)
	}

	check := func(label string, s *Durable) {
		t.Helper()
		got, err := s.Matter(ctx, m.ID)
		if err != nil {
			t.Fatal(label, err)
		}
		if got.Name != "Unit matter" || got.Status == StatusClosed || got.ClosedOn != "" {
			t.Fatalf("%s: unaudited change kept: name %q status %q", label, got.Name, got.Status)
		}
		if _, ok := s.LatestClose(m.ID); ok {
			t.Fatalf("%s: close record kept without its audit rows", label)
		}
		if _, ok := s.IdemGet("close-1"); ok {
			t.Fatalf("%s: idempotency key consumed by a failed close", label)
		}
		if n := len(s.Audits()); n != audits {
			t.Fatalf("%s: %d practice audit rows, want %d", label, n, audits)
		}
	}
	check("memory", store)
	if n := count(t, pool, `SELECT count(*) FROM audit_log`); n != ledger {
		t.Fatalf("audit_log %d rows, want %d", n, ledger)
	}
	if n := count(t, pool, `SELECT count(*) FROM practice_records`); n != docs {
		t.Fatalf("practice_records %d rows, want %d", n, docs)
	}
	again, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	check("restart", again)

	// The same key works once the ledger accepts the rows, and the close is audited.
	closed, _, err := svc.CloseMatter(ctx, admin, m.ID, CloseInput{Reason: "done", Acknowledge: true, IdempotencyKey: "close-1"})
	if err != nil || closed.Status != StatusClosed {
		t.Fatal(err, closed.Status)
	}
	if n := count(t, pool, `SELECT count(*) FROM audit_log WHERE entity_id = $1 AND reason LIKE '%done%'`, string(m.ID)); n == 0 {
		t.Fatal("close committed without audit_log rows")
	}
}

// TestConcurrentClosesSerialize: the open-status check and the close write run in one
// unit, so of many concurrent closes exactly one wins and one close record is stored.
func TestConcurrentClosesSerialize(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(1), domain.RoleAdmin, domain.RoleAttorney)
	putUser(t, store.Memory, admin, "Avery Admin")
	area := makeArea(t, svc, admin, "Probate")
	m, err := makeMatterErr(svc, admin, area, "Race matter")
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	errs := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		go func() {
			<-start
			_, _, err := svc.CloseMatter(ctx, admin, m.ID, CloseInput{Reason: "race", Acknowledge: true})
			errs <- err
		}()
	}
	close(start)
	wins := 0
	for i := 0; i < n; i++ {
		err := <-errs
		switch {
		case err == nil:
			wins++
		case !strings.Contains(err.Error(), "already closed"):
			t.Fatalf("unexpected error %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d closes succeeded, want 1", wins)
	}
	if got := count(t, pool, `SELECT count(*) FROM practice_records WHERE kind = 'close'`); got != 1 {
		t.Fatalf("%d close records stored, want 1", got)
	}
}

// TestEnableProjectionBackfillsNotes: a note stored in practice_records before projection
// appears in core.notes after EnableProjection (CORE-36 upgraded-install path).
func TestEnableProjectionBackfillsNotes(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(1), domain.RoleAdmin, domain.RoleAttorney)
	staff := person(tid(2), domain.RoleStaff)
	putUser(t, store.Memory, admin, "Avery Admin")
	putUser(t, store.Memory, staff, "Sam Staff")
	for _, u := range []domain.Principal{admin, staff} {
		name := "Avery Admin"
		if u.UserID == staff.UserID {
			name = "Sam Staff"
		}
		if _, err := pool.ExecContext(ctx, `INSERT INTO users (id, created_at, updated_at, created_by, name, email, roles, active,
default_hourly_rate_cents, contact_id, bar_number, bar_state)
VALUES ($1,0,0,$2,$3,$4,'[]',1,0,NULL,'','') ON CONFLICT DO NOTHING`,
			string(u.UserID), string(domain.SystemUserID), name, string(u.UserID)+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO users (id, created_at, updated_at, created_by, name, email, roles, active,
default_hourly_rate_cents, contact_id, bar_number, bar_state)
VALUES ($1,0,0,$1,'System','system@local','[]',1,0,NULL,'','') ON CONFLICT DO NOTHING`,
		string(domain.SystemUserID)); err != nil {
		t.Fatal(err)
	}

	area := makeArea(t, svc, admin, "Notes Backfill")
	matter := makeMatter(t, svc, admin, area, "Pre-projection notes", "")
	note, err := svc.CreateNote(ctx, staff, NoteInput{MatterID: matter.ID, Title: "Legacy note", Body: "written before projection"})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM notes WHERE id = $1`, string(note.ID)); n != 0 {
		t.Fatalf("core.notes already had the note before EnableProjection: %d", n)
	}
	if err := store.EnableProjection(ctx); err != nil {
		t.Fatal(err)
	}
	var title string
	if err := pool.QueryRowContext(ctx, `SELECT title FROM notes WHERE id = $1`, string(note.ID)).Scan(&title); err != nil {
		t.Fatalf("core.notes empty after EnableProjection: %v", err)
	}
	if title != "Legacy note" {
		t.Fatalf("title %q", title)
	}
}

func TestPublicContactProvenanceSurvivesRestartAndProjection(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnableProjection(ctx); err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	public := domain.Principal{Source: domain.SourceService, ModuleID: "intake", PublicWorkflowID: "verified-workflow", Roles: []domain.Role{domain.RoleStaff}}
	c, err := svc.CreateContact(ctx, public, ContactInput{Kind: KindPerson, GivenName: "Avery", FamilyName: "Sample"})
	if err != nil {
		t.Fatal(err)
	}
	// Even the durable store preserves the original creation provenance on update.
	c.CreatedModuleID, c.CreatedWorkflowID = "claimed-module", "claimed-workflow"
	if err := store.UpdateContact(ctx, c); err != nil {
		t.Fatal(err)
	}
	again, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := again.Contact(ctx, c.ID)
	if err != nil || got.CreatedModuleID != "intake" || got.CreatedWorkflowID != "verified-workflow" {
		t.Fatalf("reload: %+v %v", got, err)
	}
	var module, workflow string
	if err := pool.QueryRowContext(ctx, `SELECT created_module_id,created_workflow_id FROM contacts WHERE id=$1`, string(c.ID)).Scan(&module, &workflow); err != nil {
		t.Fatal(err)
	}
	if module != got.CreatedModuleID || workflow != got.CreatedWorkflowID {
		t.Fatal("projection lost creation provenance")
	}
}
