package portablecommit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledata"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

const (
	auditEntity = "portable_contact_commit"
	auditField  = "committed"
)

// none is the zero count. one is its successor, the single provenance row an
// assignment must change. The forms match the section 5 integer flags.
const (
	none = int(0)
	one  = none + 1
)

var (
	// ErrUnavailable means the commit cannot run. The caller is not a current
	// trusted administrator, a dependency is missing, or the write is not inside
	// the contact store's transaction.
	ErrUnavailable = errors.New("portable contact commit is unavailable")

	// ErrConflict means the source identity is already reserved for different
	// facts, or the destination contact no longer matches the approved facts.
	ErrConflict = errors.New("portable contact commit conflicts with stored identity or destination")

	// ErrUnsupported means the approved projection carries data the contact
	// service cannot store without dropping or inventing a field.
	ErrUnsupported = errors.New("portable contact commit refused unsupported contact data")
)

// Recorder appends the commit audit. The practice store appends the contact's
// own audit in the same transaction.
type Recorder interface {
	Record(ctx context.Context, principal domain.Principal, change audit.Change) (domain.AuditEntry, error)
}

// Result is the destination of one commit. Repeated is true when every contact
// was already stored for these facts and this call wrote nothing.
type Result struct {
	Revision string
	Repeated bool
	Contacts []Committed
}

// Committed is one source contact and the destination contact it owns.
type Committed struct {
	SourceID  string
	ContactID domain.ID
	Repeated  bool
}

// Service commits approved new contacts. It has no HTTP route.
type Service struct {
	repo     *portableimport.Repository
	approval *portableapproval.Service
	contacts *practice.Service
	durable  *practice.Durable
	recorder Recorder
	clock    func() time.Time
}

// New requires the staging repository, the contacts approval service, the
// practice service backed by durable, and audit. durable's pool is the only
// transaction this writer will use.
func New(repo *portableimport.Repository, approval *portableapproval.Service, contacts *practice.Service, durable *practice.Durable, recorder Recorder) (*Service, error) {
	if repo == nil || approval == nil || contacts == nil || durable == nil || durable.Pool() == nil || recorder == nil {
		return nil, errors.New("portable contact commit requires staging, approval, contacts, and audit")
	}
	return &Service{repo: repo, approval: approval, contacts: contacts, durable: durable, recorder: recorder, clock: time.Now}, nil
}

// Commit writes sel or replays it. Approval grants stay non-committing; a
// failed revalidation writes nothing.
func (s *Service) Commit(ctx context.Context, principal domain.Principal, sel portableapproval.Selection) (Result, error) {
	var result Result
	err := audit.WithTx(ctx, s.durable.Pool(), func(ctx context.Context) error {
		if audit.Tx(ctx, s.durable.Pool()) == nil {
			return ErrUnavailable
		}
		var err error
		result, err = s.commit(ctx, principal, sel)
		return err
	})
	if err != nil {
		s.durable.Reload(ctx)
		return Result{}, err
	}
	return result, nil
}

type decoded struct {
	sourceID string
	hash     string
	body     projection
}

