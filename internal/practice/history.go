package practice

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

// History returns edit history for a matter or contact, newest first.
// Attorney-only values are redacted for staff.
func (s *Service) History(ctx context.Context, p domain.Principal, entity string, id domain.ID) ([]HistoryRow, error) {
	switch entity {
	case "matter":
		// History is not a shared client item. A client read of the matter does not include it.
		if err := s.gateMatterShared(ctx, p, id, domain.ActionRead, false); err != nil {
			return nil, err
		}
	case "contact":
		if err := s.readableContact(ctx, p, id); err != nil {
			return nil, err
		}
	default:
		return nil, domain.Invalid("entity", "history is available for a matter or contact")
	}
	rows := s.db.Audits()
	var out []HistoryRow
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if entity == "matter" && row.MatterID != id && row.Entry.EntityID != id {
			continue
		}
		if entity == "contact" && row.ContactID != id && row.Entry.EntityID != id {
			continue
		}
		if !row.MatterID.IsZero() && !s.visibleMatter(ctx, p, row.MatterID) {
			continue
		}
		if s.auditRecordAllows(ctx, p, row.Entry) {
			out = append(out, s.historyRow(ctx, p, row))
		}
	}
	return out, nil
}

// Timeline returns matter events, newest first.
func (s *Service) Timeline(ctx context.Context, p domain.Principal, matter domain.ID) ([]TimelineEntry, error) {
	if err := s.gateMatter(ctx, p, matter, domain.ActionRead); err != nil {
		return nil, err
	}
	// A client who can read the shared matter still only sees client-visible events.
	clientView := s.gateMatterShared(ctx, p, matter, domain.ActionRead, false) != nil
	events, err := s.sharedEvents(ctx, matter, time.Time{})
	if err != nil {
		return nil, err
	}
	var out []TimelineEntry
	for i := len(events) - 1; i >= 0; i-- {
		row := events[i]
		if row.MatterID != matter {
			continue
		}
		if clientView && !row.ClientVisible {
			continue
		}
		if !s.pasuEventAllows(ctx, p, row) || !s.fileEventAllows(ctx, p, row) || !s.moneyEventAllows(ctx, p, row) {
			continue
		}
		out = append(out, s.timelineRow(ctx, row))
	}
	return out, nil
}

// ActivityFeed returns the firm activity stream the caller can see.
func (s *Service) ActivityFeed(ctx context.Context, p domain.Principal, actorKindFilter string) ([]ActivityGroup, error) {
	view, err := s.Activity(ctx, p, ActivityQuery{Tab: actorKindFilter})
	if err != nil {
		return nil, err
	}
	return view.Groups, nil
}

// Activity returns the feed with tab counts, staff chips, and a page.
// The Agents tab is API tokens and modules together.
func (s *Service) Activity(ctx context.Context, p domain.Principal, q ActivityQuery) (ActivityView, error) {
	ctx = withSettingsMemo(ctx)
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionRead}); err != nil {
		return ActivityView{}, err
	}
	window := s.intSetting(ctx, "activity.window_days", domain.ActivityWindowDays)
	limit := s.intSetting(ctx, "activity.page_size", domain.ActivityPageSize)
	cutoff := s.clock().AddDate(0, 0, -window)
	events, err := s.sharedEvents(ctx, "", cutoff)
	if err != nil {
		return ActivityView{}, err
	}
	var all []TimelineEntry
	for i := len(events) - 1; i >= 0; i-- {
		row := events[i]
		if row.CreatedAt.Before(cutoff) {
			continue
		}
		if !s.feedAllows(ctx, p, row) {
			continue
		}
		all = append(all, s.timelineRow(ctx, row))
	}
	view := ActivityView{Tab: q.Tab, UserID: string(q.UserID), People: []ActivityChip{}}
	people := map[domain.ID]int{}
	for _, row := range all {
		view.All++
		switch row.ActorKind {
		case "client":
			view.Clients++
		case "staff":
			view.Staff++
			people[row.ActorID]++
		}
		if row.ActorKind == "agent" || row.ActorKind == "module" || row.ModuleID != "" {
			view.Agents++
		}
	}
	for id, count := range people {
		name := string(id)
		if user, err := s.db.User(ctx, id); err == nil && user.Name != "" {
			name = user.Name
		}
		view.People = append(view.People, ActivityChip{ID: id, Name: name, Count: count})
	}
	var rows []TimelineEntry
	for _, row := range all {
		if !activityTab(q.Tab, row.ActorKind, row.ModuleID) {
			continue
		}
		if !q.UserID.IsZero() && row.ActorID != q.UserID {
			continue
		}
		rows = append(rows, row)
	}
	if q.Cursor != "" {
		cut := 0
		for cut < len(rows) && string(rows[cut].ID) != q.Cursor {
			cut++
		}
		if cut < len(rows) {
			rows = rows[cut+1:]
		}
	}
	if len(rows) > limit {
		view.Next = string(rows[limit-1].ID)
		rows = rows[:limit]
	}
	view.Groups = groupActivity(rows, s.clock(), s.setting(ctx, "firm.time_zone", "UTC"))
	if view.Groups == nil {
		view.Groups = []ActivityGroup{}
	}
	return view, nil
}

