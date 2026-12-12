package dashboard

import (
	"fmt"
	"net/http"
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
