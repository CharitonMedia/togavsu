package marketplace

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The service keeps its records in one JSON document and each package in a file named by
// its digest, under one data directory. Writes go to a temporary file, are synced and
// renamed over the old one, so a crash leaves the previous state or the new one.
//
// ponytail: ceiling: one process and one state file, rewritten whole on each write; fine
// for hundreds of listings. Upgrade path: a Postgres store behind the same methods.
// trigger: the state file passes 10 MB, or a second marketplace replica is deployed.

// Author is a publisher account.
type Author struct {
	EmailVerified     bool      `json:"email_verified"`
	EmailTokenHash    string    `json:"email_token_hash,omitempty"`
	EmailTokenExpires time.Time `json:"email_token_expires,omitempty"`
	FeePaid           bool      `json:"fee_paid"`
	Domain            string    `json:"domain"`
	DomainToken       string    `json:"domain_token,omitempty"`
	DomainVerified    bool      `json:"domain_verified"`
	Banned            bool      `json:"banned"`
	BanReason         string    `json:"ban_reason,omitempty"`
	BannedAt          time.Time `json:"banned_at,omitempty"`
	LoginFailures     int       `json:"login_failures"`
	LockedUntil       time.Time `json:"locked_until,omitempty"`

	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Email        string    `json:"email"`
	PasswordHash string    `json:"password_hash"`
	CreatedAt    time.Time `json:"created_at"`
}

// Token is an author's API session, stored as a SHA-256 of the bearer value.
type Token struct {
	Hash      string    `json:"hash"`
	AuthorID  string    `json:"author_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Key is a signing key an author registered. It signs packages only once Verified: the
// author proved they hold the private key by signing the challenge.
type Key struct {
	Revoked      bool      `json:"revoked"`
	KeyID        string    `json:"key_id"`
	AuthorID     string    `json:"author_id"`
	PublicKeyPEM string    `json:"public_key_pem"`
	Challenge    string    `json:"challenge"`
	Verified     bool      `json:"verified"`
	CreatedAt    time.Time `json:"created_at"`
	VerifiedAt   time.Time `json:"verified_at,omitempty"`
}

// Version is one immutable upload.
type Version struct {
	ReportCleanAt          time.Time `json:"report_clean_at,omitempty"`
	ReportCleanImageDigest string    `json:"report_clean_image_digest,omitempty"`
	ReportRepeatNotified   bool      `json:"report_repeat_notified,omitempty"`
	ScanFindingIDs         []string  `json:"scan_finding_ids,omitempty"`
	ScanStatus             string    `json:"scan_status,omitempty"`
	ScanReasons            []string  `json:"scan_reasons,omitempty"`
	ScanErrors             int       `json:"scan_errors,omitempty"`
	ScanErrorNotified      bool      `json:"scan_error_notified,omitempty"`
	LastScanned            time.Time `json:"last_scanned,omitempty"`

	Version     string         `json:"version"`
	Name        string         `json:"name"`
	Permissions []string       `json:"permissions"`
	Manifest    map[string]any `json:"manifest"`
	Digest      string         `json:"digest"`
	Signature   string         `json:"signature"`
	KeyID       string         `json:"key_id"`
	Size        int64          `json:"size"`
	ReleasedAt  time.Time      `json:"released_at"`
	Flagged     bool           `json:"flagged"`
	FlagNote    string         `json:"flag_note"`
}

// MalwareHit retains the evidence and the version's state before quarantine.
// Version and image digests bind a later recheck to the original artifact.
type MalwareHit struct {
	Version       string   `json:"version"`
	PackageDigest string   `json:"package_digest"`
	ImageDigest   string   `json:"image_digest"`
	Database      string   `json:"database"`
	Findings      []string `json:"findings"`
	Before        Version  `json:"before"`
	Verified      bool     `json:"verified"`
	Cleared       bool     `json:"cleared"`
}

// MalwarePullState is the independent pull that a temporary malware hold covers.
// A pointer distinguishes a known live state from legacy records with no snapshot.
type MalwarePullState struct {
	Pulled          bool   `json:"pulled"`
	Note            string `json:"note"`
	VerifiedMalware bool   `json:"verified_malware"`
}

// ListingRecord is one module's listing. Its id is the module id in the signed manifest.
// Price and SalesURL are the author's information; Togavsu never sells or bills the module.
type ListingRecord struct {
	// VerifiedMalwarePull survives unban and clean rechecks of other pending hits.
	VerifiedMalwarePull   bool              `json:"verified_malware_pull,omitempty"`
	MalwareHits           []MalwareHit      `json:"malware_hits,omitempty"`
	MalwarePending        bool              `json:"malware_pending,omitempty"`
	BeforeMalwarePull     *MalwarePullState `json:"before_malware_pull,omitempty"`
	BeforeMalwarePullNote string            `json:"before_malware_pull_note,omitempty"`
	// Report baselines retain severity-bearing risk IDs until every report rescan finishes.
	ReportScanFindingIDs    map[string][]string `json:"report_scan_finding_ids,omitempty"`
	ReportScanWorse         bool                `json:"report_scan_worse,omitempty"`
	ReportScanErrorNotified bool                `json:"report_scan_error_notified,omitempty"`
	ReportScanBefore        map[string]string   `json:"report_scan_before,omitempty"`
	ReportScanVersions      []string            `json:"report_scan_versions,omitempty"`
	Hidden                  bool                `json:"hidden"`
	ID                      string              `json:"id"`
	AuthorID                string              `json:"author_id"`
	PriceNote               string              `json:"price_note"`
	Price                   ListingPrice        `json:"price"`
	// SalesURL is an optional link to the author's own sales page (not a Togavsu checkout).
	SalesURL  string    `json:"sales_url,omitempty"`
	Versions  []Version `json:"versions"`
	Flagged   bool      `json:"flagged"`
	FlagNote  string    `json:"flag_note"`
	Pulled    bool      `json:"pulled"`
	PullNote  string    `json:"pull_note"`
	CreatedAt time.Time `json:"created_at"`
}

// AlertRecord is one operator flag or pull.
type AlertRecord struct {
	ID        string    `json:"id"`
	ModuleID  string    `json:"module_id"`
	Version   string    `json:"version,omitempty"`
	Kind      string    `json:"kind"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
}

