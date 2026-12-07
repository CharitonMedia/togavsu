package marketplace

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"

	shared "github.com/CharitonMedia/togavsu/internal/marketplace"
)

var (
	ErrEmailUnverified = errors.New("email_unverified")
	ErrFeeUnpaid       = errors.New("fee_unpaid")
	ErrAuthorBanned    = errors.New("author_banned")
	ErrUnderReview     = errors.New("under_review")
	errReportWorse     = fmt.Errorf("%w: new security issues", ErrUnderReview)
	ErrRateLimited     = errors.New("rate_limited")
)

func reportHoldMessage(worse bool) string {
	if worse {
		return "Hidden after a report: the last automatic rescan found new security issues; it returns when a rescan clears them"
	}
	return "Hidden while an automatic rescan runs after a report"
}

func authorView(a Author) AuthorView {
	return AuthorView{ID: a.ID, Name: a.Name, Email: a.Email, EmailVerified: a.EmailVerified, FeePaid: a.FeePaid, Domain: a.Domain, DomainVerified: a.DomainVerified, Banned: a.Banned}
}

func findAuthor(st *State, id string) *Author {
	for i := range st.Authors {
		if st.Authors[i].ID == id {
			return &st.Authors[i]
		}
	}
	return nil
}

func publishAllowed(st *State, id string, cfg Config) error {
	a := findAuthor(st, id)
	if a == nil {
		return ErrUnauthorized
	}
	if a.Banned {
		return ErrAuthorBanned
	}
	if !a.EmailVerified {
		return ErrEmailUnverified
	}
	if cfg.FeeMode != "off" && cfg.AuthorFeeCents > 0 && !a.FeePaid {
		return ErrFeeUnpaid
	}
	return nil
}

func (m *Market) verification(st *State, a *Author, token string) {
	a.EmailTokenHash = hashToken(token)
	a.EmailTokenExpires = m.now().Add(dur("h", m.cfg.EmailTokenHours))
	m.queueMail(st, a.Email, "Verify your marketplace email", "Open this one-time link to verify your email:\n"+strings.TrimRight(m.cfg.PublicURL, "/")+"/verify-email?token="+token)
}

func (m *Market) ResendVerification(a Author) error {
	token, err := randomText()
	if err != nil {
		return err
	}
	return m.commit(func(st *State) error {
		current := findAuthor(st, a.ID)
		if current == nil {
			return ErrUnauthorized
		}
		if current.Banned {
			return ErrAuthorBanned
		}
		if !current.EmailVerified {
			m.verification(st, current, token)
		}
		return nil
	})
}

func (m *Market) VerifyEmail(token string) error {
	if token == "" {
		return invalid("token", "this email link is invalid or expired")
	}
	return m.commit(func(st *State) error {
		for i := range st.Authors {
			a := &st.Authors[i]
			if a.EmailTokenHash == hashToken(token) && m.now().Before(a.EmailTokenExpires) {
				if a.Banned {
					return ErrAuthorBanned
				}
				a.EmailVerified = true
				a.EmailTokenHash = ""
				a.EmailTokenExpires = time.Time{}
				return nil
			}
		}
		return invalid("token", "this email link is invalid or expired")
	})
}

