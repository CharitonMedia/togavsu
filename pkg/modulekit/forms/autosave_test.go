package forms

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestAutosavePatchApply(t *testing.T) {
	dst := Answers{"keep": {Value: "1"}}
	trueUnknown := true
	AutosavePatch{Answers: Answers{"a": {Value: "x"}}}.Apply(&dst)
	AutosavePatch{Field: "b", Value: "y"}.Apply(&dst)
	AutosavePatch{Field: "c", Unknown: &trueUnknown}.Apply(&dst)
	if dst.Get("keep").StringValue() != "1" || dst.Get("a").StringValue() != "x" || dst.Get("b").StringValue() != "y" {
		t.Fatalf("dst = %#v", dst)
	}
	if !dst.Get("c").Unknown || dst.Get("c").Value != nil {
		t.Fatalf("unknown answer = %#v", dst["c"])
	}
}

func autosaveDraftRequest(method, id, form string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, "/autosave?echo=1", body)
	r.Header.Set("Origin", "null")
	r.Header.Set(autosaveFormHeader, form)
	header := autosaveDraftHeader
	if method == http.MethodGet {
		header = autosaveCheckHeader
	}
	r.Header.Set(header, id)
	return r
}

func assertAutosaveStatus(t *testing.T, h http.Handler, id, form, want string) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, autosaveDraftRequest(http.MethodGet, id, form, nil))
	if w.Code != http.StatusNoContent || w.Header().Get("X-Togavsu-Autosave") != want || w.Body.Len() != 0 ||
		w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Allow-Origin") != "null" {
		t.Fatalf("check %s: status %d, headers %v, body %q", id, w.Code, w.Header(), w.Body.String())
	}
}

func authorizeTestForm(r *http.Request) (string, error) {
	key := r.Header.Get(autosaveFormHeader)
	if key == "" {
		key = r.URL.Path
	}
	return key, nil
}

func prepareAutosave(t *testing.T, h http.Handler, id, form string) string {
	t.Helper()
	r := autosaveDraftRequest(http.MethodGet, "", form, nil)
	r.Header.Set(autosavePrepareHeader, id)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	revision := w.Header().Get(autosaveRevisionHeader)
	if w.Code != http.StatusNoContent || w.Header().Get("X-Togavsu-Autosave") != "not-saved" || revision == "" {
		t.Fatalf("prepare %s: status %d, headers %v", id, w.Code, w.Header())
	}
	return revision
}

func TestAutosaveDraftArrivingLateDoesNotOverwrite(t *testing.T) {
	var stored Answers
	saves := 0
	h := AutosaveHandlerWithAuthorization(func(_ *http.Request, patch AutosavePatch) (Answers, error) {
		saves++
		patch.Apply(&stored)
		return stored, nil
	}, authorizeTestForm)
	const form = "response:screen"
	oldRevision := prepareAutosave(t, h, "9999999999999.old", form)
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	late := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := autosaveDraftRequest(http.MethodPost, "9999999999999.old", form, reader)
		req.Header.Set(autosaveRevisionHeader, oldRevision)
		req.URL.RawQuery += "&view=earlier"
		h.ServeHTTP(late, req)
	}()
	// Send the start of the old request and hold the rest of its body.
	if _, err := io.WriteString(writer, `{"field":"name",`); err != nil {
		t.Fatal(err)
	}
	assertAutosaveStatus(t, h, "9999999999999.old", form, "not-saved")
	newRevision := prepareAutosave(t, h, "1.new", form)
	const latest = `{"field":"name","value":"New"}`
	w := httptest.NewRecorder()
	req := autosaveDraftRequest(http.MethodPost, "1.new", form, strings.NewReader(latest))
	req.Header.Set(autosaveRevisionHeader, newRevision)
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("X-Togavsu-Autosave") != "saved" {
		t.Fatalf("new draft: status %d, headers %v", w.Code, w.Header())
	}
	if _, err := io.WriteString(writer, `"value":"Old"}`); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
	if late.Code != http.StatusConflict || late.Header().Get("X-Togavsu-Autosave") != "" ||
		stored.Get("name").StringValue() != "New" || saves != 1 {
		t.Fatalf("late draft: status %d, headers %v, stored %v, saves %d", late.Code, late.Header(), stored, saves)
	}
	assertAutosaveStatus(t, h, "9999999999999.old", form, "not-saved")
	assertAutosaveStatus(t, h, "1.new", "another-response:screen", "not-saved")
	assertAutosaveStatus(t, h, "1.new", form, "saved")
}

func TestAutosaveDraftRepeatWhileSaving(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	saves := 0
	h := AutosaveHandlerWithAuthorization(func(_ *http.Request, _ AutosavePatch) (Answers, error) {
		saves++
		if saves == 1 {
			close(started)
			<-release
		}
		return nil, nil
	}, authorizeTestForm)
	revision := prepareAutosave(t, h, "1.draft", "form")
	var wg sync.WaitGroup
	var responses [2]*httptest.ResponseRecorder
	for i := range responses {
		responses[i] = httptest.NewRecorder()
		wg.Go(func() {
			req := autosaveDraftRequest(http.MethodPost, "1.draft", "form", strings.NewReader("name=Avery"))
			req.Header.Set(autosaveRevisionHeader, revision)
			h.ServeHTTP(responses[i], req)
		})
	}
	<-started
	assertAutosaveStatus(t, h, "9000000000000.draft", "form", "not-saved")
	finish()
	wg.Wait()
	for _, w := range responses {
		if w.Code/100 != 2 || w.Header().Get("X-Togavsu-Autosave") != "saved" {
			t.Fatalf("draft: status %d, headers %v", w.Code, w.Header())
		}
	}
	if saves != 1 {
		t.Fatalf("save was called %d times", saves)
	}
	assertAutosaveStatus(t, h, "1.draft", "form", "saved")
	assertAutosaveStatus(t, AutosaveHandler(nil), "1.draft", "form", "not-saved")
}

