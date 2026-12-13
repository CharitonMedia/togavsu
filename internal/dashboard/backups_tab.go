package dashboard

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// BackupsAdmin backs the Backups and Updates admin tabs (PRD 6, 8.7): the backup list
// with Back up now and Download, the backup destinations with Add and Test, Restore,
// and the update history with Update now. The core supplies it over the same API
// handlers that answer /api/v1/backups, /api/v1/backup-destinations,
// /api/v1/restores and /api/v1/updates, so the screens, the API and MCP check the
// admin role and write the audit log the same way.
type BackupsAdmin interface {
	// Backups is the Backups tab's data for p.
	Backups(r *http.Request, p domain.Principal) (*BackupsPanel, error)
	// Updates is the Updates tab's data for p.
	Updates(r *http.Request, p domain.Principal) (*UpdatesPanel, error)
	// Act runs one tab form and returns the notice to show.
	Act(r *http.Request, p domain.Principal, action string) (string, error)
}

// BackupsActionPrefix is where the Backups tab's forms post. Restore is multipart and
// can carry a backup archive of many gigabytes, so sign-in (core/ui.go authenticate)
// checks only the session there and reads none of the body; the CSRF token is checked
// by the API calls the restore handler makes with it, before the archive is read.
const BackupsActionPrefix = "/admin/backups/"

// UpdatesActionPrefix is where the Updates tab's form posts.
const UpdatesActionPrefix = "/admin/updates/"

// BackupsUploadBytes caps the Backups tab's form bodies: the largest archive the
// backup upload API takes plus room for the form fields.
const BackupsUploadBytes = 64<<30 + 1<<20

// BackupRow is one backup on the Backups tab.
type BackupRow struct {
	ID                string
	CreatedAt         time.Time
	Kind              string
	Status            string
	Bytes             int64
	Files             bool
	DestinationErrors []string
}

// KindLabel is the plain name of how the backup was made.
func (b BackupRow) KindLabel() string {
	switch b.Kind {
	case "nightly":
		return "Nightly"
	case "manual":
		return "Back up now"
	case "pre_update":
		return "Before an update"
	case "safety":
		return "Before a restore"
	case "imported":
		return "Uploaded file"
	}
	return b.Kind
}

// Size is the archive size in plain units.
func (b BackupRow) Size() string { return byteSize(b.Bytes) }

// DestinationRow is one backup destination on the Backups tab.
type DestinationRow struct {
	ID            string
	Kind          string
	Name          string
	RetentionDays int
}

// KindLabel is the plain name of the destination's kind.
func (d DestinationRow) KindLabel() string {
	switch d.Kind {
	case "local_path":
		return "Folder on this server"
	case "network_path":
		return "Network folder"
	case "s3":
		return "S3 storage"
	case "sftp":
		return "SFTP server"
	}
	return d.Kind
}

// RestoreRow is one restore on the Backups tab.
type RestoreRow struct {
	ID        string
	CreatedAt time.Time
	BackupID  string
	Status    string
	Error     string
	Reenter   []string
	// ModuleData says, per module, whether its data folder was put back.
	ModuleData []string
}

// StatusLabel is the restore's status in plain words.
func (r RestoreRow) StatusLabel() string {
	switch r.Status {
	case "completed":
		return "Finished"
	case "failed":
		return "Failed"
	case "running":
		return "Running"
	case "scheduled":
		return "Waiting for the warning to end"
	}
	return r.Status
}

// WaitingRestore is the restore waiting on its countdown, which the admin can call off.
type WaitingRestore struct {
	StartsAt time.Time
	SetAt    string // its created_at, as the API gives it; the call-off names it
	BackupID string // "" for an uploaded file
	Reason   string
}

// BackupsPanel is the Backups tab's data.
type BackupsPanel struct {
	Backups      []BackupRow
	Destinations []DestinationRow
	Restores     []RestoreRow
	// Carryovers are the work saved after each restore, newest first; CarryError is why
	// they couldn't be read.
	Carryovers []CarryoverSet
	CarryError string
	// Waiting is the restore set to start after its countdown, if one is; the tab shows
	// it with Call off in place of the restore form, which would be refused meanwhile.
	Waiting *WaitingRestore
	// Error is why the lists couldn't be read, such as the supervisor not answering.
	Error string
	// Warn is true when the restore API takes a warning delay (DelayField); the
	// restore form then asks for it in minutes, from DelayMin to DelayMax, filled in
	// with DefaultDelay, the firm's restore warning setting.
	Warn         bool
	DelayField   string
	DefaultDelay int
	DelayMin     int
	DelayMax     int
}

