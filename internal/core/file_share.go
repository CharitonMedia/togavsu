package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// CORE-44 file share links. GET /api/v1/files/{file_id}/share-link (files:read and
// files:share) returns an address that serves one file's current version once, with no
// sign-in, for files.share_link_minutes. A texting module hands it to its provider for
// an outbound picture or PDF.
//
// The address is the credential, so it is shown only in the response that made it. The
// core keeps the SHA-256 of its secret part, never the address. Its creation is audited
// with the file and the expiry only. The fetch path carries the secret, so nothing
// logs request paths for it: the core keeps no access log, and the fetch is never a
// service call (auditServiceCall records paths only for signed-in module calls).

// shareLinkPath is the public prefix of a file share link.
const shareLinkPath = "/share/f/"

// shareTokenBytes is the random length of a link's secret: 32 bytes (a SHA-256's
// length), 43 base64url characters.
const shareTokenBytes = sha256.Size

func (a *App) fileShareRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/files/{file_id}/share-link", a.fileShareLinkJSON)
	m.HandleFunc("GET "+shareLinkPath+"{share_token}", a.fileShareDownload)
}

// shareRoleOK is the operation's role rule: admin, attorney or staff, which a module's
// own service call holds as staff (CORE-30). Clients and accountants are refused.
func shareRoleOK(p domain.Principal) bool {
	return p.HasRole(domain.RoleAdmin) || p.HasRole(domain.RoleAttorney) || p.HasRole(domain.RoleStaff)
}