func TestAutosaveAuthorizesBeforeReceiptAccess(t *testing.T) {
	var receipts, writes int
	authorize := func(r *http.Request) (string, error) {
		key := r.URL.Query().Get("record")
		if key == "" || key != r.Header.Get("X-Test-Viewer") {
			return "", errors.New("access denied")
		}
		return key, nil
	}
	h := autosaveHandler(Form{}, autosaveDrafts{
		check: func(r *http.Request, draft autosaveDraft, _ bool) (autosaveReceipt, error) {
			receipts++
			return autosaveReceipt{saved: AuthorizedAutosaveForm(r) == "case-a"}, nil
		},
		apply: func(r *http.Request, _ autosaveDraft, _ AutosavePatch) (Answers, error) {
			writes++
			if AuthorizedAutosaveForm(r) != "case-a" {
				t.Errorf("save did not receive its authorized form")
			}
			return nil, errAutosaveStale
		},
	}, authorize)
	for _, test := range []struct {
		method, viewer, record, wantAck string
		wantCode                        int
	}{
		{http.MethodGet, "case-b", "case-a", "not-saved", http.StatusNoContent},
		{http.MethodGet, "case-b", "case-b", "not-saved", http.StatusNoContent},
		{http.MethodGet, "case-a", "case-a", "saved", http.StatusNoContent},
		{http.MethodPost, "case-b", "case-a", "", http.StatusForbidden},
		{http.MethodPost, "case-a", "case-a", "", http.StatusConflict},
	} {
		r := autosaveDraftRequest(test.method, "1.draft", "claimed-case-a", strings.NewReader("name=Avery"))
		r.URL.RawQuery += "&record=" + test.record
		r.Header.Set("X-Test-Viewer", test.viewer)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != test.wantCode || w.Header().Get("X-Togavsu-Autosave") != test.wantAck {
			t.Fatalf("%+v: status %d, headers %v", test, w.Code, w.Header())
		}
	}
	if receipts != 2 || writes != 1 {
		t.Fatalf("receipt lookups %d, writes %d", receipts, writes)
	}
}

func TestAutosaveHandlerCompatibility(t *testing.T) {
	var legacy func(AutosaveFunc) http.Handler = AutosaveHandler
	var legacyForm func(Form, AutosaveFunc) http.Handler = AutosaveHandlerForm
	for _, handler := range []http.Handler{legacy(nil), legacyForm(Form{}, nil)} {
		assertAutosaveStatus(t, handler, "1.draft", "form", "not-saved")
	}
}

func TestAutosaveDeniedPreparationIsTerminal(t *testing.T) {
	authorize := func(r *http.Request) (string, error) {
		if r.URL.Query().Get("record") == "private" {
			return "", errors.New("denied")
		}
		return "", nil
	}
	h := AutosaveHandlerFormWithAuthorization(Form{}, nil, authorize)
	for _, header := range []string{autosavePrepareHeader, autosaveCheckHeader} {
		var first *httptest.ResponseRecorder
		for _, record := range []string{"private", "missing"} {
			r := httptest.NewRequest(http.MethodGet, "/autosave?record="+record, nil)
			r.Header.Set(header, "1.draft")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			code, acknowledgment := http.StatusNoContent, "not-saved"
			if header == autosavePrepareHeader {
				code, acknowledgment = http.StatusForbidden, ""
			}
			if w.Code != code || w.Header().Get("X-Togavsu-Autosave") != acknowledgment || w.Header().Get(autosaveRevisionHeader) != "" {
				t.Fatalf("%s %s: status %d, headers %v", header, record, w.Code, w.Header())
			}
			if first != nil && first.Body.String() != w.Body.String() {
				t.Errorf("%s disclosed the record in the response body", header)
			}
			first = w
		}
	}
}

func TestAutosaveReceiptFollowsResolvedForm(t *testing.T) {
	saves := 0
	h := AutosaveHandlerWithAuthorization(func(r *http.Request, _ AutosavePatch) (Answers, error) {
		if AuthorizedAutosaveForm(r) != "response-a" {
			t.Fatal("save reached the wrong response")
		}
		saves++
		return nil, nil
	}, func(r *http.Request) (string, error) {
		return r.URL.Query().Get("record"), nil
	})
	var revision string
	request := func(method, draft, hint, record string) *httptest.ResponseRecorder {
		t.Helper()
		r := autosaveDraftRequest(method, draft, hint, strings.NewReader("name=Avery"))
		r.URL.RawQuery += "&record=" + record
		if draft == "" {
			r.Header.Set(autosavePrepareHeader, "draft-a")
		} else if method == http.MethodPost {
			r.Header.Set(autosaveRevisionHeader, revision)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := request(http.MethodGet, "", "screen-a", "response-a")
	if w.Code != http.StatusNoContent {
		t.Fatalf("prepare: status %d, headers %v", w.Code, w.Header())
	}
	revision = w.Header().Get(autosaveRevisionHeader)
	if w := request(http.MethodPost, "draft-a", "screen-b", "response-a"); w.Header().Get("X-Togavsu-Autosave") != "saved" {
		t.Fatalf("save: status %d, headers %v", w.Code, w.Header())
	}
	if w := request(http.MethodPost, "draft-a", "screen-c", "response-a"); w.Code != http.StatusNoContent {
		t.Fatalf("repeat: status %d, headers %v", w.Code, w.Header())
	}
	if w := request(http.MethodGet, "draft-a", "screen-a", "response-b"); w.Header().Get("X-Togavsu-Autosave") != "not-saved" {
		t.Fatalf("another form: status %d, headers %v", w.Code, w.Header())
	}
	if w := request(http.MethodPost, "unprepared", "screen-a", "response-a"); w.Code != http.StatusConflict {
		t.Fatalf("unprepared draft: status %d, headers %v", w.Code, w.Header())
	}
	if saves != 1 {
		t.Fatalf("save was called %d times", saves)
	}
}

func TestAutosaveCheckFailureDoesNotReportNotSaved(t *testing.T) {
	h := autosaveHandler(Form{}, autosaveDrafts{
		check: func(_ *http.Request, _ autosaveDraft, _ bool) (autosaveReceipt, error) {
			return autosaveReceipt{}, errors.New("receipt lookup failed")
		},
	}, authorizeTestForm)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, autosaveDraftRequest(http.MethodGet, "1.draft", "form", nil))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Togavsu-Autosave") != "" {
		t.Fatalf("failed check: status %d, headers %v", w.Code, w.Header())
	}
}

