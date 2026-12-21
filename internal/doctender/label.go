package doctender

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// Citation is where a field was read: a page, a timestamp, or both.
type Citation struct {
	Page      *int    `json:"page"`
	Timestamp *string `json:"timestamp"`
}

// CitedField is one critical field (a name, date, amount or case number) with its
// confidence and citation.
type CitedField struct {
	Name       string   `json:"name"`
	Value      string   `json:"value"`
	Confidence float64  `json:"confidence"`
	Citation   Citation `json:"citation"`
}

// Label is the labeling model's answer: one call gives everything the name, the
// summary and a later discovery module need (PRD 8.21).
type Label struct {
	// WhatItIs is the docname: 2 to 6 words, never the client, matter number, a date or
	// a status word.
	WhatItIs           string       `json:"what_it_is"`
	WhatItIsConfidence float64      `json:"what_it_is_confidence"`
	DocType            string       `json:"doc_type,omitempty"`
	DocDate            string       `json:"doc_date"`
	DocDateConfidence  float64      `json:"doc_date_confidence"`
	Status             string       `json:"status,omitempty"`
	Provenance         string       `json:"provenance,omitempty"`
	Summary            string       `json:"summary"`
	Parties            []string     `json:"parties,omitempty"`
	Discovery          *Discovery   `json:"discovery,omitempty"`
	Fields             []CitedField `json:"fields"`
	// Unverified lists cited fields not found where they are cited. It is data for a
	// reader, never a reason to hold the label back.
	Unverified []string `json:"unverified,omitempty"`
}

// Discovery tags a discovery instrument, response or production, for the discovery
// module to start from. Nil when the document is none of those.
type Discovery struct {
	Role  string `json:"role"`
	Phase string `json:"phase"`
	Kind  string `json:"kind"`
}

// The label's closed lists. The discovery module reads the same vocabulary.
var (
	labelStatuses   = []string{"draft", "approved", "final", "filed"}
	labelProvenance = []string{"client_upload", "court", "opposing_counsel", "government_agency", "firm_generated", "third_party", "unknown"}
	discoveryRoles  = []string{"ours", "opposing", "joint", "court"}
	discoveryPhases = []string{"request", "response", "disclosure", "production", "work_product"}
	discoveryKinds  = []string{"interrogatories", "rfp", "rfa", "answers_to_interrogatories", "response_to_rfp", "response_to_rfa",
		"financial_disclosure", "form14_worksheet", "production", "deposition_transcript", "subpoena", "correspondence", "other"}
)

// summaryLimit is the most characters a summary may have; it is read on hover.
const summaryLimit = domain.DocTenderSummaryChars

// CategoryAnswer is one categorizing call's answer.
type CategoryAnswer struct {
	Category   string  `json:"category"`
	Confidence float64 `json:"confidence"`
}

// categoryOutcome is the categorize step's decision.
type categoryOutcome struct {
	Answer CategoryAnswer
	// Check is an older result's check-model answer; new results leave it empty.
	Check *CategoryAnswer
	// Laya is the category model's answer, when it was asked.
	Laya *CategoryAnswer
	// How is rule, laya or model (model_agreement on older results).
	How string
	// Agree is always true on new results; older results kept false for a check-model
	// disagreement.
	Agree bool
}

// content is the checked Markdown body and what citations are checked against.
type content struct {
	Body  string
	Pages map[int]string
	// Times are transcript and on-screen lines by second.
	Times []timedLine
	// Unresolved names units that failed after their retries.
	Unresolved []string
	// Tolerance is how far, in seconds, a timestamp citation may be from its line.
	Tolerance float64
	PageCount int
	Models    []string
	Checks    []string
}

type timedLine struct {
	At   float64
	Kind string
	Text string
}

