package portablecommit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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

// DuplicateDecision determines how a commit handles a prior upload's source ID.
type DuplicateDecision int

const (
	ReplayExisting DuplicateDecision = iota
	RequireDuplicateDecision
	CreateDuplicates
	ImportNewOnly
)

// ErrDuplicateDecision means a prior import needs an explicit operator choice.
var ErrDuplicateDecision = errors.New("previously imported contacts require confirmation")

// Recorder appends the commit audit. The practice store appends the contact's
// own audit in the same transaction.
type Recorder interface {
	Record(ctx context.Context, principal domain.Principal, change audit.Change) (domain.AuditEntry, error)
}

// Result reports the contacts written or verified by this commit. Repeated is
// true when the call wrote nothing.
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
	evidence *EvidencePolicy
}

// EvidencePolicy supplies the installation's shared evidence exclusion and
// checks its audit history while both repository locks are held.
type EvidencePolicy struct {
	Lock               func(context.Context, portableapproval.Selection) (peer *portableimport.Repository, unlock func(), err error)
	Check              func(context.Context, portableapproval.Selection) error
	OwnsJob            func(context.Context, domain.Principal, portableapproval.Selection) bool
	LockAdministrators func(context.Context, domain.Principal, domain.ID) error
}

// New requires the staging repository, the contacts approval service, the
// practice service backed by durable, and audit. durable's pool is the only
// transaction this writer will use.
func New(repo *portableimport.Repository, approval *portableapproval.Service, contacts *practice.Service, durable *practice.Durable, recorder Recorder, evidence *EvidencePolicy) (*Service, error) {
	if repo == nil || approval == nil || contacts == nil || durable == nil || durable.Pool() == nil || recorder == nil {
		return nil, errors.New("portable contact commit requires staging, approval, contacts, and audit")
	}
	if evidence != nil && (evidence.Lock == nil || evidence.Check == nil || evidence.OwnsJob == nil || evidence.LockAdministrators == nil) {
		return nil, errors.New("portable contact commit evidence policy is incomplete")
	}
	return &Service{repo: repo, approval: approval, contacts: contacts, durable: durable, recorder: recorder, clock: time.Now, evidence: evidence}, nil
}

// Commit writes sel or replays it. Approval grants stay non-committing; a
// failed revalidation writes nothing.
//
// Order:
//  1. Revalidate on a detached context. A missing approval audit commits in
//     its own transaction before the repository writes the audited stamp, so
//     a later contact rollback cannot remove that audit or leave the stamp
//     behind it.
//  2. HoldEvidenceAndScope. The repository takes its root lock, then the
//     evidence reference, then the scope, and drops root before returning.
//     Release is the scope lock, then the evidence lock. Nothing in the rest
//     of Commit takes those locks again.
//  3. Recheck authority, the evidence pointer, the approval, and the
//     projection bytes without writing.
//  4. Open and finish the contact transaction while the practice store's
//     mutation exclusion is held. Commit returns only after that transaction
//     commits or rolls back, and only then releases the filesystem exclusion.
func (s *Service) Commit(ctx context.Context, principal domain.Principal, sel portableapproval.Selection) (Result, error) {
	return s.CommitWithDuplicateDecision(ctx, principal, sel, ReplayExisting, "")
}

