package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// backupsAdmin is the Backups and Updates admin tabs (dashboard.BackupsAdmin). Every
// read and every form runs the API's own handler for the same job (GET and POST
// /api/v1/backups, /api/v1/backups/{id}/download by link, /api/v1/backup-destinations,
// /api/v1/backup-uploads, /api/v1/restores and /api/v1/updates) with the admin's own
// session, so the tabs check the admin role, validate, and write the audit log exactly
// as the API does, and can do nothing the API would refuse.
type backupsAdmin struct {
	app *App
}

// restoreDelayField is the POST /api/v1/restores field that sets how long signed-in
// users are warned before a restore starts. The form offers the range of
// backups.restore_warning_minutes, 0 starting at once, and fills in the firm's setting.
const restoreDelayField = "warning_minutes"

// call runs one API call through the API's own handler, as MCP does, as the person
// behind r: their session cookie, or bearer token, and the CSRF token their form
// carried. Each call gets a fresh caller memo, so it authenticates its own request. A
// refused call comes back as the API's own error, which the tab shows.
func (a *backupsAdmin) call(r *http.Request, method, path, ctype string, body io.Reader, out any) error {
	if body == nil {
		body = http.NoBody
	}
	inner, err := http.NewRequestWithContext(context.WithValue(r.Context(), callerKey{}, &callerMemo{}), method, path, body)
	if err != nil {
		return err
	}
	inner.RemoteAddr = r.RemoteAddr
	inner.Host = r.Host
	for _, h := range []string{"Authorization", "Cookie", "X-Forwarded-For", "X-Forwarded-Proto", "User-Agent"} {
		if v := r.Header.Get(h); v != "" {
			inner.Header.Set(h, v)
		}
	}
	if method != http.MethodGet {
		csrf := r.Header.Get("X-CSRF-Token")
		if csrf == "" {
			csrf = r.FormValue("csrf")
		}
		inner.Header.Set("X-CSRF-Token", csrf)
	}
	if ctype != "" {
		inner.Header.Set("Content-Type", ctype)
	}
	rec := httptest.NewRecorder()
	a.app.Handler().ServeHTTP(rec, inner)
	if rec.Code >= http.StatusBadRequest {
		return apiFailure(rec)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(rec.Body.Bytes(), out)
}

// apiFailure turns an API error answer into the error the tab shows, keeping its code
// so a refused admin check stays a refusal.
func apiFailure(rec *httptest.ResponseRecorder) error {
	var e domain.APIError
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	switch {
	case e.Code == "restore_outcome_unknown":
		// The operation may have committed even though the answer was lost.
		e.Message = unknownRestoreMessage
	case e.Code == "not_configured":
		e.Message = "Backups and updates need the supervisor, and this install doesn't have one set up."
	case e.Code == "supervisor_unavailable" || e.Code == "supervisor_error" || rec.Code == http.StatusBadGateway:
		e.Message = "The supervisor didn't answer, so Togavsu couldn't do that. Try again in a minute. If it keeps happening, check that the supervisor container is running."
	case e.Message == "":
		e.Message = "Togavsu couldn't do that. Try again."
	default:
		e.Message = sentence(e.Message)
	}
	if e.Code == "" {
		e.Code = "internal"
	}
	return &e
}

// sentence starts an API message with a capital and ends it with a full stop, as the
// tab's other notices read.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[n:]
	if !strings.HasSuffix(s, ".") && !strings.HasSuffix(s, "?") && !strings.HasSuffix(s, "!") {
		s += "."
	}
	return s
}

// shown keeps a refusal (the admin check) as an error and turns any other failure into
// a line on the tab, so a supervisor that is down still lets the page open.
func shown(err error) (string, error) {
	if err == nil {
		return "", nil
	}
	var api *domain.APIError
	if errors.As(err, &api) {
		switch api.Code {
		case domain.CodeForbidden, domain.CodeUnauthenticated:
			return "", err
		}
		return api.Message, nil
	}
	return "", err
}

