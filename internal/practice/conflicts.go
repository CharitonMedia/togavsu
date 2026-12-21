package practice

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// CreateConflict stores a conflict name. The reason is attorney-only.
func (s *Service) CreateConflict(ctx context.Context, p domain.Principal, in ConflictInput) (_ domain.ConflictRecord, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionWrite, MatterID: in.MatterID, SharedWithClient: true}); err != nil {
		return domain.ConflictRecord{}, err
	}
	if !in.MatterID.IsZero() {
		if _, err := s.db.Matter(ctx, in.MatterID); err != nil {
			return domain.ConflictRecord{}, missing(err, "matter")
		}
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return domain.ConflictRecord{}, domain.Invalid("name", "name is required")
	}
	switch in.Relationship {
	case "prior client", "opposing party", "other", "":
		if in.Relationship == "" {
			in.Relationship = "other"
		}
	default:
		return domain.ConflictRecord{}, domain.Invalid("relationship", "unknown relationship")
	}
	switch in.Scope {
	case "client", "matter", "":
		if in.Scope == "" {
			in.Scope = "client"
		}
	default:
		return domain.ConflictRecord{}, domain.Invalid("scope", "unknown scope")
	}
	if strings.TrimSpace(in.Reason) != "" {
		if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResConflictReason, Action: domain.ActionWrite, MatterID: in.MatterID}); err != nil {
			return domain.ConflictRecord{}, err
		}
	}
	if !validDate(in.DateOfBirth) || !validDate(in.StartsOn) || !validDate(in.EndsOn) {
		return domain.ConflictRecord{}, domain.Invalid("date", "use YYYY-MM-DD")
	}
	meta, err := s.meta(p)
	if err != nil {
		return domain.ConflictRecord{}, err
	}
	if p.Source == domain.SourceService && p.ModuleID != "" && p.UserID.IsZero() {
		meta.CreatedBy = domain.ID(p.ModuleID)
		in.Source = string(domain.SourceService)
	}
	row := domain.ConflictRecord{
		Meta: meta, Name: name, Aliases: in.Aliases, DateOfBirth: in.DateOfBirth, Relationship: in.Relationship,
		Scope: in.Scope, Reason: strings.TrimSpace(in.Reason), MatterID: in.MatterID, StartsOn: in.StartsOn,
		EndsOn: in.EndsOn, Source: in.Source,
	}
	if err := s.db.InsertConflict(ctx, row); err != nil {
		return domain.ConflictRecord{}, err
	}
	changes := []change{{
		MatterID: row.MatterID, Entity: "conflict_record", EntityID: row.ID, Field: "name", New: row.Name, Kind: "create",
		Action: "conflict_record.created", Summary: "Added conflict record " + row.Name,
	}}
	if row.Reason != "" {
		changes = append(changes, change{
			MatterID: row.MatterID, Entity: "conflict_record", EntityID: row.ID, Field: "reason",
			New: row.Reason, Kind: "create", AttorneyOnly: true, SkipEvent: true,
		})
	}
	if err := s.record(ctx, p, changes); err != nil {
		return domain.ConflictRecord{}, err
	}
	return s.redactConflict(ctx, p, row), nil
}