// CommitWithDuplicateDecision applies the operator's choice under the same
// evidence exclusion as Commit.
func (s *Service) CommitWithDuplicateDecision(ctx context.Context, principal domain.Principal, sel portableapproval.Selection, duplicates DuplicateDecision, confirmed string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	// This call owns the contact transaction. Joining a transaction the caller
	// opened would release the source exclusion and the practice store before
	// that transaction commits.
	if audit.Tx(ctx, s.durable.Pool()) != nil {
		return Result{}, ErrUnavailable
	}
	if sel.FirmID == "" || sel.FirmID != s.repo.InstallationID() || sel.Revision == "" {
		return Result{}, ErrUnavailable
	}
	if s.evidence != nil && !s.evidence.OwnsJob(ctx, principal, sel) {
		return Result{}, ErrUnavailable
	}
	grant, err := s.approval.Revalidate(audit.Detach(ctx), principal, sel)
	if err != nil {
		return Result{}, err
	}
	if err := grantReady(grant, sel); err != nil {
		return Result{}, err
	}
	var peer *portableimport.Repository
	if s.evidence != nil {
		other, release, err := s.evidence.Lock(ctx, sel)
		if err != nil {
			return Result{}, err
		}
		defer release()
		peer = other
	}
	scope := portableimport.Scope{Owner: sel.FirmID, Job: sel.JobID}
	var unlock func()
	if peer == nil {
		unlock, err = s.repo.HoldEvidenceAndScope(scope, sel.EvidenceReference)
	} else {
		unlock, err = s.repo.HoldOverlapEvidenceAndScope(scope, sel.EvidenceReference, peer)
	}
	if err != nil {
		return Result{}, holdErr(err)
	}
	defer unlock()
	if s.evidence != nil {
		if err := s.evidence.Check(ctx, sel); err != nil {
			return Result{}, err
		}
	}
	if _, err := s.recheck(ctx, principal, sel, grant); err != nil {
		return Result{}, err
	}
	if err := fireBeforeWrite(); err != nil {
		return Result{}, err
	}
	var result Result
	err = s.durable.Transact(ctx, s.contacts, func(ctx context.Context, contacts *practice.Service) error {
		if audit.Tx(ctx, s.durable.Pool()) == nil {
			return ErrUnavailable
		}
		writer := *s
		writer.contacts = contacts
		var err error
		result, err = writer.commit(ctx, principal, sel, grant, duplicates, confirmed)
		return err
	})
	if errors.Is(err, practice.ErrTransactionOpen) {
		return Result{}, ErrUnavailable
	}
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

type decoded struct {
	sourceID string
	hash     string
	body     projection
}

func (s *Service) commit(ctx context.Context, principal domain.Principal, sel portableapproval.Selection, grant portableapproval.Grant, duplicates DuplicateDecision, confirmed string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	checked, err := s.recheck(ctx, principal, sel, grant)
	if err != nil {
		return Result{}, err
	}
	binding := checked.binding
	items := checked.items
	result := Result{Revision: grant.Revision, Contacts: make([]Committed, 0, len(items))}
	wrote, copied := none, none
	var originals []string
	for _, item := range items {
		row, inserted, err := s.reserve(ctx, principal, grant, binding, item)
		if err != nil {
			return Result{}, err
		}
		if !inserted && duplicates == ImportNewOnly {
			continue
		}
		var original string
		var needsDecision bool
		if !inserted && row.JobID != grant.JobID {
			previous, found, err := s.loadDuplicate(ctx, grant, item.sourceID)
			if err != nil {
				return Result{}, err
			}
			if found {
				row = previous
			} else if duplicates == CreateDuplicates {
				originals = append(originals, duplicateIdentity(item.sourceID, row))
				original = row.ContactID
			} else if duplicates == RequireDuplicateDecision {
				needsDecision = true
			}
		}
		if !inserted {
			if row.ProjectionSHA256 != item.hash {
				return Result{}, ErrConflict
			}
			if err := s.matches(ctx, principal, domain.ID(row.ContactID), item.body, domain.ID(row.CreatedBy)); err != nil {
				return Result{}, err
			}
		}
		if needsDecision {
			return Result{}, ErrDuplicateDecision
		}
		if !inserted && original == "" {
			result.Contacts = append(result.Contacts, Committed{SourceID: item.sourceID, ContactID: domain.ID(row.ContactID), Repeated: true})
			continue
		}
		contactID, err := s.writeContact(ctx, principal, item.body)
		if err != nil {
			return Result{}, err
		}
		if original != "" {
			if err := s.recordDuplicate(ctx, principal, grant, item, original, contactID); err != nil {
				return Result{}, err
			}
			copied++
		} else if err := s.assignContact(ctx, grant, item.sourceID, item.hash, contactID); err != nil {
			return Result{}, err
		}
		if err := s.matches(ctx, principal, contactID, item.body, principal.UserID); err != nil {
			return Result{}, err
		}
		wrote++
		result.Contacts = append(result.Contacts, Committed{SourceID: item.sourceID, ContactID: contactID})
	}
	// A fully completed retry needs no new authorization because it writes
	// nothing. Every write must still match the outstanding set shown.
	if duplicates == CreateDuplicates && wrote > none && confirmed != duplicateFingerprint(originals) {
		return Result{}, ErrDuplicateDecision
	}
	if wrote > none {
		if err := s.audit(ctx, principal, grant, binding, wrote, copied); err != nil {
			return Result{}, err
		}
	}
	if err := fireVisibleBarrier(); err != nil {
		return Result{}, err
	}
	if err := fireCommitFault(); err != nil {
		return Result{}, err
	}
	result.Repeated = wrote == none
	return result, nil
}

func duplicateIdentity(sourceID string, row reservation) string {
	return strings.Join([]string{sourceID, row.ContactID, fmt.Sprint(row.CreatedAt)}, "\x00")
}

func duplicateFingerprint(originals []string) string {
	slices.Sort(originals)
	sum := sha256.Sum256([]byte(strings.Join(originals, "\x00")))
	return hex.EncodeToString(sum[:])
}

type checkedSource struct {
	binding string
	items   []decoded
}

func grantReady(grant portableapproval.Grant, sel portableapproval.Selection) error {
	if grant.CommitAllowed || grant.DomainWrites != none || grant.Revision != sel.Revision || grant.FirmID != sel.FirmID || grant.JobID != sel.JobID {
		return ErrConflict
	}
	version, sum := portabledata.ContactsImportContract()
	if grant.FormatVersion != version || grant.SchemaSHA256 != sum || grant.TableVersion == "" || grant.SourceSystem == "" || grant.DatasetID == "" {
		return portableapproval.ErrStale
	}
	return nil
}

func holdErr(err error) error {
	if err == nil {
		return nil
	}
	return ErrUnavailable
}

func (s *Service) recheck(ctx context.Context, principal domain.Principal, sel portableapproval.Selection, grant portableapproval.Grant) (checkedSource, error) {
	if err := grantReady(grant, sel); err != nil {
		return checkedSource{}, err
	}
	held, err := s.repo.ReadHeld(portableimport.Scope{Owner: sel.FirmID, Job: sel.JobID}, sel.EvidenceReference)
	if err != nil || held.Cancelled || !held.ApprovalOK || !held.AssociationOK {
		return checkedSource{}, ErrUnavailable
	}
	if !held.CurrentOK || held.CurrentRevision != grant.EvidenceRevision || held.Approval.Revision != grant.Revision || held.Approval.EvidenceRevision != grant.EvidenceRevision {
		return checkedSource{}, portableapproval.ErrStale
	}
	if held.Approval.Sensitive != grant.SensitiveContact {
		return checkedSource{}, ErrConflict
	}
	assoc := held.Association
	if assoc.OutcomeAuditID == "" || assoc.SourceSystem != grant.SourceSystem || assoc.DatasetID != grant.DatasetID || assoc.ProfileID != grant.ProfileID || assoc.Namespace != grant.Namespace || assoc.EvidenceReference != grant.EvidenceReference || assoc.EvidenceRevision != grant.EvidenceRevision || assoc.ArchiveDigest != grant.ArchiveDigest {
		return checkedSource{}, portableapproval.ErrStale
	}
	approver := domain.ID(held.Approval.AdministratorID)
	if s.evidence != nil && audit.Tx(ctx, s.durable.Pool()) != nil {
		if err := s.evidence.LockAdministrators(ctx, principal, approver); err != nil {
			return checkedSource{}, err
		}
	}
	if err := s.approval.AuthorizeSelection(ctx, principal, approver, held.Approval.Sensitive); err != nil {
		return checkedSource{}, err
	}
	items, err := decodeApproved(grant, sel, held.Projections, held.Approval)
	if err != nil {
		return checkedSource{}, err
	}
	return checkedSource{binding: assoc.OutcomeAuditID, items: items}, nil
}

func decodeApproved(grant portableapproval.Grant, sel portableapproval.Selection, projections map[string][]byte, approval portableimport.ContactApproval) ([]decoded, error) {
	want := map[string]portableapproval.ContactFact{}
	for _, contact := range grant.Contacts {
		if _, ok := want[contact.SourceID]; ok || contact.SourceID == "" || contact.ProjectionSHA256 == "" {
			return nil, ErrConflict
		}
		want[contact.SourceID] = contact
	}
	if len(want) == 0 || len(want) != len(sel.SourceIDs) || len(approval.Contacts) != len(want) {
		return nil, ErrConflict
	}
	for _, contact := range approval.Contacts {
		fact, ok := want[contact.SourceID]
		if !ok || fact.ProjectionSHA256 != contact.ProjectionSHA256 {
			return nil, ErrConflict
		}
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
		raw := projections[id]
		if len(raw) == 0 {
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

func (s *Service) audit(ctx context.Context, principal domain.Principal, grant portableapproval.Grant, binding string, wrote, copied int) error {
	sum := sha256.Sum256([]byte(strings.Join([]string{auditEntity, grant.FirmID, grant.JobID, grant.Revision}, "\x00")))
	trace := strings.Join([]string{
		"revision=" + grant.Revision,
		"profile=" + grant.ProfileID,
		"evidence=" + grant.EvidenceReference,
		"evidence_revision=" + grant.EvidenceRevision,
		"binding=" + binding,
		"contacts=" + strconv.Itoa(wrote),
	}, " ")
	if copied > none {
		trace += " duplicates=" + strconv.Itoa(copied)
	}
	_, err := s.recorder.Record(ctx, principal, audit.Change{
		Entity: auditEntity, EntityID: domain.ID(hex.EncodeToString(sum[:])),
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
