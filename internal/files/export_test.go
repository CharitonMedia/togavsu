package files

import (
	"database/sql"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestEnv is the synthetic file install used by external package tests.
type TestEnv struct {
	e *env
}

// OpenTestEnv builds one synthetic firm with the file service and its database.
// extra migrations, such as Doc Tender's, are applied with the core and files
// migrations as one ordered set.
func OpenTestEnv(t *testing.T, extra ...db.Migration) *TestEnv {
	t.Helper()
	return &TestEnv{e: newEnv(t, extra...)}
}

func (x *TestEnv) Service() *Service          { return x.e.svc }
func (x *TestEnv) Admin() domain.Principal    { return x.e.admin }
func (x *TestEnv) Pool() *sql.DB              { return x.e.pool }
func (x *TestEnv) Root() string               { return x.e.root }
func (x *TestEnv) Staff() domain.Principal    { return x.e.staff }
func (x *TestEnv) Outsider() domain.Principal { return x.e.outsider }
func (x *TestEnv) Client() domain.Principal   { return x.e.client }
func (x *TestEnv) Accountant() domain.Principal {
	return x.e.accountant
}
func (x *TestEnv) OpenMatter() domain.ID { return x.e.open }

// Now reads the file service's clock, the clock a portable commit checks a
// signed-in caller's session expiry against. Each read moves it on by one
// millisecond, as every read of the service's clock does.
func (x *TestEnv) Now() time.Time { return x.e.clock.now() }

// Advance moves the file service's clock forward by d.
func (x *TestEnv) Advance(d time.Duration) { x.e.clock.advance(d) }
func (x *TestEnv) WalledMatter() domain.ID { return x.e.walled }
func (x *TestEnv) Notified() int {
	x.e.versionMu.Lock()
	defer x.e.versionMu.Unlock()
	return len(x.e.versions)
}

func (x *TestEnv) Create(p domain.Principal, name string, matter domain.ID, body string) FileView {
	return x.e.create(p, NewFile{Name: name, MatterID: matter}, body)
}

// SetPortableImportFault installs the rollback barrier for one import test.
func SetPortableImportFault(fn func() error) { portableImportFault = fn }

// SetPortableReplayVerified installs the hook that runs after a replay has
// checked the stored original, whatever the check found. A nil function
// clears it.
func SetPortableReplayVerified(fn func()) { portableReplayVerified = fn }

// NotifiedVersions copies the after-commit version notices seen so far.
func (x *TestEnv) NotifiedVersions() []VersionCreated {
	x.e.versionMu.Lock()
	defer x.e.versionMu.Unlock()
	return append([]VersionCreated(nil), x.e.versions...)
}

// SetCommitReplyFault replaces the reply of a commit that create's own
// transaction reached. A nil function clears it.
func SetCommitReplyFault(fn func(error) error) { commitReplyFault = fn }

// SetReconcileFault makes the lost-reply lookup fail. A nil function clears it.
func SetReconcileFault(fn func() error) { reconcileFault = fn }

// SetCommitBoundaryFault runs fn as the last step of create's transaction
// body, before the cancellation check that precedes COMMIT. A nil function
// clears it.
func SetCommitBoundaryFault(fn func()) { commitBoundaryFault = fn }