// RunConflictCheck scores contacts, parties, and conflict records in the application.
func (s *Service) RunConflictCheck(ctx context.Context, p domain.Principal, matter domain.ID, names ...string) (_ ConflictRun, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if err := s.gateMatterShared(ctx, p, matter, domain.ActionRead, false); err != nil {
		return ConflictRun{}, err
	}
	maxNames := s.intSetting(ctx, "practice.conflict_additional_names_max", domain.ConflictAdditionalNamesMax)
	maxChars := s.intSetting(ctx, "practice.conflict_name_max_chars", domain.ConflictNameMaxChars)
	if len(names) > maxNames {
		return ConflictRun{}, domain.Invalid("names", fmt.Sprintf("at most %d additional names are allowed", maxNames))
	}
	parties := s.db.Parties(matter, domain.ID(""))
	var probes []nameProbe
	checkedNames := make([]string, 0, len(names))
	for _, name := range names {
		if !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxChars {
			return ConflictRun{}, domain.Invalid("names", fmt.Sprintf("each additional name must contain at most %d characters", maxChars))
		}
		name = strings.TrimSpace(name)
		if name == "" {
			return ConflictRun{}, domain.Invalid("names", "each additional name must be nonempty")
		}
		checkedNames = append(checkedNames, name)
		probes = append(probes, nameProbe{name: name})
	}
	for _, party := range parties {
		contact, err := s.db.Contact(ctx, party.ContactID)
		if err != nil {
			continue
		}
		probes = append(probes, namesOf(contact.FullName, contact.AlsoKnownAs, contact.PreferredName, contact.DateOfBirth)...)
	}
	floor := s.intSetting(ctx, "practice.conflict_score_minimum", domain.ConflictScoreMinimum)
	best := map[string]Hit{}
	consider := func(kind string, id domain.ID, name, dob, reason string) {
		top := 0
		for _, probe := range probes {
			if score := ScoreName(probe.name, name, probe.dob, dob); score > top {
				top = score
			}
		}
		if top < floor || top == 0 {
			return
		}
		key := kind + ":" + string(id)
		if prev, ok := best[key]; ok && prev.Score >= top {
			return
		}
		best[key] = Hit{MatchedRecordType: kind, MatchedID: id, Score: top, Name: name, Reason: reason}
	}
	for _, contact := range s.db.Contacts() {
		if s.onMatter(matter, contact.ID) {
			continue
		}
		if s.readableContact(ctx, p, contact.ID) != nil {
			continue
		}
		consider("contact", contact.ID, contact.FullName, contact.DateOfBirth, "")
		for _, alias := range splitAliases(contact.AlsoKnownAs) {
			consider("contact", contact.ID, alias, contact.DateOfBirth, "")
		}
	}
	for _, party := range s.db.Parties(domain.ID(""), domain.ID("")) {
		if party.MatterID == matter || !s.visibleMatter(ctx, p, party.MatterID) {
			continue
		}
		contact, err := s.db.Contact(ctx, party.ContactID)
		if err != nil {
			continue
		}
		consider("party", party.ID, contact.FullName, contact.DateOfBirth, "")
	}
	for _, record := range s.db.ConflictRecords() {
		if !record.MatterID.IsZero() && !s.visibleMatter(ctx, p, record.MatterID) {
			continue
		}
		consider("conflict_record", record.ID, record.Name, record.DateOfBirth, record.Reason)
		for _, alias := range splitAliases(record.Aliases) {
			consider("conflict_record", record.ID, alias, record.DateOfBirth, record.Reason)
		}
	}
	meta, err := s.meta(p)
	if err != nil {
		return ConflictRun{}, err
	}
	run := ConflictRun{ID: meta.ID, MatterID: matter, CreatedAt: meta.CreatedAt, CreatedBy: actorID(p), Names: checkedNames}
	if p.Source == domain.SourceService && p.ModuleID != "" && p.UserID.IsZero() {
		run.CreatedBy = domain.ID(p.ModuleID)
	}
	for _, hit := range best {
		id, err := s.id()
		if err != nil {
			return ConflictRun{}, err
		}
		hit.ID = id
		run.Hits = append(run.Hits, hit)
	}
	sortHits(run.Hits)
	if err := s.db.AppendRun(ctx, run); err != nil {
		return ConflictRun{}, err
	}
	now := s.clock()
	for _, party := range parties {
		if err := s.db.MarkChecked(ctx, party.ID, now); err != nil {
			return ConflictRun{}, err
		}
	}
	if err := s.record(ctx, p, []change{{
		MatterID: matter, Entity: "conflict_check", EntityID: run.ID, Field: "hits",
		New: strconvHits(len(run.Hits)), Kind: "create", Action: "conflict.checked",
		Summary: "Ran a conflict check",
	}}); err != nil {
		return ConflictRun{}, err
	}
	return s.redactRun(ctx, p, run), nil
}

