package modules

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
)

// Module statuses (API contract Module.status, plus the terminal states the runtime
// keeps for history). removed and cancelled never leave the API: List and Get skip them
// and Uninstall answers uninstalling.
const (
	StatusAwaiting     = "awaiting_approval"
	StatusInstalled    = "installed"
	StatusDisabled     = "disabled"
	StatusUninstalling = "uninstalling"
	StatusRemoved      = "removed"
	StatusCancelled    = "cancelled"
)

// Deps wires the module runtime. DB is the core pool the audit store uses, so a state
// change and its audit row commit together.
type Deps struct {
	DB       *sql.DB
	Key      []byte
	Audit    *audit.Service
	Settings Settings
	Matters  domain.MatterReader
	Users    Users
	Tokens   Tokens
	Help     Help
	Widgets  Widgets
	// Nav is the sidebar's module entries; nil leaves the sidebar to the core entries.
	Nav Nav
	// Pages registers enabled modules' layout_pages with the dashboard and serves the
	// module layout calls; nil leaves module screens without per-user layouts.
	Pages   LayoutPages
	Runtime Runtime
	Backups Backups
	// Signing checks package signatures (*marketplace.Service). Nil refuses every
	// install and update, so a composition that leaves it out fails closed.
	Signing Verifier
	// Contacts applies the core contact rule (*practice.Service satisfies it). Nil means
	// no contact-keyed module row is readable, so a composition that leaves it out fails
	// closed.
	Contacts ContactReader
	// SMSParties checks matter access and returns the requested contact's party rows.
	SMSParties func(context.Context, domain.Principal, domain.ID, ...domain.ID) ([]domain.MatterParty, error)
	Phone      func(context.Context, domain.Principal, domain.ID) (domain.ContactPhone, error)
	// BooksContactOK reports whether a books:read module may receive contact.updated for
	// the contact (CORE-02). moduleID is the installed module so the books-reader principal
	// is authenticated. Nil drops every contact.updated for books:read modules.
	BooksContactOK func(ctx context.Context, moduleID string, contactID domain.ID) (bool, error)
	// FileReadable applies the retained file row's current placement policy to events,
	// including events queued after purge; ordinary file reads still refuse purge.
	// Nil fails closed for file.* events that identify a file.
	FileReadable func(ctx context.Context, moduleID string, fileID domain.ID) (bool, error)
	// ReadInvoice checks invoice visibility without marking it viewed. Nil denies client reads.
	ReadInvoice func(context.Context, domain.Principal, domain.ID) error
	// ReadClientTrustEntry checks that the linked contact owns a client ledger entry.
	ReadClientTrustEntry func(context.Context, domain.Principal, domain.ID) error
	// PaymentRecordReadable applies billing's live read policy to contact-only payment
	// extensions and views. Nil refuses those rows.
	PaymentRecordReadable func(context.Context, domain.Principal, domain.ID) (bool, error)
	// PaymentReadable checks money events against their current parent payment policy.
	PaymentReadable func(context.Context, string, domain.Event) (bool, error)
	// EventDetail fills the ids and amount an invoices.* or payments.* delivery carries
	// (CORE-41). Nil sends those events with their record ids only.
	EventDetail            func(context.Context, domain.Event) (EventDetail, error)
	RecordProcessorPayment func(context.Context, domain.Principal, ProcessorPaymentRecord, string, ProcessorPaymentResult, json.RawMessage) (json.RawMessage, error)
	HTTP                   *http.Client
	Now                    func() time.Time
}

// Service is the module runtime (PRD 9).
type Service struct {
	d            Deps
	schemas      *Schemas
	mu           sync.Mutex // serializes lifecycle changes
	cacheMu      sync.RWMutex
	cache        map[string]*Installed
	installedIDs map[string]bool
	// deploys counts each module's container deployments in this process; see Deploys.
	deploys map[string]uint64
	// gates bind bot calls to a deployment; a redeploy cuts off the ones not yet answered.
	gateMu sync.Mutex
	gates  map[string]*deployGate
	// pausedMu guards the latest failed backup resume for each module.
	pausedMu sync.Mutex
	paused   map[string]BackupPause
	aiOnce   sync.Once
	aiErr    error

	// AIBaseURLs overrides provider endpoints, as doctender.Router.BaseURLs does.
	AIBaseURLs map[string]string
	// AIConnections are the connections and jobs from the AI screen.
	AIConnections doctender.Connections

	// setup is the background queue of installs, updates and starts (setup.go).
	setup setupQueue

	inboundOnce sync.Once
	inbound     *inboundRate

	publicOnce sync.Once
	public     *publicRate

	// mailMatchingCheck verifies a match_token on createAiCall (CORE-27).
	mailMatchingCheck func(ctx context.Context, p domain.Principal, credential string) error

	// planEvents records a payment.plans.v1 event in the core (batch 3 PRD 5.8).
	planEvents func(ctx context.Context, ev PlanEvent) error
}

// SetMailMatchingCheck wires CORE-27 mail_matching grant verification for AI calls.
func (s *Service) SetMailMatchingCheck(fn func(ctx context.Context, p domain.Principal, credential string) error) {
	s.mailMatchingCheck = fn
}

// MailAuthKey is the HMAC key for mail match tokens and filing grants (CORE-26, CORE-27).
func (s *Service) MailAuthKey() []byte { return s.subkey("mail-task-auth") }

// Installed is an installed module as the runtime serves it.
type Installed struct {
	ID              string
	Version         string
	Status          string
	Enabled         bool
	Manifest        Manifest
	ApprovedNetwork []NetworkEntry
	NetworkSettings map[string]string // saved values for approved setting-based destinations only
	Approved        map[string]bool
	TokenID         string
}

// New checks dependencies.
func New(d Deps) (*Service, error) {
	if d.DB == nil || len(d.Key) != limits().AESKeyBytes || d.Audit == nil || d.Settings == nil || d.Matters == nil || d.Users == nil || d.Tokens == nil {
		return nil, errors.New("modules: db, 32-byte key, audit, settings, matters, users and tokens are required")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.HTTP == nil {
		d.HTTP = http.DefaultClient
	}
	s := &Service{d: d, schemas: &Schemas{DB: d.DB, Now: d.Now}, cache: map[string]*Installed{}}
	s.schemas.Password = s.dbPassword
	return s, nil
}

// dbPassword is the module's database password from its sealed copy in core.modules, or
// "" when the core holds none (an uninstalled module). It never logs the password.
// The module sessions in Schemas read it here (sessions.go).
func (s *Service) dbPassword(ctx context.Context, module string) (string, error) {
	r, err := scanMod(s.d.DB.QueryRowContext(ctx, `SELECT `+modSelect+` FROM core.modules WHERE id = $1`, module))
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return s.open(r.DBPassword)
}

// twoPhaseCheck refuses a module install, update or migration while Postgres runs with
// max_prepared_transactions at 0, and tells the admins (noteTwoPhase).
func (s *Service) twoPhaseCheck(ctx context.Context) error {
	ready, err := s.noteTwoPhase(ctx)
	if err != nil {
		return err
	}
	if !ready {
		return domain.Conflict(TwoPhaseRestartMessage)
	}
	return nil
}

// noteTwoPhase reads max_prepared_transactions. While it is 0 every active admin has a
// notification with TwoPhaseRestartMessage; once it is on, those notifications go away.
func (s *Service) noteTwoPhase(ctx context.Context) (bool, error) {
	err := s.schemas.TwoPhaseReady(ctx)
	if err == nil {
		_, derr := s.d.DB.ExecContext(ctx, `DELETE FROM core.notifications WHERE kind = $1`, TwoPhaseNoticeKind)
		return true, derr
	}
	if !errors.Is(err, ErrTwoPhaseOff) {
		return false, err
	}
	log.Printf("modules: %s", TwoPhaseRestartMessage)
	// A notice written by an earlier core told the admin to restart. Give it today's text.
	if _, err := s.d.DB.ExecContext(ctx, `UPDATE core.notifications SET title = $2, updated_at = $3 WHERE kind = $1 AND title <> $2`,
		TwoPhaseNoticeKind, TwoPhaseRestartMessage, domain.UnixMicroUTC(s.now())); err != nil {
		return false, err
	}
	admins, err := s.activeAdmins(ctx)
	if err != nil {
		return false, err
	}
	for _, u := range admins {
		id, err := domain.NewID()
		if err != nil {
			return false, err
		}
		if _, err := s.d.DB.ExecContext(ctx, `INSERT INTO core.notifications (id, created_at, updated_at, created_by, user_id, kind, title, link, matter_id, read_at)
SELECT $1, $2, $2, $3, $4, $5, $6, $7, NULL, 0
WHERE NOT EXISTS (SELECT 1 FROM core.notifications WHERE kind = $5 AND user_id = $4)`,
			string(id), domain.UnixMicroUTC(s.now()), string(domain.SystemUserID), u, TwoPhaseNoticeKind, TwoPhaseRestartMessage, "/admin?tab=modules"); err != nil {
			return false, err
		}
	}
	return false, nil
}

// activeAdmins lists the ids of the active users who hold the admin role.
func (s *Service) activeAdmins(ctx context.Context) ([]string, error) {
	rows, err := s.d.DB.QueryContext(ctx, `SELECT id, roles FROM core.users WHERE active = 1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var admins []string
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		roles, perr := domain.ParseRoles(raw)
		if perr == nil && (domain.Principal{Roles: roles}).HasRole(domain.RoleAdmin) {
			admins = append(admins, id)
		}
	}
	return admins, rows.Err()
}

// Schemas exposes the schema owner for the core's delete and merge paths.
func (s *Service) Schemas() *Schemas { return s.schemas }

func (s *Service) now() time.Time { return s.d.Now().UTC() }

// Migrate applies the module runtime's own core migrations in the allocated module and safety blocks to plain,
// a pool without a search_path, as files and billing do.
func Migrate(ctx context.Context, plain *sql.DB) error {
	ms, err := Migrations()
	if err != nil {
		return err
	}
	if err := db.ValidateMigrationVersions(ms); err != nil {
		return err
	}
	return db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms})
}

// --- secrets ---

func (s *Service) subkey(purpose string) []byte {
	mac := hmac.New(sha256.New, s.d.Key)
	mac.Write([]byte("togavsu-modules:" + purpose))
	return mac.Sum(nil)
}

func (s *Service) seal(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	block, err := aes.NewCipher(s.subkey("seal"))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return "v1:" + base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (s *Service) open(sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, "v1:"))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(s.subkey("seal"))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("modules: sealed value is short")
	}
	out, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	return string(out), err
}

// --- access ---

func requireModuleAdmin(p domain.Principal, id string) error {
	if demo.Enabled && !demo.VisitorInstallable(id) {
		return domain.Forbidden(demo.Unavailable)
	}
	return requireAdmin(p)
}

func requireAdmin(p domain.Principal) error {
	if p.Source == domain.SourceModule || p.ModuleID != "" {
		return domain.Forbidden("modules can't manage modules")
	}
	if p.UserID.IsZero() || !p.HasRole(domain.RoleAdmin) {
		return domain.Forbidden("admin role is required")
	}
	return nil
}

// --- rows ---

type modRow struct {
	ID, Name, Version, Status, Source, PackageID, PendingPackageID string
	Enabled                                                        bool
	TokenID, TokenSecret, WebhookSecret, DBRole, DBPassword        string
	SchemaState, LastError, CreatedBy, StartupState, StartupError  string
	CreatedAt, UpdatedAt                                           int64
	// DataQuietSince is when the schema last stopped changing; 0 while the module can
	// write to it (see migration 1001).
	DataQuietSince int64
	// DeleteBackupID is the backup a delete-data uninstall under way checked
	// (migration 2380).
	DeleteBackupID string
	// Price columns store the manifest price (CORE-35); the core never charges them.
	Price ManifestPrice
}

const modCols = `id, name, version, status, enabled, source, package_id, pending_package_id, token_id, token_secret, webhook_secret, db_role, db_password, schema_state, last_error, created_by, created_at, data_quiet_since, price_amount_cents, price_currency, price_interval, price_note, delete_backup_id, startup_state, startup_error`
const modSelect = modCols + `, updated_at`

func (s *Service) q(ctx context.Context) audit.Querier { return audit.Conn(ctx, s.d.DB) }

func scanMod(sc audit.RowScanner) (modRow, error) {
	var r modRow
	var enabled int
	err := sc.Scan(&r.ID, &r.Name, &r.Version, &r.Status, &enabled, &r.Source, &r.PackageID, &r.PendingPackageID, &r.TokenID,
		&r.TokenSecret, &r.WebhookSecret, &r.DBRole, &r.DBPassword, &r.SchemaState, &r.LastError, &r.CreatedBy, &r.CreatedAt, &r.DataQuietSince,
		&r.Price.AmountCents, &r.Price.Currency, &r.Price.Interval, &r.Price.Note, &r.DeleteBackupID, &r.StartupState, &r.StartupError, &r.UpdatedAt)
	r.Enabled = enabled == one
	return r, err
}

func (s *Service) row(ctx context.Context, id string) (modRow, error) {
	r, err := scanMod(s.q(ctx).QueryRowContext(ctx, `SELECT `+modSelect+` FROM core.modules WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return modRow{}, domain.NotFound("module")
	}
	return r, err
}

func (s *Service) installedRow(ctx context.Context, id string) (modRow, error) {
	r, err := s.row(ctx, id)
	if err == nil && r.Status != StatusInstalled && r.Status != StatusDisabled {
		return modRow{}, domain.Conflict("module " + id + " isn't installed")
	}
	return r, err
}

func b2i(b bool) int {
	if b {
		return one
	}
	return zero
}

func (s *Service) saveRow(ctx context.Context, r modRow) error {
	return s.saveRowReturningStamp(ctx, &r)
}

// Bring-up must use the timestamp of its own commit. Rereading it later
// could let an older request claim a newer retry's row and credentials.
func (s *Service) saveRowReturningStamp(ctx context.Context, r *modRow) error {
	at := s.now().UnixMicro()
	price := r.Price.normalize()
	return s.q(ctx).QueryRowContext(ctx, `INSERT INTO core.modules (`+modCols+`, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26)
ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, version = EXCLUDED.version, status = EXCLUDED.status, enabled = EXCLUDED.enabled,
source = EXCLUDED.source, package_id = EXCLUDED.package_id, pending_package_id = EXCLUDED.pending_package_id, token_id = EXCLUDED.token_id,
token_secret = EXCLUDED.token_secret, webhook_secret = EXCLUDED.webhook_secret, db_role = EXCLUDED.db_role, db_password = EXCLUDED.db_password,
schema_state = EXCLUDED.schema_state, last_error = EXCLUDED.last_error, data_quiet_since = EXCLUDED.data_quiet_since,
price_amount_cents = EXCLUDED.price_amount_cents, price_currency = EXCLUDED.price_currency, price_interval = EXCLUDED.price_interval,
price_note = EXCLUDED.price_note, delete_backup_id = EXCLUDED.delete_backup_id, startup_state = EXCLUDED.startup_state, startup_error = EXCLUDED.startup_error, updated_at = GREATEST(EXCLUDED.updated_at, core.modules.updated_at + 1)
RETURNING updated_at`,
		r.ID, r.Name, r.Version, r.Status, b2i(r.Enabled), r.Source, r.PackageID, r.PendingPackageID, r.TokenID, r.TokenSecret,
		r.WebhookSecret, r.DBRole, r.DBPassword, r.SchemaState, r.LastError, r.CreatedBy, r.CreatedAt, r.DataQuietSince,
		price.AmountCents, price.Currency, price.Interval, price.Note, r.DeleteBackupID, r.StartupState, r.StartupError, at).Scan(&r.UpdatedAt)
}

type pkgRow struct {
	ID, Version, Digest, KeyID string
	Manifest                   Manifest
	Archive                    []byte
}

func (s *Service) savePackage(ctx context.Context, p domain.Principal, pkg *Package, key Signer, raw []byte) (string, error) {
	id, err := domain.NewID()
	if err != nil {
		return "", err
	}
	man, err := json.Marshal(pkg.Manifest)
	if err != nil {
		return "", err
	}
	at := s.now().UnixMicro()
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO core.module_packages (id, created_at, updated_at, created_by, module_id, version, digest, key_id, manifest, archive)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, string(id), at, at, string(p.UserID), pkg.Manifest.ID, pkg.Manifest.Version, pkg.PackageDigest(), key.KeyID,
		string(man), base64.StdEncoding.EncodeToString(raw))
	return string(id), err
}

