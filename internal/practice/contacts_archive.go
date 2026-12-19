package practice

import (
	"bytes"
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

func (h *Handler) contactsArchive(w http.ResponseWriter, r *http.Request, p domain.Principal, rows []domain.Contact) {
	ctx := r.Context()
	exportID, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	records := make([]portabledata.ContactRecord, len(rows))
	for i, row := range rows {
		records[i] = portableContact(row)
	}
	version := h.ApplicationVersion
	if version == "" {
		version = "dev"
	}
	archive := contactsZIPBuffer{limit: maxContactsZIPBytes}
	if err := portabledata.WriteContactsArchive(ctx, &archive, string(exportID), version, h.Svc.clock(), records); err != nil {
		writeErr(w, err)
		return
	}
	reader := bytes.NewReader(archive.data.Bytes())
	size := reader.Size()
	if _, err := portabledata.VerifyCoreSchemas(ctx, reader, size); err != nil {
		writeErr(w, err)
		return
	}
	// Recheck the current administrator and the exact projected rows before publication.
	refresh := h.RefreshPrincipal
	if refresh == nil {
		refresh = h.Principal
	}
	current, err := refresh(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if current.UserID != p.UserID || !canDownloadContactsArchive(current) {
		writeErr(w, domain.Forbidden("contact archive is no longer authorized"))
		return
	}
	visible, err := h.Svc.ListContacts(ctx, current)
	if err != nil {
		writeErr(w, err)
		return
	}
	byID := make(map[string]portabledata.ContactRecord, len(visible))
	for _, row := range visible {
		record := portableContact(row)
		byID[record.ID] = record
	}
	for _, record := range records {
		if byID[record.ID] != record {
			writeErr(w, domain.Forbidden("contact archive contents changed; request a new export"))
			return
		}
	}
	if err := h.Svc.record(ctx, current, []change{{
		Entity: "contact_export", EntityID: exportID, Field: "download_zip",
		New: strconv.Itoa(len(records)), SkipEvent: true,
	}}); err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="contacts.zip"`)
	w.Header().Set("Content-Length", fmt.Sprint(size))
	_, _ = io.Copy(w, reader)
}