// DecideConflictOnCheck records a decision only when the hit belongs to that check.
func (s *Service) DecideConflictOnCheck(ctx context.Context, p domain.Principal, checkID, hitID domain.ID, decision, reason string) (_ Hit, err error) {
	run, _, ok := s.db.FindHit(hitID)
	if !ok || run.ID != checkID {
		return Hit{}, domain.NotFound("conflict hit")
	}
	return s.DecideConflict(ctx, p, hitID, decision, reason)
}

// DecideConflict records an attorney decision. The reason is attorney-only.
func (s *Service) DecideConflict(ctx context.Context, p domain.Principal, hitID domain.ID, decision, reason string) (Hit, error) {
	var recipient noGoRecipient
	if decision == DecisionNoGo {
		if !p.HasRole(domain.RoleAttorney) {
			return Hit{}, domain.Forbidden("only an attorney may record No-Go")
		}
		run, _, ok := s.db.FindHit(hitID)
		if !ok {
			return Hit{}, domain.NotFound("conflict hit")
		}
		if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResConflictReason, Action: domain.ActionConflictDecide, MatterID: run.MatterID}); err != nil {
			return Hit{}, err
		}
		if s.noGo != nil {
			if store, ok := s.db.(*Durable); ok {
				release, err := store.reserveNoGo(ctx, hitID)
				if err != nil {
					return Hit{}, err
				}
				defer release()
			}
			_, prior, found := s.db.FindHit(hitID)
			if found && prior.Decision == DecisionNoGo && prior.NoGo != nil && prior.NoGo.Success {
				if err := s.checkNoGoReplay(p, prior, reason); err != nil {
					return Hit{}, err
				}
				payment, err := s.noGo.Payment(ctx, run.MatterID)
				if err != nil {
					return Hit{}, err
				}
				if payment == nil || !payment.RefundOutcomeUnknown {
					return s.redactHit(ctx, p, prior), nil
				}
			}
			if found && prior.Decision == DecisionNoGo && prior.NoGo != nil && prior.NoGo.OutcomeUnknown {
				if s.noGo.AuditRecords == nil || prior.NoGo.AuditRecordID.IsZero() {
					return Hit{}, domain.Conflict("The prior No-Go outcome could not be verified.")
				}
				verifyCtx, cancel := context.WithTimeout(audit.Detach(context.WithoutCancel(ctx)), commitRecoveryTimeout())
				records, err := s.noGo.AuditRecords(verifyCtx, run.MatterID)
				if err != nil {
					cancel()
					return Hit{}, domain.Conflict("The prior No-Go outcome could not be verified.")
				}
				for _, record := range records {
					if record.ID != prior.NoGo.AuditRecordID {
						continue
					}
					if record.SealedAt == nil {
						cancel()
						return Hit{}, domain.Conflict("The prior No-Go outcome could not be verified.")
					}
					result := *prior.NoGo
					result.OutcomeUnknown, result.Success = false, true
					result.Errors = append(append([]string(nil), result.Errors...), "The sealed No-Go audit was confirmed.")
					prior.NoGo = &result
					err := s.db.SaveHit(verifyCtx, prior)
					cancel()
					if err != nil {
						return Hit{}, err
					}
					if err := s.checkNoGoReplay(p, prior, reason); err != nil {
						return Hit{}, err
					}
					return s.redactHit(ctx, p, prior), nil
				}
				cancel()
			}
			prepared, err := s.prepareNoGo(ctx, run.MatterID)
			if err != nil {
				return Hit{}, err
			}
			recipient = prepared
		}
	}
	hit, err := s.decideConflict(ctx, p, hitID, decision, reason)
	if err == nil && decision == DecisionNoGo && s.noGo != nil {
		run, _, ok := s.db.FindHit(hitID)
		if ok {
			conflictType := "matter_level"
			if hit.MatchedRecordType == "conflict_record" {
				if record, err := s.db.Conflict(ctx, hit.MatchedID); err == nil && record.Scope == "client" {
					conflictType = "client_level"
				}
			}
			result := s.executeNoGo(ctx, p, run.MatterID, conflictType, reason, recipient, func(ctx context.Context, result NoGoResult) error {
				run, current, ok := s.db.FindHit(hitID)
				if !ok {
					return domain.NotFound("conflict hit")
				}
				if current.Decision != DecisionNoGo || current.ReviewID != hit.ReviewID {
					return pendingWriteConflict()
				}
				current.NoGo = &result
				if store, ok := s.db.(*Durable); ok {
					return store.stageSealedNoGo(ctx, run, current)
				}
				return s.db.SaveHit(ctx, current)
			})
			hit.NoGo = &result
			if result.Success {
				return hit, nil
			}
			if result.OutcomeUnknown {
				// Recovery may have reloaded the hit atomically saved with the seal.
				_, current, found := s.db.FindHit(hitID)
				if found && current.NoGo != nil && current.NoGo.Success && current.NoGo.AuditRecordID == result.AuditRecordID {
					return s.redactHit(ctx, p, current), nil
				}
			}
			_, current, found := s.db.FindHit(hitID)
			if !found || current.Decision != DecisionNoGo || current.ReviewID != hit.ReviewID {
				return hit, noGoResultSaveError{pendingWriteConflict()}
			}
			// Refund or delivery may have happened after the request was cancelled.
			persistCtx, cancel := context.WithTimeout(audit.Detach(context.WithoutCancel(ctx)), commitRecoveryTimeout())
			saveErr := s.db.SaveHit(persistCtx, hit)
			cancel()
			if saveErr != nil {
				return hit, noGoResultSaveError{saveErr}
			}
		}
	}
	return hit, err
}