func (s *Service) loadPackage(ctx context.Context, id string) (pkgRow, error) {
	var r pkgRow
	var man, archive string
	err := s.q(ctx).QueryRowContext(ctx, `SELECT id, version, digest, key_id, manifest, archive FROM core.module_packages WHERE id = $1`, id).
		Scan(&r.ID, &r.Version, &r.Digest, &r.KeyID, &man, &archive)
	if errors.Is(err, sql.ErrNoRows) {
		return pkgRow{}, domain.NotFound("module package")
	}
	if err != nil {
		return pkgRow{}, err
	}
	if err := json.Unmarshal([]byte(man), &r.Manifest); err != nil {
		return pkgRow{}, err
	}
	r.Archive, err = base64.StdEncoding.DecodeString(archive)
	return r, err
}

// Permission is one requested scope with the admin's decision.
type PermissionView struct {
	Scope        string        `json:"scope"`
	Reason       string        `json:"reason"`
	Required     bool          `json:"required"`
	Approved     bool          `json:"approved"`
	Network      *NetworkEntry `json:"network,omitempty"`
	NetworkLabel string        `json:"-"`
	Decision     string        `json:"-"`
}

func (s *Service) permissions(ctx context.Context, module string) ([]PermissionView, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT scope, required, decision FROM core.module_permissions WHERE module_id = $1 ORDER BY scope`, module)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PermissionView{}
	for rows.Next() {
		var pv PermissionView
		var req int
		if err := rows.Scan(&pv.Scope, &req, &pv.Decision); err != nil {
			return nil, err
		}
		pv.Required = req == one
		pv.Approved = pv.Decision == "approved"
		out = append(out, pv)
	}
	return out, rows.Err()
}

func (s *Service) putPermission(ctx context.Context, p domain.Principal, module, scope string, required bool, decision string) error {
	id, err := domain.NewID()
	if err != nil {
		return err
	}
	at := s.now().UnixMicro()
	decidedAt := int64(0)
	decidedBy := ""
	if decision != "pending" {
		decidedAt, decidedBy = at, string(p.UserID)
	}
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO core.module_permissions (id, created_at, updated_at, created_by, module_id, scope, required, decision, decided_by, decided_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT (module_id, scope) DO UPDATE SET required = EXCLUDED.required, decision = EXCLUDED.decision,
decided_by = EXCLUDED.decided_by, decided_at = EXCLUDED.decided_at, updated_at = EXCLUDED.updated_at`,
		string(id), at, at, string(p.UserID), module, scope, b2i(required), decision, decidedBy, decidedAt)
	return err
}

// --- audit and events ---

func actorKind(p domain.Principal) string {
	switch {
	case p.Source == domain.SourceSystem:
		return "system"
	case p.Source == domain.SourceModule:
		return "module"
	case p.HasRole(domain.RoleClient) && !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff):
		return "client"
	case p.Source == domain.SourceAPIToken:
		return "agent"
	}
	return "staff"
}

// moduleEntityID is the audit entity id of a module (module ids are slugs, not UUIDs).
func moduleEntityID(module string) domain.ID {
	sum := sha256.Sum256([]byte("module:" + module))
	return domain.ID(fmt.Sprintf("%x", sum[:limits().KeyIDBytes]))
}

func (s *Service) audit(ctx context.Context, p domain.Principal, module, field, old, new, reason string) error {
	_, err := s.d.Audit.Record(ctx, p, audit.Change{Entity: "module:" + module, EntityID: moduleEntityID(module), Field: field, Old: old, New: new, Reason: reason})
	return err
}

// auditRead records that a module looked at something. The row doesn't wait for the disk.
func (s *Service) auditRead(ctx context.Context, p domain.Principal, module, field, what, reason string) error {
	_, err := s.d.Audit.Record(ctx, p, audit.Change{Entity: "module:" + module, EntityID: moduleEntityID(module), Field: field, New: what, Reason: reason, Read: true})
	return err
}

func (s *Service) event(ctx context.Context, p domain.Principal, action, module, summary string, matter domain.ID) error {
	id, err := domain.NewID()
	if err != nil {
		return err
	}
	at := s.now().UnixMicro()
	actor := string(p.UserID)
	if actor == "" {
		actor = p.ModuleID
	}
	var m any
	if !matter.IsZero() {
		m = string(matter)
	}
	_, err = s.q(ctx).ExecContext(ctx, `INSERT INTO core.events (id, created_at, updated_at, created_by, actor_kind, actor_id, action, record_type, record_id, matter_id, summary, client_visible)
VALUES ($1,$2,$3,$4,$5,$6,$7,'module',$8,$9,$10,0)`, string(id), at, at, actor, actorKind(p), actor, action, module, m, summary)
	return err
}

// commit runs fn in one transaction with its audit rows and events.
func (s *Service) commit(ctx context.Context, fn func(ctx context.Context) error) error {
	return audit.WithTx(ctx, s.d.DB, fn)
}

// --- view ---

// View is the API contract's Module.
type View struct {
	ID          string           `json:"id"`
	Source      string           `json:"-"`
	Name        string           `json:"name"`
	Version     string           `json:"version"`
	Enabled     bool             `json:"enabled"`
	Permissions []PermissionView `json:"permissions"`
	Replaces    *string          `json:"replaces"`
	Status      string           `json:"status"`
	// Startup is the actual bring-up: pending_approval, installed, starting, running, or failed.
	Startup string `json:"startup"`
	// Price is the manifest price shown on the install screen (CORE-35). Never charged.
	Price ManifestPrice `json:"price,omitempty"`
	// PriceDisplay is the human text of Price for the admin install screen.
	PriceDisplay string `json:"price_display,omitempty"`
	// PublicPages are manifest public_pages paths (CORE-32), shown at install.
	PublicPages []string `json:"public_pages,omitempty"`
	// PublicOperations are manifest public_operations (CORE-32), shown at install.
	PublicOperations []string `json:"public_operations,omitempty"`
	// LastError is the last failed bring-up (help, widgets, sidebar or container).
	LastError string `json:"last_error"`
	// BackupPaused is set while the module's latest resume after a backup failed, so
	// it still holds its writes; the admin tab flags it.
	BackupPaused *BackupPause `json:"-"`
}

func (s *Service) view(ctx context.Context, r modRow) (View, error) {
	perms, err := s.permissions(ctx, r.ID)
	if err != nil {
		return View{}, err
	}
	var settingSpecs []SettingSpec
	v := View{Source: r.Source, ID: r.ID, Name: r.Name, Version: r.Version, Enabled: r.Enabled, Permissions: perms, Status: r.Status, Startup: startupOf(r), LastError: combinedLastError(r),
		Price: r.Price, PriceDisplay: r.Price.Display(), BackupPaused: s.backupPause(r.ID)}
	if r.PackageID != "" {
		pkg, err := s.loadPackage(ctx, r.PackageID)
		if err != nil {
			return View{}, err
		}
		settingSpecs = append(settingSpecs, pkg.Manifest.Settings...)
		for _, declared := range pkg.Manifest.requests() {
			for i := range v.Permissions {
				if v.Permissions[i].Scope == declared.Scope {
					v.Permissions[i].Reason = declared.Reason
					v.Permissions[i].Required = declared.IsRequired()
					if entry, ok := networkRequest(declared.Scope, declared.Reason, declared.Required); ok {
						v.Permissions[i].Network = &entry
						v.Permissions[i].NetworkLabel = entry.Description(pkg.Manifest.Settings)
					}
				}
			}
		}
		if pkg.Manifest.Replaces != "" {
			rep := pkg.Manifest.Replaces
			v.Replaces = &rep
		}
		if !pkg.Manifest.Price.empty() {
			v.Price = pkg.Manifest.Price
			v.PriceDisplay = pkg.Manifest.Price.Display()
		}
		for _, pg := range pkg.Manifest.PublicPages {
			path := strings.TrimSpace(pg.Path)
			if path == "" {
				continue
			}
			v.PublicPages = append(v.PublicPages, path)
		}
		v.PublicOperations = append([]string{}, pkg.Manifest.PublicOperations...)
	}
	// Pending updates ask for decisions about the candidate signed manifest.
	if r.PendingPackageID != "" {
		candidate, err := s.loadPackage(ctx, r.PendingPackageID)
		if err != nil {
			return View{}, err
		}
		settingSpecs = append(settingSpecs, candidate.Manifest.Settings...)
		for _, declared := range candidate.Manifest.requests() {
			for i := range v.Permissions {
				if v.Permissions[i].Scope == declared.Scope {
					v.Permissions[i].Reason = declared.Reason
					v.Permissions[i].Required = declared.IsRequired()
					if entry, ok := networkRequest(declared.Scope, declared.Reason, declared.Required); ok {
						v.Permissions[i].Network = &entry
						v.Permissions[i].NetworkLabel = entry.Description(candidate.Manifest.Settings)
					}
				}
			}
		}
	}
	var stored map[string]string
	for i := range v.Permissions {
		permission := &v.Permissions[i]
		if permission.Network == nil || permission.Network.HostSetting == "" {
			continue
		}
		if stored == nil {
			stored, err = s.settingsOf(ctx, r.ID)
			if err != nil {
				return View{}, err
			}
		}
		key := permission.Network.HostSetting
		value, saved := stored[key]
		if saved {
			for _, spec := range settingSpecs {
				if spec.Key == key {
					if spec.Secret {
						value, err = s.open(value)
						if err != nil {
							return View{}, err
						}
					}
					break
				}
			}
		}
		address := permission.Network.SettingHost(value)
		if address == "" {
			address = "none"
		}
		// NetworkLabel is admin UI only. Show the same host the proxy compares,
		// without URL credentials, paths or query strings, even for sealed settings.
		permission.NetworkLabel += "; saved address: " + address
	}
	return v, nil
}