type apiList[T any] struct {
	Data []T `json:"data"`
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// Backups is the Backups tab: the backups, the destinations and the restores.
func (a *backupsAdmin) Backups(r *http.Request, p domain.Principal) (*dashboard.BackupsPanel, error) {
	def, err := a.app.intSetting(r.Context(), "backups.restore_warning_minutes")
	if err != nil {
		return nil, err
	}
	rng := restoreWarning()
	v := &dashboard.BackupsPanel{Warn: true, DelayField: restoreDelayField, DefaultDelay: def, DelayMin: int(rng.Min), DelayMax: int(rng.Max)}
	var backups apiList[struct {
		ID                string   `json:"id"`
		CreatedAt         string   `json:"created_at"`
		Kind              string   `json:"kind"`
		Status            string   `json:"status"`
		Bytes             int64    `json:"bytes"`
		Files             bool     `json:"files"`
		DestinationErrors []string `json:"destination_errors"`
	}]
	msg, err := shown(a.call(r, http.MethodGet, "/api/v1/backups", "", nil, &backups))
	if err != nil {
		return nil, err
	}
	if msg != "" {
		v.Error = msg
		return v, nil
	}
	for _, b := range backups.Data {
		v.Backups = append(v.Backups, dashboard.BackupRow{ID: b.ID, CreatedAt: parseTime(b.CreatedAt), Kind: b.Kind, Status: b.Status,
			Bytes: b.Bytes, Files: b.Files, DestinationErrors: b.DestinationErrors})
	}
	var dests apiList[struct {
		ID            string `json:"id"`
		Kind          string `json:"kind"`
		Name          string `json:"name"`
		RetentionDays int    `json:"retention_days"`
	}]
	if msg, err := shown(a.call(r, http.MethodGet, "/api/v1/backup-destinations", "", nil, &dests)); err != nil {
		return nil, err
	} else if msg != "" {
		v.Error = msg
	}
	for _, d := range dests.Data {
		v.Destinations = append(v.Destinations, dashboard.DestinationRow{ID: d.ID, Kind: d.Kind, Name: d.Name, RetentionDays: d.RetentionDays})
	}
	var restores apiList[struct {
		ID         string   `json:"id"`
		CreatedAt  string   `json:"created_at"`
		BackupID   *string  `json:"backup_id"`
		Status     string   `json:"status"`
		Error      string   `json:"error"`
		Reenter    []string `json:"reenter"`
		ModuleData []string `json:"module_data"`
	}]
	if msg, err := shown(a.call(r, http.MethodGet, "/api/v1/restores", "", nil, &restores)); err != nil {
		return nil, err
	} else if msg != "" && v.Error == "" {
		v.Error = msg
	}
	var waiting struct {
		StartsAt  string  `json:"starts_at"`
		CreatedAt string  `json:"created_at"`
		BackupID  *string `json:"backup_id"`
		Reason    string  `json:"reason"`
	}
	err = a.call(r, http.MethodGet, "/api/v1/restores/scheduled", "", nil, &waiting)
	var api *domain.APIError
	switch {
	case err == nil:
		v.Waiting = &dashboard.WaitingRestore{StartsAt: parseTime(waiting.StartsAt), SetAt: waiting.CreatedAt, Reason: waiting.Reason}
		if waiting.BackupID != nil {
			v.Waiting.BackupID = *waiting.BackupID
		}
	case errors.As(err, &api) && api.Code == domain.CodeNotFound:
		// None waits.
	default:
		if msg, err := shown(err); err != nil {
			return nil, err
		} else if v.Error == "" {
			v.Error = msg
		}
	}
	for _, rs := range restores.Data { // the API lists them newest first
		row := dashboard.RestoreRow{ID: rs.ID, CreatedAt: parseTime(rs.CreatedAt), Status: rs.Status, Error: rs.Error, Reenter: rs.Reenter, ModuleData: rs.ModuleData}
		if rs.BackupID != nil {
			row.BackupID = *rs.BackupID
		}
		v.Restores = append(v.Restores, row)
	}
	return v, nil
}

// Updates is the Updates tab: the update history, newest first.
func (a *backupsAdmin) Updates(r *http.Request, p domain.Principal) (*dashboard.UpdatesPanel, error) {
	v := &dashboard.UpdatesPanel{}
	var list apiList[struct {
		ID        string `json:"id"`
		CreatedAt string `json:"created_at"`
		Status    string `json:"status"`
		FromImage string `json:"from_image"`
		ToImage   string `json:"to_image"`
		Reason    string `json:"reason"`
	}]
	msg, err := shown(a.call(r, http.MethodGet, "/api/v1/updates", "", nil, &list))
	if err != nil {
		return nil, err
	}
	v.Error = msg
	for _, u := range list.Data {
		v.Updates = append(v.Updates, dashboard.UpdateRow{ID: u.ID, CreatedAt: parseTime(u.CreatedAt), Status: u.Status,
			FromImage: u.FromImage, ToImage: u.ToImage, Reason: updateReason(u.Reason)})
	}
	return v, nil
}

// updateReason says why an update stopped, in plain words.
func updateReason(code string) string {
	switch code {
	case "signature":
		return "The new version failed its signature check."
	case "digest":
		return "The release didn't name a fixed image."
	case "pull":
		return "The new version couldn't be downloaded."
	case "backup":
		return "The backup before the update failed."
	case "migration", "migrate":
		return "A database change in the new version failed."
	case "health", "unhealthy":
		return "The new version didn't start cleanly, so Togavsu went back."
	case "paused":
		return "Automatic updates were paused."
	case "outside_window":
		return "It was outside the update window."
	case "not_configured":
		return "This install isn't set up to get signed releases."
	}
	return code
}

// Act runs one form on the Backups or Updates tab.
func (a *backupsAdmin) Act(r *http.Request, p domain.Principal, action string) (string, error) {
	switch action {
	case "backups/backup-now":
		var got struct {
			CreatedAt string `json:"created_at"`
			Bytes     int64  `json:"bytes"`
		}
		if err := a.call(r, http.MethodPost, "/api/v1/backups", "application/json", strings.NewReader("{}"), &got); err != nil {
			return "", err
		}
		return "Backup made (" + dashboard.BackupRow{Bytes: got.Bytes}.Size() + "). It's at the top of the list.", nil
	case "backups/destination":
		return a.addDestination(r)
	case "backups/destination-test":
		id := r.FormValue("destination_id")
		if id == "" || strings.ContainsAny(id, "/?#") {
			return "", domain.Invalid("destination_id", "Pick a destination to test.")
		}
		var got struct {
			Name string `json:"name"`
		}
		if err := a.call(r, http.MethodPost, "/api/v1/backup-destinations/"+url.PathEscape(id)+"/test", "application/json", strings.NewReader("{}"), &got); err != nil {
			return "", err
		}
		return got.Name + " passed the test. Togavsu wrote a test file there, read it back and deleted it.", nil
	case "backups/restore":
		return a.restore(r)
	case "backups/cancel-restore":
		// The restore this page showed, so a page left open never calls off a newer one.
		path := "/api/v1/restores/scheduled"
		if at := r.PostFormValue("set_at"); at != "" {
			path += "?" + url.Values{"created_at": {at}}.Encode()
		}
		if err := a.call(r, http.MethodDelete, path, "", nil, nil); err != nil {
			return "", err
		}
		return "Restore called off. Everyone signed in sees that it won't happen.", nil
	case "updates/update-now":
		if err := a.call(r, http.MethodPost, "/api/v1/updates", "application/json", strings.NewReader("{}"), nil); err != nil {
			return "", err
		}
		return "Update started. If there's a newer release, Togavsu backs up, installs it, and is down for a minute or two. Reload this page to see the result in the history.", nil
	}
	return "", domain.NotFound("action")
}

// destinationSettings are the settings each kind of destination takes, as the
// backup destination API names them.
var destinationSettings = map[string][]string{
	"local_path":   {"path"},
	"network_path": {"path"},
	"s3":           {"endpoint", "region", "bucket", "prefix", "access_key", "secret_key"},
	"sftp":         {"host", "port", "user", "identity_file", "known_hosts", "remote_path"},
}

func (a *backupsAdmin) addDestination(r *http.Request) (string, error) {
	kind := r.FormValue("kind")
	keys, ok := destinationSettings[kind]
	if !ok {
		return "", domain.Invalid("kind", "Pick the kind of destination.")
	}
	days, err := strconv.Atoi(strings.TrimSpace(r.FormValue("retention_days")))
	if err != nil {
		return "", domain.Invalid("retention_days", "Enter how many days to keep copies, as a whole number.")
	}
	set := map[string]any{}
	for _, k := range keys {
		v := strings.TrimSpace(r.FormValue(k))
		if v == "" {
			continue
		}
		if k == "port" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return "", domain.Invalid("port", "The port is a whole number from 1 to 65535.")
			}
			set[k] = n
			continue
		}
		set[k] = v
	}
	body, _ := json.Marshal(map[string]any{"kind": kind, "name": r.FormValue("name"), "retention_days": days, "settings": set})
	var saved struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := a.call(r, http.MethodPost, "/api/v1/backup-destinations", "application/json", bytes.NewReader(body), &saved); err != nil {
		return "", err
	}
	// A new destination is tested at once, so a wrong path or key shows now and not on
	// the night the first copy fails.
	if err := a.call(r, http.MethodPost, "/api/v1/backup-destinations/"+url.PathEscape(saved.ID)+"/test", "application/json", strings.NewReader("{}"), nil); err != nil {
		msg := "the test failed"
		var api *domain.APIError
		if errors.As(err, &api) {
			msg = strings.TrimSuffix(api.Message, ".")
		}
		return saved.Name + " is saved, but its test failed: " + msg + ". Fix the destination's settings and click Test.", nil
	}
	return saved.Name + " is saved and passed its test. Every automatic backup gets copied there.", nil
}

