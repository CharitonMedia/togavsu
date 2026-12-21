package practice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

// ponytail: keep up to 32 MiB of ZIP bytes in memory per download.
// Upgrade to core-managed encrypted scratch storage.
// Trigger: a supported export reaches the limit.
const maxContactsZIPBytes = 32 << 20

type contactsZIPBuffer struct {
	data  bytes.Buffer
	limit int
}

func (b *contactsZIPBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.data.Len() {
		return 0, &domain.APIError{Code: "too_large", Message: "Contacts ZIP is too large. Narrow the contact filters and try again."}
	}
	return b.data.Write(p)
}

func canDownloadContactsArchive(p domain.Principal) bool {
	return !p.UserID.IsZero() && p.ModuleID == "" && !p.MustChangePassword && p.HasRole(domain.RoleAdmin) &&
		(p.Source == domain.SourceUI || p.Source == domain.SourceAPIToken)
}

func portableContact(row domain.Contact) portabledata.ContactRecord {
	return portabledata.ContactRecord{
		ID: string(row.ID), Kind: row.Kind, FullName: row.FullName, Archived: row.Archived,
	}
}

func (h *Handler) contactsArchive(w http.ResponseWriter, r *http.Request, p domain.Principal, matches func(*Service, domain.Contact) bool) {
	exportID, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	archive := contactsZIPBuffer{limit: maxContactsZIPBytes}
	build := func(ctx context.Context, snap *Service) error {
		current, count, err := h.buildContactsArchive(r.WithContext(ctx), p, snap, matches, &archive, exportID)
		if err != nil {
			return err
		}
		return snap.record(ctx, current, []change{{
			Entity: "contact_export", EntityID: exportID, Field: "download_zip",
			New: strconv.Itoa(count), SkipEvent: true,
		}})
	}
	if durable, ok := h.Svc.db.(*Durable); ok {
		err = durable.transactAuditSnapshot(r.Context(), h.Svc, build)
	} else {
		err = build(r.Context(), h.Svc)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	reader := bytes.NewReader(archive.data.Bytes())
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="contacts.zip"`)
	w.Header().Set("Content-Length", fmt.Sprint(reader.Size()))
	_, _ = io.Copy(w, reader)
}

func (h *Handler) buildContactsArchive(r *http.Request, p domain.Principal, snap *Service, matches func(*Service, domain.Contact) bool, archive *contactsZIPBuffer, exportID domain.ID) (domain.Principal, int, error) {
	ctx := r.Context()
	rows, err := snap.ListContacts(ctx, p)
	if err != nil {
		return domain.Principal{}, 0, err
	}
	records := make([]portabledata.ContactRecord, 0, len(rows))
	for _, row := range rows {
		if matches(snap, row) {
			records = append(records, portableContact(row))
		}
	}
	version := h.ApplicationVersion
	if version == "" {
		version = "dev"
	}
	var source portabledata.ContactsArchiveSource
	if h.ContactsDatasetID != nil {
		dataset, err := h.ContactsDatasetID(ctx)
		if err != nil {
			return domain.Principal{}, 0, err
		}
		source = portabledata.ContactsArchiveSource{System: "togavsu", DatasetID: dataset}
	}
	if err := portabledata.WriteContactsArchive(ctx, archive, string(exportID), version, snap.clock(), source, records); err != nil {
		if errors.Is(err, portabledata.ErrProjectionLimit) {
			return domain.Principal{}, 0, &domain.APIError{Code: "too_large", Message: "Contacts ZIP is too large. Narrow the contact filters and try again."}
		}
		return domain.Principal{}, 0, err
	}
	reader := bytes.NewReader(archive.data.Bytes())
	size := reader.Size()
	if _, err := portabledata.VerifyCoreSchemas(ctx, reader, size); err != nil {
		return domain.Principal{}, 0, err
	}
	// Recheck the current administrator and the exact projected rows before publication.
	refresh := h.RefreshPrincipal
	if refresh == nil {
		refresh = h.Principal
	}
	current, err := refresh(r)
	if err != nil {
		return domain.Principal{}, 0, err
	}
	if current.UserID != p.UserID || !canDownloadContactsArchive(current) {
		return domain.Principal{}, 0, domain.Forbidden("contact archive is no longer authorized")
	}
	visible, err := snap.ListContacts(ctx, current)
	if err != nil {
		return domain.Principal{}, 0, err
	}
	byID := make(map[string]portabledata.ContactRecord, len(visible))
	for _, row := range visible {
		record := portableContact(row)
		byID[record.ID] = record
	}
	for _, record := range records {
		if byID[record.ID] != record {
			return domain.Principal{}, 0, domain.Forbidden("contact archive contents changed; request a new export")
		}
	}
	return current, len(records), nil
}
