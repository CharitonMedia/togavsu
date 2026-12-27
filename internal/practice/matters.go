package practice

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// CreateMatter assigns the next matter number and writes the audit log.
func (s *Service) CreateMatter(ctx context.Context, p domain.Principal, in MatterInput) (_ domain.Matter, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionWrite}); err != nil {
		return domain.Matter{}, err
	}
	var replay domain.Matter
	hit, hold, err := s.idemBegin(ctx, p, in.IdempotencyKey, "create_matter", "", createMatterKey(in), &replay)
	if err != nil {
		return domain.Matter{}, err
	}
	defer hold.abort()
	if hit {
		return replay, nil
	}
	row, err := s.prepareMatter(ctx, p, domain.Matter{}, in, true)
	if err != nil {
		return domain.Matter{}, err
	}
	format := s.setting(ctx, "firm.matter_number_format", domain.MatterNumberFormat)
	year := s.todayDate(ctx).Year()
	stored, err := s.db.InsertMatter(ctx, row, func(existing []string) (string, error) {
		return nextNumber(format, year, existing)
	})
	if err != nil {
		if row.Number != "" {
			return domain.Matter{}, conflictField(err, "number", "matter number "+row.Number+" is already used")
		}
		return domain.Matter{}, conflict(err)
	}
	if stored.Status == StatusClosed {
		closeID, err := s.id()
		if err != nil {
			return domain.Matter{}, err
		}
		if err := s.db.AppendClose(ctx, CloseRecord{
			ID: closeID, MatterID: stored.ID, Reason: stored.CloseReason,
			Warnings: []Warning{}, Acknowledged: false, PreviousStatus: StatusOpen,
			ClosedOn: stored.ClosedOn, At: stored.CreatedAt, ActorID: actorID(p),
		}); err != nil {
			return domain.Matter{}, err
		}
	}
	if err := s.saveCustom(ctx, p, RecordMatter, stored.ID, stored.PracticeAreaID, in.Custom); err != nil {
		return domain.Matter{}, err
	}
	if err := s.record(ctx, p, matterChanges(domain.Matter{}, stored, "", "matter.created", "Opened matter "+stored.Number)); err != nil {
		return domain.Matter{}, err
	}
	if err := s.saveLinkedFields(ctx, p, stored.ID, in); err != nil {
		return domain.Matter{}, err
	}
	if err := hold.finish(ctx, stored); err != nil {
		return domain.Matter{}, err
	}
	return stored, nil
}

// createMatterKey is the request a create's idempotency fingerprint covers. One assigned
// person is written the way it was before the list existed, so a create retried after an
// upgrade still matches.
func createMatterKey(in MatterInput) MatterInput {
	in.AssignedStaffID = ""
	if len(in.AssignedStaffIDs) == k1 {
		in.AssignedStaffID, in.AssignedStaffIDs = in.AssignedStaffIDs[0], nil
	}
	return in
}

// UpdateMatter edits fields other than number and close state.
func (s *Service) UpdateMatter(ctx context.Context, p domain.Principal, id domain.ID, in MatterInput) (_ domain.Matter, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.gateMatter(ctx, p, id, domain.ActionWrite); err != nil {
		return domain.Matter{}, err
	}
	prev, err := s.db.Matter(ctx, id)
	if err != nil {
		return domain.Matter{}, missing(err, "matter")
	}
	row, err := s.prepareMatter(ctx, p, prev, in, false)
	if err != nil {
		return domain.Matter{}, err
	}
	if err := s.db.UpdateMatter(ctx, row); err != nil {
		return domain.Matter{}, missing(err, "matter")
	}
	if err := s.saveCustom(ctx, p, RecordMatter, row.ID, row.PracticeAreaID, in.Custom); err != nil {
		return domain.Matter{}, err
	}
	if err := s.record(ctx, p, matterChanges(prev, row, "", "matter.updated", "Updated matter "+row.Number)); err != nil {
		return domain.Matter{}, err
	}
	if err := s.saveLinkedFields(ctx, p, row.ID, in); err != nil {
		return domain.Matter{}, err
	}
	return row, nil
}

// GetMatter returns a matter the caller can see.
func (s *Service) GetMatter(ctx context.Context, p domain.Principal, id domain.ID) (MatterView, error) {
	if err := s.gateMatter(ctx, p, id, domain.ActionRead); err != nil {
		return MatterView{}, err
	}
	row, err := s.db.Matter(ctx, id)
	if err != nil {
		return MatterView{}, missing(err, "matter")
	}
	if err := s.refreshTrust(ctx); err != nil {
		return MatterView{}, err
	}
	view, err := s.matterView(ctx, p, row)
	if err != nil {
		return MatterView{}, err
	}
	views := []MatterView{view}
	if err := s.fillEvergreen(ctx, views); err != nil {
		return MatterView{}, err
	}
	return views[0], nil
}

// ListMatters returns matters the caller can see.
func (s *Service) ListMatters(ctx context.Context, p domain.Principal, status string, area domain.ID) ([]MatterView, error) {
	rows, _, err := s.ListMattersPage(ctx, p, MatterQuery{Status: status, Area: area})
	return rows, err
}

// MatterQuery narrows and pages ListMattersPage.
type MatterQuery struct {
	Status string
	Area   domain.ID
	// Keep, when set, drops matters before the access check.
	Keep func(domain.Matter) bool
	// Offset skips that many readable matters; Max returns at most that many (zero is
	// every one).
	Offset, Max int
	// Bare views carry only the matter, for lists that show no parties, fields or glance.
	Bare bool
}