// List returns every module that isn't removed or cancelled.
func (s *Service) List(ctx context.Context, p domain.Principal) ([]View, error) {
	if err := requireAdmin(p); err != nil {
		return nil, err
	}
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT `+modSelect+` FROM core.modules WHERE status NOT IN ('removed', 'cancelled') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var mods []modRow
	for rows.Next() {
		r, err := scanMod(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		mods = append(mods, r)
	}
	rows.Close()
	out := []View{}
	// Bound the entire pass, even when every module uses the same stalled
	// supervisor. Rendering the stored views still uses the caller's context.
	healthCtx, cancel := context.WithTimeout(ctx, moduleRecoveryTimeout())
	defer cancel()
	for _, r := range mods {
		r = s.reconcile(healthCtx, r)
		v, err := s.view(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Get returns one module.
func (s *Service) Get(ctx context.Context, p domain.Principal, id string) (View, error) {
	if err := requireAdmin(p); err != nil {
		return View{}, err
	}
	r, err := s.row(ctx, id)
	if err != nil {
		return View{}, err
	}
	if r.Status == StatusRemoved || r.Status == StatusCancelled {
		// Removed and cancelled are history, not contract Module states.
		return View{}, domain.NotFound("module")
	}
	return s.view(ctx, s.reconcile(ctx, r))
}

// Manifest is a present module's signed manifest, undecided ones included.
func (s *Service) Manifest(ctx context.Context, p domain.Principal, id string) (Manifest, error) {
	if err := requireAdmin(p); err != nil {
		return Manifest{}, err
	}
	r, err := s.row(ctx, id)
	if err != nil {
		return Manifest{}, err
	}
	pkg, err := s.loadPackage(ctx, r.PackageID)
	return pkg.Manifest, err
}

// --- install ---

// checkFile verifies an uploaded signed package file with the firm's trust root.
func (s *Service) checkFile(ctx context.Context, p domain.Principal, file []byte) (marketplace.Verified, error) {
	if s.d.Signing == nil {
		return marketplace.Verified{}, refuse(CodeUnsigned, "no signature check is configured, so no package can be trusted")
	}
	// A bare package archive carries no signature at all (AC-013).
	if !json.Valid(file) {
		return marketplace.Verified{}, refuse(CodeUnsigned, "this package isn't signed; upload the signed package file (.signed.json) its author made")
	}
	return s.d.Signing.VerifyLocalFile(ctx, p, file)
}

// download fetches and verifies a listing's version from the marketplace.
func (s *Service) download(ctx context.Context, p domain.Principal, listing, version string) (marketplace.Verified, error) {
	if s.d.Signing == nil {
		return marketplace.Verified{}, &domain.APIError{Code: "marketplace_unconfigured", Message: "no marketplace is configured"}
	}
	return s.d.Signing.FetchForInstall(ctx, p, listing, version)
}

// verify reads and checks a package whose signature the marketplace component has
// verified. Nothing in it is used before this passes.
func (s *Service) verify(v marketplace.Verified) (*Package, Signer, []db.Migration, error) {
	pkg, ms, err := CheckSigned(v)
	if err != nil {
		return nil, Signer{}, nil, err
	}
	return pkg, Signer{KeyID: v.Signer.KeyID, Source: v.Signer.Source, Name: v.Signer.Author}, ms, nil
}

// CheckSigned is the install check on a package whose signature passed: it unpacks the
// package, refuses a manifest that differs from the signed one, and runs the migration
// checks. Install and update run it before anything in the package is used.
func CheckSigned(v marketplace.Verified) (*Package, []db.Migration, error) {
	pkg, err := ReadPackage(v.Package)
	if err != nil {
		return nil, nil, err
	}
	if pkg.Manifest.ID != v.ModuleID || pkg.Manifest.Version != v.Version {
		return nil, nil, refuse(CodeTampered, "the package manifest doesn't match the signed manifest")
	}
	if err := pkg.CheckFiles(); err != nil {
		return nil, nil, err
	}
	ms, err := pkg.CheckedMigrations()
	if err != nil {
		return nil, nil, err
	}
	return pkg, ms, nil
}

// CheckPackage is CheckSigned without the signature: it unpacks package bytes and runs
// the manifest and migration checks the core runs at install.
func CheckPackage(raw []byte) (*Package, []db.Migration, error) {
	pkg, err := ReadPackage(raw)
	if err != nil {
		return nil, nil, err
	}
	if err := pkg.CheckFiles(); err != nil {
		return nil, nil, err
	}
	ms, err := pkg.CheckedMigrations()
	if err != nil {
		return nil, nil, err
	}
	return pkg, ms, nil
}

// Install verifies an uploaded signed package file and records it awaiting the admin's
// permission decisions (PRD 9.3). Nothing runs and no schema is created until they are
// approved.
func (s *Service) Install(ctx context.Context, p domain.Principal, file []byte) (View, error) {
	if demo.Enabled {
		return View{}, domain.Forbidden(demo.Unavailable)
	}
	if err := requireAdmin(p); err != nil {
		return View{}, err
	}
	v, err := s.checkFile(ctx, p, file)
	if err != nil {
		return View{}, err
	}
	return s.install(ctx, p, v)
}

// InstallFromMarketplace downloads a listing's version and installs it. A pulled module
// can't be downloaded; the firm can still install it from a local file (PRD 10.4).
func (s *Service) InstallFromMarketplace(ctx context.Context, p domain.Principal, listing, version string) (View, error) {
	// The public demo installs only the one listing a visitor may try (demo.VisitorInstallable).
	if err := requireModuleAdmin(p, listing); err != nil {
		return View{}, err
	}
	v, err := s.download(ctx, p, listing, version)
	if err != nil {
		return View{}, err
	}
	return s.install(ctx, p, v)
}

// requireCapabilities refuses a package the running supervisor can't deploy before any
// schema or version change.
func (s *Service) requireCapabilities(ctx context.Context, m Manifest) error {
	if err := s.requireDataCapability(ctx, m); err != nil {
		return err
	}
	return s.requireRegistryLogin(ctx, m)
}

// requireDataCapability refuses data-bearing packages.
func (s *Service) requireDataCapability(ctx context.Context, m Manifest) error {
	if m.Container.DataDir == "" {
		return nil
	}
	checker, ok := s.d.Runtime.(DataCapability)
	if !ok {
		return domain.Conflict(ErrSupervisorTooOld.Error())
	}
	if err := checker.CheckDataCapability(ctx); err != nil {
		if errors.Is(err, ErrSupervisorTooOld) {
			return domain.Conflict(ErrSupervisorTooOld.Error())
		}
		return err
	}
	return nil
}

// install records a verified package awaiting the admin's permission decisions.
func (s *Service) install(ctx context.Context, p domain.Principal, v marketplace.Verified) (View, error) {
	source, raw := v.Source, v.Package
	if source != "local" && source != "marketplace" {
		return View{}, invalid("source", "source is local or marketplace")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.twoPhaseCheck(ctx); err != nil {
		return View{}, err
	}
	pkg, key, ms, err := s.verify(v)
	if err != nil {
		return View{}, err
	}
	m := pkg.Manifest
	if err := s.requireCapabilities(ctx, m); err != nil {
		return View{}, err
	}
	if err := s.assertClientHomeFree(ctx, m.ID, m.ClientHome); err != nil {
		return View{}, err
	}
	if err := s.checkSystemMailUnique(ctx, m); err != nil {
		return View{}, err
	}
	existing, err := s.row(ctx, m.ID)
	switch {
	case err == nil && existing.Status != StatusRemoved && existing.Status != StatusCancelled:
		return View{}, domain.Conflict("module " + m.ID + " is already installed; update it instead")
	case err != nil && !isNotFound(err):
		return View{}, err
	}
	// A kept schema from an earlier uninstall is picked up; its migration history must
	// still match this package.
	if err := s.schemas.CheckHistory(ctx, m.ID, ms); err != nil {
		return View{}, refuse(CodeMigration, err.Error())
	}
	var out View
	err = s.commit(ctx, func(ctx context.Context) error {
		pid, err := s.savePackage(ctx, p, pkg, key, raw)
		if err != nil {
			return err
		}
		if _, err := s.q(ctx).ExecContext(ctx, `DELETE FROM core.module_permissions WHERE module_id = $1`, m.ID); err != nil {
			return err
		}
		for _, perm := range m.requests() {
			if err := s.putPermission(ctx, p, m.ID, perm.Scope, perm.IsRequired(), "pending"); err != nil {
				return err
			}
		}
		r := modRow{ID: m.ID, Name: m.Name, Version: m.Version, Status: StatusAwaiting, StartupState: StartupPending, Source: source, PackageID: pid,
			SchemaState: "none", CreatedBy: string(p.UserID), CreatedAt: s.now().UnixMicro(), Price: m.Price}
		if existing.ID != "" {
			r.SchemaState, r.DBRole, r.DataQuietSince = existing.SchemaState, existing.DBRole, existing.DataQuietSince
		}
		if err := s.saveRow(ctx, r); err != nil {
			return err
		}
		if err := s.audit(ctx, p, m.ID, "status", existing.Status, StatusAwaiting, "install "+m.Version+" signed by "+key.KeyID); err != nil {
			return err
		}
		if err := s.event(ctx, p, "module.install_requested", m.ID, "Install requested: "+m.Name+" "+m.Version, ""); err != nil {
			return err
		}
		out, err = s.view(ctx, r)
		return err
	})
	return out, err
}

func isNotFound(err error) bool {
	var api *domain.APIError
	return errors.As(err, &api) && api.Code == domain.CodeNotFound
}

// Decision is one scope decision.
type Decision struct {
	Scope    string `json:"scope"`
	Decision string `json:"decision"`
}

// DecidePermissions records the admin's approve or decline for each requested scope.
// A declined required scope cancels the install, or drops a pending update while the
// old version keeps running. When every required scope is approved the module installs
// (or updates) without a core restart.
func (s *Service) DecidePermissions(ctx context.Context, p domain.Principal, id string, decisions []Decision) (View, error) {
	if demo.Enabled {
		if !demo.VisitorInstallable(id) {
			return View{}, domain.Forbidden(demo.Unavailable)
		}
		// The demo reaches nothing outside its own stack.
		for _, d := range decisions {
			if d.Decision == "approve" && isNetworkScope(d.Scope) {
				return View{}, domain.Forbidden(demo.Unavailable + ": network access")
			}
		}
	}
	return s.decidePermissions(ctx, p, id, decisions)
}

func (s *Service) decidePermissions(ctx context.Context, p domain.Principal, id string, decisions []Decision) (View, error) {
	if err := requireAdmin(p); err != nil {
		return View{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.row(ctx, id)
	if err != nil {
		return View{}, err
	}
	pendingUpdate := r.PendingPackageID != "" && (r.Status == StatusInstalled || r.Status == StatusDisabled)
	if r.Status != StatusAwaiting && !pendingUpdate {
		return View{}, domain.Conflict("module " + id + " has no permissions awaiting a decision")
	}
	if err := s.twoPhaseCheck(ctx); err != nil {
		return View{}, err
	}
	perms, err := s.permissions(ctx, id)
	if err != nil {
		return View{}, err
	}
	byScope := map[string]string{}
	for _, d := range decisions {
		if d.Decision != "approve" && d.Decision != "decline" {
			return View{}, invalid("decisions", "a decision is approve or decline")
		}
		byScope[d.Scope] = d.Decision
	}
	// During an update the pending manifest says which scopes are required; rows that
	// were approved earlier still carry the running version's flag.
	required := map[string]bool{}
	for _, pv := range perms {
		required[pv.Scope] = pv.Required
	}
	if pendingUpdate {
		pkg, err := s.loadPackage(ctx, r.PendingPackageID)
		if err != nil {
			return View{}, err
		}
		for _, perm := range pkg.Manifest.requests() {
			required[perm.Scope] = perm.IsRequired()
		}
	}
	for scope := range byScope {
		found := false
		for _, pv := range perms {
			found = found || pv.Scope == scope
		}
		if !found {
			return View{}, invalid("decisions", scope+" isn't requested")
		}
	}
	// changes holds every scope whose decision moves: each pending scope, and any
	// earlier decision the admin explicitly reverses (an approved scope can be declined
	// here, PRD 9.3: the reissued token carries only what stays approved).
	type change struct {
		scope, from, to string
		required        bool
	}
	var changes []change
	declinedRequired := ""
	for _, pv := range perms {
		d, ok := byScope[pv.Scope]
		if !ok {
			if pv.Decision == "pending" {
				return View{}, invalid("decisions", "decide every requested permission: "+pv.Scope+" is missing")
			}
			continue
		}
		to := map[string]string{"approve": "approved", "decline": "declined"}[d]
		if to == pv.Decision {
			continue
		}
		changes = append(changes, change{pv.Scope, pv.Decision, to, required[pv.Scope]})
		if to == "declined" && required[pv.Scope] && declinedRequired == "" {
			declinedRequired = pv.Scope
		}
	}
	if declinedRequired != "" {
		err := s.commit(ctx, func(ctx context.Context) error {
			for _, c := range changes {
				if pendingUpdate {
					// The update is dropped: its new scopes go, and the running version
					// keeps the decisions it runs under.
					if c.from != "pending" {
						continue
					}
					if _, err := s.q(ctx).ExecContext(ctx, `DELETE FROM core.module_permissions WHERE module_id = $1 AND scope = $2`, id, c.scope); err != nil {
						return err
					}
					continue
				}
				if err := s.putPermission(ctx, p, id, c.scope, c.required, c.to); err != nil {
					return err
				}
			}
			old := r.Status
			what := "install cancelled"
			if pendingUpdate {
				r.PendingPackageID = ""
				what = "update dropped; version " + r.Version + " keeps running"
			} else {
				r.Status = StatusCancelled
			}
			if err := s.saveRow(ctx, r); err != nil {
				return err
			}
			if err := s.audit(ctx, p, id, "status", old, r.Status, "required permission "+declinedRequired+" declined: "+what); err != nil {
				return err
			}
			return s.event(ctx, p, "module.permissions_decided", id, "Required permission "+declinedRequired+" declined: "+what, "")
		})
		if err != nil {
			return View{}, err
		}
		if pendingUpdate {
			return View{}, refuse(CodeDeclined, "required permission "+declinedRequired+" was declined; the update is dropped and version "+r.Version+" keeps running")
		}
		return View{}, refuse(CodeDeclined, "required permission "+declinedRequired+" was declined; the install is cancelled")
	}
	// Recheck at approval: the package may have been waiting while the supervisor changed.
	pid := r.PackageID
	if pendingUpdate {
		pid = r.PendingPackageID
	}
	candidate, err := s.loadPackage(ctx, pid)
	if err != nil {
		return View{}, err
	}
	if err := s.requireCapabilities(ctx, candidate.Manifest); err != nil {
		return View{}, err
	}
	// From here the decisions are saved, so the install or update they allow has to
	// finish too: a page closed or reloaded now would leave the module approved but never
	// started, with nothing left to approve.
	ctx = context.WithoutCancel(ctx)
	if err := s.commit(ctx, func(ctx context.Context) error {
		for _, c := range changes {
			if err := s.putPermission(ctx, p, id, c.scope, c.required, c.to); err != nil {
				return err
			}
			if err := s.audit(ctx, p, id, "permission:"+c.scope, c.from, c.to, ""); err != nil {
				return err
			}
		}
		return s.event(ctx, p, "module.permissions_decided", id, "Permissions decided", "")
	}); err != nil {
		return View{}, err
	}
	if pendingUpdate {
		prior := map[string]string{}
		for _, c := range changes {
			prior[c.scope] = c.from
		}
		if _, err := s.applyUpdate(ctx, p, r, r.PendingPackageID, prior); err != nil {
			return View{}, err
		}
	} else if err := s.activate(ctx, p, r); err != nil {
		return View{}, err
	}
	r, err = s.row(ctx, id)
	if err != nil {
		return View{}, err
	}
	return s.view(ctx, s.reconcile(ctx, r))
}

func (s *Service) approvedScopes(ctx context.Context, module string) ([]string, error) {
	perms, err := s.permissions(ctx, module)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, pv := range perms {
		if pv.Approved && !isNetworkScope(pv.Scope) {
			out = append(out, pv.Scope)
		}
	}
	sort.Strings(out)
	return out, nil
}

// activate creates the schema and login, runs the migrations, issues the scoped token
// and brings the module up: help pages, widgets and its container.
func (s *Service) activate(ctx context.Context, p domain.Principal, r modRow) error {
	if err := s.twoPhaseCheck(ctx); err != nil {
		return err
	}
	pkg, err := s.loadPackage(ctx, r.PackageID)
	if err != nil {
		return err
	}
	parsed, err := ReadPackage(pkg.Archive)
	if err != nil {
		return err
	}
	ms, err := parsed.Migrations()
	if err != nil {
		return err
	}
	// The schema, its rows and the new container happen under one lease, from the
	// first provisioning step to the container's start, so a backup never catches a
	// schema the install committed beside no container, or the container halfway up.
	ctx, release, err := s.leaseWhenFree(ctx, r.ID)
	if err != nil {
		return err
	}
	defer release()
	if err := s.requireCapabilities(ctx, pkg.Manifest); err != nil {
		return err
	}
	existed, err := s.schemas.SchemaExists(ctx, r.ID)
	if err != nil {
		return err
	}
	role, password, err := s.schemas.Provision(ctx, r.ID)
	if err != nil {
		return err
	}
	if _, err := s.schemas.Migrate(ctx, r.ID, role, ms); err != nil {
		if !existed {
			if derr := s.schemas.Drop(ctx, r.ID); derr != nil {
				log.Printf("modules: drop %s after a failed install: %v", r.ID, derr)
			}
		} else if lerr := s.schemas.Lock(ctx, r.ID); lerr != nil {
			log.Printf("modules: lock %s after a failed install: %v", r.ID, lerr)
		} else {
			r.DataQuietSince = s.now().UnixMicro()
		}
		r.Status, r.LastError = StatusCancelled, err.Error()
		if serr := s.commit(ctx, func(ctx context.Context) error {
			if err := s.saveRow(ctx, r); err != nil {
				return err
			}
			return s.audit(ctx, p, r.ID, "status", StatusAwaiting, StatusCancelled, "migration failed")
		}); serr != nil {
			return serr
		}
		return refuse(CodeMigration, err.Error())
	}
	scopes, err := s.approvedScopes(ctx, r.ID)
	if err != nil {
		return err
	}
	tokenID, tokenSecret, err := s.d.Tokens.IssueModuleToken(ctx, p, r.ID, scopes)
	if err != nil {
		return err
	}
	webhook, err := randomSecret()
	if err != nil {
		return err
	}
	r.TokenID, r.DBRole, r.SchemaState, r.LastError, r.DataQuietSince = tokenID, role, "active", "", int64(zero)
	if r.TokenSecret, err = s.seal(tokenSecret); err != nil {
		return err
	}
	if r.WebhookSecret, err = s.seal(webhook); err != nil {
		return err
	}
	if r.DBPassword, err = s.seal(password); err != nil {
		return err
	}
	r.Status, r.Enabled, r.StartupState = StatusInstalled, true, StartupStarting
	if err := s.commit(ctx, func(ctx context.Context) error {
		if err := s.saveRowReturningStamp(ctx, &r); err != nil {
			return err
		}
		if err := s.audit(ctx, p, r.ID, "status", StatusAwaiting, StatusInstalled, "installed "+r.Version); err != nil {
			return err
		}
		return s.event(ctx, p, "module.installed", r.ID, "Installed "+r.Name+" "+r.Version, "")
	}); err != nil {
		return err
	}
	return s.bringUp(ctx, p, r, pkg.Manifest)
}

// bringUp publishes the module's guide and widgets and starts its container. These are
// live registrations: no core restart (PRD 9.3).
func (s *Service) bringUp(ctx context.Context, p domain.Principal, r modRow, m Manifest) error {
	s.beginDeploy(r.ID)
	attemptCtx, cancelAttempt := finishContext(ctx)
	owned, err := s.markAttemptStart(attemptCtx, &r)
	cancelAttempt()
	if err != nil || !owned {
		s.endDeploy(r.ID)
		return err
	}
	s.setInstalledID(r.ID, true)
	var other []string
	runtime := ""
	if err := s.SyncPublicPages(ctx, r.ID, m.PublicPages); err != nil {
		other = append(other, "public_pages: "+err.Error())
	}
	if s.d.Help != nil {
		pages := make([]help.PageInput, 0, len(m.Help.Pages))
		for _, pg := range m.Help.Pages {
			pages = append(pages, help.PageInput{ID: pg.ID, Title: pg.Title, Markdown: pg.Body, Keywords: pg.Keywords, Covers: pg.Covers})
		}
		if _, err := s.d.Help.ReplacePages(ctx, p, r.ID, pages); err != nil {
			other = append(other, "help: "+err.Error())
		} else if err := s.d.Help.SetModuleEnabled(ctx, r.ID, true); err != nil {
			other = append(other, "help: "+err.Error())
		}
	}
	if s.d.Widgets != nil {
		ws, err := m.DashboardWidgets()
		if err == nil {
			s.d.Widgets.RemoveModule(r.ID)
			err = s.d.Widgets.AddModule(r.ID, ws, func(widgetID string) dashboard.Source { return s.widgetSource(r.ID, widgetID) })
		}
		if err != nil {
			other = append(other, "widgets: "+err.Error())
		}
	}
	if s.d.Nav != nil {
		s.d.Nav.RemoveModuleNav(r.ID)
		if err := s.d.Nav.AddModuleNav(r.ID, NavEntries(m), s.badgeCounter(r.ID, m)); err != nil {
			other = append(other, "sidebar: "+err.Error())
		}
	}
	if s.d.Pages != nil {
		if err := s.d.Pages.AddModulePages(r.ID, m.PageLayouts()); err != nil {
			other = append(other, "layout pages: "+err.Error())
		}
	}
	if s.d.Runtime != nil {
		dep, err := s.deployment(ctx, r, m)
		if err == nil {
			dep.RegistryLogin, err = s.deployLogin(ctx, dep.Image)
		}
		if err == nil {
			err = s.deployWhenFree(ctx, dep)
		}
		s.deployed(r.ID)
		if err != nil {
			var download *ImageDownloadError
			if errors.As(err, &download) {
				runtime = download.Error()
			} else {
				runtime = "container: " + err.Error()
			}
		}
	}
	s.endDeploy(r.ID)
	warnings := strings.Join(other, "; ")
	started := r
	// The health probe can use its entire timeout. Give the outcome write
	// its own deadline so that even a timed-out probe is recorded.
	if runtime == "" && s.d.Runtime != nil {
		s.confirmRunning(ctx, &r)
	} else if runtime != "" {
		r.StartupState, r.StartupError = StartupFailed, runtime
	} else {
		r.StartupState, r.StartupError = StartupRunning, ""
	}
	persistCtx, cancel := finishContext(ctx)
	defer cancel()
	return s.persistBringUp(persistCtx, started, warnings, r.StartupState, r.StartupError)
}

// deployWhenFree starts the module's container, waiting while a backup or restore
// holds the modules (ErrSupervisorBusy) and trying again once it lets go. Callers have
// committed the version or install by then, so a request that disconnects doesn't end
// the wait: stopping early would leave the old container running against the new
// schema with nobody to start the new one.
func (s *Service) deployWhenFree(ctx context.Context, dep Deployment) error {
	ctx = context.WithoutCancel(ctx)
	return whenFree(dep.Module, "start", func() error { return s.d.Runtime.Deploy(ctx, dep) })
}

// whenFree runs step, waiting while a backup, a restore or another module's change holds
// the modules (ErrSupervisorBusy) and running it again once it lets go.
func whenFree(module, what string, step func() error) error {
	pause, err := time.ParseDuration(strconv.Itoa(int(limits().BusyRetryMillis)) + "ms")
	if err != nil {
		return err
	}
	logged := false
	for {
		err := step()
		if !errors.Is(err, ErrSupervisorBusy) {
			return err
		}
		if !logged {
			log.Printf("modules: %s waits to %s until the running backup, restore or other module's change ends", module, what)
			logged = true
		}
		time.Sleep(pause)
	}
}

// leaseWhenFree takes the supervisor lease for a module change, waiting while a
// backup or restore runs. Steps run with the returned context go ahead under it,
// and no backup starts until release, so none catches the change halfway. A
// runtime without leases has nothing to hold.
func (s *Service) leaseWhenFree(ctx context.Context, module string) (context.Context, func(), error) {
	l, ok := s.d.Runtime.(Leaser)
	if !ok {
		return ctx, func() {}, nil
	}
	var leased context.Context
	var release func()
	err := whenFree(module, "change", func() error {
		var err error
		leased, release, err = l.Lease(ctx)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return leased, release, nil
}

// stopWhenFree stops the module's container, waiting while a backup or restore
// holds the modules, so a stop is never skipped because one was running.
func (s *Service) stopWhenFree(ctx context.Context, module string) error {
	return whenFree(module, "stop", func() error { return s.d.Runtime.Stop(ctx, module) })
}

func (s *Service) deployment(ctx context.Context, r modRow, m Manifest) (Deployment, error) {
	token, err := s.open(r.TokenSecret)
	if err != nil {
		return Deployment{}, err
	}
	webhook, err := s.open(r.WebhookSecret)
	if err != nil {
		return Deployment{}, err
	}
	pass, err := s.open(r.DBPassword)
	if err != nil {
		return Deployment{}, err
	}
	return Deployment{Egress: "proxy", Module: r.ID, Version: m.Version, Image: m.Container.Image, Digest: m.Container.Digest, Port: m.Container.Port, DataDir: m.Container.DataDir,
		Secrets: map[string]string{"togavsu_api_token": token, "togavsu_webhook_secret": webhook, "togavsu_db_role": r.DBRole,
			"togavsu_db_password": pass, "togavsu_db_schema": SchemaFor(r.ID)}}, nil
}

// bringDown removes the module from the screens and stops its container.
// Only a failed stop or removal leaves the container's writes unconfirmed.
func (s *Service) bringDown(ctx context.Context, module string, remove bool) (errs []string, containerFailure bool) {
	s.setInstalledID(module, !remove)
	s.beginDeploy(module)
	defer s.endDeploy(module) // runs after deployed, so a held call sees the new count
	defer s.deployed(module)

	if _, err := s.q(ctx).ExecContext(ctx, `DELETE FROM core.module_public_pages WHERE module_id = $1`, module); err != nil {
		errs = append(errs, "public_pages: "+err.Error())
	}
	// Keep admin-approved contract links while disabled so re-enable restores them.
	// CallContract already refuses a disabled provider. Remove links only on uninstall.
	if remove {
		if _, err := s.q(ctx).ExecContext(ctx, `DELETE FROM core.module_contract_links WHERE consumer_id = $1 OR provider_id = $1`, module); err != nil {
			errs = append(errs, "contracts: "+err.Error())
		}
	}
	if s.d.Widgets != nil {
		s.d.Widgets.RemoveModule(module)
	}
	if s.d.Nav != nil {
		s.d.Nav.RemoveModuleNav(module)
	}
	if s.d.Pages != nil {
		s.d.Pages.RemoveModulePages(module)
	}
	if s.d.Help != nil {
		var err error
		if remove {
			err = s.d.Help.RemoveModule(ctx, module)
		} else {
			err = s.d.Help.SetModuleEnabled(ctx, module, false)
		}
		if err != nil && !isNotFound(err) {
			errs = append(errs, "help: "+err.Error())
		}
	}
	if s.d.Runtime != nil {
		if err := s.stopWhenFree(ctx, module); err != nil {
			containerFailure = true
			errs = append(errs, "container: "+err.Error())
		}
		if remove {
			if err := whenFree(module, "remove", func() error { return s.d.Runtime.Remove(ctx, module) }); err != nil {
				containerFailure = true
				errs = append(errs, "container: "+err.Error())
			}
		}
	}
	return errs, containerFailure
}

// Enable turns an installed, disabled module back on with a fresh token.
func (s *Service) Enable(ctx context.Context, p domain.Principal, id string) (View, error) {
	if err := requireModuleAdmin(p, id); err != nil {
		return View{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.installedRow(ctx, id)
	if err != nil {
		return View{}, err
	}
	state, err := s.preparation(ctx, id)
	if err != nil {
		return View{}, err
	}
	if state == pendingDisable {
		if err := s.recoverPreparedUninstall(ctx, r); err != nil {
			return View{}, domain.Conflict("the previous disable is still being recovered: " + err.Error())
		}
	}
	pkg, err := s.loadPackage(ctx, r.PackageID)
	if err != nil {
		return View{}, err
	}
	if err := s.assertClientHomeFree(ctx, id, pkg.Manifest.ClientHome); err != nil {
		return View{}, err
	}
	if err := s.requireRegistryLogin(ctx, pkg.Manifest); err != nil {
		return View{}, err
	}
	// A paused module can be healthy but unable to save. Keep the redeploy
	// and explicit resume together so a new backup cannot take a write hold
	// between them. The supervisor may itself have resumed it while we waited.
	paused := s.backupPause(id) != nil
	if paused {
		var release func()
		ctx, release, err = s.leaseWhenFree(ctx, id)
		if err != nil {
			return View{}, err
		}
		defer release()
		paused = s.backupPause(id) != nil
	}
	if !paused && s.alreadyHealthy(ctx, r) {
		return s.Get(ctx, p, id)
	}
	if !r.Enabled {
		scopes, err := s.approvedScopes(ctx, id)
		if err != nil {
			return View{}, err
		}
		tid, secret, err := s.d.Tokens.IssueModuleToken(ctx, p, id, scopes)
		if err != nil {
			return View{}, err
		}
		r.TokenID = tid
		if r.TokenSecret, err = s.seal(secret); err != nil {
			return View{}, err
		}
		if _, password, err := s.schemas.Provision(ctx, id); err != nil {
			return View{}, err
		} else if r.DBPassword, err = s.seal(password); err != nil {
			return View{}, err
		}
		r.DataQuietSince = int64(zero)
	}
	r.Status, r.Enabled, r.LastError, r.StartupState, r.StartupError = StatusInstalled, true, "", StartupStarting, ""
	if err := s.commit(ctx, func(ctx context.Context) error {
		if err := s.saveRowReturningStamp(ctx, &r); err != nil {
			return err
		}
		if err := s.audit(ctx, p, id, "enabled", "false", "true", ""); err != nil {
			return err
		}
		return s.event(ctx, p, "module.enabled", id, "Enabled "+r.Name, "")
	}); err != nil {
		return View{}, err
	}
	if err := s.bringUp(ctx, p, r, pkg.Manifest); err != nil {
		return View{}, err
	}
	if paused {
		recovery, cancel := finishContext(ctx)
		defer cancel()
		outcome, err := s.row(recovery, id)
		if err != nil {
			return View{}, err
		}
		if outcome.StartupState == StartupFailed {
			return View{}, domain.Conflict(combinedLastError(outcome))
		}
		if err := s.resumePreparation(recovery, id, ""); err != nil {
			return View{}, domain.Conflict(err.Error())
		}
	}
	return s.Get(ctx, p, id)
}

// Disable stops the module and revokes its token; its schema and data stay (PRD 9.9).
func (s *Service) Disable(ctx context.Context, p domain.Principal, id string) (View, error) {
	if err := requireModuleAdmin(p, id); err != nil {
		return View{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.installedRow(ctx, id)
	if err != nil {
		return View{}, err
	}
	if d, err := s.replacing(ctx, id); err != nil {
		return View{}, err
	} else if d != "" {
		return View{}, domain.Conflict("module " + id + " replaces " + d + "; switch " + d + " back to the core first")
	}
	// Serialize the drain, disable and stop against backups and restores.
	ctx, release, err := s.leaseWhenFree(ctx, id)
	if err != nil {
		return View{}, err
	}
	defer release()
	current, err := s.row(ctx, id)
	if err != nil {
		return View{}, err
	}
	if current != r {
		return View{}, domain.Conflict("the module changed while waiting to stop it; try again")
	}
	state, err := s.preparation(ctx, id)
	if err != nil {
		return View{}, err
	}
	data := s.keepsData(ctx, r) || state == pendingDisable || state == unconfirmedDisable
	quiet := !data || (!r.Enabled && r.DataQuietSince != int64(zero) && state == "")
	// An earlier preparation can leave a hold or a stopped container.
	// Preserve that intent until disable commits, and treat its drain as unknown.
	if r.Enabled && data && (state == "" || state == unconfirmedDisable) {
		hold, err := domain.NewID()
		if err != nil {
			return View{}, err
		}
		op := "disable-" + string(hold)
		if err := s.setPreparation(ctx, id, "pause:"+op); err != nil {
			return View{}, err
		}
		drainCtx, cancel := context.WithTimeout(ctx, moduleDrainTimeout())
		drainErr := s.drainForStop(drainCtx, id, op)
		cancel()
		quiet = drainErr == nil
		if drainErr != nil {
			log.Printf("modules: disable %s: drain unconfirmed: %v", id, drainErr)
		}
	}
	// Revoke access and persist the fence before stopping the container or
	// locking its login. A canceled request or crash leaves a safe retry.
	if data {
		r.DataQuietSince = int64(zero)
	}
	token := r.TokenID
	r.Status, r.Enabled, r.TokenID, r.TokenSecret, r.StartupState, r.StartupError = StatusDisabled, false, "", "", StartupInstalled, ""
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), moduleRecoveryTimeout())
	defer cancel()
	if err := s.commit(ctx, func(ctx context.Context) error {
		if token != "" {
			if err := s.d.Tokens.RevokeModuleToken(ctx, p, token); err != nil && !isNotFound(err) {
				return err
			}
		}
		if err := s.saveRow(ctx, r); err != nil {
			return err
		}
		if data {
			if err := s.setPreparation(ctx, id, pendingDisable); err != nil {
				return err
			}
		}
		if err := s.audit(ctx, p, id, "enabled", "true", "false", ""); err != nil {
			return err
		}
		return s.event(ctx, p, "module.disabled", id, "Disabled "+r.Name, "")
	}); err != nil {
		return View{}, err
	}
	// Try both fences even if one fails. Lock first so no new database
	// sessions can outlive an ambiguous container stop.
	lockErr := s.schemas.Lock(ctx, id)
	errs, containerFailure := s.bringDown(ctx, id, false)
	if len(errs) > 0 {
		log.Printf("modules: disable %s: %s", id, strings.Join(errs, "; "))
	}
	if lockErr != nil {
		log.Printf("modules: disable %s: lock login: %v", id, lockErr)
	}
	if lockErr == nil && !containerFailure {
		if quiet {
			r.DataQuietSince = s.now().UnixMicro()
			if err := s.commit(ctx, func(ctx context.Context) error {
				if err := s.saveRow(ctx, r); err != nil {
					return err
				}
				return s.setPreparation(ctx, id, "")
			}); err != nil {
				return View{}, err
			}
		} else if err := s.setPreparation(ctx, id, unconfirmedDisable); err != nil {
			return View{}, err
		}
	}
	if containerFailure {
		// Disabled reports a stopped module; one whose container may still run and
		// write its files isn't, so the admin hears it and can disable it again.
		return View{}, domain.Conflict("module " + id + " is disabled, but its container couldn't be confirmed stopped, so it may still be running. Disable it again")
	}
	if data && lockErr != nil {
		return View{}, domain.Conflict("module " + id + " is disabled, but its database login couldn't be confirmed locked. Disable it again")
	}
	return s.Get(ctx, p, id)
}

// UpdateResult is the API contract's ModuleUpdateResult.
type UpdateResult struct {
	Module          View   `json:"module"`
	PreviousVersion string `json:"previous_version"`
	Outcome         string `json:"outcome"`
}

// Update installs a new signed version from an uploaded signed package file. New
// permissions wait for the admin while the old version keeps running; a migration that
// already ran and changed refuses the update; a failing migration rolls back and the old
// version keeps running (PRD 9.3, 9.9).
func (s *Service) Update(ctx context.Context, p domain.Principal, id string, file []byte) (UpdateResult, error) {
	if demo.Enabled {
		return UpdateResult{}, domain.Forbidden(demo.Unavailable)
	}
	if err := requireAdmin(p); err != nil {
		return UpdateResult{}, err
	}
	v, err := s.checkFile(ctx, p, file)
	if err != nil {
		return UpdateResult{}, err
	}
	return s.update(ctx, p, id, v)
}

// UpdateFromMarketplace downloads a listing's version and updates to it, as Update does.
func (s *Service) UpdateFromMarketplace(ctx context.Context, p domain.Principal, id, version string) (UpdateResult, error) {
	if demo.Enabled {
		return UpdateResult{}, domain.Forbidden(demo.Unavailable)
	}
	if err := requireAdmin(p); err != nil {
		return UpdateResult{}, err
	}
	v, err := s.download(ctx, p, id, version)
	if err != nil {
		return UpdateResult{}, err
	}
	return s.update(ctx, p, id, v)
}

func (s *Service) update(ctx context.Context, p domain.Principal, id string, v marketplace.Verified) (UpdateResult, error) {
	raw := v.Package
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.installedRow(ctx, id)
	if err != nil {
		return UpdateResult{}, err
	}
	if err := s.twoPhaseCheck(ctx); err != nil {
		return UpdateResult{}, err
	}
	pkg, key, ms, err := s.verify(v)
	if err != nil {
		return UpdateResult{}, err
	}
	m := pkg.Manifest
	if m.ID != id {
		return UpdateResult{}, invalid("package", "this package is module "+m.ID+", not "+id)
	}
	if m.Version == r.Version {
		return UpdateResult{}, domain.Conflict("version " + m.Version + " is already installed")
	}
	if err := s.checkSystemMailUnique(ctx, m); err != nil {
		return UpdateResult{}, err
	}
	if err := s.requireCapabilities(ctx, m); err != nil {
		return UpdateResult{}, err
	}
	if err := s.schemas.CheckHistory(ctx, id, ms); err != nil {
		return UpdateResult{}, refuse(CodeMigration, err.Error())
	}
	current, err := s.permissions(ctx, id)
	if err != nil {
		return UpdateResult{}, err
	}
	approved := map[string]bool{}
	for _, pv := range current {
		if pv.Approved {
			approved[pv.Scope] = true
		}
	}
	var fresh []Permission
	for _, perm := range m.requests() {
		if !approved[perm.Scope] {
			fresh = append(fresh, perm)
		}
	}
	var pid string
	err = s.commit(ctx, func(ctx context.Context) error {
		var err error
		if pid, err = s.savePackage(ctx, p, pkg, key, raw); err != nil {
			return err
		}
		if len(fresh) == 0 {
			return s.event(ctx, p, "module.update_requested", id, "Update to "+m.Version, "")
		}
		for _, perm := range fresh {
			if err := s.putPermission(ctx, p, id, perm.Scope, perm.IsRequired(), "pending"); err != nil {
				return err
			}
		}
		r.PendingPackageID = pid
		if err := s.saveRow(ctx, r); err != nil {
			return err
		}
		if err := s.audit(ctx, p, id, "pending_version", "", m.Version, "new permissions await approval"); err != nil {
			return err
		}
		return s.event(ctx, p, "module.update_requested", id, "Update to "+m.Version+" awaits permission approval", "")
	})
	if err != nil {
		return UpdateResult{}, err
	}
	prev := r.Version
	if len(fresh) > 0 {
		v, err := s.view(ctx, r)
		return UpdateResult{Module: v, PreviousVersion: prev, Outcome: "awaiting_approval"}, err
	}
	return s.applyUpdate(ctx, p, r, pid, nil)
}

// applyUpdate runs the new version's migrations and switches to it. prior holds the
// permission decisions the admin just changed for this update (scope to earlier
// decision); if the update fails, keepPrevious brings the decisions and the running
// token back in step with the version that keeps running.
func (s *Service) applyUpdate(ctx context.Context, p domain.Principal, r modRow, pid string, prior map[string]string) (UpdateResult, error) {
	prev := r.Version
	if err := s.twoPhaseCheck(ctx); err != nil {
		return UpdateResult{}, err
	}
	pkg, err := s.loadPackage(ctx, pid)
	if err != nil {
		return UpdateResult{}, err
	}
	parsed, err := ReadPackage(pkg.Archive)
	if err != nil {
		return UpdateResult{}, err
	}
	ms, err := parsed.Migrations()
	if err != nil {
		return UpdateResult{}, err
	}
	// The migration, the version switch and the new container happen under one
	// lease, so a backup never catches the new schema and version beside the old
	// container's files.
	ctx, release, err := s.leaseWhenFree(ctx, r.ID)
	if err != nil {
		return UpdateResult{}, err
	}
	defer release()
	if err := s.requireCapabilities(ctx, pkg.Manifest); err != nil {
		return UpdateResult{}, err
	}
	_, err = s.schemas.Migrate(ctx, r.ID, r.DBRole, ms)
	if !r.Enabled && r.DataQuietSince > int64(zero) {
		// Migrations change a locked schema too; an earlier backup no longer holds it.
		r.DataQuietSince = s.now().UnixMicro()
	}
	if err != nil {
		refused := errors.Is(err, ErrChangedMigration) || errors.Is(err, ErrMissingMigration)
		save := len(prior) > 0 || r.PendingPackageID != "" || !refused
		r.PendingPackageID = ""
		if !refused {
			r.LastError = err.Error()
		}
		after, kerr := s.keepPrevious(ctx, p, &r, prior, pkg.Version)
		if kerr != nil {
			return UpdateResult{}, kerr
		}
		if save {
			if serr := s.commit(ctx, func(ctx context.Context) error {
				if err := s.saveRowReturningStamp(ctx, &r); err != nil {
					return err
				}
				if refused {
					return nil
				}
				return s.audit(ctx, p, r.ID, "version", prev, prev, "update to "+pkg.Version+" kept the previous version: "+err.Error())
			}); serr != nil {
				return UpdateResult{}, serr
			}
		}
		if aerr := after(); aerr != nil {
			return UpdateResult{}, aerr
		}
		if refused {
			return UpdateResult{}, refuse(CodeMigration, err.Error())
		}
		v, verr := s.view(ctx, r)
		return UpdateResult{Module: v, PreviousVersion: prev, Outcome: "kept_previous"}, verr
	}
	if err := s.commit(ctx, func(ctx context.Context) error { return s.dropUnrequested(ctx, p, r.ID, pkg.Manifest) }); err != nil {
		return UpdateResult{}, err
	}
	s.forget(r.ID)
	scopes, err := s.approvedScopes(ctx, r.ID)
	if err != nil {
		return UpdateResult{}, err
	}
	if r.Enabled {
		tid, secret, err := s.d.Tokens.IssueModuleToken(ctx, p, r.ID, scopes)
		if err != nil {
			return UpdateResult{}, err
		}
		old := r.TokenID
		r.TokenID = tid
		if r.TokenSecret, err = s.seal(secret); err != nil {
			return UpdateResult{}, err
		}
		defer func() {
			if old != "" {
				if err := s.d.Tokens.RevokeModuleToken(ctx, p, old); err != nil {
					log.Printf("modules: revoke old token of %s: %v", r.ID, err)
				}
			}
		}()
	}
	r.Version, r.Name, r.PackageID, r.PendingPackageID, r.LastError, r.Price, r.StartupState, r.StartupError = pkg.Manifest.Version, pkg.Manifest.Name, pid, "", "", pkg.Manifest.Price, StartupStarting, ""
	if !r.Enabled {
		r.StartupState = StartupInstalled
	}
	if err := s.commit(ctx, func(ctx context.Context) error {
		if err := s.saveRowReturningStamp(ctx, &r); err != nil {
			return err
		}
		if err := s.audit(ctx, p, r.ID, "version", prev, r.Version, "updated"); err != nil {
			return err
		}
		return s.event(ctx, p, "module.updated", r.ID, "Updated "+r.Name+" to "+r.Version, "")
	}); err != nil {
		return UpdateResult{}, err
	}
	if r.Enabled {
		if err := s.bringUp(ctx, p, r, pkg.Manifest); err != nil {
			return UpdateResult{}, err
		}
	}
	r, err = s.row(ctx, r.ID)
	if err != nil {
		return UpdateResult{}, err
	}
	v, err := s.view(ctx, s.reconcile(ctx, r))
	return UpdateResult{Module: v, PreviousVersion: prev, Outcome: "updated"}, err
}

// keepPrevious brings a module whose update failed back in step with the version that
// keeps running (PRD 9.3). Decisions for scopes only the failed version requested are
// removed, so a later Enable or event delivery can't grant them. prior holds the
// decisions the admin changed for this update (scope to earlier decision): each goes
// back to its earlier value, except an approved scope the running version doesn't
// require that the admin declined. That decline stands, and the running module gets a
// token reissued from what stays approved, so the withdrawn scope leaves the running
// token too. The caller saves r, then calls the returned func to revoke the old token
// and redeploy with the new one.
func (s *Service) keepPrevious(ctx context.Context, p domain.Principal, r *modRow, prior map[string]string, failed string) (func() error, error) {
	none := func() error { return nil }
	running, err := s.loadPackage(ctx, r.PackageID)
	if err != nil {
		return none, err
	}
	required := map[string]bool{}
	for _, perm := range running.Manifest.requests() {
		required[perm.Scope] = perm.IsRequired()
	}
	narrowed := false
	err = s.commit(ctx, func(ctx context.Context) error {
		if err := s.dropUnrequested(ctx, p, r.ID, running.Manifest); err != nil {
			return err
		}
		current, err := s.permissions(ctx, r.ID)
		if err != nil {
			return err
		}
		for _, pv := range current {
			was, changed := prior[pv.Scope]
			if !changed {
				continue
			}
			to := was
			if was == "approved" && pv.Decision == "declined" && !required[pv.Scope] {
				to, narrowed = "declined", true
			}
			if err := s.putPermission(ctx, p, r.ID, pv.Scope, required[pv.Scope], to); err != nil {
				return err
			}
			if to != pv.Decision {
				if err := s.audit(ctx, p, r.ID, "permission:"+pv.Scope, pv.Decision, to, "update to "+failed+" failed; version "+r.Version+" keeps its decision"); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil || !narrowed || !r.Enabled {
		return none, err
	}
	scopes, err := s.approvedScopes(ctx, r.ID)
	if err != nil {
		return none, err
	}
	tid, secret, err := s.d.Tokens.IssueModuleToken(ctx, p, r.ID, scopes)
	if err != nil {
		return none, err
	}
	sealed, err := s.seal(secret)
	if err != nil {
		return none, err
	}
	old := r.TokenID
	r.TokenID, r.TokenSecret = tid, sealed
	return func() error {
		if old != "" {
			if err := s.d.Tokens.RevokeModuleToken(ctx, p, old); err != nil && !isNotFound(err) {
				return err
			}
		}
		return s.bringUp(ctx, p, *r, running.Manifest)
	}, nil
}

// dropUnrequested removes the module's permission decisions for scopes the new
// manifest no longer requests, so the reissued token carries only what the running
// version declares (PRD 9.3). Each removal is audited.
func (s *Service) dropUnrequested(ctx context.Context, p domain.Principal, id string, m Manifest) error {
	want := map[string]bool{}
	for _, perm := range m.requests() {
		want[perm.Scope] = true
	}
	current, err := s.permissions(ctx, id)
	if err != nil {
		return err
	}
	for _, pv := range current {
		if want[pv.Scope] {
			continue
		}
		if _, err := s.q(ctx).ExecContext(ctx, `DELETE FROM core.module_permissions WHERE module_id = $1 AND scope = $2`, id, pv.Scope); err != nil {
			return err
		}
		if err := s.audit(ctx, p, id, "permission:"+pv.Scope, pv.Decision, "removed", "version "+m.Version+" no longer requests it"); err != nil {
			return err
		}
	}
	return nil
}

// backupHolds reports why b can't stand in for a backup of the module's current data:
// it must be a complete archive this installation wrote, not one being deleted, taken
// after the schema last stopped changing (quietSince). A module that can still write
// (quietSince 0) has no such backup.
func backupHolds(b Backup, quietSince int64) error {
	switch {
	case b.ID == "" || b.SHA256 == "":
		return errors.New("the backup is incomplete")
	case b.Source != "":
		return errors.New("the backup came from " + b.Source + ", not from this installation")
	case b.Deleting:
		return errors.New("the backup is being deleted")
	case quietSince == int64(zero):
		return errors.New("the module can still write its data, so an earlier backup may miss some of it")
	case !b.CreatedAt.After(time.UnixMicro(quietSince)):
		return errors.New("the backup is older than the module's last data change")
	}
	return nil
}

// keepsData reports whether the module's manifest names a data folder, so it may have
// a data volume. It says yes when the package can't be read.
func (s *Service) keepsData(ctx context.Context, r modRow) bool {
	pkg, err := s.loadPackage(ctx, r.PackageID)
	return err != nil || pkg.Manifest.Container.DataDir != ""
}

// backupHasFiles reports why b can't stand in for a backup of a module that keeps a
// data folder: the archive must hold a copy of the module's data volume.
func (s *Service) backupHasFiles(ctx context.Context, r modRow, b Backup) error {
	pkg, err := s.loadPackage(ctx, r.PackageID)
	if err != nil {
		return err
	}
	if pkg.Manifest.Container.DataDir == "" {
		return nil
	}
	listed := false
	for _, m := range b.ModuleData {
		listed = listed || m == r.ID
	}
	if !listed {
		return errors.New("the backup has no copy of the module's files")
	}
	// The record lists the module; the archive itself must be there and open.
	// Checked now, while nothing has been stopped, dropped or removed.
	dc, ok := s.d.Runtime.(DataChecker)
	if !ok {
		return nil
	}
	err = dc.CheckData(ctx, r.ID, b.ID)
	if errors.Is(err, ErrSupervisorTooOld) || errors.Is(err, errSupervisorNotFound) {
		// A supervisor without the check still checks at the delete itself.
		return nil
	}
	if errors.Is(err, ErrBackupLacksModuleData) {
		return errors.New("the backup's copy of the module's files can't be read back")
	}
	return err
}

// freshBackup locks the module's login and stops its container, so nothing writes
// its rows or its data folder between the backup and the delete, and takes a full
// backup. If the backup fails, the login is unlocked again and the module starts
// again. On success it returns the undo for the stop and the lock, which the caller
// runs if the uninstall fails before it is saved.
func (s *Service) freshBackup(ctx context.Context, r modRow) (Backup, func(), error) {
	if r.Enabled && r.Status == StatusInstalled {
		leased, release, err := s.leaseWhenFree(ctx, r.ID)
		if err != nil {
			return Backup{}, nil, err
		}
		undo, err := s.prepareEnabledDelete(leased, r)
		release()
		if err != nil {
			if undo != nil {
				undo()
			}
			return Backup{}, nil, domain.Conflict("the module could not be made quiet, so its data wasn't deleted: " + err.Error())
		}
		b, err := s.d.Backups.Create(ctx, UninstallBackupReason)
		if err == nil && (b.ID == "" || b.SHA256 == "") {
			err = errors.New("the backup is incomplete")
		}
		if err != nil {
			undo()
			return Backup{}, nil, domain.Conflict("the backup failed, so the module data wasn't deleted: " + err.Error())
		}
		return b, undo, nil
	}
	if s.keepsData(ctx, r) && r.DataQuietSince == int64(zero) {
		return Backup{}, nil, domain.Conflict("the module's writes have not been confirmed stopped; enable and disable it before deleting its data")
	}
	exists, err := s.schemas.SchemaExists(ctx, r.ID)
	if err != nil {
		return Backup{}, nil, err
	}
	// The undo is set up before the login changes: Lock can turn the login off and
	// then fail (or be canceled) while it ends the module's sessions.
	var put putBack
	undo := s.undoStop(ctx, r, &put)
	if exists && r.DataQuietSince == int64(zero) {
		put.locked = true
		if err := s.schemas.Lock(ctx, r.ID); err != nil {
			undo()
			return Backup{}, nil, err
		}
	}
	// A disabled module's container is stopped too: a disable whose stop failed may
	// have left it running. A module with no container is already stopped.
	if s.d.Runtime != nil {
		if err = s.stopWhenFree(ctx, r.ID); err != nil {
			err = fmt.Errorf("stop the module: %w", err)
		}
		put.stopped = err == nil
	}
	var b Backup
	if err == nil {
		b, err = s.d.Backups.Create(ctx, UninstallBackupReason)
		if err == nil && (b.ID == "" || b.SHA256 == "") {
			err = errors.New("the backup is incomplete")
		}
	}
	if err != nil {
		undo()
		return Backup{}, nil, domain.Conflict("the backup failed, so the module data wasn't deleted: " + err.Error())
	}
	return b, undo, nil
}

// UninstallBackupReason is the reason the core gives the supervisor for the backup it
// takes before deleting a module's data. The supervisor takes only its own reasons;
// manual makes a full backup that is listed and kept like one an admin takes.
const UninstallBackupReason = "manual"

// putBack is what an uninstall changed before it was saved: the login it locked
// (or began to lock) and the container it stopped.
type putBack struct{ locked, stopped bool }

// undoStop returns the step that puts back what put records, for a module that is
// enabled: it unlocks the login and starts the container. The step reads put when it
// runs, so it can be set up before the changes it undoes. It runs on a context cut
// loose from the request, so a canceled request still gets the module back; it has
// no time limit. A step that fails is logged and emailed to the admins.
func (s *Service) undoStop(ctx context.Context, r modRow, put *putBack) func() {
	ctx = context.WithoutCancel(ctx)
	return func() {
		if !r.Enabled {
			return
		}
		var failed []string
		if put.locked {
			if err := s.schemas.Unlock(ctx, r.ID); err != nil {
				failed = append(failed, "unlock its database login: "+err.Error())
			}
		}
		if put.stopped {
			if err := s.redeploy(ctx, r); err != nil {
				failed = append(failed, "start its container: "+err.Error())
			}
		}
		if len(failed) == int(zero) {
			return
		}
		log.Printf("modules: put %s back after a stopped uninstall: %s", r.ID, strings.Join(failed, "; "))
		body := "An uninstall of the module " + r.ID + " stopped before it deleted anything, and Togavsu couldn't put the module back as it was. " +
			"It couldn't " + strings.Join(failed, ", and couldn't ") + ".\n\n" +
			"The module stays installed and enabled, but it may not run or reach its data until it is put back. " +
			"Disable the module and enable it again on the Modules screen, or try the uninstall again."
		if err := s.tellAdmins(ctx, r.ID, "Module "+r.ID+" needs a hand after a stopped uninstall", body); err != nil {
			log.Printf("modules: email the admins about %s: %v", r.ID, err)
		}
	}
}

// redeploy starts the module's container again from its installed package.
func (s *Service) redeploy(ctx context.Context, r modRow) error {
	pkg, err := s.loadPackage(ctx, r.PackageID)
	if err != nil {
		return err
	}
	dep, err := s.deployment(ctx, r, pkg.Manifest)
	if err != nil {
		return err
	}
	if dep.RegistryLogin, err = s.deployLogin(ctx, dep.Image); err != nil {
		return err
	}
	return s.deployWhenFree(ctx, dep)
}

// UninstallInput is the API contract's ModuleUninstall.
type UninstallInput struct {
	Data         string  `json:"data"`
	Confirmation string  `json:"confirmation"`
	BackupID     *string `json:"backup_id"`
}

// Uninstall removes the module without a restart. Keep data locks the schema for a later
// reinstall; Delete data drops the schema and its login, only after the typed
// confirmation (the module id) and a backup that includes the schema (PRD 9.9).
func (s *Service) Uninstall(ctx context.Context, p domain.Principal, id string, in UninstallInput) (View, error) {
	if err := requireModuleAdmin(p, id); err != nil {
		return View{}, err
	}
	if in.Data != "keep" && in.Data != "delete" {
		return View{}, invalid("data", "choose keep or delete")
	}
	if in.Confirmation != id {
		return View{}, invalid("confirmation", "type the module id, "+id+", to confirm")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.row(ctx, id)
	if err != nil {
		return View{}, err
	}
	if r.Status == StatusRemoved || r.Status == StatusCancelled {
		return View{}, domain.NotFound("module")
	}
	if d, err := s.replacing(ctx, id); err != nil {
		return View{}, err
	} else if d != "" {
		return View{}, domain.Conflict("module " + id + " replaces " + d + "; switch " + d + " back to the core first")
	}
	if err := s.recoverPreparedUninstall(ctx, r); err != nil {
		return View{}, domain.Conflict("the previous uninstall's recovery is still pending: " + err.Error())
	}
	preparation, err := s.preparation(ctx, id)
	if err != nil {
		return View{}, err
	}
	if in.Data == "delete" && preparation == unconfirmedDisable {
		next := "disable it again with a working quiesce endpoint"
		if !r.Enabled {
			next = "enable the module and disable it again with a working quiesce endpoint"
		}
		return View{}, domain.Conflict("the module's writes have not been confirmed stopped; " + next + " before deleting its data")
	}
	backup := ""
	var checked Backup
	named := false
	// retry is a delete that stopped partway and finishes against the backup it saved.
	retry := in.Data == "delete" && r.Status == StatusUninstalling && r.DeleteBackupID != ""
	// undo puts back a stop and a login lock made for this uninstall. It runs if the
	// uninstall fails before it is saved, after the lease below is released.
	undo := func() {}
	saved := false
	defer func() {
		if !saved {
			undo()
		}
	}()
	if r.DeleteBackupID != "" && in.Data != "delete" {
		return View{}, domain.Conflict("an uninstall that deletes this module's data is under way and may have deleted some of it; finish it with data set to delete")
	}
	if retry {
		// A delete that stopped partway: the backup was checked before anything was
		// deleted, and some of the data may be gone now, so the same backup stands.
		backup = r.DeleteBackupID
	} else if in.Data == "delete" {
		if s.d.Backups == nil {
			return View{}, domain.Conflict("no backup service is available; data can't be deleted without a backup")
		}
		if in.BackupID != nil && *in.BackupID != "" {
			b, err := s.d.Backups.Get(ctx, *in.BackupID)
			if err == nil {
				err = backupHolds(b, r.DataQuietSince)
			}
			if err != nil {
				return View{}, domain.Conflict("that backup can't be used, so the module data wasn't deleted: " + err.Error() +
					". Leave the backup empty and Togavsu takes a new one")
			}
			backup, checked, named = b.ID, b, true
		} else {
			b, u, err := s.freshBackup(ctx, r)
			if err != nil {
				return View{}, err
			}
			undo = u
			backup, checked = b.ID, b
		}
	}
	// From here to the end, removing the container, the files and the schema happen
	// under one lease: no backup or restore starts partway, and the backup the
	// delete relies on can't be deleted or pruned until the delete is done.
	ctx, release, err := s.leaseWhenFree(ctx, id)
	if err != nil {
		return View{}, err
	}
	defer release()
	if in.Data == "delete" {
		current, err := s.row(ctx, id)
		if err != nil {
			return View{}, err
		}
		if current != r {
			return View{}, domain.Conflict("the module changed while waiting to delete its data; try again")
		}
		if !retry {
			// A restore can invalidate a backup before we get this lease.
			// Verify the copy under the lease before removing the container.
			if err := s.backupHasFiles(ctx, r, checked); err != nil {
				return View{}, domain.Conflict("the backup can't be used, so the module data wasn't deleted: " + err.Error())
			}
		}
		if named && s.d.Runtime != nil {
			if err := s.stopWhenFree(ctx, id); err != nil {
				return View{}, domain.Conflict("the module's container couldn't be confirmed stopped: " + err.Error())
			}
			undo = s.undoStop(ctx, r, &putBack{stopped: true})
		}
		// The backup is pinned before the record names it, so retention and backup
		// delete leave it from then until the uninstall is done. Then the whole archive
		// is read back, on a retry too, before anything is deleted against it.
		if err := s.pinBackup(ctx, id, backup); err != nil {
			return View{}, err
		}
		if !retry {
			defer func() {
				if !saved {
					s.unpinBackup(ctx, id, backup)
				}
			}()
		}
		if err := s.checkBackup(ctx, backup); err != nil {
			if !errors.Is(err, ErrBackupUnreadable) {
				return View{}, err
			}
			if retry {
				return View{}, domain.Conflict("the backup this delete relies on, " + backup + ", can't be read back, so nothing more was deleted: " + err.Error() +
					". Some of the module's data may already be gone; restore a backup that holds it to get it back")
			}
			return View{}, domain.Conflict("that backup can't be read back, so the module data wasn't deleted: " + err.Error() +
				". Leave the backup empty and Togavsu takes a new one")
		}
	}
	old := r.Status
	r.Status = StatusUninstalling
	// The checked backup is saved before anything is deleted, so a retry after a
	// partial delete finishes against it.
	r.DeleteBackupID = backup
	if err := s.commit(ctx, func(ctx context.Context) error {
		if err := s.saveRow(ctx, r); err != nil {
			return err
		}
		if preparation == unconfirmedDisable && in.Data == "keep" {
			return nil
		}
		return s.setPreparation(ctx, r.ID, "")
	}); err != nil {
		return View{}, err
	}
	saved = true
	if r.TokenID != "" {
		if err := s.d.Tokens.RevokeModuleToken(ctx, p, r.TokenID); err != nil && !isNotFound(err) {
			return View{}, err
		}
	}
	if errs, containerFailure := s.bringDown(ctx, id, true); len(errs) > 0 {
		log.Printf("modules: uninstall %s: %s", id, strings.Join(errs, "; "))
		// Data goes only once the container is gone: one that still runs can write
		// files the backup doesn't hold, and holds the data volume open.
		if in.Data == "delete" && containerFailure {
			return View{}, domain.Conflict("the module's container couldn't be removed, so its data wasn't deleted. Try the uninstall again")
		}
	}
	// The module's data volume, if it had one, is in the same backup as its schema.
	// It goes before the schema: if the volume can't be removed, nothing is deleted
	// yet, and the uninstall can be tried again against the same backup.
	if rm, ok := s.d.Runtime.(DataRemover); ok && in.Data == "delete" {
		err := rm.RemoveData(ctx, id, backup)
		if errors.Is(err, ErrSupervisorTooOld) && !s.keepsData(ctx, r) {
			// No volume to delete, and a supervisor from before module data has
			// no route for it: the uninstall goes on as it did with it.
			err = nil
		}
		if err != nil {
			if errors.Is(err, ErrSupervisorTooOld) {
				return View{}, domain.Conflict("the supervisor needs an update before it can delete this module's files, so its data was kept. Update Togavsu, then try the uninstall again")
			}
			if errors.Is(err, ErrBackupLacksModuleData) {
				// Nothing was deleted: the backup can't stand behind this delete, so
				// a retry takes or names another one.
				r.DeleteBackupID = ""
				if serr := s.commit(ctx, func(ctx context.Context) error { return s.saveRow(ctx, r) }); serr != nil {
					return View{}, serr
				}
				s.unpinBackup(ctx, id, backup)
				return View{}, domain.Conflict("that backup has no copy of the module's files, so its data was kept. Leave the backup empty and Togavsu takes a new one")
			}
			return View{}, domain.Conflict("the module's files couldn't be deleted, so its data was kept: " + err.Error() + ". Try the uninstall again")
		}
	}
	if exists, err := s.schemas.SchemaExists(ctx, id); err != nil {
		return View{}, err
	} else if exists {
		if in.Data == "delete" {
			err = s.schemas.Drop(ctx, id)
			r.SchemaState, r.DataQuietSince = "dropped", int64(zero)
		} else {
			err = s.schemas.Lock(ctx, id)
			r.SchemaState = "locked"
			if preparation != unconfirmedDisable {
				r.DataQuietSince = s.now().UnixMicro()
			}
		}
		if err != nil {
			return View{}, err
		}
	}
	r.Status, r.Enabled, r.TokenID, r.TokenSecret, r.DBPassword, r.WebhookSecret, r.PendingPackageID = StatusRemoved, false, "", "", "", "", ""
	r.DeleteBackupID = ""
	reason := "uninstalled; data kept"
	if in.Data == "delete" {
		reason = "uninstalled; data deleted after backup " + backup
	}
	if err := s.commit(ctx, func(ctx context.Context) error {
		// CORE-06: delete removes sealed secrets; keep leaves them for a later reinstall.
		if in.Data == "delete" {
			if err := s.deleteModuleSecrets(ctx, id); err != nil {
				return err
			}
		}
		if err := s.saveRow(ctx, r); err != nil {
			return err
		}
		if _, err := s.q(ctx).ExecContext(ctx, `UPDATE core.module_deliveries SET status = 'failed', last_error = 'module removed', updated_at = $1 WHERE module_id = $2 AND status = 'pending'`, s.now().UnixMicro(), id); err != nil {
			return err
		}
		if err := s.audit(ctx, p, id, "status", old, StatusRemoved, reason); err != nil {
			return err
		}
		return s.event(ctx, p, "module.removed", id, "Removed "+r.Name+": "+reason, "")
	}); err != nil {
		return View{}, err
	}
	if in.Data == "delete" {
		s.unpinBackup(ctx, id, backup)
	}
	// The contract's Module.status has no removed value: the response reports the last
	// contract state, uninstalling, with the module disabled. The record then leaves List
	// and Get (not_found), and module.removed has gone out with the commit.
	v, err := s.view(ctx, r)
	v.Status, v.Enabled, v.Startup = StatusUninstalling, false, StartupInstalled
	return v, err
}

// --- installed cache ---

func (s *Service) hasInstalledID(ctx context.Context, id string) (bool, error) {
	s.cacheMu.RLock()
	ids := s.installedIDs
	installed := ids[id]
	s.cacheMu.RUnlock()
	if ids != nil {
		return installed, nil
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.installedIDs == nil {
		rows, err := s.q(ctx).QueryContext(ctx, `SELECT id FROM core.modules WHERE status IN ('installed', 'disabled')`)
		if err != nil {
			return false, err
		}
		defer rows.Close()
		ids := make(map[string]bool)
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return false, err
			}
			ids[id] = true
		}
		if err := rows.Err(); err != nil {
			return false, err
		}
		s.installedIDs = ids
	}
	return s.installedIDs[id], nil
}

func (s *Service) setInstalledID(id string, installed bool) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	delete(s.cache, id)
	if installed && s.installedIDs != nil {
		s.installedIDs[id] = true
	} else if !installed {
		delete(s.installedIDs, id)
	}
}

func (s *Service) forget(id string) {
	s.cacheMu.Lock()
	delete(s.cache, id)
	s.cacheMu.Unlock()
}

func (s *Service) deployed(id string) {
	s.cacheMu.Lock()
	if s.deploys == nil {
		s.deploys = map[string]uint64{}
	}
	s.deploys[id]++
	s.cacheMu.Unlock()
}

// Deploys counts the container deployments this process has run for a module. An
// update saves the new version before its container is up, so a reader that keeps
// what a module serves goes by this count too: a document read in between came from
// the old container and is read again once the count moves.
func (s *Service) Deploys(id string) uint64 {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	return s.deploys[id]
}

var errInstalledManifest = errors.New("load installed module manifest")

func (s *Service) cachedInstalled(id string) *Installed {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	return s.cache[id]

}

// Installed returns an installed module's manifest and approvals. It reads through a
// small cache that lifecycle changes clear, so screens and the API follow installs,
// updates and removals without a restart.
func (s *Service) Installed(ctx context.Context, id string) (*Installed, error) {
	if in := s.cachedInstalled(id); in != nil {
		return in, nil
	}
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	if r.Status != StatusInstalled && r.Status != StatusDisabled {
		return nil, domain.NotFound("module")
	}
	pkg, err := s.loadPackage(ctx, r.PackageID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errInstalledManifest, err)
	}
	scopes, err := s.approvedScopes(ctx, id)
	if err != nil {
		return nil, err
	}
	in := &Installed{ID: r.ID, Version: r.Version, Status: r.Status, Enabled: r.Enabled, Manifest: pkg.Manifest, Approved: map[string]bool{}, TokenID: r.TokenID}
	for _, sc := range scopes {
		in.Approved[sc] = true
	}
	in.ApprovedNetwork, err = s.approvedNetwork(ctx, id, pkg.Manifest)
	if err != nil {
		return nil, err
	}
	s.cacheMu.Lock()
	s.cache[id] = in
	s.cacheMu.Unlock()
	return in, nil
}

// Enabled lists the enabled modules.
func (s *Service) Enabled(ctx context.Context) ([]*Installed, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT id FROM core.modules WHERE status = 'installed' AND enabled = 1 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := make([]*Installed, 0, len(ids))
	for _, id := range ids {
		in, err := s.Installed(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, nil
}

// reclaimSchemas gives the login of each module, installed or with its data kept,
// back its schema and grants. A restore loads the database as the core's login with no owners or grants, so
// without this a module would come back unable to read its tables. It also sets each
// login to what the module's record says (matchLogin). The core does it before it
// reports healthy; a module a restore stopped stays stopped until an admin starts it.
func (s *Service) reclaimSchemas(ctx context.Context) error {
	mods, err := audit.QueryRows(ctx, s.q(ctx), scanMod, `SELECT `+modSelect+` FROM core.modules ORDER BY id`)
	if err != nil {
		return err
	}
	for _, r := range mods {
		if err := s.schemas.Reclaim(ctx, r.ID); err != nil {
			return err
		}
		if err := s.matchLogin(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// matchLogin sets the module's login to what its record says. Logins live outside
// the database a restore replaces, so after a restore they can disagree with the
// restored records: an enabled module's login signs in with the password its record
// holds, and any other module's login can't sign in at all.
func (s *Service) matchLogin(ctx context.Context, r modRow) error {
	exists, err := s.schemas.RoleExists(ctx, r.ID)
	if err != nil || !exists {
		return err
	}
	if !r.Enabled || r.Status != StatusInstalled {
		return s.schemas.Lock(ctx, r.ID)
	}
	if r.DBPassword == "" {
		return nil
	}
	password, err := s.open(r.DBPassword)
	if err != nil {
		// A restore without the key that sealed it: the admin enters the module's
		// keys again (Reenter), and the login stays as it is until then.
		log.Printf("modules: %s: login left as it is: its password can't be opened: %v", r.ID, err)
		return nil
	}
	return s.schemas.Login(ctx, r.ID, password)
}

// Start re-registers every enabled module's widgets and sidebar entries when the core
// starts. Help pages are persistent; the widget catalog and the sidebar are in memory.
// A demo build registers only the modules it runs (demo.RunsModule).
//
// Start first finishes any two-phase work a stopped core left prepared (ResolvePrepared
// in twophase.go), rolls back any transaction a module prepared on its own and tells the
// admins (RollbackStray in prepared.go), and checks max_prepared_transactions, so the
// admins hear about a database that still needs its restart.
func (s *Service) Start(ctx context.Context) error {
	if err := s.reclaimSchemas(ctx); err != nil {
		return err
	}
	if _, err := s.noteTwoPhase(ctx); err != nil {
		return err
	}
	res, err := s.schemas.ResolvePrepared(ctx)
	if err != nil {
		log.Printf("modules: finishing prepared module work at start: %v", err)
	} else if res.Committed > zero || res.RolledBack > zero {
		log.Printf("modules: finished prepared module work at start: %d committed, %d rolled back", res.Committed, res.RolledBack)
	}
	// Core has already verified that no Supervisor bring-back is writing.
	if err := s.rollbackStray(ctx, true); err != nil {
		log.Printf("modules: rolling back transactions modules left prepared, at start: %v", err)
	}
	mods, err := s.Enabled(ctx)
	if err != nil {
		return err
	}
	for _, in := range mods {
		if demo.Enabled && !demo.RunsModule(in.ID) {
			continue
		}
		if s.d.Nav != nil {
			if err := s.d.Nav.AddModuleNav(in.ID, NavEntries(in.Manifest), s.badgeCounter(in.ID, in.Manifest)); err != nil {
				return err
			}
		}
		if s.d.Pages != nil {
			if err := s.d.Pages.AddModulePages(in.ID, in.Manifest.PageLayouts()); err != nil {
				return err
			}
		}
		if s.d.Widgets == nil {
			continue
		}
		ws, err := in.Manifest.DashboardWidgets()
		if err != nil {
			return err
		}
		id := in.ID
		if err := s.d.Widgets.AddModule(id, ws, func(widgetID string) dashboard.Source { return s.widgetSource(id, widgetID) }); err != nil {
			return err
		}
	}
	// A restart isn't evidence of success. Keep the persisted state until a
	// health read confirms it, including when the supervisor is unavailable.
	healthCtx, cancel := context.WithTimeout(ctx, moduleRecoveryTimeout())
	defer cancel()
	for _, in := range mods {
		if healthCtx.Err() != nil {
			break
		}
		if r, err := s.row(healthCtx, in.ID); err == nil {
			s.reconcile(healthCtx, r)
		}
	}
	return nil
}