func TestPostgresAutosaveDraftReceipts(t *testing.T) {
	dsn := testkit.NewDatabase(t, "forms", t.Name())
	conn, err := db.OpenPostgres(dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, `CREATE TABLE autosave_drafts (
		scope text NOT NULL, draft_id text NOT NULL, sequence bigint NOT NULL, saved boolean NOT NULL,
		PRIMARY KEY (scope, draft_id))`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `CREATE TABLE answers (name text)`); err != nil {
		t.Fatal(err)
	}
	saves := 0
	save := func(r *http.Request, tx *sql.Tx, patch AutosavePatch) (Answers, error) {
		saves++
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO answers VALUES ($1)`, patch.Value); err != nil {
			return nil, err
		}
		if patch.Value == "Rollback" {
			return nil, ErrAutosaveTransient
		}
		return nil, nil
	}
	post := func(h http.Handler, id, revision, value string, code int, ack string) {
		t.Helper()
		w := httptest.NewRecorder()
		body := fmt.Sprintf(`{"field":"name","value":%q}`, value)
		req := autosaveDraftRequest(http.MethodPost, id, "form", strings.NewReader(body))
		req.Header.Set(autosaveRevisionHeader, revision)
		h.ServeHTTP(w, req)
		if w.Code != code || w.Header().Get("X-Togavsu-Autosave") != ack {
			t.Fatalf("post %s: status %d, headers %v, body %q", id, w.Code, w.Header(), w.Body.String())
		}
	}
	h := PostgresAutosaveHandlerForm(Form{}, conn, save, authorizeTestForm)
	old := prepareAutosave(t, h, "9000000000000.draft", "form")
	first := prepareAutosave(t, h, "3.draft", "form")
	post(h, "3.draft", first, "Rollback", http.StatusServiceUnavailable, "")
	assertAutosaveStatus(t, h, "3.draft", "form", "not-saved")
	post(h, "3.draft", first, "Avery", http.StatusOK, "saved")
	latest := prepareAutosave(t, h, "1.draft", "form")
	post(h, "1.draft", latest, "Casey", http.StatusOK, "saved")
	h = PostgresAutosaveHandlerForm(Form{}, conn, save, authorizeTestForm)
	assertAutosaveStatus(t, h, "1.draft", "form", "saved")
	post(h, "1.draft", latest, "Repeat latest", http.StatusNoContent, "saved")
	assertAutosaveStatus(t, h, "3.draft", "form", "not-saved")
	post(h, "3.draft", first, "Repeat pruned", http.StatusConflict, "")
	post(h, "9000000000000.draft", old, "Stale", http.StatusConflict, "")
	assertAutosaveStatus(t, h, "9000000000000.draft", "form", "not-saved")
	var names string
	if err := conn.QueryRowContext(ctx, `SELECT string_agg(name, ',' ORDER BY name) FROM answers`).Scan(&names); err != nil {
		t.Fatal(err)
	}
	if names != "Avery,Casey" || saves != 3 {
		t.Fatalf("answers %s, saves %d", names, saves)
	}
	t.Run("ordinary writes and reservation limits", func(t *testing.T) {
		checkAutosaveReservations(t, h)
		var receipts int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM autosave_drafts`).Scan(&receipts); err != nil {
			t.Fatal(err)
		}
		if receipts != 5 { // The latest receipt for each of the five records.
			t.Fatalf("after committing, got %d receipts, want 5", receipts)
		}
	})
}