// noGoResultSaveError accompanies the outcome of an authorized, executed No-Go.
type noGoResultSaveError struct{ cause error }

const noGoResultUnsaved = "Togavsu could not save the No-Go outcome. Reconcile any completed refund before retrying."

func (e noGoResultSaveError) Error() string { return noGoResultUnsaved }
func (e noGoResultSaveError) Unwrap() error { return e.cause }

func (s *Service) checkNoGoReplay(p domain.Principal, hit Hit, reason string) error {
	review, ok := s.db.ConflictReview(hit.ReviewID)
	if !ok || review.DecidedBy != actorID(p) || review.Reason != strings.TrimSpace(reason) {
		return domain.Conflict("The recorded No-Go has a different decision maker or reason.")
	}
	return nil
}

func (s *Service) decideConflict(ctx context.Context, p domain.Principal, hitID domain.ID, decision, reason string) (_ Hit, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	if store, ok := s.db.(*Durable); ok && decision != DecisionNoGo && store.noGoHit == hitID && !hitID.IsZero() {
		return Hit{}, pendingWriteConflict()
	}
	switch decision {
	case DecisionClear, DecisionEscalate, DecisionNoGo:
	default:
		return Hit{}, domain.Invalid("decision", "decision must be clear, escalate, or no go")
	}
	run, hit, ok := s.db.FindHit(hitID)
	if !ok {
		return Hit{}, domain.NotFound("conflict hit")
	}
	if _, err := s.gate(ctx, p, domain.ResourceRef{
		Resource: domain.ResConflictReason, Action: domain.ActionConflictDecide, MatterID: run.MatterID,
	}); err != nil {
		return Hit{}, err
	}
	if decision != DecisionNoGo && hit.NoGo != nil && hit.NoGo.OutcomeUnknown {
		return Hit{}, domain.Conflict("The prior No-Go outcome could not be verified.")
	}
	meta, err := s.meta(p)
	if err != nil {
		return Hit{}, err
	}
	review := domain.ConflictReview{
		Meta: meta, MatterID: run.MatterID, ConflictRecordID: hit.MatchedID, Confidence: hit.Score,
		Decision: decision, Reason: strings.TrimSpace(reason), DecidedBy: actorID(p), DecidedAt: meta.CreatedAt.UnixMicro(),
	}
	if hit.MatchedRecordType != "conflict_record" {
		review.ConflictRecordID = domain.ID("")
	}
	if err := s.db.InsertReview(ctx, review); err != nil {
		return Hit{}, err
	}
	prevReason := hit.Reason
	hit.Decision = decision
	if decision != DecisionNoGo {
		hit.NoGo = nil
	}
	hit.Reason = review.Reason
	hit.ReviewID = review.ID
	if err := s.db.SaveHit(ctx, hit); err != nil {
		return Hit{}, err
	}
	if err := s.record(ctx, p, []change{{
		MatterID: run.MatterID, Entity: "matter", EntityID: run.MatterID, Field: "conflict_reason",
		Old: prevReason, New: review.Reason, Reason: decision, Kind: "update", AttorneyOnly: true,
		Action: "conflict_check.decided", Summary: "Recorded a conflict decision",
	}}); err != nil {
		return Hit{}, err
	}
	return s.redactHit(ctx, p, hit), nil
}