func activityTab(tab, kind, module string) bool {
	switch tab {
	case "", "all":
		return true
	case "clients":
		return kind == "client"
	case "staff":
		return kind == "staff"
	case "agents":
		return kind == "agent" || kind == "module" || module != ""
	case "module":
		return kind == "module" || module != ""
	default:
		return kind == tab
	}
}

func (s *Service) timelineRow(ctx context.Context, row domain.Event) TimelineEntry {
	name := row.ActorKind
	if row.ActorKind == "module" {
		name = string(row.ActorID)
	}
	if user, err := s.db.User(ctx, row.ActorID); err == nil && user.Name != "" {
		name = user.Name
	}
	return TimelineEntry{
		ID: row.ID, CreatedBy: row.CreatedBy, At: row.CreatedAt, ActorKind: row.ActorKind, ActorID: row.ActorID,
		ActorName: name, ModuleID: row.ModuleID, Action: row.Action, Summary: row.Summary, ClientVisible: row.ClientVisible,
		RecordType: row.RecordType, RecordID: row.RecordID, MatterID: row.MatterID,
	}
}

// SetPaymentReadable connects timeline and feed visibility to the financial event policy.
func (s *Service) SetPaymentReadable(check func(context.Context, domain.Principal, domain.Event) bool) {
	s.paymentReadable = check
}

// moneyEventAllows applies the shared payment and trust scope floor to event reads.
// Keep module webhook classification separate: CORE-41's approved notice subscriptions
// do not authorize arbitrary reads of financial history.
func (s *Service) moneyEventAllows(ctx context.Context, p domain.Principal, row domain.Event) bool {
	if !row.PaymentEvent() && row.RecordType != "payment_plan" && row.RecordType != "payment_plan_occurrence" && row.RecordType != "trust" && !strings.HasPrefix(row.RecordType, "trust_") && !strings.HasPrefix(row.Action, "trust.") {
		return true
	}
	if s.paymentReadable == nil {
		return false
	}
	return s.paymentReadable(ctx, p, row)
}

// SetPasuNoticeEventReadable connects native event history to the current
// notification ownership and domain authorization policy.
func (s *Service) SetPasuNoticeEventReadable(check func(context.Context, domain.Principal, domain.Event) bool) {
	s.pasuNoticeReadable = check
}

