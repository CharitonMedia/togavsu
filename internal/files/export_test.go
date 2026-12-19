package files

import (
	"database/sql"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestEnv is the synthetic file install used by external package tests.
type TestEnv struct {
	e *env
}

// OpenTestEnv builds one synthetic firm with the file service and its database.
func OpenTestEnv(t *testing.T) *TestEnv {
	t.Helper()
	return &TestEnv{e: newEnv(t)}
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
func (x *TestEnv) OpenMatter() domain.ID   { return x.e.open }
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

// NotifiedVersions copies the after-commit version notices seen so far.
func (x *TestEnv) NotifiedVersions() []VersionCreated {
	x.e.versionMu.Lock()
	defer x.e.versionMu.Unlock()
	return append([]VersionCreated(nil), x.e.versions...)
}

// Arrivals returns the arrival jobs QueueArrival queued in a transaction that
// committed: those whose doc_tender_jobs row exists. A rolled-back import's
// job row is gone with its file, so it is not counted.
func (x *TestEnv) Arrivals(t *testing.T) []VersionCreated {
	t.Helper()
	x.e.versionMu.Lock()
	all := append([]VersionCreated(nil), x.e.arrivals...)
	x.e.versionMu.Unlock()
	var out []VersionCreated
	for _, ev := range all {
		var n int
		if err := x.e.pool.QueryRow(`SELECT count(*) FROM doc_tender_jobs WHERE file_version_id = $1`, string(ev.VersionID)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			out = append(out, ev)
		}
	}
	return out
}

// ArrivalJobs counts the doc_tender_jobs rows written for versionID.
func (x *TestEnv) ArrivalJobs(t *testing.T, versionID domain.ID) int {
	t.Helper()
	var n int
	if err := x.e.pool.QueryRow(`SELECT count(*) FROM doc_tender_jobs WHERE file_version_id = $1`, string(versionID)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// SetArrivalFault makes QueueArrival fail after it wrote its job row. A nil
// function clears it.
func (x *TestEnv) SetArrivalFault(fn func() error) {
	x.e.versionMu.Lock()
	defer x.e.versionMu.Unlock()
	x.e.arrivalFault = fn
}

// SetCommitReplyFault replaces the reply of a commit that create's own
// transaction reached. A nil function clears it.
func SetCommitReplyFault(fn func(error) error) { commitReplyFault = fn }

// SetReconcileFault makes the lost-reply lookup fail. A nil function clears it.
func SetReconcileFault(fn func() error) { reconcileFault = fn }