// ListMattersPage lists the matters p can read in list order (open first, newest opened,
// then number), checking access to each matter it reaches and building views only for
// the page it returns. more reports whether readable matters follow the page.
func (s *Service) ListMattersPage(ctx context.Context, p domain.Principal, q MatterQuery) (out []MatterView, more bool, err error) {
	ctx = withSettingsMemo(ctx)
	if err := s.gateMatterList(ctx, p); err != nil {
		return nil, false, err
	}
	if !q.Bare {
		if err := s.refreshTrust(ctx); err != nil {
			return nil, false, err
		}
	}
	all := s.db.Matters()
	idx := make([]int, 0, len(all))
	for i := range all {
		row := &all[i]
		if q.Status != "" && row.Status != q.Status || !q.Area.IsZero() && row.PracticeAreaID != q.Area || q.Keep != nil && !q.Keep(*row) {
			continue
		}
		idx = append(idx, i)
	}
	if ClientOnly(p) {
		sort.Slice(idx, func(i, j int) bool { return clientMatterOrder(&all[idx[i]], &all[idx[j]]) })
	} else {
		sort.Slice(idx, func(i, j int) bool { return matterOrder(&all[idx[i]], &all[idx[j]]) })
	}
	skip := q.Offset
	for _, i := range idx {
		row := all[i]
		if !s.visibleMatter(ctx, p, row.ID) {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		if q.Max > 0 && len(out) == q.Max {
			more = true
			break
		}
		view := MatterView{Matter: row}
		if !q.Bare {
			if view, err = s.matterView(ctx, p, row); err != nil {
				return nil, false, err
			}
		}
		out = append(out, view)
	}
	if !q.Bare {
		if err := s.fillEvergreen(ctx, out); err != nil {
			return nil, false, err
		}
	}
	return out, more, nil
}

// CountMatters counts the matters ListMatters would return, without building their views.
func (s *Service) CountMatters(ctx context.Context, p domain.Principal, status string, area domain.ID) (int, error) {
	ctx = withSettingsMemo(ctx)
	if err := s.gateMatterList(ctx, p); err != nil {
		return 0, err
	}
	visible := func(id domain.ID) bool { return s.visibleMatter(ctx, p, id) }
	if b, ok := s.batchViewFor(ctx, p); ok {
		visible = func(id domain.ID) bool { return s.visibleIn(ctx, b, p, id) }
	}
	var n int
	keys := s.matterKeys()
	for i := range keys {
		row := &keys[i]
		if (status == "" || row.Status == status) && (area.IsZero() || row.PracticeAreaID == area) && visible(row.ID) {
			n++
		}
	}
	return n, nil
}

// gateMatterList authorizes a collection read. A client-only principal skips the
// firm-wide matter gate and is filtered per matter by clientMatter (CORE-11).
func (s *Service) gateMatterList(ctx context.Context, p domain.Principal) error {
	if ClientOnly(p) {
		return nil
	}
	_, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionRead})
	return err
}

// CountAccessEndedMatters counts closed matters where the client's linked contact is a
// client party and the access window has ended (CORE-11).
func (s *Service) CountAccessEndedMatters(ctx context.Context, p domain.Principal) (int, error) {
	if !ClientOnly(p) {
		return 0, nil
	}
	user, err := s.db.User(ctx, p.UserID)
	if err != nil || user.ContactID.IsZero() {
		return 0, nil
	}
	days := s.intSetting(ctx, "client_access.days_after_close", domain.ClientAccessDaysAfterClose)
	now := s.todayDate(ctx)
	var n int
	for _, party := range s.db.Parties(domain.ID(""), user.ContactID) {
		if party.Role != "client" {
			continue
		}
		row, err := s.db.Matter(ctx, party.MatterID)
		if err != nil {
			continue
		}
		if row.Status == StatusClosed && !domain.ClientAccessActive(row.Status, row.ClosedOn, days, now) {
			n++
		}
	}
	return n, nil
}

// matterKeys is every matter's key, through the memory store's light list when it has
// one.
func (s *Service) matterKeys() []MatterKey {
	if k, ok := s.db.(interface{ MatterKeys() []MatterKey }); ok {
		return k.MatterKeys()
	}
	rows := s.db.Matters()
	keys := make([]MatterKey, len(rows))
	for i := range rows {
		keys[i] = matterKeyOf(rows[i].ID, &rows[i])
	}
	return keys
}

// SetTrustRefresh connects the trust cache to reads of the practice copy.
func (s *Service) SetTrustRefresh(read func(context.Context) error, closeMatter func(context.Context, domain.ID) error) {
	s.trustRefresh, s.trustCloseRefresh = read, closeMatter
}

func (s *Service) refreshTrust(ctx context.Context) error {
	if s.trustRefresh == nil || ctx.Value(unitKey{}) != nil {
		return nil
	}
	return s.trustRefresh(ctx)
}

// PreviewClose returns warnings without closing the matter. It is a staff close screen, not a shared client item.
func (s *Service) PreviewClose(ctx context.Context, p domain.Principal, id domain.ID) (domain.Matter, []Warning, error) {
	if err := s.gateMatterShared(ctx, p, id, domain.ActionRead, false); err != nil {
		return domain.Matter{}, nil, err
	}
	row, err := s.db.Matter(ctx, id)
	if err != nil {
		return domain.Matter{}, nil, missing(err, "matter")
	}
	if err := s.refreshTrust(ctx); err != nil {
		return domain.Matter{}, nil, err
	}
	warnings, err := s.closeWarnings(ctx, row.ID)
	if err != nil {
		return domain.Matter{}, nil, err
	}
	return row, warnings, nil
}