func (s *Service) pasuEventAllows(ctx context.Context, p domain.Principal, row domain.Event) bool {
	switch row.RecordType {
	case "pasu_task":
		return pasutasks.RequireStaff(p) == nil &&
			(p.Source != domain.SourceAPIToken || slices.Contains(p.Scopes, "pasu_tasks:read"))
	case domain.PasuNoticeEventRecord, domain.PasuTaskNoticeDeletionRecord, domain.PasuInboxNoticeDeletionRecord:
		return s.pasuNoticeReadable != nil && s.pasuNoticeReadable(ctx, p, row)
	case domain.PasuInboxEventRecord:
		if (row.Action != domain.PasuInboxEventAction && row.Action != "pasu_inbox.accepted") ||
			pasutasks.RequireStaff(p) != nil ||
			(p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "pasu_inbox:read")) {
			return false
		}
		// Administrators can inspect firm handoffs in regular activity without
		// acquiring the recipient's ability to accept or change the receipt.
		if p.HasRole(domain.RoleAdmin) {
			return true
		}
		// Identify the addressed recipient from the retained original receipt.
		r, ok := s.db.(interface {
			PasuInboxEventRecipient(context.Context, domain.ID, domain.ID) (bool, error)
		})
		if !ok {
			return false
		}
		owned, err := r.PasuInboxEventRecipient(ctx, row.RecordID, p.UserID)
		return err == nil && owned
	default:
		return true
	}
}

// feedAllows hides unreadable payments, matters, contacts and attorney-only files.
func (s *Service) feedAllows(ctx context.Context, p domain.Principal, row domain.Event) bool {
	if !s.pasuEventAllows(ctx, p, row) {
		return false
	}
	if !s.moneyEventAllows(ctx, p, row) {
		return false
	}
	if !s.fileEventAllows(ctx, p, row) {
		return false
	}
	if !row.MatterID.IsZero() && !s.visibleMatter(ctx, p, row.MatterID) {
		return false
	}
	contactID, aboutContact := s.eventContact(ctx, row)
	if !aboutContact {
		return true
	}
	if contactID.IsZero() || s.readableContact(ctx, p, contactID) != nil {
		return false
	}
	return true
}

// fileEventAllows applies the same file rule to timelines, Activities and listEvents.
// Resolve the current flags on every read, including events written before a file
// became attorney-only. A lookup failure must not expose a file's summary. For a client
// sharing alone decides: a shared file shows that it was shared, firm-only mark or not,
// and nothing of its versions or changes (domain.ClientSeesFileEvent).
func (s *Service) fileEventAllows(ctx context.Context, p domain.Principal, row domain.Event) bool {
	// An upload isn't a file yet: only its owner sees its events.
	if row.RecordType == "file_upload" {
		return row.UploadOwner(p)
	}
	if row.RecordType != "file" {
		return true
	}
	if s.fileEventCheck != nil {
		ok, err := s.fileEventCheck(ctx, p, row.RecordID)
		if err != nil || !ok {
			return false
		}
	}
	if domain.FirmPerson(p) {
		return true
	}
	reader, ok := s.db.(interface {
		FileFlags(context.Context, domain.ID) (attorneyOnly, shared bool, err error)
	})
	if !ok {
		return false
	}
	only, shared, err := reader.FileFlags(ctx, row.RecordID)
	if err != nil {
		return false
	}
	if !p.HasRole(domain.RoleClient) {
		return !only
	}
	own := !p.UserID.IsZero() && row.ActorID == p.UserID
	if !shared {
		return own && !only
	}
	return own || row.ClientVisible && domain.ClientSeesFileEvent(row.Action, row.Summary)
}

func (s *Service) eventContact(ctx context.Context, row domain.Event) (domain.ID, bool) {
	switch row.RecordType {
	case "contact":
		return row.RecordID, true
	case "contact_phone":
		phone, err := s.db.Phone(ctx, row.RecordID)
		if err != nil {
			return "", true
		}
		return phone.ContactID, true
	case "contact_email":
		for _, email := range s.db.Emails(domain.ID("")) {
			if email.ID == row.RecordID {
				return email.ContactID, true
			}
		}
		return "", true
	case "contact_address":
		for _, address := range s.db.Addresses(domain.ID("")) {
			if address.ID == row.RecordID {
				return address.ContactID, true
			}
		}
		return "", true
	case "contact_tag":
		for _, tag := range s.db.Tags(domain.ID("")) {
			if tag.ID == row.RecordID {
				return tag.ContactID, true
			}
		}
		return "", true
	case "note":
		note, err := s.db.Note(ctx, row.RecordID)
		if err != nil || note.ContactID.IsZero() {
			return "", false
		}
		return note.ContactID, true
	default:
		return "", false
	}
}

