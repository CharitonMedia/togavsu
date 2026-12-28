package practice

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// nullable distinguishes an omitted field from an explicit JSON null.
type nullable[T any] struct {
	value   *T
	present bool
}

type nullableIntake = nullable[string]

func (n *nullable[T]) UnmarshalJSON(raw []byte) error {
	n.present = true
	return json.Unmarshal(raw, &n.value)
}
func (n nullable[T]) patch() **T {
	if !n.present {
		return nil
	}
	return &n.value
}

type customFieldWrite struct {
	DefinitionID *domain.ID `json:"definition_id"`
	Key          *string    `json:"key"`
	Text         *string    `json:"text"`
	LongText     *string    `json:"long_text"`
	Number       *float64   `json:"number"`
	MoneyCents   *int64     `json:"money_cents"`
	Date         *string    `json:"date"`
	Boolean      *bool      `json:"boolean"`
	Pick         *string    `json:"pick"`
	ContactID    *domain.ID `json:"contact_id"`
}

type matterWrite struct {
	IntakeDOB             nullableIntake         `json:"intake_dob"`
	OpposingParty         nullableIntake         `json:"opposing_party"`
	SituationBrief        nullableIntake         `json:"situation_brief"`
	IntakeFlags           []string               `json:"intake_flags"`
	Name                  *string                `json:"name"`
	PracticeAreaID        *domain.ID             `json:"practice_area_id"`
	Status                *string                `json:"status"`
	Stage                 *string                `json:"stage"`
	CaseNumber            *string                `json:"case_number"`
	StateCaseNumber       *string                `json:"state_case_number"`
	Court                 *string                `json:"court"`
	CountyID              *domain.ID             `json:"county_id"`
	ClientPosition        *string                `json:"client_position"`
	OpenedOn              *string                `json:"opened_on"`
	StatuteOfLimitations  *string                `json:"statute_of_limitations_on"`
	BillingType           *string                `json:"billing_type"`
	FlatFeeCents          *int64                 `json:"flat_fee_cents"`
	MatterRateCents       *int64                 `json:"matter_rate_cents"`
	ResponsibleAttorneyID *domain.ID             `json:"responsible_attorney_user_id"`
	AssignedStaffUserIDs  []domain.ID            `json:"assigned_staff_user_ids"`
	ReferralSourceID      *domain.ID             `json:"referral_source_id"`
	EvergreenMinimumCents nullable[domain.Cents] `json:"evergreen_minimum_cents"`
	ProBono               *bool                  `json:"pro_bono"`
	ZeroFee               *bool                  `json:"zero_fee"`
	AlsoAskedAboutAreaID  nullable[domain.ID]    `json:"also_asked_about_practice_area_id"`
	CustomFields          []customFieldWrite     `json:"custom_fields"`
}

type matterCreateWrite struct {
	matterWrite
	Number        nullableIntake `json:"number"`
	ClosedOn      nullableIntake `json:"closed_on"`
	Imported      bool           `json:"imported"`
	DefaultNumber bool           `json:"default_number"`
}

func (w matterCreateWrite) input() MatterInput {
	in := w.matterWrite.input()
	in.Imported = w.Imported
	in.DefaultNumber = w.DefaultNumber
	if w.Number.present {
		in.NumberSet = true
		if w.Number.value != nil {
			in.Number = *w.Number.value
		}
	}
	if w.ClosedOn.present {
		in.ClosedOnSet = true
		if w.ClosedOn.value != nil {
			in.ClosedOn = *w.ClosedOn.value
		}
	}
	return in
}