// CloseMatter closes a matter. Unpaid invoices and leftover trust warn and do not block.
func (s *Service) CloseMatter(ctx context.Context, p domain.Principal, id domain.ID, in CloseInput) (_ domain.Matter, _ CloseRecord, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.gateMatter(ctx, p, id, domain.ActionWrite); err != nil {
		return domain.Matter{}, CloseRecord{}, err
	}
	var replay replayMatter
	hit, hold, err := s.idemBegin(ctx, p, in.IdempotencyKey, "close_matter", string(id), in, &replay)
	if err != nil {
		return domain.Matter{}, CloseRecord{}, err
	}
	defer hold.abort()
	if hit {
		return replay.Matter, replay.Close, nil
	}
	prev, err := s.db.Matter(ctx, id)
	if err != nil {
		return domain.Matter{}, CloseRecord{}, missing(err, "matter")
	}
	if prev.Status == StatusClosed {
		return domain.Matter{}, CloseRecord{}, domain.Conflict("matter is already closed")
	}
	// A close may have waited across midnight for the practice write lock.
	if s.trustCloseRefresh != nil {
		if err := s.trustCloseRefresh(ctx, id); err != nil {
			return domain.Matter{}, CloseRecord{}, err
		}
	}
	warnings, err := s.closeWarnings(ctx, id)
	if err != nil {
		return domain.Matter{}, CloseRecord{}, err
	}
	if (in.ClosedOnSet || in.ClosedOn != "") && in.DefaultClosedOn {
		return domain.Matter{}, CloseRecord{}, domain.Invalid("closed_on", "choose either closed_on or default_closed_on")
	}
	closedOn := s.today(ctx)
	if in.ClosedOnSet || in.ClosedOn != "" {
		if in.ClosedOn == "" || !validDate(in.ClosedOn) {
			return domain.Matter{}, CloseRecord{}, domain.Invalid("closed_on", "use YYYY-MM-DD")
		}
		if prev.OpenedOn != "" && in.ClosedOn < prev.OpenedOn {
			return domain.Matter{}, CloseRecord{}, domain.Invalid("closed_on", "closed_on cannot be before opened_on")
		}
		closedOn = in.ClosedOn
	} else if in.Imported && !in.DefaultClosedOn {
		return domain.Matter{}, CloseRecord{}, domain.Invalid("closed_on", "closed_on is required for imported closes unless default_closed_on is true")
	}
	next := prev
	next.Status = StatusClosed
	next.ClosedOn = closedOn
	next.CloseReason = strings.TrimSpace(in.Reason)
	next.UpdatedAt = s.clock()
	if err := s.db.UpdateMatter(ctx, next); err != nil {
		return domain.Matter{}, CloseRecord{}, err
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.Matter{}, CloseRecord{}, err
	}
	record := CloseRecord{
		ID: meta.ID, MatterID: id, Reason: next.CloseReason, Warnings: warnings,
		Acknowledged: in.Acknowledge, PreviousStatus: prev.Status, ClosedOn: closedOn,
		At: meta.CreatedAt, ActorID: actorID(p),
	}
	if err := s.db.AppendClose(ctx, record); err != nil {
		return domain.Matter{}, CloseRecord{}, err
	}
	changes := matterChanges(prev, next, in.Reason, "matter.closed", "Closed matter "+next.Number)
	if err := s.record(ctx, p, changes); err != nil {
		return domain.Matter{}, CloseRecord{}, err
	}
	if err := hold.finish(ctx, replayMatter{Matter: next, Close: record}); err != nil {
		return domain.Matter{}, CloseRecord{}, err
	}
	return next, record, nil
}

type replayMatter struct {
	Matter domain.Matter
	Close  CloseRecord
}

// ReopenMatter restores the pre-close status. The close date and reason stay.
// The OpenAPI reopen roles are admin, attorney and staff. domain.Policy has no reopen
// action. ActionConflictDecide is the existing decision that allows those three roles
// and still applies client scope.
func (s *Service) ReopenMatter(ctx context.Context, p domain.Principal, id domain.ID, reason string) (_ domain.Matter, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if _, err := s.gate(ctx, p, domain.ResourceRef{
		Resource: domain.ResMatter, Action: domain.ActionConflictDecide, MatterID: id,
	}); err != nil {
		return domain.Matter{}, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return domain.Matter{}, domain.Invalid("reason", "type a reason for reopening the matter")
	}
	prev, err := s.db.Matter(ctx, id)
	if err != nil {
		return domain.Matter{}, missing(err, "matter")
	}
	if prev.Status != StatusClosed {
		return domain.Matter{}, domain.Conflict("matter is not closed")
	}
	closeRow, ok := s.db.LatestClose(id)
	restored := StatusOpen
	if ok && closeRow.PreviousStatus != "" {
		restored = closeRow.PreviousStatus
	}
	next := prev
	next.Status = restored
	next.UpdatedAt = s.clock()
	if err := s.db.UpdateMatter(ctx, next); err != nil {
		return domain.Matter{}, err
	}
	if err := s.record(ctx, p, []change{{
		MatterID: id, Entity: "matter", EntityID: id, Field: "status",
		Old: prev.Status, New: restored, Reason: reason, Kind: "update",
		Action: "matter.reopened", Summary: "Reopened matter " + next.Number + ": " + reason,
	}}); err != nil {
		return domain.Matter{}, err
	}
	return next, nil
}