func (s *Service) historyRow(ctx context.Context, p domain.Principal, row storedAudit) HistoryRow {
	name := string(row.Entry.ActorID)
	if user, err := s.db.User(ctx, row.Entry.ActorID); err == nil && user.Name != "" {
		name = user.Name
	}
	out := HistoryRow{
		ID: row.Entry.ID, At: row.Entry.CreatedAt, ActorID: row.Entry.ActorID, ActorName: name, Role: row.Entry.Role,
		Source: row.Entry.Source, Entity: row.Entry.Entity, EntityID: row.Entry.EntityID, Field: row.Entry.Field,
		Old: row.Entry.OldValue, New: row.Entry.NewValue, Kind: kindOf(row.Entry.OldValue, row.Entry.NewValue),
		Reason: row.Entry.Reason,
	}
	if row.Entry.Entity == "pasu_task" && row.Entry.Field == pasutasks.ArtifactAuditField {
		for _, ref := range []string{out.Old, out.New} {
			if ref != "" && (s.pasuArtifactAudit == nil || !s.pasuArtifactAudit(ctx, p, row.Entry.EntityID, ref)) {
				out.Old, out.New, out.Redacted = Redacted, Redacted, true
				break
			}
		}
	}
	// Also protect reads of audit rows written by older versions, without
	// rewriting or deleting anything from the append-only ledger.
	if row.Entry.Entity == "matter" && purgedIntakeField(row.Entry.Field) {
		out.Old, out.New, out.Redacted = Redacted, Redacted, true
	}
	if row.AttorneyOnly || row.Entry.Field == "conflict_reason" || row.Entry.Field == "ssn_ein_ciphertext" {
		d, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResConflictReason, Action: domain.ActionRead, MatterID: row.MatterID})
		if err != nil || d.Redact || !d.Allow {
			out.Old = Redacted
			out.New = Redacted
			if out.Reason != "" {
				out.Reason = Redacted
			}
			out.Redacted = true
		}
	}
	return out
}

// UpdateAudit refuses to change an audit row.
func (s *Service) UpdateAudit(ctx context.Context, row domain.AuditEntry) (err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.db.UpdateAudit(ctx, row); err != nil {
		return domain.AppendOnly("audit_log")
	}
	return nil
}

// DeleteAudit refuses to delete an audit row.
func (s *Service) DeleteAudit(ctx context.Context, id domain.ID) (err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.db.DeleteAudit(ctx, id); err != nil {
		return domain.AppendOnly("audit_log")
	}
	return nil
}

// UpdateEvent refuses to change a timeline row.
func (s *Service) UpdateEvent(ctx context.Context, row domain.Event) (err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.db.UpdateEvent(ctx, row); err != nil {
		return domain.AppendOnly("events")
	}
	return nil
}

// DeleteEvent refuses to delete a timeline row.
func (s *Service) DeleteEvent(ctx context.Context, id domain.ID) (err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.db.DeleteEvent(ctx, id); err != nil {
		return domain.AppendOnly("events")
	}
	return nil
}

// FeedAllows reports whether p may see row in the Activities feed: not on a matter
// p cannot read (role, client scope), not about a contact p cannot read, and not naming an
// attorney-only file unless p is an admin, attorney or staff member. The core's event list
// (listEvents) applies it to every row of core.events.
func (s *Service) FeedAllows(ctx context.Context, p domain.Principal, row domain.Event) bool {
	return s.feedAllows(ctx, p, row)
}

// sharedEvents reads the core stream in composed installs, including module events.
func (s *Service) sharedEvents(ctx context.Context, matter domain.ID, since time.Time) ([]domain.Event, error) {
	if reader, ok := s.db.(interface {
		ReadEvents(context.Context, domain.ID, time.Time) ([]domain.Event, error)
	}); ok {
		return reader.ReadEvents(ctx, matter, since)
	}
	return s.db.Events(), nil
}