func (w matterWrite) input() MatterInput {
	in := MatterInput{IntakeDOB: w.IntakeDOB.patch(), OpposingParty: w.OpposingParty.patch(), SituationBrief: w.SituationBrief.patch(), IntakeFlags: w.IntakeFlags,
		StateCaseNumber: w.StateCaseNumber, ProBono: w.ProBono, ZeroFee: w.ZeroFee,
		AlsoAskedAboutAreaID: w.AlsoAskedAboutAreaID.patch(), EvergreenMinimumCents: w.EvergreenMinimumCents.patch()}
	if w.Name != nil {
		in.Name = *w.Name
	}
	if w.PracticeAreaID != nil {
		in.PracticeAreaID = *w.PracticeAreaID
	}
	if w.Status != nil {
		in.Status = *w.Status
	}
	if w.Stage != nil {
		in.Stage = *w.Stage
	}
	if w.CaseNumber != nil {
		in.CaseNumber = *w.CaseNumber
	}
	if w.Court != nil {
		in.Court = *w.Court
	}
	if w.CountyID != nil {
		in.CountyID = *w.CountyID
	}
	if w.ClientPosition != nil {
		in.ClientPosition = *w.ClientPosition
	}
	if w.OpenedOn != nil {
		in.OpenedOn = *w.OpenedOn
	}
	if w.StatuteOfLimitations != nil {
		in.StatuteOfLimitations = *w.StatuteOfLimitations
	}
	if w.BillingType != nil {
		in.BillingType = *w.BillingType
	}
	if w.FlatFeeCents != nil {
		in.FlatFeeCents = domain.Cents(*w.FlatFeeCents)
	}
	if w.MatterRateCents != nil {
		in.MatterRateCents = domain.Cents(*w.MatterRateCents)
	}
	if w.ResponsibleAttorneyID != nil {
		in.ResponsibleAttorneyID = *w.ResponsibleAttorneyID
	}
	in.AssignedStaffIDs = w.AssignedStaffUserIDs
	if w.ReferralSourceID != nil {
		in.ReferralSourceID = *w.ReferralSourceID
	}
	return in
}

func (w matterWrite) patch() MatterPatch {
	patch := MatterPatch{
		IntakeDOB: w.IntakeDOB.patch(), OpposingParty: w.OpposingParty.patch(), SituationBrief: w.SituationBrief.patch(), IntakeFlags: w.IntakeFlags,
		Name: w.Name, PracticeAreaID: w.PracticeAreaID, Status: w.Status, Stage: w.Stage,
		CaseNumber: w.CaseNumber, Court: w.Court, CountyID: w.CountyID, ClientPosition: w.ClientPosition,
		OpenedOn: w.OpenedOn, StatuteOfLimitations: w.StatuteOfLimitations, BillingType: w.BillingType,
		ResponsibleAttorneyID: w.ResponsibleAttorneyID, AssignedStaffIDs: w.AssignedStaffUserIDs, ReferralSourceID: w.ReferralSourceID,
		StateCaseNumber: w.StateCaseNumber, ProBono: w.ProBono, ZeroFee: w.ZeroFee,
		AlsoAskedAboutAreaID: w.AlsoAskedAboutAreaID.patch(), EvergreenMinimumCents: w.EvergreenMinimumCents.patch(),
	}
	if w.FlatFeeCents != nil {
		cents := domain.Cents(*w.FlatFeeCents)
		patch.FlatFeeCents = &cents
	}
	if w.MatterRateCents != nil {
		cents := domain.Cents(*w.MatterRateCents)
		patch.MatterRateCents = &cents
	}
	return patch
}

type contactWrite struct {
	Kind             *string            `json:"kind"`
	Prefix           *string            `json:"prefix"`
	GivenName        *string            `json:"given_name"`
	MiddleName       *string            `json:"middle_name"`
	FamilyName       *string            `json:"family_name"`
	Suffix           *string            `json:"suffix"`
	OrganizationName *string            `json:"organization_name"`
	PreferredName    *string            `json:"preferred_name"`
	AlsoKnownAs      []string           `json:"also_known_as"`
	DateOfBirth      *string            `json:"date_of_birth"`
	DateOfDeath      *string            `json:"date_of_death"`
	Identifier       *string            `json:"identifier"`
	IdentifierKind   *string            `json:"identifier_kind"`
	EntityType       *string            `json:"entity_type"`
	FormationState   *string            `json:"formation_state"`
	FormationDate    *string            `json:"formation_date"`
	Source           *string            `json:"source"`
	CustomFields     []customFieldWrite `json:"custom_fields"`
}