// NeedsCaseNumber lists open matters with a court or a docket-shaped name and no case number.
func (s *Service) NeedsCaseNumber(ctx context.Context, p domain.Principal) ([]domain.Matter, error) {
	if !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) {
		return nil, domain.Forbidden(domain.ReasonRole)
	}
	patterns := s.listSetting(ctx, "practice.case_number_patterns", []string{domain.DefaultCasePattern})
	var out []domain.Matter
	for _, row := range s.db.Matters() {
		if row.Status != StatusOpen || strings.TrimSpace(row.CaseNumber) != "" {
			continue
		}
		if !s.visibleMatter(ctx, p, row.ID) {
			continue
		}
		matched := false
		if strings.TrimSpace(row.Court) != "" {
			matched = true
		}
		for _, pattern := range patterns {
			ok, err := domain.MatchCasePattern(pattern, row.Name)
			if err != nil {
				return nil, domain.Invalid("case_number_pattern", "pattern is invalid")
			}
			if ok {
				matched = true
			}
		}
		if matched {
			out = append(out, row)
		}
	}
	return out, nil
}

// PinMarker pins a firm marker. Also asked about names a practice area.
func (s *Service) PinMarker(ctx context.Context, p domain.Principal, matter domain.ID, label string, area domain.ID) (_ MatterMarker, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.gateMatter(ctx, p, matter, domain.ActionWrite); err != nil {
		return MatterMarker{}, err
	}
	if err := s.ensureMarkers(ctx); err != nil {
		return MatterMarker{}, err
	}
	def, ok := s.db.MarkerByLabel(label)
	if !ok {
		return MatterMarker{}, domain.Invalid("marker", "unknown marker")
	}
	return s.pinDef(ctx, p, matter, def, area)
}

// PinMarkerID pins a firm or module marker by its definition id.
func (s *Service) PinMarkerID(ctx context.Context, p domain.Principal, matter, markerID, area domain.ID) (_ MatterMarker, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.gateMatter(ctx, p, matter, domain.ActionWrite); err != nil {
		return MatterMarker{}, err
	}
	if err := s.ensureMarkers(ctx); err != nil {
		return MatterMarker{}, err
	}
	def, ok := s.db.Marker(markerID)
	if !ok {
		return MatterMarker{}, domain.Invalid("marker_id", "unknown marker")
	}
	return s.pinDef(ctx, p, matter, def, area)
}

// pinDef pins def on a matter the caller may write. An inactive marker is not pinned.
func (s *Service) pinDef(ctx context.Context, p domain.Principal, matter domain.ID, def MarkerDef, area domain.ID) (MatterMarker, error) {
	if def.Inactive {
		return MatterMarker{}, domain.Invalid("marker", "this marker is inactive")
	}
	label := def.Label
	if def.ModuleID == "" && label == MarkerAlsoAsked {
		if area.IsZero() {
			return MatterMarker{}, domain.Invalid("practice_area_id", "type a practice area id; Also asked about needs one")
		}
		if _, err := s.db.Area(ctx, area); err != nil {
			return MatterMarker{}, domain.Invalid("practice_area_id", "unknown practice area")
		}
	} else {
		area = domain.ID("")
	}
	meta, err := s.meta(p)
	if err != nil {
		return MatterMarker{}, err
	}
	row := MatterMarker{
		ID: meta.ID, MatterID: matter, MarkerID: def.ID, Label: def.Label,
		PracticeAreaID: area, CreatedAt: meta.CreatedAt, CreatedBy: actorID(p),
	}
	if err := s.db.PutMatterMarker(ctx, row); err != nil {
		return MatterMarker{}, conflict(err)
	}
	if err := s.record(ctx, p, []change{{
		MatterID: matter, Entity: "matter", EntityID: matter, Field: "marker",
		New: label, Kind: "create", Action: "matter.marker_set", Summary: "Marked the matter " + label,
	}}); err != nil {
		return MatterMarker{}, err
	}
	return row, nil
}

// RemoveMarker takes a pinned marker off a matter.
func (s *Service) RemoveMarker(ctx context.Context, p domain.Principal, matter domain.ID, label string, area domain.ID) (err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.gateMatter(ctx, p, matter, domain.ActionWrite); err != nil {
		return err
	}
	row, err := s.db.DeleteMatterMarker(ctx, matter, label, area)
	if err != nil {
		return missing(err, "marker")
	}
	return s.record(ctx, p, []change{{
		MatterID: matter, Entity: "matter", EntityID: matter, Field: "marker",
		Old: row.Label, Kind: "delete", Action: "matter.marker_removed", Summary: "Removed marker " + row.Label,
	}})
}

// RemoveMarkerID takes one pinned marker off by its row id.
func (s *Service) RemoveMarkerID(ctx context.Context, p domain.Principal, id domain.ID) (err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	row, ok := s.findMarker(id)
	if !ok {
		return domain.NotFound("marker")
	}
	if err := s.gateMatter(ctx, p, row.MatterID, domain.ActionWrite); err != nil {
		return err
	}
	return s.unpin(ctx, p, row)
}

// GetMarker returns one pinned marker the caller can see.
func (s *Service) GetMarker(ctx context.Context, p domain.Principal, id domain.ID) (MatterMarker, error) {
	row, ok := s.findMarker(id)
	if !ok {
		return MatterMarker{}, domain.NotFound("marker")
	}
	if err := s.gateMatterShared(ctx, p, row.MatterID, domain.ActionRead, false); err != nil {
		return MatterMarker{}, err
	}
	return row, nil
}