func (a *App) fileShareLinkJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	link, err := a.CreateFileShareLink(r.Context(), p, domain.ID(r.PathValue("file_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, link)
}

// FileShareLink is the contract's FileShareLink.
type FileShareLink struct {
	URL       string `json:"url"`
	ExpiresAt string `json:"expires_at"`
}

// CreateFileShareLink makes a share link for file id as p. p must be able to read the
// file (role, client scope and attorney-only rules, in the files service) and the file must be live
// and not quarantined.
func (a *App) CreateFileShareLink(ctx context.Context, p domain.Principal, id domain.ID) (FileShareLink, error) {
	if !shareRoleOK(p) {
		return FileShareLink{}, domain.Forbidden("admin, attorney, or staff role is required")
	}
	if a.docs == nil || a.docs.Files == nil {
		return FileShareLink{}, domain.NotFound("file")
	}
	if _, err := a.docs.Files.CheckShareable(ctx, p, id); err != nil {
		return FileShareLink{}, err
	}
	host := strings.TrimSpace(a.domainName)
	if host == "" {
		return FileShareLink{}, domain.Invalid("domain", "This install has no firm domain set, so Togavsu can't make a share link. Set the domain when you install Togavsu.")
	}
	life, err := a.shareLinkLife(ctx)
	if err != nil {
		return FileShareLink{}, err
	}
	raw := make([]byte, shareTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return FileShareLink{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	rowID, err := domain.NewID()
	if err != nil {
		return FileShareLink{}, err
	}
	now := a.now().UTC()
	expires := now.Add(life)
	err = audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
		if _, err := audit.Conn(ctx, a.Pool).ExecContext(ctx, `INSERT INTO core_file_share_links
(id, token_hash, file_id, created_at, expires_at, used_at, created_by, module_id, source) VALUES ($1,$2,$3,$4,$5,0,$6,$7,$8)`,
			string(rowID), hash[:], string(id), now.UnixMicro(), expires.UnixMicro(), string(p.UserID), p.ModuleID, string(p.Source)); err != nil {
			return err
		}
		// The audit row names the file and the expiry. The address is not in it.
		_, err := a.Audit.Record(ctx, p, audit.Change{Entity: "file", EntityID: id, Field: "share_link",
			New: "expires " + domain.FormatUTC(expires), Reason: "file share link " + string(rowID)})
		return err
	})
	if err != nil {
		return FileShareLink{}, err
	}
	return FileShareLink{URL: "https://" + host + shareLinkPath + token, ExpiresAt: domain.FormatUTC(expires)}, nil
}

// shareLinkLife is files.share_link_minutes as a duration. The registry holds it to 1
// to 1440 minutes.
func (a *App) shareLinkLife(ctx context.Context) (time.Duration, error) {
	v, err := a.Settings.Get(ctx, "files.share_link_minutes")
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, errors.New("core: files.share_link_minutes is not a whole number")
	}
	life, err := time.ParseDuration(strconv.Itoa(n) + "m")
	return life, err
}

// errShareGone is a link that was used, ran out, or whose file can't be served now.
var errShareGone = &domain.APIError{Code: domain.CodeGone, Message: "This link no longer works. Ask the firm to send the file again."}

// fileShareDownload serves /share/f/{share_token} with no session: the address is the
// credential. The first GET within the link's time takes it; every later one, and any
// after the time runs out, gets 410. A HEAD request (a texting provider often sends one
// before it fetches a picture) gets the same headers and no body, and leaves the link
// unused. The file goes out with files.ServeShared's protection: a plain preview type
// inline, anything else as a sandboxed attachment, nosniff, and verified as it streams.
func (a *App) fileShareDownload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	token := r.PathValue("share_token")
	if r.Method == http.MethodHead {
		info, err := a.peekFileShare(r.Context(), token)
		if err != nil {
			writeErr(w, err)
			return
		}
		files.SharedHeaders(w, info)
		return
	}
	limit, _ := r.Context().Value(shareLimitKey{}).(*shareLimit)
	dl, err := a.openFileShare(r.Context(), token, limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	files.ServeShared(w, r, dl)
}

// shareLimitKey carries a size limit from a caller, such as /mcp, that can't carry
// a larger file. A larger file is refused and the link stays unused.
type shareLimitKey struct{}

type shareLimit struct {
	max     int64
	refused bool
}

// shareMaker is who made a link and for which file.
type shareMaker struct {
	file domain.ID
	p    domain.Principal
}

// openFileShare takes the link and opens its file as the person or module that made it.
// The take is one atomic update, so two requests at once can't both get the file. The
// take, the checks on the file and the size check share one transaction, so a file
// over limit leaves the link unused. The stored object is opened only after that
// transaction has ended, for the exact version it checked, so a slow or failing storage
// backend never holds a database connection or the link's row. The download is logged
// only once the object has opened, so a missing object uses up the link and raises its
// storage alert but logs no download.
func (a *App) openFileShare(ctx context.Context, token string, limit *shareLimit) (*files.Download, error) {
	if len(token) != base64.RawURLEncoding.EncodedLen(shareTokenBytes) || a.docs == nil || a.docs.Files == nil {
		return nil, domain.NotFound("share link")
	}
	var fits func(int64) bool
	if limit != nil {
		fits = func(size int64) bool { return size <= limit.max }
	}
	var sv files.SharedVersion
	var checkErr error
	err := audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
		row, err := a.shareRow(ctx, token, true)
		if err != nil {
			return err
		}
		// Any refusal after the take still uses up the link, as it always has,
		// except a file over the caller's limit.
		p, err := a.sharePrincipal(ctx, domain.ID(row.user), row.module, domain.ActorSource(row.source))
		if err != nil {
			checkErr = err
			return nil
		}
		sv, checkErr = a.docs.Files.CheckShared(ctx, p, domain.ID(row.file), fits)
		if errors.Is(checkErr, files.ErrShareTooLarge) {
			return checkErr
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, files.ErrShareTooLarge) && limit != nil {
			limit.refused = true
			return nil, domain.Conflict("This file is over the size this caller can carry. The link was not used.")
		}
		return nil, err
	}
	switch {
	case errors.Is(checkErr, errShareGone):
		return nil, checkErr
	case checkErr != nil:
		return nil, shareFileErr(checkErr)
	}
	if beforeShareOpen != nil {
		beforeShareOpen(ctx, token)
	}
	// A missing or changed object raises its storage alert here, apart from
	// any transaction; the link stays used and no download is logged.
	dl, err := a.docs.Files.OpenSharedVersion(audit.Detach(ctx), sv)
	if err != nil {
		return nil, shareFileErr(err)
	}
	return dl, nil
}

// beforeShareOpen, when a test sets it, runs after a share link's transaction has
// ended and before its stored object is opened.
var beforeShareOpen func(ctx context.Context, token string)