func TestPostgresAutosaveCommitOutcomes(t *testing.T) {
	dsn := testkit.NewDatabase(t, "forms", t.Name())
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	var loseReply bool
	conn := sql.OpenDB(commitReplyConnector{stdlib.GetConnector(*config), &loseReply})
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	for _, ddl := range []string{
		`CREATE TABLE autosave_drafts (
			scope text NOT NULL, draft_id text NOT NULL, sequence bigint NOT NULL, saved boolean NOT NULL,
			PRIMARY KEY (scope, draft_id))`,
		`CREATE TABLE answers (name text UNIQUE DEFERRABLE INITIALLY DEFERRED)`,
		`INSERT INTO answers VALUES ('existing')`,
	} {
		if _, err := conn.ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	saves := 0
	handler := PostgresAutosaveHandlerForm(Form{}, conn, func(r *http.Request, tx *sql.Tx, patch AutosavePatch) (Answers, error) {
		saves++
		_, err := tx.ExecContext(r.Context(), `INSERT INTO answers VALUES ($1)`, patch.Value)
		return nil, err
	}, authorizeTestForm)
	post := func(id, revision, value string, want int) {
		t.Helper()
		req := autosaveDraftRequest(http.MethodPost, id, "form", strings.NewReader(fmt.Sprintf(`{"field":"name","value":%q}`, value)))
		req.Header.Set(autosaveRevisionHeader, revision)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != want || (res.Header().Get("X-Togavsu-Autosave") == "saved") != (want == http.StatusNoContent) {
			t.Fatalf("post %q: got %d, want %d, headers %v", value, res.Code, want, res.Header())
		}
	}
	post("", "", "existing", http.StatusServiceUnavailable)
	loseReply = true
	post("", "", "ordinary", http.StatusGatewayTimeout)
	revision := prepareAutosave(t, handler, "tagged", "form")
	loseReply = true
	post("tagged", revision, "tagged", http.StatusGatewayTimeout)
	assertAutosaveStatus(t, handler, "tagged", "form", "saved")
	post("tagged", revision, "duplicate", http.StatusNoContent)
	var names string
	if err := conn.QueryRowContext(ctx, `SELECT string_agg(name, ',' ORDER BY name) FROM answers`).Scan(&names); err != nil {
		t.Fatal(err)
	}
	if names != "existing,ordinary,tagged" || saves != 3 {
		t.Fatalf("answers %q, save calls %d", names, saves)
	}
}

// Drop the result after a real COMMIT to model a connection loss at that point.
type commitReplyConnector struct {
	driver.Connector
	loseReply *bool
}

func (c commitReplyConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return commitReplyConn{conn, c.loseReply}, nil
}

type commitReplyConn struct {
	driver.Conn
	loseReply *bool
}

func (c commitReplyConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return commitReplyTx{tx, c.loseReply}, nil
}

type commitReplyTx struct {
	driver.Tx
	loseReply *bool
}

func (tx commitReplyTx) Commit() error {
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	if *tx.loseReply {
		*tx.loseReply = false
		return io.ErrUnexpectedEOF
	}
	return nil
}

func TestMemoryAutosaveOrdinaryWritesAndReservationLimits(t *testing.T) {
	h := AutosaveHandlerWithAuthorization(func(_ *http.Request, patch AutosavePatch) (Answers, error) {
		if patch.Value == "Rollback" {
			return nil, ErrAutosaveTransient
		}
		return nil, nil
	}, authorizeTestForm)
	checkAutosaveReservations(t, h)
}

func checkAutosaveReservations(t *testing.T, h http.Handler) {
	t.Helper()
	write := func(method, id, record, value string, want int, revision ...string) {
		t.Helper()
		body := fmt.Sprintf(`{"field":"name","value":%q}`, value)
		w := httptest.NewRecorder()
		r := autosaveDraftRequest(method, id, record, strings.NewReader(body))
		if len(revision) != 0 {
			r.Header.Set(autosaveRevisionHeader, revision[0])
		}
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s %s: status %d, want %d, body %s", method, record, id, w.Code, want, w.Body.String())
		}
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch} {
		record := "ordinary-" + method
		reserved := prepareAutosave(t, h, "reserved", record)
		write(method, "", record, "Rollback", http.StatusServiceUnavailable)
		write(http.MethodPost, "reserved", record, "After rollback", http.StatusOK, reserved)
		earlier := prepareAutosave(t, h, "earlier", record)
		write(method, "", record, "Ordinary", http.StatusOK)
		write(http.MethodPost, "earlier", record, "Outdated", http.StatusConflict, earlier)
		assertAutosaveStatus(t, h, "reserved", record, "not-saved")
		recreated := prepareAutosave(t, h, "earlier", record)
		if recreated == earlier {
			t.Fatal("a delayed preparation reused a pruned revision")
		}
		write(http.MethodPost, "earlier", record, "Outdated after delayed preparation", http.StatusConflict, earlier)
		write(http.MethodPost, "earlier", record, "Missing revision after delayed preparation", http.StatusConflict)
		write(http.MethodPost, "earlier", record, "Current reservation", http.StatusOK, recreated)
		write(method, "", record, "Current", http.StatusOK)
	}
	const record = "bounded"
	var revisions []string
	for i := 0; i <= autosaveReservationLimit; i++ {
		revisions = append(revisions, prepareAutosave(t, h, fmt.Sprintf("draft-%d", i), record))
	}
	write(http.MethodPost, "draft-0", record, "Evicted", http.StatusConflict, revisions[0])
	write(http.MethodPost, "draft-1", record, "Still reserved", http.StatusOK, revisions[1])
	latest := fmt.Sprintf("draft-%d", autosaveReservationLimit)
	write(http.MethodPost, latest, record, "Latest", http.StatusOK, revisions[autosaveReservationLimit])
	assertAutosaveStatus(t, h, latest, record, "saved")
	assertAutosaveStatus(t, h, "draft-1", record, "not-saved")
	write(http.MethodPost, "draft-2", record, "Pruned", http.StatusConflict, revisions[2])
}