// ListMarkers returns pinned markers on matters the caller can see.
func (s *Service) ListMarkers(ctx context.Context, p domain.Principal, matter domain.ID) ([]MatterMarker, error) {
	if !matter.IsZero() {
		if err := s.gateMatterShared(ctx, p, matter, domain.ActionRead, false); err != nil {
			return nil, err
		}
		return s.db.MatterMarkers(matter), nil
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionRead}); err != nil {
		return nil, err
	}
	var out []MatterMarker
	for _, row := range s.db.MatterMarkers(domain.ID("")) {
		if s.visibleMatter(ctx, p, row.MatterID) {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *Service) findMarker(id domain.ID) (MatterMarker, bool) {
	for _, row := range s.db.MatterMarkers(domain.ID("")) {
		if row.ID == id {
			return row, true
		}
	}
	return MatterMarker{}, false
}

// ZeroFee reports whether the matter carries the zero-fee marker.
func (s *Service) ZeroFee(matter domain.ID) bool {
	for _, row := range s.db.MatterMarkers(matter) {
		if row.Label == MarkerZeroFee {
			return true
		}
	}
	return false
}

func (s *Service) prepareMatter(ctx context.Context, p domain.Principal, prev domain.Matter, in MatterInput, create bool) (domain.Matter, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return domain.Matter{}, domain.Invalid("name", "name is required")
	}
	if in.PracticeAreaID.IsZero() {
		return domain.Matter{}, domain.Invalid("practice_area_id", "practice area is required")
	}
	area, err := s.db.Area(ctx, in.PracticeAreaID)
	if err != nil {
		return domain.Matter{}, domain.Invalid("practice_area_id", "unknown practice area")
	}
	if !area.Active && create {
		return domain.Matter{}, domain.Invalid("practice_area_id", "practice area is inactive")
	}
	if in.Status == StatusConflictNoGo {
		return domain.Matter{}, domain.Invalid("status", "record Conflict No-Go through the attorney conflict decision")
	}
	if prev.Status == StatusConflictNoGo && in.Status != "" && in.Status != prev.Status {
		return domain.Matter{}, domain.Invalid("status", "a Conflict No-Go matter cannot change status through a generic matter write")
	}
	if create {
		if (in.NumberSet || in.Number != "") && in.DefaultNumber {
			return domain.Matter{}, domain.Invalid("number", "choose either number or default_number")
		}
		if in.NumberSet || in.Number != "" {
			num := strings.TrimSpace(in.Number)
			if num == "" {
				return domain.Matter{}, domain.Invalid("number", "matter number must not be blank")
			}
			in.Number = num
		} else if (in.Imported || isHistoricalMatterBatch(ctx)) && !in.DefaultNumber {
			return domain.Matter{}, domain.Invalid("number", "number is required for imported matters unless default_number is true")
		}
	} else if in.NumberSet || (in.Number != "" && strings.TrimSpace(in.Number) != prev.Number) {
		return domain.Matter{}, domain.Invalid("number", "matter number cannot be changed")
	}
	status := in.Status
	if status == "" {
		if create {
			status = StatusOpen
		} else {
			status = prev.Status
		}
	}
	if status == StatusClosed && !create && prev.Status != StatusClosed {
		return domain.Matter{}, domain.Invalid("status", "close the matter with a close")
	}
	if !create && (in.ClosedOnSet || in.ClosedOn != "") {
		return domain.Matter{}, domain.Invalid("closed_on", "use closeMatter to set closed_on")
	}
	if prev.Status == StatusClosed {
		status = StatusClosed
	}
	if status != StatusProspect && status != StatusOpen && status != StatusOnHold && status != StatusClosed && status != StatusConflictNoGo {
		return domain.Matter{}, domain.Invalid("status", "unknown status")
	}
	if in.Stage != "" && area.Stages != "" {
		var stages []string
		if err := unmarshalList(area.Stages, &stages); err == nil && len(stages) > 0 && !containsString(stages, in.Stage) {
			return domain.Matter{}, domain.Invalid("stage", "stage is not on this practice area")
		}
	}
	billing := in.BillingType
	if billing == "" {
		billing = prev.BillingType
	}
	if billing == "" {
		billing = BillingHourly
	}
	switch billing {
	case BillingFlat, BillingHourly, BillingMixed, BillingContingency, BillingProBono:
	default:
		return domain.Matter{}, domain.Invalid("billing_type", "unknown billing type")
	}
	if !validDate(in.OpenedOn) || !validDate(in.StatuteOfLimitations) {
		return domain.Matter{}, domain.Invalid("date", "use YYYY-MM-DD")
	}
	if !in.CountyID.IsZero() {
		if _, err := s.db.County(ctx, in.CountyID); err != nil {
			return domain.Matter{}, domain.Invalid("county_id", "unknown county")
		}
	}
	if !in.ReferralSourceID.IsZero() {
		if _, err := s.db.Referral(ctx, in.ReferralSourceID); err != nil {
			return domain.Matter{}, domain.Invalid("referral_source_id", "unknown referral source")
		}
	}
	if !in.ResponsibleAttorneyID.IsZero() {
		if err := s.requireLawyer(ctx, in.ResponsibleAttorneyID); err != nil {
			return domain.Matter{}, err
		}
	}
	staff, err := s.checkStaff(ctx, prev.AssignedStaff(), in.AssignedStaffIDs)
	if err != nil {
		return domain.Matter{}, err
	}
	if err := s.requireCustom(ctx, p, RecordMatter, in.PracticeAreaID, prev.ID, in.Custom); err != nil {
		return domain.Matter{}, err
	}
	if err := s.checkLinkedFields(ctx, in); err != nil {
		return domain.Matter{}, err
	}
	stateNumber := prev.StateCaseNumber
	if in.StateCaseNumber != nil {
		if stateNumber, err = stateCaseNumber(*in.StateCaseNumber); err != nil {
			return domain.Matter{}, err
		}
	}
	meta := prev.Meta
	if create {
		meta, err = s.meta(p)
		if err != nil {
			return domain.Matter{}, err
		}
	} else {
		meta.UpdatedAt = s.clock()
	}
	opened := in.OpenedOn
	if opened == "" {
		if prev.OpenedOn != "" {
			opened = prev.OpenedOn
		} else {
			opened = s.today(ctx)
		}
	}
	number := prev.Number
	closedOn := prev.ClosedOn
	if create {
		number = in.Number
		if status == StatusClosed {
			if !in.ClosedOnSet && in.ClosedOn == "" {
				return domain.Matter{}, domain.Invalid("closed_on", "closed_on is required when creating a closed matter; use closeMatter to close an open matter")
			}
			if in.ClosedOn == "" || !validDate(in.ClosedOn) {
				return domain.Matter{}, domain.Invalid("closed_on", "use YYYY-MM-DD")
			}
			if opened != "" && in.ClosedOn < opened {
				return domain.Matter{}, domain.Invalid("closed_on", "closed_on cannot be before opened_on")
			}
			closedOn = in.ClosedOn
			if number == "" && !in.DefaultNumber {
				return domain.Matter{}, domain.Invalid("number", "number is required when creating a closed matter unless default_number is true")
			}
		} else {
			if in.ClosedOnSet || in.ClosedOn != "" {
				return domain.Matter{}, domain.Invalid("closed_on", "closed_on is only allowed for a closed matter")
			}
		}
	}
	row := domain.Matter{
		Meta: meta, Number: number, Name: name, PracticeAreaID: in.PracticeAreaID, Status: status,
		Stage: in.Stage, CaseNumber: in.CaseNumber, StateCaseNumber: stateNumber, Court: in.Court, CountyID: in.CountyID,
		ClientPosition: in.ClientPosition, OpenedOn: opened, ClosedOn: closedOn, CloseReason: prev.CloseReason,
		StatuteOfLimitations: in.StatuteOfLimitations, BillingType: billing, FlatFeeCents: in.FlatFeeCents,
		MatterRateCents: in.MatterRateCents, ResponsibleAttorneyID: in.ResponsibleAttorneyID,
		AssignedStaffIDs: staff, ReferralSourceID: in.ReferralSourceID, Archived: prev.Archived,
		IntakeDOB: prev.IntakeDOB, OpposingParty: prev.OpposingParty, SituationBrief: prev.SituationBrief,
		IntakeFlags: append([]string{}, prev.IntakeFlags...), IntakeConflictsResult: prev.IntakeConflictsResult,
	}
	if len(staff) > 0 {
		row.AssignedStaffID = staff[0]
	}
	if in.IntakeDOB != nil {
		row.IntakeDOB = *in.IntakeDOB
	}
	if in.OpposingParty != nil {
		row.OpposingParty = *in.OpposingParty
	}
	if in.SituationBrief != nil {
		row.SituationBrief = *in.SituationBrief
	}
	if in.IntakeFlags != nil {
		row.IntakeFlags = append([]string{}, in.IntakeFlags...)
	}
	if prev.Status == StatusConflictNoGo && (row.IntakeDOB != nil || row.OpposingParty != nil || row.SituationBrief != nil || len(row.IntakeFlags) != 0) {
		return domain.Matter{}, domain.Conflict("intake cannot be restored after a Conflict No-Go")
	}
	if row.IntakeDOB != nil && !validDate(*row.IntakeDOB) {
		return domain.Matter{}, domain.Invalid("intake_dob", "use YYYY-MM-DD")
	}
	return row, nil
}