func (w contactWrite) input() ContactInput {
	in := ContactInput{}
	if w.Kind != nil {
		in.Kind = *w.Kind
	}
	if w.GivenName != nil {
		in.GivenName = *w.GivenName
	}
	if w.MiddleName != nil {
		in.MiddleName = *w.MiddleName
	}
	if w.FamilyName != nil {
		in.FamilyName = *w.FamilyName
	}
	if w.Suffix != nil {
		in.Suffix = *w.Suffix
	}
	if w.OrganizationName != nil {
		in.FullName = *w.OrganizationName
	}
	if w.PreferredName != nil {
		in.PreferredName = *w.PreferredName
	}
	if w.AlsoKnownAs != nil {
		in.AlsoKnownAs = joinAKA(w.AlsoKnownAs)
	}
	if w.DateOfBirth != nil {
		in.DateOfBirth = *w.DateOfBirth
	}
	if w.DateOfDeath != nil {
		in.DateOfDeath = *w.DateOfDeath
	}
	if w.Identifier != nil {
		in.SSNEIN = *w.Identifier
	}
	if w.EntityType != nil {
		in.EntityType = *w.EntityType
	}
	if w.FormationState != nil {
		in.FormationState = *w.FormationState
	}
	if w.FormationDate != nil {
		in.FormationDate = *w.FormationDate
	}
	if w.Source != nil {
		in.Source = *w.Source
	}
	if w.Prefix != nil {
		in.Prefix = *w.Prefix
	}
	return in
}

func (w contactWrite) patch() ContactPatch {
	patch := ContactPatch{
		Kind: w.Kind, Prefix: w.Prefix, GivenName: w.GivenName, MiddleName: w.MiddleName, FamilyName: w.FamilyName,
		Suffix: w.Suffix, FullName: w.OrganizationName, PreferredName: w.PreferredName,
		DateOfBirth: w.DateOfBirth, DateOfDeath: w.DateOfDeath, SSNEIN: w.Identifier,
		EntityType: w.EntityType, FormationState: w.FormationState, FormationDate: w.FormationDate, Source: w.Source,
	}
	if w.AlsoKnownAs != nil {
		aka := joinAKA(w.AlsoKnownAs)
		patch.AlsoKnownAs = &aka
	}
	return patch
}

type partyWrite struct {
	MatterID       domain.ID       `json:"matter_id"`
	ContactID      domain.ID       `json:"contact_id"`
	Role           *string         `json:"role"`
	Primary        *bool           `json:"primary"`
	RoleAttributes json.RawMessage `json:"role_attributes"`
	ServiceAddress *string         `json:"service_address_id"`
	Notes          *string         `json:"notes"`
}

func (w partyWrite) input() PartyInput {
	in := PartyInput{ContactID: w.ContactID}
	if w.Role != nil {
		in.Role = *w.Role
	}
	if w.Primary != nil {
		in.Primary = *w.Primary
	}
	if len(w.RoleAttributes) > 0 {
		in.RoleAttributes = string(w.RoleAttributes)
	}
	if w.ServiceAddress != nil {
		in.ServiceAddress = *w.ServiceAddress
	}
	if w.Notes != nil {
		in.Notes = *w.Notes
	}
	return in
}

func (w partyWrite) patch() PartyPatch {
	patch := PartyPatch{Role: w.Role, Primary: w.Primary, ServiceAddress: w.ServiceAddress, Notes: w.Notes}
	if len(w.RoleAttributes) > 0 {
		raw := string(w.RoleAttributes)
		patch.RoleAttributes = &raw
	}
	return patch
}

type noteWrite struct {
	MatterID         domain.ID  `json:"matter_id"`
	ContactID        domain.ID  `json:"contact_id"`
	Title            *string    `json:"title"`
	Body             *string    `json:"body"`
	Pinned           *bool      `json:"pinned"`
	Tags             []string   `json:"tags"`
	Status           *string    `json:"status"`
	Imported         *bool      `json:"imported"`
	OriginalDate     *string    `json:"original_date"`
	OriginalAuthorID *domain.ID `json:"original_author_id"`
	SourceAuthor     *string    `json:"source_author"`
}

func (w noteWrite) input() NoteInput {
	in := NoteInput{MatterID: w.MatterID, ContactID: w.ContactID, Tags: w.Tags, Imported: w.Imported}
	if w.Title != nil {
		in.Title = *w.Title
	}
	if w.Body != nil {
		in.Body = *w.Body
	}
	if w.Pinned != nil {
		in.Pinned = *w.Pinned
	}
	if w.Status != nil {
		in.Status = *w.Status
	}
	if w.OriginalDate != nil {
		in.OriginalDate = *w.OriginalDate
	}
	if w.OriginalAuthorID != nil {
		in.OriginalAuthorID = *w.OriginalAuthorID
	}
	if w.SourceAuthor != nil {
		in.SourceAuthor = *w.SourceAuthor
	}
	return in
}