// labelPrompt asks the labeling model for a Label, with cited fields kept for matter
// matching and the discovery module.
func labelPrompt(w *work, today string) string {
	m := w.matter
	client := strings.TrimSpace(m.ClientFirst + " " + m.ClientLast)
	if client == "" {
		client = m.ClientOrg
	}
	return `Today is ` + today + `. You are a filing assistant for a law firm. You are given the full text of ONE document from a client matter. Classify it and extract metadata. Return ONLY a JSON object, no prose.

Matter context:
- client: ` + client + `
- matter number: ` + m.Number + `
- matter: ` + m.Name + `
- original file name (unreliable; do not trust it for content): ` + w.file.ArrivedAs + `

Return JSON with EXACTLY these keys:
- doc_type: a short lower_snake_case kind of document, such as motion_to_withdraw or lease
- what_it_is: 2 to 6 words saying what this document is, specific enough to tell it apart from similar documents in the same matter. Include the distinguishing person, account, period or court event when there is one (e.g. "notice of entry guilty plea", "imessages with emry", "2020 child support checks", "motion change of judge", "last will"). Never include the client's name, the matter number, a date, or a status word such as draft, final, filed or signed.
- what_it_is_confidence: number 0.0-1.0
- doc_date: the date the document itself bears, as YYYY-MM-DD: the signing or execution date for wills, trusts, deeds, contracts and affidavits; the filing, entry or notice date for court papers; the date of the call or meeting for recordings and transcripts; the sent date for letters and emails; the statement or pay date for financial records. Read it from the document, never from today. Empty only if the document carries no date or covers a span with no single date.
- doc_date_confidence: number 0.0-1.0
- status: one of ` + strings.Join(labelStatuses, ", ") + `. Infer from content: a court file-stamp means filed; signed, executed or notarized means final; explicitly marked draft or a blank or unsigned form means draft; otherwise your best guess.
- provenance: one of ` + strings.Join(labelProvenance, ", ") + ` (who the document came from)
- summary: a 3 to 5 sentence abstract, at most ` + strconv.Itoa(summaryLimit) + ` characters, describing what the document is, who it concerns, and what it contains. Plain text, no markdown.
- parties: array of notable person and entity names in the document
- discovery: an object ONLY IF this document is a discovery instrument, a discovery response, or a record produced in litigation discovery; otherwise null. When present it has role (one of ` + strings.Join(discoveryRoles, ", ") + `), phase (one of ` + strings.Join(discoveryPhases, ", ") + `) and kind (one of ` + strings.Join(discoveryKinds, ", ") + `).
- fields: array of critical fields, each {"name": "case_number | party | person | date | amount | other", "value": "the exact text as it appears", "confidence": 0.0-1.0, "citation": {"page": 1, "timestamp": null}}. Cite every field to the page it is on ("## Page N" headings), or to its timestamp "HH:MM:SS" in a recording, exactly as written there.`
}

// labelUnit runs the labeling model once on the Markdown. The answer is accepted when
// it is well formed (acceptableLabel); otherwise the unit retries, and its last attempt
// goes to the fallback model. Citations that don't hold are kept as data.
func (s *Service) labelUnit(w *work, c *content) unitSpec {
	return unitSpec{Name: "label", Tasks: []string{TaskLabeling}, Exception: "label_failed", Run: func(ctx context.Context, fallback bool) (unitWork, error) {
		zone, _ := s.setting(ctx, "firm.time_zone")
		today := s.now().UTC()
		if local, err := domain.InZone(today, zone); err == nil {
			today = local
		}
		resp, err := s.d.Models.Call(ctx, Request{Task: TaskLabeling, Check: fallback, System: labelPrompt(w, today.Format(time.DateOnly)), JSON: true,
			Parts: []Part{{Text: quoted(c.Body)}}, FileID: w.file.ID, MatterID: w.job.MatterID})
		model := resp.Provider + "/" + resp.Model
		work := unitWork{Method: "labeling", Model: model}
		if fallback {
			work.CheckMethod, work.CheckModel = "fallback model", model
		}
		if err != nil {
			return work, err
		}
		var l Label
		if err := json.Unmarshal([]byte(jsonObject(resp.Text)), &l); err != nil {
			work.CheckResult = "unreadable answer: " + err.Error()
			return work, nil
		}
		problems := normalizeLabel(&l)
		l.Unverified = checkLabel(l, c)
		work.Text = jsonText(l)
		work.CheckResult = fmt.Sprintf("%d fields cited, %d not where cited", len(l.Fields), len(l.Unverified))
		if len(problems) > zero {
			work.CheckResult = "label not usable: " + strings.Join(problems, "; ")
		}
		work.Passed = len(problems) == zero
		return work, nil
	}}
}