// ConflictChecks lists checks the caller can see, with attorney-only reasons redacted.
func (s *Service) ConflictChecks(ctx context.Context, p domain.Principal, matter domain.ID) ([]ConflictRun, error) {
	if err := s.gateMatterShared(ctx, p, matter, domain.ActionRead, false); err != nil {
		return nil, err
	}
	runs := s.db.Runs(matter)
	for i := range runs {
		runs[i] = s.redactRun(ctx, p, runs[i])
	}
	return runs, nil
}

func (s *Service) redactRun(ctx context.Context, p domain.Principal, run ConflictRun) ConflictRun {
	kept := make([]Hit, 0, len(run.Hits))
	for _, hit := range run.Hits {
		if !s.visibleHit(ctx, p, hit) {
			continue
		}
		kept = append(kept, s.redactHit(ctx, p, hit))
	}
	run.Hits = kept
	return run
}

func (s *Service) visibleHit(ctx context.Context, p domain.Principal, hit Hit) bool {
	switch hit.MatchedRecordType {
	case "contact":
		return s.readableContact(ctx, p, hit.MatchedID) == nil
	case "party":
		party, err := s.db.Party(ctx, hit.MatchedID)
		if err != nil {
			return false
		}
		return s.visibleMatter(ctx, p, party.MatterID)
	case "conflict_record":
		row, err := s.db.Conflict(ctx, hit.MatchedID)
		if err != nil {
			return false
		}
		if row.MatterID.IsZero() {
			return true
		}
		return s.visibleMatter(ctx, p, row.MatterID)
	default:
		return false
	}
}

func (s *Service) redactHit(ctx context.Context, p domain.Principal, hit Hit) Hit {
	d, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResConflictReason, Action: domain.ActionRead})
	if err != nil || d.Redact || !d.Allow || !p.HasRole(domain.RoleAttorney) {
		if hit.Reason != "" {
			hit.Reason = Redacted
		}
	}
	return hit
}

func (s *Service) redactConflict(ctx context.Context, p domain.Principal, row domain.ConflictRecord) domain.ConflictRecord {
	d, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResConflictReason, Action: domain.ActionRead, MatterID: row.MatterID})
	if err != nil || d.Redact || !d.Allow || !p.HasRole(domain.RoleAttorney) {
		if row.Reason != "" {
			row.Reason = Redacted
		}
	}
	return row
}