func (s *Service) commit(ctx context.Context, principal domain.Principal, sel portableapproval.Selection) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if sel.FirmID == "" || sel.FirmID != s.repo.InstallationID() || sel.Revision == "" {
		return Result{}, ErrUnavailable
	}
	grant, err := s.approval.Revalidate(ctx, principal, sel)
	if err != nil {
		return Result{}, err
	}
	if grant.CommitAllowed || grant.DomainWrites != none || grant.Revision != sel.Revision || grant.FirmID != sel.FirmID || grant.JobID != sel.JobID {
		return Result{}, ErrConflict
	}
	version, sum := portabledata.ContactsImportContract()
	if grant.FormatVersion != version || grant.SchemaSHA256 != sum || grant.TableVersion == "" || grant.SourceSystem == "" || grant.DatasetID == "" {
		return Result{}, portableapproval.ErrStale
	}
	binding, err := s.binding(ctx, grant)
	if err != nil {
		return Result{}, err
	}
	items, err := s.approved(ctx, grant, sel)
	if err != nil {
		return Result{}, err
	}
	result := Result{Revision: grant.Revision, Contacts: make([]Committed, 0, len(items))}
	wrote := none
	for _, item := range items {
		row, inserted, err := s.reserve(ctx, principal, grant, binding, item)
		if err != nil {
			return Result{}, err
		}
		if !inserted {
			if row.ProjectionSHA256 != item.hash {
				return Result{}, ErrConflict
			}
			if err := s.matches(ctx, principal, domain.ID(row.ContactID), item.body, domain.ID(row.CreatedBy)); err != nil {
				return Result{}, err
			}
			result.Contacts = append(result.Contacts, Committed{SourceID: item.sourceID, ContactID: domain.ID(row.ContactID), Repeated: true})
			continue
		}
		contactID, err := s.writeContact(ctx, principal, item.body)
		if err != nil {
			return Result{}, err
		}
		if err := s.assignContact(ctx, grant, item.sourceID, item.hash, contactID); err != nil {
			return Result{}, err
		}
		if err := s.matches(ctx, principal, contactID, item.body, principal.UserID); err != nil {
			return Result{}, err
		}
		wrote++
		result.Contacts = append(result.Contacts, Committed{SourceID: item.sourceID, ContactID: contactID})
	}
	if wrote > none {
		if err := s.audit(ctx, principal, grant, binding, wrote); err != nil {
			return Result{}, err
		}
	}
	if err := fireCommitFault(); err != nil {
		return Result{}, err
	}
	result.Repeated = wrote == none
	return result, nil
}

func (s *Service) binding(ctx context.Context, grant portableapproval.Grant) (string, error) {
	assoc, ok, err := s.repo.Association(ctx, portableimport.Scope{Owner: grant.FirmID, Job: grant.JobID})
	if err != nil || !ok || assoc.OutcomeAuditID == "" {
		return "", ErrUnavailable
	}
	if assoc.SourceSystem != grant.SourceSystem || assoc.DatasetID != grant.DatasetID || assoc.ProfileID != grant.ProfileID || assoc.Namespace != grant.Namespace || assoc.EvidenceReference != grant.EvidenceReference || assoc.EvidenceRevision != grant.EvidenceRevision || assoc.ArchiveDigest != grant.ArchiveDigest {
		return "", portableapproval.ErrStale
	}
	return assoc.OutcomeAuditID, nil
}

func (s *Service) approved(ctx context.Context, grant portableapproval.Grant, sel portableapproval.Selection) ([]decoded, error) {
	want := map[string]portableapproval.ContactFact{}
	for _, contact := range grant.Contacts {
		if _, ok := want[contact.SourceID]; ok || contact.SourceID == "" || contact.ProjectionSHA256 == "" {
			return nil, ErrConflict
		}
		want[contact.SourceID] = contact
	}
	if len(want) == 0 || len(want) != len(sel.SourceIDs) {
		return nil, ErrConflict
	}
	ids := append([]string(nil), sel.SourceIDs...)
	slices.Sort(ids)
	items := make([]decoded, 0, len(ids))
	seen := map[string]struct{}{}
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			return nil, ErrConflict
		}
		seen[id] = struct{}{}
		fact, ok := want[id]
		if !ok {
			return nil, ErrConflict
		}
		raw, err := s.repo.Projection(ctx, portableimport.Scope{Owner: grant.FirmID, Job: grant.JobID}, entityContacts, id)
		if err != nil || len(raw) == 0 {
			return nil, ErrUnavailable
		}
		sum := sha256.Sum256(raw)
		hash := hex.EncodeToString(sum[:])
		if hash != fact.ProjectionSHA256 {
			return nil, ErrConflict
		}
		body, err := decodeProjection(id, raw)
		if err != nil {
			return nil, err
		}
		items = append(items, decoded{sourceID: id, hash: hash, body: body})
	}
	return items, nil
}

