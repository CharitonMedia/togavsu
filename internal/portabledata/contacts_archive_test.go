package portabledata

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestContactsArchiveRoundTrip(t *testing.T) {
	for _, contacts := range [][]ContactRecord{
		nil,
		{{ID: "0001", Kind: "person", FullName: "Synthetic 名", Archived: true}},
	} {
		var buffer bytes.Buffer
		ctx := context.Background()
		created := time.Date(2026, time.December, 17, 9, 0, 0, 0, time.UTC)
		source := ContactsArchiveSource{System: "togavsu", DatasetID: "synthetic-firm"}
		if err := WriteContactsArchive(ctx, &buffer, "synthetic-export", "dev", created, source, contacts); err != nil {
			t.Fatal(err)
		}
		reader := bytes.NewReader(buffer.Bytes())
		header, err := VerifyCoreSchemas(ctx, reader, reader.Size())
		if err != nil {
			t.Fatal(err)
		}
		if header.Completeness != "partial" || header.ExportID != "synthetic-export" || !header.CreatedAt.Equal(created) {
			t.Fatalf("unexpected header: %+v", header)
		}
		archive, err := zip.NewReader(reader, reader.Size())
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := archive.Open("manifest.json")
		if err != nil {
			t.Fatal(err)
		}
		var gotSource ContactsArchiveSource
		decodeErr := json.NewDecoder(manifest).Decode(&gotSource)
		if err := manifest.Close(); err != nil {
			t.Fatal(err)
		}
		if decodeErr != nil || gotSource != source {
			t.Fatalf("manifest source %+v, %v, want %+v", gotSource, decodeErr, source)
		}
		data, err := archive.Open("data/contacts.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(data)
		for _, want := range contacts {
			var got ContactRecord
			if err := decoder.Decode(&got); err != nil || got != want {
				t.Fatalf("got %+v, %v, want %+v", got, err, want)
			}
		}
		if decoder.More() {
			t.Fatal("unexpected contact record")
		}
		if err := data.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestContactsArchiveRejectsDuplicateAndCanceledExport(t *testing.T) {
	var buffer bytes.Buffer
	created := time.Now().UTC()
	contacts := []ContactRecord{{ID: "same", Kind: "person", FullName: "Ada"}, {ID: "same", Kind: "person", FullName: "Grace"}}
	if err := WriteContactsArchive(context.Background(), &buffer, "synthetic", "dev", created, ContactsArchiveSource{}, contacts); err == nil {
		t.Fatal("accepted duplicate contact ID")
	}
	buffer.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WriteContactsArchive(ctx, &buffer, "synthetic", "dev", created, ContactsArchiveSource{}, nil); !errors.Is(err, context.Canceled) || buffer.Len() != 0 {
		t.Fatalf("canceled write yielded %v and %d bytes", err, buffer.Len())
	}
}

func TestContactsArchiveRejectsInvalidNames(t *testing.T) {
	for _, name := range []string{"", "  Ada", "Ada\nLovelace"} {
		contacts := []ContactRecord{{ID: "c1", Kind: "person", FullName: name}}
		var buffer bytes.Buffer
		if err := WriteContactsArchive(context.Background(), &buffer, "synthetic", "dev", time.Now(), ContactsArchiveSource{}, contacts); err == nil {
			t.Errorf("archive accepted an invalid contact name %q", name)
		}
	}
}