// CarryItemRow is one record on the Work saved after a restore panel: a record staff
// saved after the backup a restore went back to.
type CarryItemRow struct {
	Key      string
	Label    string
	MatterID string
	// MatterName is the matter's number and name, when the matter is in Togavsu now and
	// the admin can see it.
	MatterName string
	// MatterAdded is true when the matter itself was added after the backup and is in
	// the same list.
	MatterAdded bool
	Op          string
	Status      string
	Reason      string
	History     int
	// Needs are the keys of other new work the record can't come back without, such as
	// a file's new version. Its Bring back forms send them with it.
	Needs []string
}

// OpLabel says what staff did to the record after the backup.
func (c CarryItemRow) OpLabel() string {
	switch c.Op {
	case "added":
		return "Added"
	case "changed":
		return "Changed"
	case "deleted":
		return "Deleted"
	}
	return c.Op
}

// StatusLabel is the item's status in plain words.
func (c CarryItemRow) StatusLabel() string {
	switch c.Status {
	case "pending":
		return "Not brought back yet"
	case "applied":
		return "Brought back"
	case "waiting":
		return "Waiting for an update"
	case "conflict":
		return "Changed again since the restore"
	case "left_out":
		return "Left out"
	case "refused":
		return "Can't be brought back"
	}
	return c.Status
}

// CanBringBack is true when Bring back takes the item as it is.
func (c CarryItemRow) CanBringBack() bool { return c.Status == "pending" || c.Status == "left_out" }

// CanLeaveOut is true when the item can be marked left out.
func (c CarryItemRow) CanLeaveOut() bool {
	return c.Status != "applied" && c.Status != "left_out"
}

// CarryGroup is the records of one matter, or of no matter, in a carry-over list.
type CarryGroup struct {
	// Title is the matter's number and name, or a plain line when there is none to show.
	Title string
	// Summary counts the records by kind, such as "2 time entries, 1 trust sign-off".
	Summary string
	Items   []CarryItemRow
}

// CarryJobRow is a carry-over list's latest bring-back.
type CarryJobRow struct {
	ID       string
	Status   string
	Applied  int
	Error    string
	Started  time.Time
	Finished time.Time
	// Restart is set while the core the bring-back stopped hasn't come back healthy.
	Restart bool
}

// StatusLabel says how the bring-back went.
func (j CarryJobRow) StatusLabel() string {
	label := j.statusLabel()
	if j.Restart && j.Status != "running" {
		label += " Togavsu didn't come back healthy afterward and keeps trying to start it; you get an email when it's running again."
	}
	return label
}

func (j CarryJobRow) statusLabel() string {
	switch j.Status {
	case "running":
		return "Bringing records back now. Togavsu restarts for a moment; reload this page in a minute."
	case "completed":
		return fmt.Sprintf("Finished. %s written.", CarryCount(j.Applied, "record"))
	case "failed":
		if j.Error != "" {
			return "Failed, and nothing was written: " + j.Error
		}
		return "Failed, and nothing was written."
	case "interrupted":
		return "Cut off by a restart before it wrote anything. Try again."
	}
	return j.Status
}

// CarryoverSet is one carry-over list: the work saved after the backup a restore went
// back to.
type CarryoverSet struct {
	ID string
	// RestoredAt is when the restore ran; BackupAt is when the backup it went back to was
	// made.
	RestoredAt time.Time
	BackupID   string
	BackupAt   time.Time
	SafetyID   string
	Groups     []CarryGroup
	Job        *CarryJobRow
	// Ready counts the items Bring back all takes; Conflicts the ones it takes only anyway.
	Ready, Conflicts, Open int
	// HistoryReady counts the history rows Bring back all writes now, such as the audit
	// row and timeline event a download of a file that didn't change leaves. They are
	// not listed as items, and they can be all that is left to bring back.
	HistoryReady int
	// Total counts the items.
	Total int
}

// Saved counts the records in the list, in words.
func (s CarryoverSet) Saved() string { return CarryCount(s.Total, "record") }

// HistoryRows counts the history rows Bring back all writes now, in words. The panel
// names them on the Bring back all button when no item is ready.
func (s CarryoverSet) HistoryRows() string { return CarryCount(s.HistoryReady, "history row") }

// Running is true while a bring-back runs.
func (s CarryoverSet) Running() bool { return s.Job != nil && s.Job.Status == "running" }