func (s *Service) writeContact(ctx context.Context, principal domain.Principal, body projection) (domain.ID, error) {
	row, err := s.contacts.CreateContact(ctx, principal, practice.ContactInput{
		Kind: body.Kind, GivenName: body.GivenName, MiddleName: body.MiddleName, FamilyName: body.FamilyName,
		Prefix: body.Prefix, Suffix: body.Suffix, FullName: body.FullName, PreferredName: body.PreferredName,
		AlsoKnownAs: body.AlsoKnownAs, DateOfBirth: body.DateOfBirth, DateOfDeath: body.DateOfDeath,
		SSNEIN: body.SSN, EntityType: body.EntityType, FormationState: body.FormationState,
		FormationDate: body.FormationDate, Archived: body.Archived, Source: body.Source,
	})
	if err != nil {
		return "", err
	}
	for _, email := range body.Emails {
		if _, err := s.contacts.AddEmail(ctx, principal, row.ID, text(email.Label), email.Email, text(email.EffectiveFrom), flag(email.Primary)); err != nil {
			return "", err
		}
	}
	for _, phone := range body.Phones {
		if _, err := s.contacts.AddPhone(ctx, principal, row.ID, text(phone.Label), phone.PhoneE164, text(phone.EffectiveFrom), flag(phone.Primary)); err != nil {
			return "", err
		}
	}
	for _, address := range body.Addresses {
		if _, err := s.contacts.AddAddress(ctx, principal, domain.ContactAddress{
			ContactID: row.ID, Label: text(address.Label), Primary: flag(address.Primary),
			Line1: text(address.Line1), Line2: text(address.Line2), City: text(address.City), Region: text(address.Region),
			PostalCode: text(address.PostalCode), Country: text(address.Country),
			EffectiveFrom: text(address.EffectiveFrom), EffectiveTo: text(address.EffectiveTo),
		}); err != nil {
			return "", err
		}
	}
	for _, tag := range body.Tags {
		if _, err := s.contacts.AddContactTag(ctx, principal, row.ID, tag.Tag); err != nil {
			return "", err
		}
	}
	return row.ID, nil
}

func (s *Service) matches(ctx context.Context, principal domain.Principal, id domain.ID, body projection, createdBy domain.ID) error {
	row, err := s.contacts.GetContact(ctx, principal, id)
	if err != nil {
		return destinationErr(err)
	}
	emails, err := s.contacts.ListEmails(ctx, principal, id)
	if err != nil {
		return destinationErr(err)
	}
	phones, err := s.contacts.ListPhones(ctx, principal, id)
	if err != nil {
		return destinationErr(err)
	}
	addresses, err := s.contacts.ListAddresses(ctx, principal, id)
	if err != nil {
		return destinationErr(err)
	}
	tags, err := s.contacts.ListTags(ctx, principal, id)
	if err != nil {
		return destinationErr(err)
	}
	if !sameDestination(row, emails, phones, addresses, tags, body, createdBy) {
		return ErrConflict
	}
	return nil
}

func destinationErr(err error) error {
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == domain.CodeNotFound {
		return ErrConflict
	}
	return err
}

func (s *Service) audit(ctx context.Context, principal domain.Principal, grant portableapproval.Grant, binding string, wrote int) error {
	sum := sha256.Sum256([]byte(strings.Join([]string{auditEntity, grant.FirmID, grant.JobID, grant.Revision}, "\x00")))
	trace := strings.Join([]string{
		"revision=" + grant.Revision,
		"profile=" + grant.ProfileID,
		"evidence=" + grant.EvidenceReference,
		"evidence_revision=" + grant.EvidenceRevision,
		"binding=" + binding,
		"contacts=" + strconv.Itoa(wrote),
	}, " ")
	_, err := s.recorder.Record(ctx, principal, audit.Change{
		ID: domain.ID(hex.EncodeToString(sum[:])), Entity: auditEntity, EntityID: domain.ID(hex.EncodeToString(sum[:])),
		Field: auditField, New: trace, Reason: "contact import commit",
	})
	if err != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *Service) now() time.Time {
	if s.clock != nil {
		return s.clock().UTC()
	}
	return time.Now().UTC()
}