// restore starts a restore from a backup this server holds or from an uploaded file.
// The upload goes through POST /api/v1/backup-uploads and the restore through POST
// /api/v1/restores, which checks the passphrase before anyone is interrupted.
func (a *backupsAdmin) restore(r *http.Request) (_ string, err error) {
	fields := map[string]string{}
	token := ""
	defer func() {
		// The form's upload is the form's alone: a refused restore (a wrong passphrase,
		// say) removes it, as a finished restore does, so a retry doesn't leave a second
		// copy of a large archive on the data volume.
		if err != nil {
			a.dropUpload(token)
		}
	}()
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		parts, perr := r.MultipartReader()
		if perr != nil {
			return "", domain.Invalid("archive", "The upload stopped before it finished. Try again.")
		}
		// The form streams. Sign-in checked the session before this handler ran, and
		// read none of the body; the CSRF token comes first in the form and goes with
		// the archive into POST /api/v1/backup-uploads, which checks it and the admin
		// role before it reads a byte, then writes the archive straight to the uploads
		// folder. Nothing lands in a temporary file first.
		for {
			part, nerr := parts.NextPart()
			if errors.Is(nerr, io.EOF) {
				break
			}
			if nerr != nil {
				return "", domain.Invalid("archive", "The upload stopped before it finished. Try again.")
			}
			if part.FormName() != "archive" {
				v, rerr := io.ReadAll(io.LimitReader(part, restoreField+1))
				if rerr != nil || len(v) > restoreField {
					return "", domain.Invalid(part.FormName(), "That form field is too long.")
				}
				fields[part.FormName()] = string(v)
				continue
			}
			if part.FileName() == "" {
				continue
			}
			switch {
			case token != "":
				return "", domain.Invalid("archive", "Choose one backup file.")
			case fields["backup_id"] != "":
				return "", domain.Invalid("backup_id", "Pick a backup on this server or choose a file, not both.")
			}
			if token, err = a.upload(withCSRF(r, fields["csrf"]), part, part.FileName()); err != nil {
				return "", err
			}
		}
		r = withCSRF(r, fields["csrf"])
	} else {
		for _, k := range []string{"confirm", "passphrase", "backup_id", "delay", "reason"} {
			fields[k] = r.FormValue(k)
		}
	}
	if fields["confirm"] != "yes" {
		return "", domain.Invalid("confirm", "Tick the box to confirm the restore replaces everything in Togavsu.")
	}
	pass := fields["passphrase"]
	if pass == "" {
		return "", domain.Invalid("passphrase", "Enter the backup passphrase.")
	}
	in := map[string]any{"passphrase": pass}
	// No delay sent leaves the warning to the firm's setting.
	if d := strings.TrimSpace(fields["delay"]); d != "" {
		minutes, err := strconv.Atoi(d)
		if err != nil {
			return "", domain.Invalid("delay", "Enter how many minutes to warn signed-in users, 0 to start at once.")
		}
		in[restoreDelayField] = minutes
	}
	if reason := strings.TrimSpace(fields["reason"]); reason != "" {
		in["reason"] = reason
	}
	switch backup := fields["backup_id"]; {
	case backup != "" && token != "":
		return "", domain.Invalid("backup_id", "Pick a backup on this server or choose a file, not both.")
	case backup != "":
		in["backup_id"] = backup
	case token != "":
		in["upload_token"] = token
	default:
		return "", domain.Invalid("backup_id", "Pick a backup on this server or choose a downloaded backup file.")
	}
	body, _ := json.Marshal(in)
	var rec struct {
		Status string `json:"status"`
	}
	// The form's upload token is private to it, so a restore that waits and then never
	// starts removes the archive itself.
	r = r.WithContext(context.WithValue(r.Context(), formUploadKey{}, true))
	if err := a.call(r, http.MethodPost, "/api/v1/restores", "application/json", bytes.NewReader(body), &rec); err != nil {
		return "", err
	}
	if rec.Status == "scheduled" {
		return "Restore scheduled. Everyone signed in sees the warning now, and the restore starts when the countdown ends.", nil
	}
	return "Restore started. Togavsu is down until it's done; this page comes back when it is.", nil
}