// checkStaff is the assigned staff list to save: ids in the order sent, without repeats.
// Someone newly added must be an active firm user. Someone already on the matter stays
// after a deactivation, so an unrelated edit still saves.
func (s *Service) checkStaff(ctx context.Context, prev, ids []domain.ID) ([]domain.ID, error) {
	out := make([]domain.ID, 0, len(ids))
	for _, id := range ids {
		if slices.Contains(out, id) {
			continue
		}
		user, err := s.db.User(ctx, id)
		if err != nil {
			return nil, domain.Invalid("assigned_staff_user_ids", "unknown user")
		}
		if !slices.Contains(prev, id) {
			roles, err := domain.ParseRoles(user.Roles)
			if err != nil || len(roles) == 0 || ClientOnly(domain.Principal{Roles: roles}) {
				return nil, domain.Invalid("assigned_staff_user_ids", "assigned staff must be firm users, not clients")
			}
			if !user.Active {
				return nil, domain.Invalid("assigned_staff_user_ids", user.Name+" is deactivated and can't be assigned")
			}
		}
		out = append(out, id)
	}
	return out, nil
}

func (s *Service) requireLawyer(ctx context.Context, id domain.ID) error {
	user, err := s.db.User(ctx, id)
	if err != nil {
		return domain.Invalid("responsible_attorney_id", "unknown user")
	}
	roles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return domain.Invalid("responsible_attorney_id", "user has no role")
	}
	for _, role := range roles {
		if role == domain.RoleAttorney || role == domain.RoleAdmin {
			return nil
		}
	}
	return domain.Invalid("responsible_attorney_id", "The lead attorney must be an attorney or admin.")
}