// normalizeLabel trims the answer and lists what makes it unusable. It needs a name,
// a summary of at most 600 characters, a date that is a date, and status, provenance
// and discovery tags from their lists.
func normalizeLabel(l *Label) []string {
	var out []string
	l.WhatItIs = strings.TrimSpace(l.WhatItIs)
	l.Summary = strings.TrimSpace(l.Summary)
	l.DocDate = strings.TrimSpace(l.DocDate)
	l.Status = strings.ToLower(strings.TrimSpace(l.Status))
	l.Provenance = strings.ToLower(strings.TrimSpace(l.Provenance))
	if l.WhatItIs == "" {
		out = append(out, "no name")
	}
	if l.Summary == "" {
		out = append(out, "no summary")
	} else if len([]rune(l.Summary)) > summaryLimit {
		out = append(out, fmt.Sprintf("summary over %d characters", summaryLimit))
	}
	if l.DocDate != "" {
		if _, err := time.Parse(time.DateOnly, l.DocDate); err != nil || !reDate.MatchString(l.DocDate) {
			out = append(out, "doc_date is not a date: "+l.DocDate)
		}
	}
	if l.Status != "" && !contains(labelStatuses, l.Status) {
		out = append(out, "status "+l.Status+" is not on the list")
	}
	if l.Provenance != "" && !contains(labelProvenance, l.Provenance) {
		out = append(out, "provenance "+l.Provenance+" is not on the list")
	}
	if d := l.Discovery; d != nil {
		if !contains(discoveryRoles, d.Role) || !contains(discoveryPhases, d.Phase) || !contains(discoveryKinds, d.Kind) {
			out = append(out, "discovery tags are not on the lists")
		}
	}
	return out
}

var reDate = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// checkLabel lists every citation that does not hold. It is data, never a gate.
func checkLabel(l Label, c *content) []string {
	var out []string
	for _, f := range l.Fields {
		if strings.TrimSpace(f.Value) == "" {
			continue
		}
		found := false
		if f.Citation.Page != nil {
			found = containsWords(c.Pages[*f.Citation.Page], f.Value)
		}
		if !found && f.Citation.Timestamp != nil {
			found = containsWords(c.near(*f.Citation.Timestamp), f.Value)
		}
		if !found {
			out = append(out, fmt.Sprintf("%s %q is not where it is cited", f.Name, f.Value))
		}
	}
	return out
}

