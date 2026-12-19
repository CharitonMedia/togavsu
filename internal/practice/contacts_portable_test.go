package practice

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

func TestPortableExportRefusesUnreadableIdentifier(t *testing.T) {
	svc, db := newSvc(t)
	admin := person(tid(9), domain.RoleAdmin)
	putUser(t, db, admin, "Export Admin")
	const plain = "900-70-0099"
	row, err := svc.CreateContact(context.Background(), admin, ContactInput{
		Kind: KindPerson, FullName: "Sealed Person", SSNEIN: plain,
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := svc.db.Contact(context.Background(), row.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored.SSNEINCiphertext = "enc:v1:AQID"
	if err := svc.db.UpdateContact(context.Background(), stored); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	err = svc.WritePortableContacts(context.Background(), admin, PortableContacts{
		ExportID: "exp-unreadable", ApplicationVersion: "dev",
		SourceSystem: "synthetic-system", DatasetID: "synthetic-dataset",
	}, &buf)
	if err == nil || buf.Len() != 0 || !strings.Contains(err.Error(), "could not be read") {
		t.Fatal("unreadable identifier was exported")
	}
	if strings.Contains(err.Error(), plain) || strings.Contains(err.Error(), "enc:v1") || strings.Contains(err.Error(), "AQID") {
		t.Fatal("export error exposed the identifier")
	}
}

func TestPortableExportIncludesContactWithoutIdentifier(t *testing.T) {
	svc, db := newSvc(t)
	admin := person(tid(9), domain.RoleAdmin)
	putUser(t, db, admin, "Export Admin")
	if _, err := svc.CreateContact(context.Background(), admin, ContactInput{
		Kind: KindOrganization, FullName: "No Identifier Org",
	}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := svc.WritePortableContacts(context.Background(), admin, PortableContacts{
		ExportID: "exp-none", ApplicationVersion: "dev",
		SourceSystem: "synthetic-system", DatasetID: "synthetic-dataset",
	}, &buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("No Identifier Org")) || bytes.Contains(buf.Bytes(), []byte(`"ssn_ein":"`)) {
		t.Fatal("contact without an identifier did not export cleanly")
	}
}

func TestPortableExportSnapshotExcludesConcurrentUpdate(t *testing.T) {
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
	putUser(t, store.Memory, admin, "Export Admin")
	row, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, FullName: "Before Snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddEmail(ctx, admin, row.ID, "work", "before.snapshot@example.test", "2020-01-15", true); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{})
	finished := make(chan struct{})
	var once sync.Once
	restore := SetMutationWaitObserver(func() { once.Do(func() { close(started) }) })
	defer restore()
	previous := portableExportAfterContacts
	portableExportAfterContacts = func() {
		go func() {
			defer close(finished)
			_, _ = svc.UpdateContact(context.Background(), admin, row.ID, ContactInput{Kind: KindPerson, FullName: "After Snapshot"})
			_, _ = svc.AddEmail(context.Background(), admin, row.ID, "new", "after.snapshot@example.test", "2020-02-01", false)
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent update was not excluded from the export")
		}
	}
	defer func() { portableExportAfterContacts = previous }()

	var buf bytes.Buffer
	if err := svc.WritePortableContacts(ctx, admin, PortableContacts{
		ExportID: "exp-snapshot", ApplicationVersion: "dev",
		SourceSystem: "synthetic-system", DatasetID: "synthetic-dataset",
	}, &buf); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	if !bytes.Contains(raw, []byte("Before Snapshot")) || !bytes.Contains(raw, []byte("before.snapshot@example.test")) {
		t.Fatal("snapshot missed the committed contact")
	}
	if bytes.Contains(raw, []byte("After Snapshot")) || bytes.Contains(raw, []byte("after.snapshot@example.test")) {
		t.Fatal("archive mixed a concurrent contact revision")
	}
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("concurrent update did not finish after the export")
	}
	var audited bool
	for _, row := range store.Audits() {
		if row.Entry.Entity == "contact_export" && row.Entry.Field == "portable_contacts" && row.Entry.NewValue == "1" {
			audited = true
		}
	}
	if !audited {
		t.Fatal("snapshot export was not audited")
	}
}