func (s *Service) closeWarnings(ctx context.Context, matter domain.ID) ([]Warning, error) {
	var unpaid int
	var cents domain.Cents
	for _, invoice := range s.db.Invoices() {
		if invoice.MatterID != matter || invoice.Status == "void" || invoice.Status == "paid" {
			continue
		}
		if invoice.BalanceDueCents > 0 {
			unpaid++
			sum, err := cents.Add(invoice.BalanceDueCents)
			if err != nil {
				return nil, err
			}
			cents = sum
		}
	}
	var warnings []Warning
	if unpaid > 0 {
		warnings = append(warnings, Warning{Code: WarnUnpaidInvoice, Detail: fmt.Sprintf("This matter's unpaid invoices: %d, with %s still due", unpaid, cents)})
	}
	var trust domain.Cents
	for _, row := range s.db.TrustBalances() {
		if row.MatterID != matter {
			continue
		}
		sum, err := trust.Add(row.BalanceCents)
		if err != nil {
			return nil, err
		}
		trust = sum
	}
	if trust != 0 {
		warnings = append(warnings, Warning{Code: WarnNonzeroTrust, Detail: "Remaining trust balance: " + trust.String()})
	}
	if s.runningPlans != nil {
		names, err := s.runningPlans(ctx, matter)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			warnings = append(warnings, Warning{Code: WarnActivePlan, Detail: "This matter has an active payment plan: " + name + ". LawPay keeps charging the client until you cancel the plan."})
		}
	}
	if warnings == nil {
		warnings = []Warning{}
	}
	return warnings, nil
}

func (s *Service) matterView(ctx context.Context, p domain.Principal, row domain.Matter) (MatterView, error) {
	fields, err := s.shownFields(ctx, p, RecordMatter, row.ID, row.PracticeAreaID)
	if err != nil {
		return MatterView{}, err
	}
	if err := s.ensureMarkers(ctx); err != nil {
		return MatterView{}, err
	}
	view := MatterView{
		Matter: row, Parties: s.db.Parties(row.ID, domain.ID("")), CustomFields: fields,
		Markers: s.db.MatterMarkers(row.ID), Unchecked: s.unchecked(row.ID),
	}
	if closeRow, ok := s.db.LatestClose(row.ID); ok {
		view.Close = &closeRow
	}
	view.Glance = s.glance(ctx, row)
	for _, party := range view.Parties {
		name := string(party.ContactID)
		if contact, err := s.db.Contact(ctx, party.ContactID); err == nil && contact.FullName != "" {
			name = contact.FullName
		}
		view.PartyLines = append(view.PartyLines, PartyLine{ID: party.ID, ContactID: party.ContactID, Role: party.Role, Name: name, Primary: party.Primary})
		if party.Role == "client" && party.Primary {
			view.ClientName = name
		}
	}
	return view, nil
}

// MatterTimeReader reads a matter's logged hours, as billing shows them, and its entry count
// for p. Billing is the one owner of time entries.
type MatterTimeReader func(ctx context.Context, p domain.Principal, matter domain.ID) (hours string, entries int, err error)

// SetMatterTime connects billing's time entries. Until it is set the matter page shows no
// Time logged figure.
func (s *Service) SetMatterTime(read MatterTimeReader) { s.matterTime = read }