func (w noteWrite) patch() NotePatch {
	return NotePatch{
		Title: w.Title, Body: w.Body, Pinned: w.Pinned, Status: w.Status, Tags: w.Tags, HasTags: w.Tags != nil,
		HasProvenance: w.Imported != nil || w.OriginalDate != nil || w.OriginalAuthorID != nil || w.SourceAuthor != nil,
	}
}

type conflictWrite struct {
	Name         *string    `json:"name"`
	Aliases      []string   `json:"aliases"`
	DateOfBirth  *string    `json:"date_of_birth"`
	Relationship *string    `json:"relationship"`
	Scope        *string    `json:"scope"`
	Reason       *string    `json:"reason"`
	MatterID     *domain.ID `json:"matter_id"`
	FromDate     *string    `json:"from_date"`
	ToDate       *string    `json:"to_date"`
	Source       *string    `json:"source"`
}

func (w conflictWrite) input() ConflictInput {
	in := ConflictInput{}
	if w.Name != nil {
		in.Name = *w.Name
	}
	if w.Aliases != nil {
		in.Aliases = encodeConflictAliases(w.Aliases)
	}
	if w.DateOfBirth != nil {
		in.DateOfBirth = *w.DateOfBirth
	}
	if w.Relationship != nil {
		in.Relationship = *w.Relationship
	}
	if w.Scope != nil {
		in.Scope = *w.Scope
	}
	if w.Reason != nil {
		in.Reason = *w.Reason
	}
	if w.MatterID != nil {
		in.MatterID = *w.MatterID
	}
	if w.FromDate != nil {
		in.StartsOn = *w.FromDate
	}
	if w.ToDate != nil {
		in.EndsOn = *w.ToDate
	}
	if w.Source != nil {
		in.Source = *w.Source
	}
	return in
}

func when(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func idOrNil(id domain.ID) any {
	if id.IsZero() {
		return nil
	}
	return id
}

func stringOrNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func splitAKA(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func contactDoc(row domain.Contact, fields []ShownField) map[string]any {
	var identifier any
	if row.SSNEINCiphertext != "" {
		identifier = row.SSNEINCiphertext
	}
	org := ""
	if row.Kind == KindOrganization {
		org = row.FullName
	}
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"kind": row.Kind, "prefix": row.Prefix, "given_name": row.GivenName, "middle_name": row.MiddleName, "family_name": row.FamilyName,
		"suffix": row.Suffix, "organization_name": org, "full_name": row.FullName, "preferred_name": row.PreferredName,
		"also_known_as": splitAKA(row.AlsoKnownAs), "date_of_birth": row.DateOfBirth, "date_of_death": row.DateOfDeath,
		"identifier": identifier, "entity_type": row.EntityType, "formation_state": row.FormationState,
		"formation_date": row.FormationDate, "archived": row.Archived, "source": row.Source,
		"custom_fields": shownDocs(fields),
	}
}

func shownDocs(fields []ShownField) []map[string]string {
	out := make([]map[string]string, 0, len(fields))
	for _, field := range fields {
		out = append(out, map[string]string{
			"definition_id": string(field.DefinitionID), "key": field.Key, "label": field.Label, "value": field.Value,
		})
	}
	return out
}

// contactDocument is a contact as the API returns it in lists and after a write: the
// SSN or EIN masked to its last four digits. contactDocumentFull is the single-contact
// read, which returns the full number and logs the view.
func (h *Handler) contactDocument(ctx context.Context, p domain.Principal, row domain.Contact) (map[string]any, error) {
	fields, err := h.Svc.CustomFields(ctx, p, RecordContact, row.ID, domain.ID(""))
	if err != nil {
		return nil, err
	}
	if row.SSNEINCiphertext != "" {
		row.SSNEINCiphertext = MaskIdentifier(row.Kind, row.SSNEINCiphertext)
	}
	return contactDoc(row, fields), nil
}

func (h *Handler) contactDocumentFull(ctx context.Context, p domain.Principal, row domain.Contact) (map[string]any, error) {
	fields, err := h.Svc.CustomFields(ctx, p, RecordContact, row.ID, domain.ID(""))
	if err != nil {
		return nil, err
	}
	if row.SSNEINCiphertext != "" {
		view := func(ctx context.Context) error { return h.Svc.logIdentifierView(ctx, p, row) }
		if after := domain.AfterResponseFrom(ctx); after != nil {
			// The include= reader may still refuse this read; log the view only
			// once the number is sure to go out.
			after.Add(view)
		} else if err := view(ctx); err != nil {
			return nil, err
		}
	}
	return contactDoc(row, fields), nil
}

func partyDoc(row domain.MatterParty) map[string]any {
	var attrs any
	if row.RoleAttributes != "" {
		var parsed any
		if json.Unmarshal([]byte(row.RoleAttributes), &parsed) == nil {
			attrs = parsed
		} else {
			attrs = row.RoleAttributes
		}
	}
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"matter_id": row.MatterID, "contact_id": row.ContactID, "role": row.Role, "primary": row.Primary,
		"role_attributes": attrs, "service_address_id": idOrNil(domain.ID(row.ServiceAddress)), "notes": row.Notes,
	}
}