// restoreField caps each small field of the streamed restore form.
const restoreField = 1 << 12

// withCSRF is r carrying the CSRF token its streamed form held, as the header the API
// checks, so call doesn't parse the form for it.
func withCSRF(r *http.Request, token string) *http.Request {
	c := r.Clone(r.Context())
	c.Header.Set("X-CSRF-Token", token)
	return c
}

// dropUpload removes an archive this form uploaded and its name file.
func (a *backupsAdmin) dropUpload(token string) {
	if !uploadToken.MatchString(token) || a.app.backups == nil {
		return
	}
	a.app.backups.removeUpload(token)
}

// upload sends an archive the admin chose to POST /api/v1/backup-uploads, named by its
// file name the way the API asks, and returns the upload token.
func (a *backupsAdmin) upload(r *http.Request, file io.Reader, filename string) (string, error) {
	name := path.Base(strings.ReplaceAll(filename, `\`, "/"))
	target := "/api/v1/backup-uploads"
	if id := strings.TrimSuffix(name, ".tgbk"); backupID.MatchString(id) {
		target += "?backup_id=" + url.QueryEscape(id)
	}
	var got struct {
		Token string `json:"upload_token"`
	}
	if err := a.call(r, http.MethodPost, target, "application/octet-stream", file, &got); err != nil {
		return "", err
	}
	return got.Token, nil
}
