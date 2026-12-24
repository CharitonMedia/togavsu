package files

import (
	"context"
	"errors"
	"slices"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// fileStatuses are the statuses MarkStatus takes, in the order the page offers them.
var fileStatuses = []string{"draft", "final", "executed", "filed", "received"}

// versionRow is one line of the file page's Versions panel.
type versionRow struct {
	VersionView
	When, Who string
	Current   bool
	// CanRestore is true on an older version of a file the reader may change. A record
	// file and a trashed one never get it; the service refuses those.
	CanRestore bool
}

// historyRow is one line of the file page's History panel.
type historyRow struct {
	When, Who, What, Old, New string
}

// historyFields names each recorded field the way the page's controls name it.
var historyFields = map[string]string{
	"name": "Name", "folder": "Folder", "status": "Status", "category": "Category", "matter_id": "Matter",
	"contact_id": "Contact", "document_type_id": "Document type", "shared_with_client": "Share with Client",
	"attorney_only": "Restricted", "version": "Version", "trashed_at": "Trash", "purged_at": "Deleted for good",
	"download": "Downloaded", "link": "Link", "rendition": "Copy made", "import_metadata": "Imported",
}

// actorKinds names an actor the page has no person's name for.
var actorKinds = map[string]string{"staff": "Someone at the firm", "client": "The client", "agent": "An agent", "module": "A module", "system": "Togavsu"}

// fileControls fills the file page's Actions, Versions and History panels for p. A
// reader who may not change the file gets the two lists and no control. A client gets
// none of it.
func (h *Handler) fileControls(ctx context.Context, p domain.Principal, f FileView, vs []VersionView, data *pageData) error {
	if clientOnly(p) {
		return nil
	}
	can, err := h.Svc.CanChange(ctx, p, f.ID)
	if err != nil {
		return err
	}
	data.CanChange = can && domain.FirmPerson(p) && f.TrashedAt == nil
	names := map[domain.ID]string{}
	if h.People != nil && domain.FirmPerson(p) {
		if people, err := h.People(ctx); err == nil {
			for _, u := range people {
				names[u.ID] = u.Name
			}
		}
	}
	when := func(at string) string {
		t, err := domain.ParseUTC(at)
		if err != nil {
			return at
		}
		return h.Svc.firmTime(ctx, t).Format("2006-01-02 15:04 MST")
	}
	folders := map[string]string{}
	if f.MatterID != nil {
		if rows, err := h.Svc.Folders(ctx, p, *f.MatterID); err == nil {
			data.Folders = rows
			for _, fo := range rows {
				folders[string(fo.ID)] = fo.Name
			}
		}
	}

	// Newest version first.
	for i := len(vs) - 1; i >= 0; i-- {
		v := vs[i]
		row := versionRow{VersionView: v, When: when(v.CreatedAt), Who: names[v.SavedBy]}
		row.Current = f.CurrentVersionID != nil && v.ID == *f.CurrentVersionID
		row.CanRestore = data.CanChange && !row.Current && !f.Record
		data.VersionRows = append(data.VersionRows, row)
	}

	hist, err := h.Svc.History(ctx, p, f.ID)
	if err != nil {
		return err
	}
	value := func(field, v string) string {
		switch {
		case v == "":
			return ""
		case field == "folder":
			if name, ok := folders[v]; ok {
				return name
			}
			return "A folder that is gone"
		case field == "matter_id":
			// Another matter's number is not shown: the reader may have no access to it.
			if f.MatterID != nil && v == string(*f.MatterID) {
				return "This matter"
			}
			return "Another matter"
		case field == "contact_id":
			return "A contact"
		}
		return v
	}
	for i := len(hist) - 1; i >= 0; i-- {
		e := hist[i]
		row := historyRow{When: when(e.At), Who: actorKinds[e.ActorKind], What: historyFields[e.Field], Old: value(e.Field, e.OldValue), New: value(e.Field, e.NewValue)}
		if e.ActorID != nil && names[*e.ActorID] != "" {
			row.Who = names[*e.ActorID]
		}
		if row.What == "" {
			row.What = e.Field
		}
		data.HistoryRows = append(data.HistoryRows, row)
	}
	if !data.CanChange {
		return nil
	}

	data.Statuses = fileStatuses
	if h.Categories != nil && !f.Library {
		cats, err := h.Categories(ctx, p)
		var api *domain.APIError
		if err != nil && !(errors.As(err, &api) && (api.Code == domain.CodeForbidden || api.Code == domain.CodeNotFound)) {
			return err
		}
		data.Categories = cats
		// A category that was turned off stays in the list while the file has it.
		if f.CategoryID != nil && *f.CategoryID != "" && !slices.ContainsFunc(cats, func(c CategoryOption) bool { return c.Key == *f.CategoryID }) {
			data.Categories = append(data.Categories, CategoryOption{Key: *f.CategoryID})
		}
	}
	// A record file stays on its matter once it has one, and a library file has none.
	if h.Matters != nil && !f.Library && !(f.Record && f.MatterID != nil) {
		if lists, err := h.Matters(ctx, p); err == nil {
			data.Matters, data.CanMove = lists, true
		}
	}
	return nil
}

// IsStatus and IsCategory report what the page's file has now, for the selected choice.
func (d *pageData) IsStatus(status string) bool {
	return d.File != nil && d.File.Status != nil && *d.File.Status == status
}

func (d *pageData) IsCategory(key string) bool {
	return d.File != nil && d.File.CategoryID != nil && *d.File.CategoryID == key
}

// InFolder reports whether the page's file is in the folder.
func (d *pageData) InFolder(id domain.ID) bool {
	return d.File != nil && d.File.FolderID != nil && *d.File.FolderID == id
}