// NewCarryoverSet groups items by matter, matters by name and the records without one
// last, and counts what the list's buttons act on.
func NewCarryoverSet(s CarryoverSet, items []CarryItemRow) CarryoverSet {
	added := map[string]bool{}
	for _, it := range items {
		if it.Label == "matter" && it.Op == "added" {
			added[it.MatterID] = true
		}
	}
	byMatter := map[string]int{}
	var none []CarryItemRow
	for _, it := range items {
		s.Total++
		switch it.Status {
		case "pending":
			s.Ready++
		case "conflict":
			s.Conflicts++
		}
		if it.CanLeaveOut() {
			s.Open++
		}
		if it.MatterID == "" {
			none = append(none, it)
			continue
		}
		it.MatterAdded = added[it.MatterID]
		i, ok := byMatter[it.MatterID]
		if !ok {
			i = len(s.Groups)
			byMatter[it.MatterID] = i
			s.Groups = append(s.Groups, CarryGroup{Title: carryMatterTitle(it)})
		}
		s.Groups[i].Items = append(s.Groups[i].Items, it)
	}
	sort.SliceStable(s.Groups, func(i, j int) bool { return s.Groups[i].Title < s.Groups[j].Title })
	if len(none) > 0 {
		s.Groups = append(s.Groups, CarryGroup{Title: "Not part of a matter", Items: none})
	}
	for i := range s.Groups {
		s.Groups[i].Summary = carrySummary(s.Groups[i].Items)
	}
	return s
}

// carryMatterTitle names a group by its matter. Carry-over applies no matter walls, so
// every matter in the database now has its name here; one that isn't there gets a
// plain phrase instead.
func carryMatterTitle(it CarryItemRow) string {
	switch {
	case it.MatterName != "":
		return it.MatterName
	case it.MatterAdded:
		return "A matter added after the backup"
	}
	return "A matter no longer in Togavsu"
}

// carrySummary counts records by label in the order they first appear.
func carrySummary(items []CarryItemRow) string {
	var order []string
	n := map[string]int{}
	for _, it := range items {
		if n[it.Label] == 0 {
			order = append(order, it.Label)
		}
		n[it.Label]++
	}
	parts := make([]string, len(order))
	for i, label := range order {
		parts[i] = CarryCount(n[label], label)
	}
	return strings.Join(parts, ", ")
}

// CarryCount is n and the label, plural when n isn't 1: "2 time entries".
func CarryCount(n int, label string) string {
	if n == 1 {
		return "1 " + label
	}
	return fmt.Sprintf("%d %s", n, carryPlural(label))
}

// carryPlural makes a record label plural: its last word, or the word before " in ".
func carryPlural(label string) string {
	if head, tail, ok := strings.Cut(label, " in "); ok {
		return carryPlural(head) + " in " + tail
	}
	i := strings.LastIndex(label, " ") + 1
	word := label[i:]
	switch {
	case word == "":
		return label
	case strings.HasSuffix(word, "y") && len(word) > 1 && !strings.ContainsAny(word[len(word)-2:len(word)-1], "aeiou"):
		word = word[:len(word)-1] + "ies"
	case strings.HasSuffix(word, "s") || strings.HasSuffix(word, "x") || strings.HasSuffix(word, "ch") || strings.HasSuffix(word, "sh"):
		word += "es"
	default:
		word += "s"
	}
	return label[:i] + word
}

// UpdateRow is one line of the update history.
type UpdateRow struct {
	ID        string
	CreatedAt time.Time
	Status    string
	FromImage string
	ToImage   string
	Reason    string
}

// StatusLabel is the update's status in plain words.
func (u UpdateRow) StatusLabel() string {
	switch u.Status {
	case "completed":
		return "Installed"
	case "running":
		return "Running"
	case "aborted":
		return "Stopped"
	}
	return u.Status
}

// UpdatesPanel is the Updates tab's data.
type UpdatesPanel struct {
	Updates []UpdateRow
	Error   string
}

// byteSize writes a byte count the way the Files screens do (internal/files humanBytes).
func byteSize(n int64) string {
	const unit = 1 << 10
	if n < unit {
		return fmt.Sprintf("%d bytes", n)
	}
	v, suffix := float64(n), []string{"KB", "MB", "GB", "TB"}
	i := -1
	for v >= unit && i < len(suffix)-1 {
		v /= unit
		i++
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + " " + suffix[i]
}

func (h *Handler) backupsRoutes(m *http.ServeMux) {
	route := func(prefix, tab string, limit int64) {
		m.HandleFunc("POST "+prefix+"{action}", func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			h.form(func(r *http.Request, p domain.Principal) (string, string, error) {
				back := "/admin?tab=" + tab
				if err := admin(p); err != nil {
					return back, "", err
				}
				if h.Backups == nil {
					return back, "", domain.NotFound(tab)
				}
				notice, err := h.Backups.Act(r, p, tab+"/"+r.PathValue("action"))
				return back, notice, err
			})(w, r)
		})
	}
	route(BackupsActionPrefix, settings.TabBackups, BackupsUploadBytes)
	route(UpdatesActionPrefix, settings.TabUpdates, 1<<20)
}