// State is everything the service stores apart from package bytes.
// It also holds the durable scan queue, author registration checkouts and mail outbox.
type State struct {
	Outbox               []Message         `json:"outbox,omitempty"`
	ScanQueue            []ScanJob         `json:"scan_queue,omitempty"`
	Reports              []Report          `json:"reports,omitempty"`
	Checkouts            []Checkout        `json:"checkouts,omitempty"`
	StripeEventCheckouts map[string]string `json:"stripe_event_checkouts,omitempty"`
	StripeEvents         []string          `json:"stripe_events,omitempty"`

	Authors  []Author        `json:"authors"`
	Tokens   []Token         `json:"tokens"`
	Keys     []Key           `json:"keys"`
	Listings []ListingRecord `json:"listings"`
	Alerts   []AlertRecord   `json:"alerts"`
}

// fileStore persists State and package bytes under dir.
type fileStore struct {
	dir string
}

const stateName = "state.json"

func (f fileStore) packagesDir() string { return filepath.Join(f.dir, "packages") }

func (f fileStore) load() (State, error) {
	var st State
	b, err := os.ReadFile(filepath.Join(f.dir, stateName))
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("marketplace: %s: %w", stateName, err)
	}
	// Pre-verification authors have no verification fields at all. An explicit
	// false or a pending/expired token belongs to a newer account and stays unverified.
	var document struct {
		Authors []map[string]json.RawMessage `json:"authors"`
	}
	if err := json.Unmarshal(b, &document); err != nil {
		return st, err
	}
	for i, fields := range document.Authors {
		_, hasVerified := fields["email_verified"]
		_, hasToken := fields["email_token_hash"]
		_, hasExpiry := fields["email_token_expires"]
		if !hasVerified && !hasToken && !hasExpiry {
			st.Authors[i].EmailVerified = true
		}
	}
	// New records identify their marketplace checkout so scoped IDs can be
	// pruned safely. Legacy IDs have no provenance: retaining them is necessary
	// to avoid replaying an already counted payment or banned-author email.
	checkouts := map[string]bool{}
	for _, c := range st.Checkouts {
		if c.Mode == "stripe" {
			checkouts[c.ID] = true
		}
	}
	kept := st.StripeEvents[:0]
	for _, id := range st.StripeEvents {
		checkout, scoped := st.StripeEventCheckouts[id]
		if scoped && !checkouts[checkout] {
			delete(st.StripeEventCheckouts, id)
			continue
		}
		kept = append(kept, id)
	}
	st.StripeEvents = kept

	for i := range st.Listings {
		l := &st.Listings[i]
		if l.MalwarePending && l.BeforeMalwarePull == nil {
			l.BeforeMalwarePull = &MalwarePullState{Pulled: true, Note: l.BeforeMalwarePullNote, VerifiedMalware: l.VerifiedMalwarePull}
		}
	}
	return st, nil
}

func (f fileStore) writeAtomic(name string, body []byte) error {
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, privateDir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), name); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (f fileStore) save(st State) error {
	b, err := json.MarshalIndent(st, "", " ")
	if err != nil {
		return err
	}
	return f.writeAtomic(filepath.Join(f.dir, stateName), b)
}

// packagePath names the file holding the package with digest d (sha256:<hex>).
func (f fileStore) packagePath(digest string) (string, error) {
	hexPart, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || strings.ContainsAny(hexPart, `/\.`) || hexPart == "" {
		return "", errors.New("marketplace: bad digest")
	}
	return filepath.Join(f.packagesDir(), hexPart), nil
}

func (f fileStore) putPackage(digest string, body []byte) error {
	p, err := f.packagePath(digest)
	if err != nil {
		return err
	}
	return f.writeAtomic(p, body)
}

func (f fileStore) getPackage(digest string) ([]byte, error) {
	p, err := f.packagePath(digest)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}