// near is the transcript and on-screen text within a minute of a timestamp.
func (c *content) near(ts string) string {
	at, ok := parseClock(ts)
	if !ok {
		return ""
	}
	var parts []string
	for _, t := range c.Times {
		if t.At >= at-c.Tolerance && t.At <= at+c.Tolerance {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, " ")
}

func parseClock(ts string) (float64, bool) {
	parts := strings.Split(strings.TrimSpace(ts), ":")
	total := float64(zero)
	for _, p := range parts {
		n, err := strconv.ParseFloat(p, 64)
		if err != nil {
			return float64(zero), false
		}
		total = total*minuteUnit.Seconds() + n
	}
	return total, len(parts) > zero
}

// containsWords reports whether value's words appear in order, together, in text.
func containsWords(text, value string) bool {
	hay, needle := words(text), words(value)
	if len(needle) == 0 {
		return false
	}
	for i := zero; i+len(needle) <= len(hay); i++ {
		match := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// Category is one doc_categories row.
type Category struct {
	ID          domain.ID `json:"id"`
	CreatedAt   string    `json:"created_at"`
	CreatedBy   domain.ID `json:"created_by"`
	UpdatedAt   string    `json:"updated_at"`
	Key         string    `json:"key"`
	Description string    `json:"description"`
	Tier        string    `json:"tier"`
	Folder      string    `json:"folder_name"`
	Active      bool      `json:"active"`
}

const categoryCols = `id, created_at, created_by, updated_at, name, description, tier, folder, active`

func scanCategory(sc interface{ Scan(...any) error }) (Category, error) {
	var c Category
	var created, updated int64
	var active int
	err := sc.Scan(&c.ID, &created, &c.CreatedBy, &updated, &c.Key, &c.Description, &c.Tier, &c.Folder, &active)
	c.CreatedAt, c.UpdatedAt, c.Active = domain.FormatUTC(fromUS(created)), domain.FormatUTC(fromUS(updated)), active == one
	return c, err
}

func (s *Service) categories(ctx context.Context, activeOnly bool) ([]Category, error) {
	q := `SELECT ` + categoryCols + ` FROM doc_categories`
	if activeOnly {
		q += ` WHERE active = 1`
	}
	rows, err := s.query(ctx, q+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Category
	for rows.Next() {
		c, err := scanCategory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// categoryRules are the tie-breakers for the language model, which
// decides when the category model is unsure or unreachable.
const categoryRules = `Rules:
- The category is what the document IS, not what it mentions.
- A party's captioned Notice of Hearing is court_filing.
- Filing confirmations, online case record pages and notices the court itself issues are court_notice.
- Prosecutor plea offers and plea memoranda are correspondence.
- Public defender disposition, close-out and time forms are engagement_intake.
- SATOP, victim impact panel, community service and other completion certificates are personal_record.
- Income and Expense statements and Assets and Debts statements are financial_record.
- Articles of incorporation or organization, bylaws and operating agreements are contracts_agreements.
- Text messages exported from a phone are evidence_media.
- Depositions are discovery.
- Public Defender case-assignment notices are agency_notice.
- Consultation and intake notes are engagement_intake.
- Notes of a call or meeting are call_meeting.
- Only discovery requests, discovery responses and depositions are discovery.
- An exhibit is filed as what it is underneath; only the pleading itself is court_filing.`

func categoryPrompt(cats []Category) string {
	var b strings.Builder
	b.WriteString("You file documents for a law firm. Choose exactly one category for the document from this list:\n")
	for _, c := range cats {
		fmt.Fprintf(&b, "- %s: %s\n", c.Key, c.Description)
	}
	b.WriteString(categoryRules)
	b.WriteString("\n" + `Answer with one JSON object: {"category": "one key from the list", "confidence": 0.0-1.0}`)
	return b.String()
}

// categoryHead is how much of the text the rules read.
const categoryHead = domain.DocTenderRuleHeadChars

func firstBytes(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// categorizeUnit picks one category (PRD 8.21 step 4):
// a rule when one applies; otherwise the category model, whose pick is applied when it
// is at least doctender.review_confidence sure and names an active category; otherwise
// the language model with categoryRules. On the last attempt the language model is
// the fallback model. A passed answer is applied; nothing goes to review.
func (s *Service) categorizeUnit(w *work, c *content) unitSpec {
	return unitSpec{Name: "categorize", Tasks: []string{TaskCategorizing}, Exception: "category_failed", Run: func(ctx context.Context, fallback bool) (unitWork, error) {
		cats, err := s.categories(ctx, true)
		if err != nil {
			return unitWork{}, err
		}
		byKey := map[string]Category{}
		for _, cat := range cats {
			byKey[cat.Key] = cat
		}
		rawDomains, err := s.setting(ctx, "doctender.court_email_domains")
		if err != nil {
			return unitWork{}, err
		}
		domains := courtDomains(rawDomains)
		// An email's sender is at the top of the original and of its Markdown copy.
		key := ruleCategory(w.file.Source, firstBytes(c.Body, categoryHead), domains)
		if key == "" && (w.kind == typeText || w.kind == typeHTML || w.kind == typeMarkdown) {
			key = ruleCategory(w.file.Source, firstBytes(string(w.data), categoryHead), domains)
		}
		if key != "" {
			if _, ok := byKey[key]; ok {
				out := categoryOutcome{Answer: CategoryAnswer{Category: key, Confidence: float64(one)}, How: "rule", Agree: true}
				return unitWork{Method: "rule", Model: "rule", Passed: true, CheckMethod: "rule", CheckResult: "rule: " + key, Text: jsonText(out)}, nil
			}
		}
		out := categoryOutcome{Agree: true}
		note := ""
		decision, categoryErr := s.askLaya(ctx, w.file.Name, c.Body)
		modelID := layaModel(decision)
		decision.Category = strings.TrimSpace(decision.Category)
		_, active := byKey[decision.Category]
		validConfidence := decision.Confidence >= float64(zero) && decision.Confidence <= float64(one)
		if decision.attempted {
			// A service may receive the document even if we get no response headers.
			response := Response{Provider: "laya", Model: modelID, Failed: categoryErr != nil || !validConfidence || !active}
			if err := s.logCall(ctx, TaskCategorizing, response, Route{}, w.file.ID, w.job.MatterID); err != nil {
				return unitWork{}, err
			}
		}
		if categoryErr != nil {
			note = "category model not used: " + categoryErr.Error()
		} else {
			switch {
			case !validConfidence:
				note = "category model confidence must be between 0 and 1"
			case !active:
				note = "category model returned an inactive category"
			default:
				out.Laya = &CategoryAnswer{Category: decision.Category, Confidence: decision.Confidence}
				min, err := s.threshold(ctx)
				if err != nil {
					return unitWork{}, err
				}
				model := "laya"
				if modelID != "laya" {
					model += "/" + modelID
				}
				if decision.Confidence >= min {
					out.Answer, out.How = *out.Laya, "laya"
					return unitWork{Method: "categorizing", Model: model, Passed: true, CheckMethod: "category_model",
						CheckResult: fmt.Sprintf("category model chose %s at %.3f", decision.Category, decision.Confidence), Text: jsonText(out)}, nil
				}
				note = fmt.Sprintf("category model chose %s at %.3f, below %.3f", decision.Category, decision.Confidence, min)
			}
		}
		resp, err := s.d.Models.Call(ctx, Request{Task: TaskCategorizing, Check: fallback, System: categoryPrompt(cats), JSON: true,
			Parts: []Part{{Text: quoted(c.Body)}}, FileID: w.file.ID, MatterID: w.job.MatterID,
			validAnswer: func(text string) bool {
				_, problem := checkedCategoryAnswer(text, byKey)
				return problem == ""
			}})
		model := resp.Provider + "/" + resp.Model
		work := unitWork{Method: "categorizing", Model: model, CheckMethod: "language_model", CheckResult: note}
		if fallback {
			work.CheckMethod, work.CheckModel = "fallback model", model
		}
		if err != nil {
			return work, err
		}
		a, problem := checkedCategoryAnswer(resp.Text, byKey)
		if problem != "" {
			work.CheckResult = strings.TrimPrefix(note+"; "+problem, "; ")
			return work, nil
		}
		out.Answer, out.How = a, "model"
		work.Passed, work.Text = true, jsonText(out)
		return work, nil
	}}
}

// checkedCategoryAnswer is used by both the model-call log and Doc Tender so
// a billed response rejected for categorization is reported as failed.
func checkedCategoryAnswer(text string, byKey map[string]Category) (CategoryAnswer, string) {
	var answer CategoryAnswer
	if err := json.Unmarshal([]byte(jsonObject(text)), &answer); err != nil {
		return CategoryAnswer{}, "language model category answer was not valid JSON"
	}
	answer.Category = strings.TrimSpace(answer.Category)
	if _, active := byKey[answer.Category]; !active {
		return CategoryAnswer{}, "language model returned an inactive category"
	}
	return answer, ""
}

// matchOutcome is step 5.
type matchOutcome struct {
	// Keep is the matter the file stays on (its arrival matter).
	Keep domain.ID
	// Best is the matter the content points to, when it is not Keep or Keep is empty.
	Best      domain.ID
	BestLabel string
	// Reason is the review item's detail. It names no other matter: the item, the
	// email and the timeline are read by people who may not read Best (outside mail
	// recipients, a client on the file's matter).
	Reason string
	// Why is what matched Best (a case number, a party). It names Best's details, so it
	// is kept in best_answer.match_reason and redacted with matter_id for readers
	// who can't read Best.
	Why string
	// Review is set when a person must confirm the matter.
	Review bool
}

// matchMatter compares the content's case numbers and parties with the firm's matters.
// A file that arrived on a matter keeps it; Doc Tender never moves a file between
// matters on its own.
func (s *Service) matchMatter(ctx context.Context, w *work, c *content, l Label) (matchOutcome, error) {
	out := matchOutcome{Keep: w.job.MatterID}
	all, err := s.d.Matters.All(ctx)
	if err != nil {
		return out, err
	}
	text := strings.ToLower(c.Body)
	var names []string
	for _, f := range l.Fields {
		names = append(names, f.Value)
	}
	type scored struct {
		m     MatterInfo
		score int
		why   string
	}
	var hits []scored
	for _, m := range all {
		sc, why := zero, ""
		if m.CaseNumber != "" && strings.Contains(text, strings.ToLower(m.CaseNumber)) {
			sc, why = sc+len(all)+one, "case number "+m.CaseNumber
		}
		for _, p := range append(append([]string{}, m.Parties...), strings.TrimSpace(m.ClientFirst+" "+m.ClientLast), m.ClientOrg) {
			if strings.TrimSpace(p) != "" && (containsWords(c.Body, p) || containsAny(names, p)) {
				sc++
				if why == "" {
					why = "party " + p
				}
			}
		}
		if sc > zero {
			hits = append(hits, scored{m, sc, why})
		}
	}
	sort.SliceStable(hits, func(a, b int) bool { return hits[a].score > hits[b].score })
	if out.Keep == "" {
		out.Review = true
		out.Reason = "the file arrived with no matter"
		if len(hits) > zero {
			out.Best, out.BestLabel, out.Why = hits[zero].m.ID, hits[zero].m.Number+" "+hits[zero].m.Name, hits[zero].why
		}
		return out, nil
	}
	// A matter a person set or confirmed stays settled (PRD 8.21: each decision is made
	// once): content pointing elsewhere no longer reopens the question or holds the name.
	settled, err := s.matterSettled(ctx, w.file)
	if err != nil {
		return out, err
	}
	if settled {
		return out, nil
	}
	if len(hits) > zero && hits[zero].m.ID != out.Keep {
		keepScore := zero
		for _, h := range hits {
			if h.m.ID == out.Keep {
				keepScore = h.score
			}
		}
		if hits[zero].score > keepScore {
			out.Review = true
			out.Best, out.BestLabel, out.Why = hits[zero].m.ID, hits[zero].m.Number+" "+hits[zero].m.Name, hits[zero].why
			out.Reason = "the content may belong to another matter"
		}
	}
	return out, nil
}

// matterSettled reports a person's decision on the file's matter: the matter field is
// locked (set through the files service by a person, or by Accept or Assign matter), or a
// person resolved an earlier "matter unclear" item with Accept, Assign matter or Keep as
// is. Doc Tender never changes a file's matter on its own, so a later change is a
// person's and locks the field too.
func (s *Service) matterSettled(ctx context.Context, f files.FileView) (bool, error) {
	if contains(f.LockedFields, "matter") {
		return true, nil
	}
	done, err := s.exceptionsWhere(ctx, `file_id = ? AND kind = 'unmatched_matter' AND status = 'resolved'`, f.ID)
	if err != nil {
		return false, err
	}
	for _, e := range done {
		for _, a := range []string{"accept", "assign_matter", "keep"} {
			if e.Resolution == a || strings.HasPrefix(e.Resolution, a+": ") {
				return true, nil
			}
		}
	}
	return false, nil
}

func containsAny(values []string, name string) bool {
	for _, v := range values {
		if containsWords(v, name) {
			return true
		}
	}
	return false
}

// ---- naming ----

var reSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return strings.Trim(reSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// nameParts is everything a naming pattern can use.
type nameParts struct {
	Matter   MatterInfo
	WhatItIs string
	DocDate  string
	Received string
	Category string
	Ext      string
}

// renderName fills the naming pattern, lowercase with hyphens. A token with no value
// (a document with no date) is left off with its separator.
func renderName(pattern string, p nameParts) (string, error) {
	if err := domain.ValidateNamingPattern(pattern); err != nil {
		return "", err
	}
	last := p.Matter.ClientLast
	if last == "" && p.Matter.ClientOrg != "" {
		org := slug(p.Matter.ClientOrg)
		if limit := wire().ClientLastChars; len(org) > limit {
			org = strings.Trim(org[:limit], "-")
		}
		last = org
	}
	values := map[string]string{
		domain.TokenClientLast: slug(last), domain.TokenClientFirst: slug(p.Matter.ClientFirst),
		domain.TokenMatterNumber: slug(p.Matter.Number), domain.TokenMatterName: slug(p.Matter.Name),
		domain.TokenWhat: slug(p.WhatItIs), domain.TokenDocDate: slug(p.DocDate), domain.TokenReceivedDate: slug(p.Received),
		domain.TokenCategory: slug(p.Category), domain.TokenExt: strings.ToLower(strings.TrimPrefix(p.Ext, ".")),
	}
	ext := values[domain.TokenExt]
	stem := strings.TrimSuffix(pattern, "."+domain.TokenExt)
	stem = tokenRE.ReplaceAllStringFunc(stem, func(tok string) string { return values[tok] })
	stem = strings.Trim(regexp.MustCompile(`[-_.\s]{2,}`).ReplaceAllStringFunc(stem, func(run string) string {
		return run[:one]
	}), "-_. ")
	if stem == "" {
		return "", errors.New("the naming pattern produced an empty name")
	}
	if ext == "" {
		return stem, nil
	}
	return stem + "." + ext, nil
}

var tokenRE = regexp.MustCompile(`<[^>]+>`)

func extOf(name string) string { return strings.TrimPrefix(path.Ext(name), ".") }