var domainName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$`)

type DomainChallenge struct {
	TXTName  string `json:"txt_name"`
	TXTValue string `json:"txt_value"`
}

func (m *Market) SetDomain(a Author, name string) (DomainChallenge, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if len(name) > 253 || !domainName.MatchString(name) || net.ParseIP(name) != nil {
		return DomainChallenge{}, invalid("domain", "use a DNS domain name")
	}
	token, err := randomText()
	if err != nil {
		return DomainChallenge{}, err
	}
	out := DomainChallenge{TXTName: "_togavsu-verify." + name, TXTValue: "togavsu-verify=" + token}
	err = m.commit(func(st *State) error {
		current := findAuthor(st, a.ID)
		if current == nil {
			return ErrUnauthorized
		}
		if current.Banned {
			return ErrAuthorBanned
		}
		current.Domain = name
		current.DomainToken = out.TXTValue
		current.DomainVerified = false
		return nil
	})
	return out, err
}

// SetTXTResolver supplies DNS lookup. Tests use a resolver that never leaves the process.
func (m *Market) SetTXTResolver(lookup func(context.Context, string) ([]string, error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lookupTXT = lookup
}
func (m *Market) VerifyDomain(ctx context.Context, a Author) error {
	var current Author
	var lookup func(context.Context, string) ([]string, error)
	m.read(func(st *State) {
		if x := findAuthor(st, a.ID); x != nil {
			current = *x
		}
		lookup = m.lookupTXT
	})
	if current.Domain == "" || current.DomainToken == "" {
		return invalid("domain", "set your domain first")
	}
	if lookup == nil {
		lookup = net.DefaultResolver.LookupTXT
	}
	records, err := lookup(ctx, "_togavsu-verify."+current.Domain)
	if err != nil {
		return invalid("domain", "the verification TXT record was not found")
	}
	if !slices.Contains(records, current.DomainToken) {
		return invalid("domain", "the verification TXT record was not found")
	}
	return m.commit(func(st *State) error {
		x := findAuthor(st, a.ID)
		if x == nil {
			return ErrUnauthorized
		}
		if x.Banned {
			return ErrAuthorBanned
		}
		if x.Domain != current.Domain || x.DomainToken != current.DomainToken {
			return ErrConflict
		}
		x.DomainVerified = true
		return nil
	})
}

func visible(v Version) bool {
	return v.ScanStatus == "" || v.ScanStatus == "passed" || v.ScanStatus == "flagged"
}
func publicVersions(l ListingRecord) ListingRecord {
	l.Versions = slices.DeleteFunc(slices.Clone(l.Versions), func(v Version) bool { return !visible(v) })
	return l
}

func (m *Market) VersionStatus(a Author, id, version string) (Version, error) {
	var out Version
	err := ErrNotFound
	m.read(func(st *State) {
		for _, l := range st.Listings {
			if l.ID == id {
				if l.AuthorID != a.ID {
					err = ErrForbidden
					return
				}
				for _, v := range l.Versions {
					if v.Version == version {
						out = v
						err = nil
						if out.ScanStatus == "" {
							out.ScanStatus = "passed"
						}
					}
				}
			}
		}
	})
	return out, err
}

// Report records a public safety report. Reporter IPs are kept private to the operator.
type Report struct {
	ImageDigest  string    `json:"image_digest,omitempty"`
	ID           string    `json:"id"`
	ModuleID     string    `json:"module_id"`
	Version      string    `json:"version,omitempty"`
	Reason       string    `json:"reason"`
	ContactEmail string    `json:"contact_email,omitempty"`
	Source       string    `json:"source,omitempty"`
	IP           string    `json:"ip"`
	CreatedAt    time.Time `json:"created_at"`
	Closed       bool      `json:"closed"`
}

type reportResult struct {
	Status  string `json:"status"`
	Hidden  bool   `json:"hidden"`
	Message string `json:"message,omitempty"`
}

func reportAnswer(l *ListingRecord) reportResult {
	out := reportResult{Status: "received_protected", Hidden: l.Hidden}
	if l.Hidden {
		out.Status = "rescan_queued"
		if l.ReportScanWorse {
			out.Message = "Report sent. " + reportHoldMessage(true) + "."
		}
	}
	return out
}

func (m *Market) Report(ip string, in Report) error {
	_, err := m.report(ip, in)
	return err
}

// Return the hold state from the same transaction that accepts the report.
func (m *Market) report(ip string, in Report) (reportResult, error) {
	var out reportResult
	reason, err := cleanNote(in.Reason, true)
	if err != nil {
		return out, invalid("reason", "give a short reason for the report")
	}
	if in.ContactEmail != "" {
		a, e := mail.ParseAddress(in.ContactEmail)
		if e != nil || a.Address != in.ContactEmail {
			return out, invalid("contact_email", "use a valid email address")
		}
	}
	if in.Source != "" && in.Source != "firm" && in.Source != "web" {
		return out, invalid("source", "source must be firm or web")
	}
	now := m.now()
	err = m.commit(func(st *State) error {
		count := 0
		for _, r := range st.Reports {
			if r.IP == ip {
				if r.CreatedAt.After(now.AddDate(0, 0, -1)) {
					count++
				}
				if r.ModuleID == in.ModuleID && !r.CreatedAt.Before(now.AddDate(0, 0, -m.cfg.ReportWindowDays)) {
					return ErrRateLimited
				}
			}
		}
		if count >= m.cfg.ReportsPerIPPerDay {
			return ErrRateLimited
		}
		for i := range st.Listings {
			l := &st.Listings[i]
			if l.ID != in.ModuleID {
				continue
			}
			if l.Pulled {
				return ErrPulled
			}
			found := false
			var reported *Version
			for j := range l.Versions {
				v := &l.Versions[j]
				if visible(*v) && (in.Version == "" || v.Version == in.Version) {
					found = true
					reported = v
				}
			}
			if !found {
				return ErrNotFound
			}
			if in.Version == "" {
				in.Version = reported.Version
			}
			in.ID = hashToken(fmt.Sprint(now, ip, in.ModuleID, len(st.Reports)))
			in.IP = ip
			in.Reason = reason
			in.CreatedAt = now
			in.Closed = false
			in.ImageDigest = imageDigest(*reported)
			st.Reports = append(st.Reports, in)
			var cleaned *Version
			for j := range l.Versions {
				v := &l.Versions[j]
				if v.ReportCleanImageDigest == in.ImageDigest && !v.ReportCleanAt.IsZero() && (cleaned == nil || v.ReportCleanAt.After(cleaned.ReportCleanAt)) {
					cleaned = v
				}
			}
			if cleaned != nil && now.Before(cleaned.ReportCleanAt.Add(30*24*time.Hour)) {
				distinct := map[string]bool{}
				for _, r := range st.Reports {
					if r.ModuleID == l.ID && r.ImageDigest == in.ImageDigest && !r.Closed && !r.CreatedAt.Before(cleaned.ReportCleanAt) {
						distinct[r.IP] = true
					}
				}
				if len(distinct) >= m.cfg.ReportThreshold && !cleaned.ReportRepeatNotified {
					cleaned.ReportRepeatNotified = true
					m.queueMail(st, m.cfg.OperatorEmail, "Marketplace repeated reports after clean rescan", fmt.Sprintf("Module %s version %s image %s: %d distinct IPs reported again; the listing remains available after its clean rescan.", l.ID, in.Version, in.ImageDigest, len(distinct)))
				}
				out = reportAnswer(l)
				return nil
			}
			if !l.Hidden {
				l.ReportScanErrorNotified = false
			}
			l.Hidden = true
			for _, v := range l.Versions {
				if visible(v) {
					if !slices.Contains(l.ReportScanVersions, v.Version) {
						l.ReportScanVersions = append(l.ReportScanVersions, v.Version)
						if l.ReportScanBefore == nil {
							l.ReportScanBefore = map[string]string{}
						}
						status := v.ScanStatus
						if (v.Flagged || l.Flagged) && scanRank(status) < 1 {
							status = "flagged"
						}
						l.ReportScanBefore[v.Version] = status
						if l.ReportScanFindingIDs == nil {
							l.ReportScanFindingIDs = map[string][]string{}
						}
						l.ReportScanFindingIDs[v.Version] = slices.Clone(previousScanRiskIDs(v))
					}
					enqueueScan(st, l.ID, v.Version, true, true, now)
				}
			}
			m.queueMail(st, m.cfg.OperatorEmail, "Marketplace module reported", fmt.Sprintf("Module: %s\nVersion: %s\nReason: %s\nContact: %s", in.ModuleID, in.Version, reason, in.ContactEmail))
			out = reportAnswer(l)
			return nil
		}
		return ErrNotFound
	})
	return out, err
}

func addAlert(st *State, id, version, kind, note string, now time.Time) {
	st.Alerts = append(st.Alerts, AlertRecord{ID: hashToken(fmt.Sprint(now, id, version, kind, len(st.Alerts))), ModuleID: id, Version: version, Kind: kind, Note: note, CreatedAt: now})
}
func (m *Market) ban(st *State, authorID, malwareListing, malwareVersion, note string) {
	a := findAuthor(st, authorID)
	if a == nil {
		return
	}
	a.Banned = true
	a.BanReason = note
	a.BannedAt = m.now()
	for i := range st.Keys {
		if st.Keys[i].AuthorID == authorID {
			st.Keys[i].Revoked = true
		}
	}
	st.Tokens = slices.DeleteFunc(st.Tokens, func(t Token) bool { return t.AuthorID == authorID })
	for i := range st.Listings {
		l := &st.Listings[i]
		if l.AuthorID != authorID {
			continue
		}
		// A verified-malware ban permanently pulls every existing author listing,
		// including ones already quarantined. Manual operator bans (no malwareListing)
		// retain their existing restore behavior after unban.
		if malwareListing != "" {
			l.VerifiedMalwarePull = true
		}
		if l.MalwarePending {
			l.BeforeMalwarePull = &MalwarePullState{Pulled: true, Note: note, VerifiedMalware: l.VerifiedMalwarePull}
			l.PullNote = note
		}
		kind := shared.KindPull
		if l.ID == malwareListing {
			kind = shared.KindMalware
		}
		if !l.Pulled || l.ID == malwareListing {
			l.Pulled = true
			l.PullNote = note
			version := ""
			if kind == shared.KindMalware {
				version = malwareVersion
			}
			addAlert(st, l.ID, version, kind, note, m.now())
		}
	}
}
func (m *Market) Unban(id string) error {
	return m.commit(func(st *State) error {
		a := findAuthor(st, id)
		if a == nil {
			return ErrNotFound
		}
		a.Banned = false
		a.BanReason = ""
		a.BannedAt = time.Time{}
		a.LoginFailures = 0
		a.LockedUntil = time.Time{}
		return nil
	})
}
func (m *Market) Restore(id string) error {
	return m.commit(func(st *State) error {
		for i := range st.Listings {
			l := &st.Listings[i]
			if l.ID == id {
				if l.VerifiedMalwarePull {
					return invalid("listing", "This listing was pulled for verified malware and cannot be restored, even after the author's ban is lifted.")
				}
				for _, hit := range l.MalwareHits {
					if hit.Verified {
						return invalid("listing", "This listing was pulled for verified malware and cannot be restored.")
					}
				}
				if l.MalwarePending {
					return invalid("listing", "This listing is pulled pending automatic malware verification.")
				}
				if a := findAuthor(st, l.AuthorID); a != nil && a.Banned {
					return ErrAuthorBanned
				}
				if !l.Pulled {
					if l.Hidden {
						return invalid("listing", "Hidden while an automatic rescan runs after a report. Only a clearing report rescan can end this hold.")
					}
					return invalid("listing", "This listing is not pulled.")
				}
				l.Pulled = false
				l.PullNote = ""
				return nil
			}
		}
		return ErrNotFound
	})
}