func TestAutosaveHandler(t *testing.T) {
	var stored Answers
	h := AutosaveHandler(func(r *http.Request, patch AutosavePatch) (Answers, error) {
		patch.Apply(&stored)
		return stored, nil
	})
	body := `{"field":"name","value":"Avery"}`
	req := httptest.NewRequest(http.MethodPost, "/autosave", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Togavsu-Autosave"); got != "saved" {
		t.Fatalf("autosave acknowledgment = %q", got)
	}
	if stored.Get("name").StringValue() != "Avery" {
		t.Fatalf("stored = %#v", stored)
	}

	req = httptest.NewRequest(http.MethodPost, "/autosave?echo=1", strings.NewReader(`{"answers":{"email":{"value":"a@example.com"}}}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("echo code = %d", rec.Code)
	}
	if got := rec.Header().Get("X-Togavsu-Autosave"); got != "saved" {
		t.Fatalf("echo acknowledgment = %q", got)
	}
	var got Answers
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Get("email").StringValue() != "a@example.com" {
		t.Fatalf("echo = %#v", got)
	}

	for _, test := range []struct {
		body string
		err  error
		want int
	}{
		{`{`, nil, http.StatusBadRequest},
		{body, errors.New("invalid response"), http.StatusBadRequest},
		{body, fmt.Errorf("storage unavailable: %w", ErrAutosaveTransient), http.StatusServiceUnavailable},
		{body, fmt.Errorf("invalid response: %w", ErrAutosaveRejected), http.StatusUnprocessableEntity},
	} {
		hFail := AutosaveHandler(func(*http.Request, AutosavePatch) (Answers, error) {
			if test.err == nil {
				t.Fatal("invalid body reached save callback")
			}
			return nil, test.err
		})
		rec = httptest.NewRecorder()
		hFail.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(test.body)))
		if rec.Code != test.want {
			t.Fatalf("save error %v: status = %d, want %d", test.err, rec.Code, test.want)
		}
		if got := rec.Header().Get("X-Togavsu-Autosave"); got != "" {
			t.Fatalf("save error %v: acknowledgment = %q", test.err, got)
		}
	}
}

func TestAutosaveHandlerRequiresOneJSONObject(t *testing.T) {
	for _, tc := range []struct {
		name        string
		contentType string
		body        string
		want        int
	}{
		{"object with whitespace", "application/json", `{"field":"name","value":"Avery"}` + " \n\t", http.StatusNoContent},
		{"two objects", "application/json", `{"field":"name","value":"Avery"} {}`, http.StatusBadRequest},
		{"trailing text", "application/json", `{"field":"name","value":"Avery"} garbage`, http.StatusBadRequest},
		{"trailing null", "application/json", `{"field":"name","value":"Avery"} null`, http.StatusBadRequest},
		{"null", "application/json", `null`, http.StatusBadRequest},
		{"array", "application/json", `[]`, http.StatusBadRequest},
		{"mixed case", "Application/JSON; charset=UTF-8", `null`, http.StatusBadRequest},
		{"structured suffix", "Application/Vnd.Togavsu+JSON", `null`, http.StatusBadRequest},
		{"text JSON", "Text/JSON", `null`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := AutosaveHandler(func(*http.Request, AutosavePatch) (Answers, error) {
				calls++
				return nil, nil
			})
			req := httptest.NewRequest(http.MethodPost, "/save", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			res := httptest.NewRecorder()
			h.ServeHTTP(res, req)
			wantCalls := 0
			if tc.want == http.StatusNoContent {
				wantCalls = 1
			}
			if res.Code != tc.want || calls != wantCalls {
				t.Fatalf("status = %d, calls = %d, want %d and %d", res.Code, calls, tc.want, wantCalls)
			}
		})
	}
}

func TestAutosaveHandlerBodyLimit(t *testing.T) {
	for _, tt := range []struct {
		contentType string
		prefix      string
		extra       string
	}{
		{"application/x-www-form-urlencoded", "name=Avery&padding=", "&later=discarded"},
		{"application/json", `{"field":"name","value":"Avery"}`, " "},
	} {
		t.Run(tt.contentType, func(t *testing.T) {
			const limit = 1 << 20
			padding := "x"
			if tt.contentType == "application/json" {
				padding = " "
			}
			body := tt.prefix + strings.Repeat(padding, limit-len(tt.prefix))
			saves := 0
			h := AutosaveHandler(func(*http.Request, AutosavePatch) (Answers, error) {
				saves++
				return nil, nil
			})
			for _, tc := range []struct {
				body string
				code int
				ack  string
			}{
				{body + tt.extra, http.StatusRequestEntityTooLarge, ""},
				{body, http.StatusNoContent, "saved"},
			} {
				req := httptest.NewRequest(http.MethodPost, "/save", strings.NewReader(tc.body))
				req.ContentLength = -1
				req.Header.Set("Content-Type", tt.contentType)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if got := rec.Header().Get("X-Togavsu-Autosave"); rec.Code != tc.code || got != tc.ack {
					t.Errorf("body length %d: got status %d, acknowledgment %q; want %d, %q", len(tc.body), rec.Code, got, tc.code, tc.ack)
				}
			}
			if saves != 1 {
				t.Errorf("save called %d times, want 1", saves)
			}
		})
	}
}

func TestParseFormAnswers(t *testing.T) {
	form := Form{Tracks: []Track{{Screens: []Screen{{Fields: []Field{
		{ID: "name", Type: TypeText, AllowUnknown: true},
		{ID: "addr", Type: TypeAddress},
		{ID: "tags", Type: TypeMultiSelect, Options: []Option{{Value: "x"}, {Value: "y"}}},
		{ID: "ok", Type: TypeBoolean},
	}}}}}}
	got := ParseFormAnswers(form, map[string][]string{
		"name":           {"Avery"},
		"name.__unknown": {"1"},
		"addr.line1":     {"1 Main"},
		"addr.city":      {"Town"},
		"addr.state":     {"MO"},
		"addr.postal":    {"65101"},
		"tags":           {"x", "y"},
		"ok":             {"true"},
	})
	if !got.Get("name").Unknown {
		t.Fatalf("name should be unknown: %#v", got["name"])
	}
	addr := got.Get("addr").AddressValue()
	if addr.Line1 != "1 Main" || addr.City != "Town" || addr.State != "MO" || addr.Postal != "65101" {
		t.Fatalf("addr = %#v", addr)
	}
	if len(got.Get("tags").StringsValue()) != 2 {
		t.Fatalf("tags = %#v", got["tags"])
	}
	if !got.Get("ok").BoolValue() {
		t.Fatal("ok should be true")
	}
}

// TestClearUnknownThenSaveValue: unchecking "I don't know" (hidden 0 + last value)
// clears Unknown so a later value can be stored (Codex P2).
func TestClearUnknownThenSaveValue(t *testing.T) {
	form := Form{Tracks: []Track{{Screens: []Screen{{Fields: []Field{
		{ID: "name", Type: TypeText, AllowUnknown: true},
	}}}}}}
	var buf strings.Builder
	if err := RenderScreen(&buf, form.Tracks[0].Screens[0], Answers{"name": {Unknown: true}}, AudiencePublic, RenderOptions{
		AutosaveURL: "/autosave",
		FormAction:  "/submit",
		CSRFToken:   "tok",
	}); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	if !strings.Contains(html, `name="name.__unknown" value="0"`) || !strings.Contains(html, `name="name.__unknown" value="1"`) {
		t.Fatalf("render must emit hidden 0 + checkbox 1:\n%s", html)
	}
	if !strings.Contains(UnknownToggleJS, ".__unknown") || !strings.Contains(UnknownToggleJS, "disabled") {
		t.Fatal("UnknownToggleJS must toggle disabled on the field controls")
	}

	stored := Answers{"name": {Unknown: true}}
	// Uncheck: HTMX includes hidden 0 (checkbox omitted).
	clear := ParseFormAnswers(form, map[string][]string{
		"name.__unknown": {"0"},
		"csrf":           {"tok"},
	})
	stored = MergeFormSubmit(stored, clear, form)
	if stored.Get("name").Unknown {
		t.Fatalf("explicit 0 must clear Unknown: %#v", stored["name"])
	}
	// Save a real value after clearing.
	save := ParseFormAnswers(form, map[string][]string{
		"name":           {"Avery"},
		"name.__unknown": {"0"},
		"csrf":           {"tok"},
	})
	stored = MergeFormSubmit(stored, save, form)
	if stored.Get("name").Unknown || stored.Get("name").StringValue() != "Avery" {
		t.Fatalf("after clear+save: %#v", stored["name"])
	}
	// Checked again: hidden 0 then checkbox 1 → last wins.
	idk := ParseFormAnswers(form, map[string][]string{
		"name.__unknown": {"0", "1"},
	})
	if !idk.Get("name").Unknown {
		t.Fatalf("0 then 1 must be unknown: %#v", idk["name"])
	}
}

// TestClearUnknownThenSaveValueMasked: unchecking "I don't know" on a masked field
// must clear Unknown while keeping stored ciphertext (Codex P2).
func TestClearUnknownThenSaveValueMasked(t *testing.T) {
	form := Form{Tracks: []Track{{Screens: []Screen{{Fields: []Field{
		{ID: "ssn", Type: TypeMasked, AllowUnknown: true, SecretKey: "forms/ssn"},
	}}}}}}
	cipher := CipherPrefix + "kept-cipher"
	stored := Answers{"ssn": {Unknown: true, Value: cipher}}
	clear := ParseFormAnswers(form, map[string][]string{
		"ssn.__unknown": {"0"},
		"ssn":           {""},
		"csrf":          {"tok"},
	})
	stored = MergeFormSubmit(stored, clear, form)
	if stored.Get("ssn").Unknown {
		t.Fatalf("explicit 0 must clear Unknown on masked: %#v", stored["ssn"])
	}
	if stored.Get("ssn").StringValue() != cipher {
		t.Fatalf("empty masked clear must keep ciphertext: %#v", stored["ssn"])
	}
	save := ParseFormAnswers(form, map[string][]string{
		"ssn":           {"123-45-6789"},
		"ssn.__unknown": {"0"},
		"csrf":          {"tok"},
	})
	stored = MergeFormSubmit(stored, save, form)
	if stored.Get("ssn").Unknown || stored.Get("ssn").StringValue() != "123-45-6789" {
		t.Fatalf("after clear+save masked: %#v", stored["ssn"])
	}

	// Field-level autosave path (AutosavePatch.Apply) must match.
	again := Answers{"ssn": {Unknown: true, Value: cipher}}
	unk := false
	AutosavePatch{form: form, Field: "ssn", Unknown: &unk, Value: ""}.Apply(&again)
	if again.Get("ssn").Unknown || again.Get("ssn").StringValue() != cipher {
		t.Fatalf("AutosavePatch clear unknown masked: %#v", again["ssn"])
	}
}

func TestOfflineQueueJSPresent(t *testing.T) {
	if !strings.Contains(OfflineQueueJS, "localStorage") || !strings.Contains(OfflineQueueJS, "TogavsuFormsOffline") {
		t.Fatal("OfflineQueueJS missing expected pieces")
	}
	if !strings.Contains(OfflineQueueJS, "htmx:beforeSend") || !strings.Contains(OfflineQueueJS, "htmx:configRequest") {
		t.Fatal("OfflineQueueJS must capture the HTMX body for replay")
	}
	if !strings.Contains(OfflineQueueJS, "application/x-www-form-urlencoded") {
		t.Fatal("OfflineQueueJS must replay the whole-form urlencoded body")
	}
	if !strings.Contains(OfflineQueueJS, "data-autosave-masked") {
		t.Fatal("OfflineQueueJS must strip empty masked fields from whole-form posts")
	}
	if !strings.Contains(OfflineQueueJS, "X-CSRF-Token") || !strings.Contains(OfflineQueueJS, "csrfToken") {
		t.Fatal("OfflineQueueJS must carry X-CSRF-Token on enqueue and flush")
	}
	if !strings.Contains(OfflineQueueJS, "var mem") {
		t.Fatal("OfflineQueueJS must keep a memory fallback when localStorage throws on opaque origin")
	}
}

func TestAutosaveHandlerOpaqueCORS(t *testing.T) {
	h := AutosaveHandler(func(*http.Request, AutosavePatch) (Answers, error) {
		return Answers{}, nil
	})
	req := httptest.NewRequest(http.MethodOptions, "/autosave", nil)
	req.Header.Set("Origin", "null")
	req.Header.Set("Access-Control-Request-Method", "POST")
	requested := []string{"x-csrf-token", "hx-request", "if-match", "if-none-match", "if-modified-since", "if-unmodified-since"}
	req.Header.Set("Access-Control-Request-Headers", strings.Join(requested, ","))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight code = %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "null" {
		t.Fatalf("ACAO = %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
	if got := rec.Header().Get("X-Togavsu-Autosave"); got != "" {
		t.Fatalf("preflight acknowledgment = %q", got)
	}
	if got := rec.Header().Get("Access-Control-Expose-Headers"); got != "Retry-After, X-Togavsu-Autosave, X-Togavsu-Autosave-Revision, HX-Redirect, HX-Refresh, HX-Location, HX-Trigger, HX-Trigger-After-Swap, HX-Trigger-After-Settle" {
		t.Fatalf("exposed response headers = %q", got)
	}
	headers := strings.ToLower(rec.Header().Get("Access-Control-Allow-Headers"))
	for _, name := range requested {
		if !strings.Contains(headers, name) {
			t.Errorf("Allow-Headers = %q, missing %q", headers, name)
		}
	}
}

// TestOpaqueOriginOfflineQueueJS runs the Node behavioural check that localStorage
// SecurityError (opaque CSP origin) still queues and flushes with the memory fallback.
func TestOpaqueOriginOfflineQueueJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available for opaque-origin offline queue check")
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no caller")
	}
	script := filepath.Join(filepath.Dir(file), "opaque_origin_test.js")
	out, err := exec.Command(node, script).CombinedOutput()
	if err != nil {
		t.Fatalf("opaque-origin offline queue: %v\n%s", err, out)
	}
}

func TestFormsJSRegressions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available for forms JavaScript checks")
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no caller")
	}
	for _, script := range []string{"offline_queue_test.js", "autosave_htmx_test.js", "repeating_reindex_test.js"} {
		t.Run(script, func(t *testing.T) {
			out, err := exec.Command(node, filepath.Join(filepath.Dir(file), script)).CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v\n%s", script, err, out)
			}
		})
	}
}

func TestOfflineReplayMaskedClearInRepeatingRow(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available for offline replay integration check")
	}
	form := Form{Tracks: []Track{{Screens: []Screen{{Fields: []Field{
		{ID: "kids", Type: TypeRepeating, Fields: []Field{{ID: "masked", Type: TypeMasked}}},
	}}}}}}
	stored := Answers{"kids": {Value: []map[string]Answer{{
		RowIDKey: {Value: "one"},
		"masked": {Value: CipherPrefix + "stored"},
	}}}}
	var mu sync.Mutex
	var posted, persisted []Answer
	handler := AutosaveHandlerFormWithAuthorization(form, func(r *http.Request, patch AutosavePatch) (Answers, error) {
		mu.Lock()
		defer mu.Unlock()
		rows := patch.Answers.Get("kids").RowsValue()
		if len(rows) != 1 || rows[0][RowIDKey].StringValue() != "one" {
			return nil, errors.New("missing repeating row")
		}
		posted = append(posted, rows[0]["masked"])
		if len(posted) <= 2 {
			return nil, fmt.Errorf("storage unavailable: %w", ErrAutosaveTransient)
		}
		if !patch.Offline {
			return nil, errors.New("expected an offline replay")
		}
		patch.Apply(&stored)
		persisted = append(persisted, stored.Get("kids").RowsValue()[0]["masked"])
		return stored, nil
	}, authorizeTestForm)
	server := httptest.NewServer(handler)
	defer server.Close()

	out, err := exec.Command(node, "offline_queue_test.js", server.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("offline replay: %v\n%s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(posted) != 4 || posted[0].Value != ClearMaskedValue ||
		posted[1].Value != ClearMaskedValue || posted[2].Value != ClearMaskedValue || !posted[3].Unknown {
		t.Fatalf("expected two failed clears, replayed clear and checked unknown, got %+v", posted)
	}
	if len(persisted) != 2 || persisted[0].Value != "" || persisted[1].Value != "" {
		t.Fatalf("expected the stored ciphertext to clear and stay cleared, got %+v", persisted)
	}
}

func TestAutosaveHandlerAcceptsFormURLEncoded(t *testing.T) {
	form := Form{Tracks: []Track{{Screens: []Screen{{Fields: []Field{
		{ID: "name", Type: TypeText},
		{ID: "email", Type: TypeEmail},
	}}}}}}
	var stored Answers
	h := AutosaveHandlerForm(form, func(r *http.Request, patch AutosavePatch) (Answers, error) {
		patch.Apply(&stored)
		return stored, nil
	})
	body := "name=Avery&email=a%40example.com"
	req := httptest.NewRequest(http.MethodPost, "/autosave?echo=1", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	if stored.Get("name").StringValue() != "Avery" || stored.Get("email").StringValue() != "a@example.com" {
		t.Fatalf("stored = %#v", stored)
	}
}

func TestAutosaveOfflineReplayDoesNotWipe(t *testing.T) {
	dst := Answers{"name": {Value: "Avery"}}
	AutosavePatch{Offline: true, Field: "name"}.Apply(&dst)
	if dst.Get("name").StringValue() != "Avery" {
		t.Fatalf("offline empty patch wiped value: %#v", dst["name"])
	}
	AutosavePatch{Offline: true, Answers: Answers{"name": {Value: "Blake"}}}.Apply(&dst)
	if dst.Get("name").StringValue() != "Blake" {
		t.Fatalf("offline answers not applied: %#v", dst["name"])
	}
}

// TestAutosaveHXTriggerNameDoesNotErase is the Codex P1: HTMX always sends
// HX-Trigger-Name for the named control; that must not clear the just-saved value.
func TestAutosaveHXTriggerNameDoesNotErase(t *testing.T) {
	var stored Answers
	form := Form{Tracks: []Track{{Screens: []Screen{{Fields: []Field{
		{ID: "name", Type: TypeText},
	}}}}}}
	h := AutosaveHandlerForm(form, func(r *http.Request, patch AutosavePatch) (Answers, error) {
		patch.Apply(&stored)
		return stored, nil
	})
	req := httptest.NewRequest(http.MethodPost, "/autosave", strings.NewReader("name=Avery&csrf=tok"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Trigger-Name", "name")
	req.Header.Set("X-CSRF-Token", "tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	if stored.Get("name").StringValue() != "Avery" {
		t.Fatalf("HX-Trigger-Name erased name: %#v", stored)
	}
	// "I don't know" checkbox triggers as name.__unknown — must not invent a junk key.
	req = httptest.NewRequest(http.MethodPost, "/autosave", strings.NewReader("name.__unknown=1&csrf=tok"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Trigger-Name", "name.__unknown")
	req.Header.Set("X-CSRF-Token", "tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if _, junk := stored["name.__unknown"]; junk {
		t.Fatalf("junk key from HX-Trigger-Name: %#v", stored)
	}
	if !stored.Get("name").Unknown {
		t.Fatalf("unknown not applied: %#v", stored["name"])
	}
}

// TestAutosaveEndToEndHTMXShape renders a form and posts exactly what HTMX would
// send for whole-form autosave (headers included) for a normal field, an
// untouched masked field (omitted from body), and an offline form-urlencoded
// replay; checks stored answers after each.
func TestAutosaveEndToEndHTMXShape(t *testing.T) {
	form := Form{Tracks: []Track{{Screens: []Screen{{Fields: []Field{
		{ID: "name", Type: TypeText, Label: "Name"},
		{ID: "ssn", Type: TypeMasked, Label: "SSN", SecretKey: "forms/ssn"},
	}}}}}}
	sealed := CipherPrefix + "already-sealed"
	stored := Answers{"ssn": {Value: sealed}}

	var buf strings.Builder
	if err := RenderScreen(&buf, form.Tracks[0].Screens[0], stored, AudiencePublic, RenderOptions{
		AutosaveURL: "/autosave",
		FormAction:  "/submit",
		CSRFToken:   "csrf-tok",
	}); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	if !strings.Contains(html, `hx-post="/autosave"`) || !strings.Contains(html, `hx-include="this"`) {
		t.Fatalf("render missing whole-form autosave attrs: %s", html)
	}
	if !strings.Contains(html, `data-autosave-masked="1"`) {
		t.Fatalf("masked field must carry data-autosave-masked: %s", html)
	}
	if strings.Contains(html, `name="ssn" value="`) {
		t.Fatalf("unrevealed masked must render empty: %s", html)
	}

	h := AutosaveHandlerForm(form, func(r *http.Request, patch AutosavePatch) (Answers, error) {
		patch.Apply(&stored)
		return stored, nil
	})

	// 1) Whole form: name changed; empty masked omitted (OfflineQueueJS / configRequest strip).
	req := httptest.NewRequest(http.MethodPost, "/autosave", strings.NewReader("name=Avery&csrf=csrf-tok"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || stored.Get("name").StringValue() != "Avery" {
		t.Fatalf("normal field: code=%d stored=%#v", rec.Code, stored)
	}
	if stored.Get("ssn").StringValue() != sealed {
		t.Fatalf("normal field save must not touch ssn: %#v", stored["ssn"])
	}

	// 2) Whole form with empty masked posted — MergeFormSubmit keeps sealed value.
	req = httptest.NewRequest(http.MethodPost, "/autosave", strings.NewReader("name=Avery&ssn=&csrf=csrf-tok"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || stored.Get("ssn").StringValue() != sealed {
		t.Fatalf("empty masked wiped ssn: code=%d stored=%#v", rec.Code, stored)
	}

	// 3) Offline replay: same whole-form urlencoded shape.
	req = httptest.NewRequest(http.MethodPost, "/autosave", strings.NewReader("name=Blake&csrf=csrf-tok"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Togavsu-Forms-Offline", "1")
	req.Header.Set("X-CSRF-Token", "csrf-tok")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || stored.Get("name").StringValue() != "Blake" {
		t.Fatalf("offline replay: code=%d stored=%#v", rec.Code, stored)
	}
	if stored.Get("ssn").StringValue() != sealed {
		t.Fatalf("offline replay must not touch ssn: %#v", stored["ssn"])
	}
}

func TestParseFormAnswersRepeating(t *testing.T) {
	form := Form{Tracks: []Track{{Screens: []Screen{{Fields: []Field{
		{ID: "kids", Type: TypeRepeating, Fields: []Field{{ID: "name", Type: TypeText}}},
	}}}}}}
	got := ParseFormAnswers(form, map[string][]string{
		"kids[0]." + RowIDKey: {"id-0"},
		"kids[0].name":        {"Ada"},
		"kids[1]." + RowIDKey: {"id-1"},
		"kids[1].name":        {"Bea"},
	})
	rows := got.Get("kids").RowsValue()
	if len(rows) != 2 || rows[0]["name"].StringValue() != "Ada" || rows[1]["name"].StringValue() != "Bea" {
		t.Fatalf("repeating rows = %#v", got["kids"])
	}
	if rowIDOf(rows[0]) != "id-0" || rowIDOf(rows[1]) != "id-1" {
		t.Fatalf("row ids = %#v", rows)
	}
}

func TestParseFormAnswersRejectsHugeRepeatingIndex(t *testing.T) {
	form := Form{Tracks: []Track{{Screens: []Screen{{Fields: []Field{
		{ID: "kids", Type: TypeRepeating, Fields: []Field{{ID: "name", Type: TypeText}}},
	}}}}}}
	got := ParseFormAnswers(form, map[string][]string{
		"kids[0].name":          {"Ada"},
		"kids[2000000000].name": {"Boom"},
		"kids[100].name":        {"TooHigh"}, // MaxRepeatingIndex is 99
	})
	rows := got.Get("kids").RowsValue()
	if len(rows) != 1 || rows[0]["name"].StringValue() != "Ada" {
		t.Fatalf("huge index must not allocate; got %#v", got["kids"])
	}
}

func TestRendererToAutosaveHandler(t *testing.T) {
	form := Form{Tracks: []Track{{Screens: []Screen{{Fields: []Field{
		{ID: "name", Type: TypeText, Label: "Name"},
	}}}}}}
	screen := form.Tracks[0].Screens[0]
	var buf strings.Builder
	if err := RenderScreen(&buf, screen, Answers{}, AudiencePublic, RenderOptions{
		AutosaveURL: "/autosave",
		FormAction:  "/submit",
		CSRFToken:   "tok",
	}); err != nil {
		t.Fatal(err)
	}
	html := buf.String()
	if !strings.Contains(html, `hx-post="/autosave"`) || !strings.Contains(html, `name="name"`) {
		t.Fatalf("render: %s", html)
	}
	var stored Answers
	h := AutosaveHandlerForm(form, func(r *http.Request, patch AutosavePatch) (Answers, error) {
		patch.Apply(&stored)
		return stored, nil
	})
	req := httptest.NewRequest(http.MethodPost, "/autosave", strings.NewReader("name=FromRender"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || stored.Get("name").StringValue() != "FromRender" {
		t.Fatalf("renderer→handler: code=%d stored=%#v", rec.Code, stored)
	}
}