func (h *Handler) noteDoc(row domain.Note) map[string]any {
	tags := []string{}
	for _, tag := range h.Svc.db.NoteTags(row.ID) {
		tags = append(tags, tag.Tag)
	}
	return noteDocument(row, tags)
}

func noteDocument(row domain.Note, tags []string) map[string]any {
	if tags == nil {
		tags = []string{}
	}
	doc := map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"matter_id": idOrNil(row.MatterID), "contact_id": idOrNil(row.ContactID), "author_id": row.AuthorID,
		"title": row.Title, "body": row.Body, "pinned": row.Pinned, "tags": tags, "status": row.Status,
	}
	if row.Imported {
		doc["imported"] = true
		doc["original_date"] = stringOrNil(row.OriginalDate)
		doc["original_author_id"] = idOrNil(row.OriginalAuthorID)
		doc["source_author"] = stringOrNil(row.SourceAuthor)
		doc["missing_original_fields"] = noteMissingOriginalFields(row)
	}
	return doc
}

func conflictDoc(row domain.ConflictRecord) map[string]any {
	var reason any
	if row.Reason != "" {
		reason = row.Reason
	}
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"name": row.Name, "aliases": decodeConflictAliases(row.Aliases), "date_of_birth": row.DateOfBirth,
		"relationship": canonicalRelationship(row.Relationship), "scope": row.Scope, "reason": reason,
		"matter_id": idOrNil(row.MatterID), "from_date": row.StartsOn, "to_date": row.EndsOn, "source": row.Source,
	}
}

func phoneDoc(row domain.ContactPhone) map[string]any {
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"contact_id": row.ContactID, "label": row.Label, "primary": row.Primary, "e164": row.PhoneE164,
		"effective_from": row.EffectiveFrom, "effective_to": row.EffectiveTo,
	}
}

func emailDoc(row domain.ContactEmail) map[string]any {
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"contact_id": row.ContactID, "label": row.Label, "primary": row.Primary, "email": row.Email,
		"effective_from": row.EffectiveFrom, "effective_to": row.EffectiveTo,
	}
}

func addressDoc(row domain.ContactAddress) map[string]any {
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"contact_id": row.ContactID, "label": row.Label, "primary": row.Primary, "line1": row.Line1, "line2": row.Line2,
		"city": row.City, "region": row.Region, "postal_code": row.PostalCode, "country": row.Country,
		"effective_from": row.EffectiveFrom, "effective_to": row.EffectiveTo,
	}
}

func tagDoc(row domain.ContactTag) map[string]any {
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"contact_id": row.ContactID, "tag": row.Tag,
	}
}

func markerDoc(row MatterMarker) map[string]any {
	updated := row.UpdatedAt
	if updated.IsZero() {
		updated = row.CreatedAt
	}
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(updated),
		"matter_id": row.MatterID, "marker_id": row.MarkerID, "practice_area_id": idOrNil(row.PracticeAreaID),
	}
}

func fieldDoc(row FieldDef) map[string]any {
	options := row.Options
	if options == nil {
		options = []string{}
	}
	areas := row.PracticeAreaIDs
	if areas == nil {
		areas = []domain.ID{}
	}
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"record_type": row.RecordType, "key": row.Key, "label": row.Label, "field_type": row.FieldType,
		"sort_order": row.SortOrder, "required": row.Required, "practice_area_ids": areas, "options": options,
		"retired": row.Retired,
	}
}

func areaReadDoc(p domain.Principal, row domain.PracticeArea, publicStep bool) map[string]any {
	if p.ModuleID != "" && (p.UserID.IsZero() || publicStep) {
		return map[string]any{"id": row.ID, "name": row.Name, "active": row.Active}
	}
	return areaDoc(row)
}

