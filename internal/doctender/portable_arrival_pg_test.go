package doctender

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

var errSyntheticQueue = errors.New("synthetic: the arrival job could not be queued")

// arrivalDeadline bounds every portable import and replay below, so a call that
// waits for a second pool connection fails the test instead of hanging it.
const arrivalDeadline = 20 * time.Second

// portableArrival is one approved synthetic original: the commit's
// authorization lock runs in BeforeCommit, as portabledocumentcommit's does,
// and NotifyArrival asks for its Doc Tender job.
func (e *env) portableArrival(source string) files.PortableOriginal {
	body := sha256.Sum256([]byte(motion))
	archive := sha256.Sum256([]byte("synthetic archive " + source))
	svc, admin, matter := e.files, e.admin, e.open
	return files.PortableOriginal{
		Name: "motion-" + source + ".txt", MatterID: matter, MediaType: "text/plain",
		Size: int64(len(motion)), SHA256: hex.EncodeToString(body[:]),
		InstallationID: "synthetic-install", SourceSystem: "synthetic-source", DatasetID: "synthetic-dataset",
		SourceFileID: source, SourceVersionID: source + "-v1", ArchiveSHA256: hex.EncodeToString(archive[:]),
		BeforeCommit: func(ctx context.Context) error {
			auth, err := svc.LockPortableAuthorization(ctx, admin.UserID, admin.UserID, matter, "")
			if err != nil {
				return err
			}
			if !auth.CallerAllowed || !auth.ApproverAllowed || !auth.DestinationOK {
				return fmt.Errorf("synthetic authorization refused: %+v", auth)
			}
			return nil
		},
		NotifyArrival: true,
	}
}

// newArrivalEnv is newEnv with the users column the portable authorization lock
// reads (core migration 1303), which Doc Tender's own test schema leaves out.
func newArrivalEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	if _, err := e.pool.ExecContext(e.ctx, `ALTER TABLE users ADD COLUMN IF NOT EXISTS must_change_password INTEGER NOT NULL DEFAULT 0`); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) importArrival(in files.PortableOriginal) (files.PortableImported, error) {
	ctx, cancel := context.WithTimeout(e.ctx, arrivalDeadline)
	defer cancel()
	started := time.Now()
	got, err := e.files.ImportPortableOriginal(ctx, e.admin, in, strings.NewReader(motion))
	if errors.Is(err, context.DeadlineExceeded) || time.Since(started) >= arrivalDeadline {
		e.t.Fatalf("portable import stalled on the pool: %v after %s", err, time.Since(started))
	}
	return got, err
}