// peekFileShare checks the link as openFileShare does, without taking it, and returns
// the current version's details for a HEAD answer.
func (a *App) peekFileShare(ctx context.Context, token string) (files.Download, error) {
	m, err := a.findFileShare(ctx, token, false)
	if err != nil {
		return files.Download{}, err
	}
	info, err := a.docs.Files.StatShared(ctx, m.p, m.file)
	if err != nil {
		return files.Download{}, shareFileErr(err)
	}
	return info, nil
}

// shareFileErr maps a file that is unreadable, trashed, purged or quarantined since the
// link was made to 410.
func shareFileErr(err error) error {
	var api *domain.APIError
	if errors.As(err, &api) {
		return errShareGone
	}
	return err
}

// findFileShare finds a live link by its secret and rebuilds who made it. take marks
// the link used in the same statement that finds it.
func (a *App) findFileShare(ctx context.Context, token string, take bool) (shareMaker, error) {
	if len(token) != base64.RawURLEncoding.EncodedLen(shareTokenBytes) {
		return shareMaker{}, domain.NotFound("share link")
	}
	if a.docs == nil || a.docs.Files == nil {
		return shareMaker{}, domain.NotFound("share link")
	}
	row, err := a.shareRow(ctx, token, take)
	if err != nil {
		return shareMaker{}, err
	}
	p, err := a.sharePrincipal(ctx, domain.ID(row.user), row.module, domain.ActorSource(row.source))
	if err != nil {
		return shareMaker{}, err
	}
	return shareMaker{file: domain.ID(row.file), p: p}, nil
}

type shareRowData struct{ file, user, module, source string }

// shareRow finds a live link by its secret, inside the caller's transaction when it
// has one. take marks the link used in the same statement that finds it.
func (a *App) shareRow(ctx context.Context, token string, take bool) (shareRowData, error) {
	hash := sha256.Sum256([]byte(token))
	now := a.now().UnixMicro()
	q := `SELECT file_id, created_by, module_id, source FROM core_file_share_links
WHERE token_hash = $1 AND used_at = 0 AND expires_at > $2`
	if take {
		q = `UPDATE core_file_share_links SET used_at = $2
WHERE token_hash = $1 AND used_at = 0 AND expires_at > $2 RETURNING file_id, created_by, module_id, source`
	}
	conn := audit.Conn(ctx, a.Pool)
	var row shareRowData
	err := conn.QueryRowContext(ctx, q, hash[:], now).Scan(&row.file, &row.user, &row.module, &row.source)
	if errors.Is(err, sql.ErrNoRows) {
		var issued bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM core_file_share_links WHERE token_hash = $1)`, hash[:]).Scan(&issued); err != nil {
			return row, err
		}
		if !issued {
			return row, domain.NotFound("share link")
		}
		return row, errShareGone
	}
	return row, err
}

// sharePrincipal rebuilds who made a link, as they stand now: a user who is still
// active with their current roles, or a module that is still enabled with files:read
// and files:share approved, acting on its own as staff (CORE-30) or for that user.
func (a *App) sharePrincipal(ctx context.Context, userID domain.ID, moduleID string, source domain.ActorSource) (domain.Principal, error) {
	p := domain.Principal{UserID: userID, ModuleID: moduleID, Source: source}
	if moduleID != "" {
		if a.ext == nil || a.ext.Modules == nil {
			return p, errShareGone
		}
		in, err := a.ext.Modules.Installed(ctx, moduleID)
		if err != nil || !in.Enabled || !in.Approved["files:read"] || !in.Approved["files:share"] {
			return p, errShareGone
		}
	}
	if userID.IsZero() {
		if moduleID == "" {
			return p, errShareGone
		}
		p.Source, p.Roles = domain.SourceService, []domain.Role{domain.RoleStaff}
		return p, nil
	}
	u, err := a.Identity.GetUser(ctx, userID)
	if err != nil || !u.Active {
		return p, errShareGone
	}
	roles, err := domain.ParseRoles(u.Roles)
	if err != nil {
		return p, errShareGone
	}
	p.Roles = roles
	if !shareRoleOK(p) {
		return p, errShareGone
	}
	return p, nil
}