func (s *Service) onMatter(matter, contact domain.ID) bool {
	return len(s.db.Parties(matter, contact)) > 0
}

type nameProbe struct {
	name string
	dob  string
}

func namesOf(full, aka, preferred, dob string) []nameProbe {
	var out []nameProbe
	for _, name := range append([]string{full, preferred}, splitAliases(aka)...) {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		out = append(out, nameProbe{name, dob})
	}
	return out
}

func splitAliases(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n'
	})
}

func sortHits(rows []Hit) {
	for i := 1; i < len(rows); i++ {
		row := rows[i]
		j := i
		for j > 0 && row.Score > rows[j-1].Score {
			rows[j] = rows[j-1]
			j--
		}
		rows[j] = row
	}
}

func strconvHits(n int) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(
		strings.Repeat("x", 0)+itoa(n), " ", ""), "\n", ""))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// ScoreName scores two names from 0 to 100 using normalized text, trigrams, and soundex.
func ScoreName(query, candidate, queryDOB, candidateDOB string) int {
	q := normName(query)
	c := normName(candidate)
	if q == "" || c == "" {
		return 0
	}
	score := 0
	if q == c {
		score = 100
	} else {
		score = int(dice(letters(q), letters(c)) * 100)
		if containsName(q, c) && score < 90 {
			score = 90
		}
		if soundex(firstWord(q)) != "" && soundex(firstWord(q)) == soundex(firstWord(c)) && score < 75 {
			score = 75
		}
	}
	if queryDOB != "" && candidateDOB != "" {
		if queryDOB == candidateDOB && score > 0 && score < 100 {
			score += 10
		}
		if queryDOB != candidateDOB && score < 100 {
			score -= 20
		}
	}
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

func normName(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			space = false
			continue
		}
		if !space && b.Len() > 0 {
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

func letters(s string) string {
	return strings.ReplaceAll(s, " ", "")
}

func firstWord(s string) string {
	word, _, _ := strings.Cut(s, " ")
	return word
}

func containsName(a, b string) bool {
	if len(a) < 3 || len(b) < 3 {
		return false
	}
	return strings.Contains(a, b) || strings.Contains(b, a)
}

func dice(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1
	}
	ta, tb := grams(a), grams(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	inter := 0
	left, right := 0, 0
	for g, n := range ta {
		left += n
		if m := tb[g]; m < n {
			inter += m
		} else {
			inter += n
		}
	}
	for _, n := range tb {
		right += n
	}
	if left+right == 0 {
		return 0
	}
	return 2 * float64(inter) / float64(left+right)
}

func grams(s string) map[string]int {
	out := map[string]int{}
	r := []rune(s)
	if len(r) < 3 {
		out[s] = 1
		return out
	}
	for i := 0; i <= len(r)-3; i++ {
		out[string(r[i:i+3])]++
	}
	return out
}

func soundex(s string) string {
	s = strings.ToUpper(letters(s))
	if s == "" {
		return ""
	}
	first := s[0]
	var codes []byte
	prev := soundexCode(first)
	for i := 1; i < len(s); i++ {
		c := soundexCode(s[i])
		if c == '0' {
			prev = '0'
			continue
		}
		if c == prev {
			continue
		}
		codes = append(codes, c)
		prev = c
		if len(codes) == 3 {
			break
		}
	}
	for len(codes) < 3 {
		codes = append(codes, '0')
	}
	return string([]byte{first, codes[0], codes[1], codes[2]})
}

func soundexCode(b byte) byte {
	switch b {
	case 'B', 'F', 'P', 'V':
		return '1'
	case 'C', 'G', 'J', 'K', 'Q', 'S', 'X', 'Z':
		return '2'
	case 'D', 'T':
		return '3'
	case 'L':
		return '4'
	case 'M', 'N':
		return '5'
	case 'R':
		return '6'
	default:
		return '0'
	}
}