func areaDoc(row domain.PracticeArea) map[string]any {
	var stages []string
	_ = json.Unmarshal([]byte(row.Stages), &stages)
	if stages == nil {
		stages = []string{}
	}
	types := splitAKA(row.MatterTypes)
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"name": row.Name, "matter_types": types, "stages": stages, "active": row.Active,
	}
}

func countyDoc(row domain.County) map[string]any {
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"name": row.Name, "state": row.State,
	}
}

func checkDoc(run ConflictRun) map[string]any {
	hits := make([]map[string]any, 0, len(run.Hits))
	for _, hit := range run.Hits {
		var decision, reason any
		if hit.Decision != "" {
			decision = hit.Decision
		}
		if hit.Reason != "" {
			reason = hit.Reason
		}
		doc := map[string]any{
			"id": hit.ID, "matched_record_type": hit.MatchedRecordType, "matched_id": hit.MatchedID,
			"score": hit.Score, "name": hit.Name, "decision": decision, "reason": reason,
		}
		if hit.NoGo != nil {
			doc["no_go"] = hit.NoGo
		}
		hits = append(hits, doc)
	}
	return map[string]any{
		"id": run.ID, "created_at": when(run.CreatedAt), "created_by": run.CreatedBy,
		"updated_at": when(run.CreatedAt), "matter_id": run.MatterID, "hits": hits, "names": append([]string{}, run.Names...),
	}
}

func eventDoc(row TimelineEntry) map[string]any {
	return map[string]any{
		"id": row.ID, "created_at": when(row.At), "created_by": row.CreatedBy, "actor_kind": row.ActorKind,
		"actor_id": idOrNil(row.ActorID), "actor_name": row.ActorName, "module_id": row.ModuleID, "action": row.Action, "record_type": row.RecordType,
		"record_id": row.RecordID, "matter_id": idOrNil(row.MatterID), "summary": row.Summary,
		"client_visible": row.ClientVisible,
	}
}

func pageDoc(n int) map[string]any {
	return listPage(n, "")
}

func listPage(n int, next string) map[string]any {
	if n < domain.APIPageSizeMin {
		n = domain.APIPageSizeMin
	}
	var cursor any
	if next != "" {
		cursor = next
	}
	return map[string]any{"limit": n, "next_cursor": cursor}
}

func listEnvelope(rows any, n int, next string) map[string]any {
	if rows == nil {
		rows = []any{}
	}
	return map[string]any{"data": rows, "page": listPage(n, next)}
}

func referralDoc(row domain.ReferralSource) map[string]any {
	return map[string]any{
		"id": row.ID, "created_at": when(row.CreatedAt), "created_by": row.CreatedBy, "updated_at": when(row.UpdatedAt),
		"name": row.Name, "kind": row.Kind, "contact_id": idOrNil(row.ContactID), "active": row.Active,
	}
}

type conflictPatch struct {
	Name         *string             `json:"name"`
	Aliases      []string            `json:"aliases"`
	DateOfBirth  nullable[string]    `json:"date_of_birth"`
	Relationship *string             `json:"relationship"`
	Scope        *string             `json:"scope"`
	Reason       *string             `json:"reason"`
	MatterID     nullable[domain.ID] `json:"matter_id"`
	FromDate     nullable[string]    `json:"from_date"`
	ToDate       nullable[string]    `json:"to_date"`
	Source       *string             `json:"source"`
}

func applyConflictField[T any](dst *T, field nullable[T]) {
	if field.present {
		var zero T
		*dst = zero
		if field.value != nil {
			*dst = *field.value
		}
	}
}

// Keep ordinary aliases compatible with existing rows and retry keys.
// Encode lists containing delimiters so a single name stays a single match.
const aliasListPrefix = "conflict-aliases:v1:"

func encodeConflictAliases(names []string) string {
	var clean []string
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			clean = append(clean, name)
		}
	}
	for _, name := range clean {
		if strings.ContainsAny(name, ",;\n") || strings.HasPrefix(name, aliasListPrefix) {
			data, _ := json.Marshal(clean)
			return aliasListPrefix + string(data)
		}
	}
	return joinAKA(clean)
}
func decodeConflictAliases(raw string) []string {
	if data, ok := strings.CutPrefix(raw, aliasListPrefix); ok {
		var names []string
		if json.Unmarshal([]byte(data), &names) == nil && names != nil {
			return names
		}
	}
	out := []string{}
	for _, name := range splitAliases(raw) {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}