func (e *env) countRows(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRowContext(e.ctx, query, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (e *env) setArrivalFault(fn func() error) {
	e.arrivalMu.Lock()
	defer e.arrivalMu.Unlock()
	e.arrivalFault = fn
}

// oneConnection limits the pool to one connection for the rest of the test: the
// import transaction holds it, so any step that needed a second one would stall.
func (e *env) oneConnection() {
	e.pool.SetMaxOpenConns(1)
	e.t.Cleanup(func() { e.pool.SetMaxOpenConns(0) })
}

// QueueArrival writes only through the import transaction. Outside one it queues
// nothing and says so, rather than writing a job that would not roll back with the
// file.
func TestQueueArrivalRequiresTheFileTransaction(t *testing.T) {
	e := newEnv(t)
	f := e.upload(e.staff, e.open, "motion.txt", "text/plain", []byte(motion))
	before := e.countRows(`SELECT count(*) FROM doc_tender_jobs`)
	err := e.svc.QueueArrival(e.ctx, files.VersionCreated{FileID: f.ID, VersionID: *f.CurrentVersionID, MatterID: e.open, Number: 1, How: "upload", Source: "importer"})
	if !errors.Is(err, errArrivalTransaction) {
		t.Fatalf("outside a transaction: %v", err)
	}
	if e.countRows(`SELECT count(*) FROM doc_tender_jobs`) != before {
		t.Fatal("QueueArrival wrote a job outside the file transaction")
	}
}

// The approved arrival path on a one-connection pool. The Doc Tender job is
// queued on the import transaction's own connection, so the import neither waits
// for a second connection nor leaves a file without its job:
//   - a failure after the job was queued rolls the file, provenance, and job back
//     together, and the retry stores the file with exactly one arrival job;
//   - a restarted worker (another service on the same database) finds and
//     publishes that job with nothing sent after commit;
//   - concurrent replays, and a replay after the job published, queue nothing
//     more: no second arrival and no edit review.
func TestPortableArrivalQueuesWithTheFileOnOneConnection(t *testing.T) {
	e := newArrivalEnv(t)
	e.oneConnection()
	in := e.portableArrival("src-1")

	e.setArrivalFault(func() error { return errSyntheticQueue })
	if _, err := e.importArrival(in); !errors.Is(err, errSyntheticQueue) {
		t.Fatalf("import with a failing queue: %v", err)
	}
	if n := e.countRows(`SELECT count(*) FROM files WHERE source = 'importer'`); n != 0 {
		t.Fatalf("a failed queue left %d files", n)
	}
	if n := e.countRows(`SELECT count(*) FROM portable_document_provenance`); n != 0 {
		t.Fatalf("a failed queue left %d provenance rows", n)
	}
	if n := e.countRows(`SELECT count(*) FROM doc_tender_jobs`); n != 0 {
		t.Fatalf("a rolled-back import left %d Doc Tender jobs", n)
	}

	e.setArrivalFault(nil)
	got, err := e.importArrival(in)
	if err != nil || got.Repeated {
		t.Fatalf("retry %+v %v", got, err)
	}
	if got.File.CurrentVersionID == nil {
		t.Fatal("the imported file has no version")
	}
	fileID, versionID := got.File.ID, *got.File.CurrentVersionID
	var status, reason, jobFile, jobMatter string
	if err := e.pool.QueryRowContext(e.ctx, `SELECT status, reason, file_id, matter_id FROM doc_tender_jobs WHERE file_version_id = $1 AND kind = 'file'`,
		string(versionID)).Scan(&status, &reason, &jobFile, &jobMatter); err != nil {
		t.Fatalf("the committed import has no Doc Tender job: %v", err)
	}
	if status != StatusQueued || reason != reasonArrival || jobFile != string(fileID) || jobMatter != string(e.open) {
		t.Fatalf("arrival job status=%s reason=%s file=%s matter=%s", status, reason, jobFile, jobMatter)
	}
	if n := e.countRows(`SELECT count(*) FROM doc_tender_jobs`); n != 1 {
		t.Fatalf("%d jobs after one arrival", n)
	}

	// The process that committed is gone; another worker drains the queue.
	e.pool.SetMaxOpenConns(0)
	if err := e.worker("worker-after-restart").Drain(e.ctx); err != nil {
		t.Fatalf("restarted worker: %v", err)
	}
	if j := e.jobFor(fileID); j.Status != StatusPublished || j.VersionID != versionID {
		t.Fatalf("after restart the arrival job is %s for %s", j.Status, j.VersionID)
	}
	e.pool.SetMaxOpenConns(1)

	const replays = 4
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]files.PortableImported, replays)
	errs := make([]error, replays)
	for i := 0; i < replays; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			ctx, cancel := context.WithTimeout(e.ctx, arrivalDeadline)
			defer cancel()
			results[i], errs[i] = e.files.ImportPortableOriginal(ctx, e.admin, e.portableArrival("src-1"), strings.NewReader(motion))
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range errs {
		if errs[i] != nil || !results[i].Repeated || results[i].File.ID != fileID {
			t.Fatalf("concurrent replay %d %+v %v", i, results[i], errs[i])
		}
	}
	if again, err := e.importArrival(in); err != nil || !again.Repeated || again.File.ID != fileID {
		t.Fatalf("replay after publish %+v %v", again, err)
	}
	if n := e.countRows(`SELECT count(*) FROM doc_tender_jobs WHERE file_id = $1`, string(fileID)); n != 1 {
		t.Fatalf("replays queued more work: %d jobs for the file", n)
	}
	if n := e.countRows(`SELECT count(*) FROM doc_tender_jobs WHERE reason = $1`, reasonEdit); n != 0 {
		t.Fatalf("a replay after publish queued %d edit reviews", n)
	}
}

// Concurrent first imports of one approved original store one file and one
// arrival job, whether they queue for the one connection or race on several.
// Each loser replays the winner's committed original.
func TestPortableArrivalConcurrentImportsQueueOneJob(t *testing.T) {
	for _, conns := range []int{1, 4} {
		t.Run(fmt.Sprintf("conns=%d", conns), func(t *testing.T) {
			e := newArrivalEnv(t)
			e.pool.SetMaxOpenConns(conns)
			t.Cleanup(func() { e.pool.SetMaxOpenConns(0) })
			const imports = 4
			var wg sync.WaitGroup
			start := make(chan struct{})
			results := make([]files.PortableImported, imports)
			errs := make([]error, imports)
			for i := 0; i < imports; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					ctx, cancel := context.WithTimeout(e.ctx, arrivalDeadline)
					defer cancel()
					results[i], errs[i] = e.files.ImportPortableOriginal(ctx, e.admin, e.portableArrival("src-2"), strings.NewReader(motion))
				}(i)
			}
			close(start)
			wg.Wait()
			created := 0
			var fileID domain.ID
			for i := range errs {
				if errs[i] != nil {
					t.Fatalf("import %d: %v", i, errs[i])
				}
				if !results[i].Repeated {
					created++
				}
				if fileID == "" {
					fileID = results[i].File.ID
				}
				if results[i].File.ID != fileID {
					t.Fatalf("imports stored different files: %s and %s", fileID, results[i].File.ID)
				}
			}
			if created != 1 {
				t.Fatalf("%d imports created the file", created)
			}
			if n := e.countRows(`SELECT count(*) FROM files WHERE source = 'importer'`); n != 1 {
				t.Fatalf("%d files", n)
			}
			if n := e.countRows(`SELECT count(*) FROM doc_tender_jobs WHERE file_id = $1`, string(fileID)); n != 1 {
				t.Fatalf("%d jobs for one arrival", n)
			}
		})
	}
}