// fillTime puts the matter's logged time on its At a Glance card. A viewer who may not read
// billing gets no figure rather than a zero. Only the matter page asks, so a matter list
// doesn't read billing once per row.
func (s *Service) fillTime(ctx context.Context, p domain.Principal, view *MatterView) error {
	if s.matterTime == nil {
		return nil
	}
	hours, entries, err := s.matterTime(ctx, p, view.Matter.ID)
	var api *domain.APIError
	if errors.As(err, &api) && (api.Code == domain.CodeForbidden || api.Code == domain.CodeNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	view.Glance.HasTime, view.Glance.TimeHours, view.Glance.TimeEntries = true, hours, entries
	return nil
}

func (s *Service) glance(ctx context.Context, row domain.Matter) Glance {
	g := Glance{Stage: row.Stage}
	if gl, ok := s.db.(interface {
		MatterGlance(domain.ID) (int, []domain.Cents)
	}); ok {
		var balances []domain.Cents
		g.Invoices, balances = gl.MatterGlance(row.ID)
		for _, b := range balances {
			if sum, err := g.TrustCents.Add(b); err == nil {
				g.TrustCents = sum
			}
		}
	} else {
		for _, invoice := range s.db.Invoices() {
			if invoice.MatterID == row.ID {
				g.Invoices++
			}
		}
		for _, bal := range s.db.TrustBalances() {
			if bal.MatterID != row.ID {
				continue
			}
			sum, err := g.TrustCents.Add(bal.BalanceCents)
			if err == nil {
				g.TrustCents = sum
			}
		}
	}
	if row.OpenedOn != "" {
		opened, err := time.Parse("2006-01-02", row.OpenedOn)
		if err == nil {
			end := s.todayDate(ctx)
			if row.Status == StatusClosed && row.ClosedOn != "" {
				if closed, err := time.Parse("2006-01-02", row.ClosedOn); err == nil {
					end = closed
				}
			}
			days := int(end.Sub(opened).Hours() / 24)
			if days < 0 {
				days = 0
			}
			g.DaysOpen = days
		}
	}
	return g
}

func (s *Service) ensureMarkers(ctx context.Context) error {
	labels := s.listSetting(ctx, "practice.markers", domain.DefaultMarkers())
	return s.db.EnsureMarkers(ctx, labels, s.clock(), domain.SystemUserID, s.id)
}

func nextNumber(format string, year int, existing []string) (string, error) {
	head, tail, err := domain.MatterNumberParts(format, year)
	if err != nil {
		return "", domain.Invalid("matter_number_format", err.Error())
	}
	max := 0
	for _, number := range existing {
		if !strings.HasPrefix(number, head) || !strings.HasSuffix(number, tail) {
			continue
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(number, head), tail)
		if len(mid) != 4 {
			continue
		}
		v, err := strconv.Atoi(mid)
		if err != nil {
			continue
		}
		if v > max {
			max = v
		}
	}
	if max >= 9999 {
		return "", domain.Conflict("matter numbers exhausted for the year")
	}
	return head + fmt.Sprintf("%04d", max+1) + tail, nil
}

func matterChanges(prev, next domain.Matter, reason, action, summary string) []change {
	type pair struct{ field, old, neu string }
	rows := []pair{
		{"number", prev.Number, next.Number},
		{"name", prev.Name, next.Name},
		{"practice_area_id", string(prev.PracticeAreaID), string(next.PracticeAreaID)},
		{"status", prev.Status, next.Status},
		{"stage", prev.Stage, next.Stage},
		{"intake_dob", intakeText(prev.IntakeDOB), intakeText(next.IntakeDOB)},
		{"opposing_party", intakeText(prev.OpposingParty), intakeText(next.OpposingParty)},
		{"situation_brief", intakeText(prev.SituationBrief), intakeText(next.SituationBrief)},
		{"intake_flags", intakeList(prev.IntakeFlags), intakeList(next.IntakeFlags)},
		{"intake_conflicts_result", prev.IntakeConflictsResult, next.IntakeConflictsResult},
		{"case_number", prev.CaseNumber, next.CaseNumber},
		{"state_case_number", prev.StateCaseNumber, next.StateCaseNumber},
		{"court", prev.Court, next.Court},
		{"county_id", string(prev.CountyID), string(next.CountyID)},
		{"client_position", prev.ClientPosition, next.ClientPosition},
		{"opened_on", prev.OpenedOn, next.OpenedOn},
		{"statute_of_limitations", prev.StatuteOfLimitations, next.StatuteOfLimitations},
		{"billing_type", prev.BillingType, next.BillingType},
		{"flat_fee_cents", prev.FlatFeeCents.String(), next.FlatFeeCents.String()},
		{"matter_rate_cents", prev.MatterRateCents.String(), next.MatterRateCents.String()},
		{"responsible_attorney_id", string(prev.ResponsibleAttorneyID), string(next.ResponsibleAttorneyID)},
		{"assigned_staff_ids", staffList(prev.AssignedStaff()), staffList(next.AssignedStaff())},
		{"referral_source_id", string(prev.ReferralSourceID), string(next.ReferralSourceID)},
		{"closed_on", prev.ClosedOn, next.ClosedOn},
		{"close_reason", prev.CloseReason, next.CloseReason},
	}
	var out []change
	first := true
	for _, row := range rows {
		if row.old == row.neu {
			continue
		}
		ch := change{
			MatterID: next.ID, Entity: "matter", EntityID: next.ID, Field: row.field,
			Old: row.old, New: row.neu, Reason: reason, Kind: kindOf(row.old, row.neu),
		}
		if first {
			ch.Action = action
			ch.Summary = summary
			first = false
		} else {
			ch.SkipEvent = true
		}
		out = append(out, ch)
	}
	return out
}

// matterOrder is matterRowLess on pointers, with the id last so ties are stable.
func matterOrder(a, b *domain.Matter) bool {
	if openRank(a.Status) != openRank(b.Status) {
		return openRank(a.Status) < openRank(b.Status)
	}
	if a.OpenedOn != b.OpenedOn {
		return a.OpenedOn > b.OpenedOn
	}
	if a.Number != b.Number {
		return a.Number > b.Number
	}
	return a.ID < b.ID
}

// clientMatterOrder is newest opened_on first for client matter lists (CORE-11).
func clientMatterOrder(a, b *domain.Matter) bool {
	if a.OpenedOn != b.OpenedOn {
		return a.OpenedOn > b.OpenedOn
	}
	if a.Number != b.Number {
		return a.Number > b.Number
	}
	return a.ID < b.ID
}

func openRank(status string) int {
	if status == StatusClosed {
		return 1
	}
	return 0
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func unmarshalList(raw string, dest *[]string) error {
	return jsonUnmarshal([]byte(raw), dest)
}

func intakeText(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}
func intakeList(v []string) string { raw, _ := marshalStrings(v); return raw }

// staffList is ids as the JSON list the history and the matters table hold.
func staffList(ids []domain.ID) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string(id)
	}
	return intakeList(out)
}

// ReadableMatters is every matter p can read now: each one p passes the same
// Policy.Authorize (domain.Decide) that every matter read applies, client scope included.
// A page made earlier is shown to p later only while what p could read then is still
// readable. A principal no matter list is open to reads none.
func (s *Service) ReadableMatters(ctx context.Context, p domain.Principal) (map[domain.ID]bool, error) {
	ctx = withSettingsMemo(ctx)
	out := map[domain.ID]bool{}
	if err := s.gateMatterList(ctx, p); err != nil {
		var refused *domain.APIError
		if errors.As(err, &refused) {
			return out, nil
		}
		return nil, err
	}
	visible := func(id domain.ID) bool { return s.visibleMatter(ctx, p, id) }
	if b, ok := s.batchViewFor(ctx, p); ok {
		visible = func(id domain.ID) bool { return s.visibleIn(ctx, b, p, id) }
	}
	keys := s.matterKeys()
	for i := range keys {
		if visible(keys[i].ID) {
			out[keys[i].ID] = true
		}
	}
	return out, nil
}
