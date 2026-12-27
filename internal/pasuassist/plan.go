package pasuassist

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

// plan.go holds the plan side of the assistant: propose, read, edit and the
// one accept/reject decision. A plan is a reviewable scoped contract: stage
// inputs, actions, outputs, checks, dependencies and grants, never a workflow
// engine and never an effect of its own.

const (
	planColumns  = `id,matter_id,created_by,created_at,updated_at,version,title,objective,state,decided_by,decided_at`
	stageColumns = `id,plan_id,position,kind,title,instructions,output_name,input_file_id,input_version_id,review_required,requires_assignment,task_id`
)

var errNotStaff = errors.New("pasu assistant requires an authorized staff user")

// flagInt renders one bool flag as the 0/1 integer the schema stores it as.
func flagInt(b bool) int {
	if b {
		return domain.PasuTaskInitialVersion
	}
	var zero int
	return zero
}

func scanPlan(row audit.RowScanner) (Plan, error) {
	var p Plan
	var created, updated int64
	var decidedAt sql.NullInt64
	err := row.Scan(&p.ID, &p.MatterID, &p.CreatedBy, &created, &updated, &p.Version,
		&p.Title, &p.Objective, &p.State, &p.DecidedBy, &decidedAt)
	if err != nil {
		return Plan{}, err
	}
	p.CreatedAt, p.UpdatedAt = formatTime(created), formatTime(updated)
	if decidedAt.Valid {
		p.DecidedAt = formatTime(decidedAt.Int64)
	}
	return p, nil
}

func scanStage(row audit.RowScanner) (PlanStage, error) {
	var st PlanStage
	var planID domain.ID
	var review, requires int
	err := row.Scan(&st.ID, &planID, &st.Position, &st.Kind, &st.Title, &st.Instructions,
		&st.OutputName, &st.InputFileID, &st.InputVersionID, &review, &requires, &st.TaskID)
	if err != nil {
		return PlanStage{}, err
	}
	st.ReviewRequired, st.RequiresAssignment = review == domain.PasuTaskInitialVersion, requires == domain.PasuTaskInitialVersion
	st.DependsOn = []int{}
	return st, nil
}

func (s *Service) plan(ctx context.Context, id domain.ID, lock bool) (Plan, error) {
	query := `SELECT ` + planColumns + ` FROM pasu_assistant_plans WHERE id=$1`
	if lock {
		query += ` FOR UPDATE`
	}
	p, err := scanPlan(s.q(ctx).QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Plan{}, domain.NotFound("plan")
	}
	return p, err
}

// stagesOf reads one plan's stages with their dependencies, positions ascending.
func (s *Service) stagesOf(ctx context.Context, planID domain.ID) ([]PlanStage, error) {
	rows, err := audit.QueryRows(ctx, s.q(ctx), scanStage, `SELECT `+stageColumns+`
		FROM pasu_assistant_plan_stages WHERE plan_id=$1 ORDER BY position`, planID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []PlanStage{}, nil
	}
	deps, err := audit.QueryRows(ctx, s.q(ctx), func(r audit.RowScanner) (struct {
		StageID   domain.ID
		DependsOn domain.ID
	}, error) {
		var out struct {
			StageID   domain.ID
			DependsOn domain.ID
		}
		err := r.Scan(&out.StageID, &out.DependsOn)
		return out, err
	}, `SELECT d.stage_id,d.depends_on FROM pasu_assistant_stage_deps d
		JOIN pasu_assistant_plan_stages s ON s.id=d.stage_id WHERE s.plan_id=$1`, planID)
	if err != nil {
		return nil, err
	}
	byPosition := map[domain.ID]int{}
	for i := range rows {
		byPosition[rows[i].ID] = rows[i].Position
	}
	for _, d := range deps {
		if to, ok := byPosition[d.DependsOn]; ok {
			for i := range rows {
				if rows[i].ID == d.StageID {
					rows[i].DependsOn = append(rows[i].DependsOn, to)
					break
				}
			}
		}
	}
	for i := range rows {
		slices.Sort(rows[i].DependsOn)
	}
	return rows, nil
}

// planKinds maps one objective to the bounded specialist stages a
// deterministic template planner generates. Keyword order is fixed so the
// same objective always yields the same plan shape.
func planKinds(objective string) []StageKind {
	text := strings.ToLower(objective)
	kinds := []StageKind{}
	if strings.Contains(text, "summar") {
		kinds = append(kinds, DocumentSummary)
	}
	if strings.Contains(text, "schedul") || strings.Contains(text, "meeting") ||
		strings.Contains(text, "deadline") || strings.Contains(text, "calendar") {
		kinds = append(kinds, SchedulingProposal)
	}
	if strings.Contains(text, "draft") || strings.Contains(text, "prepare") || strings.Contains(text, "write") {
		kinds = append(kinds, Draft)
	}
	return kinds
}

// ordinaryObjective reports whether an objective is a multi-word office
// request. Greetings and conversational small talk such as "hello",
// "hello there", "how are you" or "nice to meet you" stay unmatched so the
// caller can pin an input or supply stages. Action verbs such as "do" stay
// in the request, so concise work like "Do payroll" still counts.
func ordinaryObjective(objective string) bool {
	tokens := peelGreetingTokens(objectiveTokens(objective))
	if greetingOnlyTokens(tokens) {
		return false
	}
	return len(tokens) >= domain.PasuAssistantOrdinaryObjectiveMinWords
}

func objectiveTokens(objective string) []string {
	text := strings.Map(func(r rune) rune {
		switch r {
		case '\u2018', '\u2019', '`':
			return '\''
		default:
			return r
		}
	}, strings.ToLower(objective))
	fields := strings.Fields(text)
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		tok := strings.TrimFunc(field, func(r rune) bool {
			return unicode.IsPunct(r) || unicode.IsSpace(r)
		})
		if tok == "" {
			continue
		}
		if expanded, ok := contractionTokens(tok); ok {
			out = append(out, expanded...)
			continue
		}
		tok = strings.ReplaceAll(tok, "'", "")
		if tok == "" {
			continue
		}
		if expanded, ok := contractionTokens(tok); ok {
			out = append(out, expanded...)
			continue
		}
		out = append(out, tok)
	}
	return out
}

func contractionTokens(tok string) ([]string, bool) {
	switch tok {
	case "what's", "whats":
		return []string{"what", "is"}, true
	case "how's", "hows":
		return []string{"how", "is"}, true
	case "it's":
		return []string{"it", "is"}, true
	case "that's":
		return []string{"that", "is"}, true
	case "there's":
		return []string{"there", "is"}, true
	case "here's":
		return []string{"here", "is"}, true
	case "who's":
		return []string{"who", "is"}, true
	case "i'm":
		return []string{"i", "am"}, true
	case "you're":
		return []string{"you", "are"}, true
	case "we're":
		return []string{"we", "are"}, true
	case "they're":
		return []string{"they", "are"}, true
	case "i've":
		return []string{"i", "have"}, true
	case "you've":
		return []string{"you", "have"}, true
	case "we've":
		return []string{"we", "have"}, true
	case "they've":
		return []string{"they", "have"}, true
	case "i'll":
		return []string{"i", "will"}, true
	case "you'll":
		return []string{"you", "will"}, true
	case "we'll":
		return []string{"we", "will"}, true
	case "they'll":
		return []string{"they", "will"}, true
	case "i'd":
		return []string{"i", "would"}, true
	case "you'd":
		return []string{"you", "would"}, true
	case "don't":
		return []string{"do", "not"}, true
	case "can't", "cannot":
		return []string{"can", "not"}, true
	case "won't":
		return []string{"will", "not"}, true
	case "isn't":
		return []string{"is", "not"}, true
	case "aren't":
		return []string{"are", "not"}, true
	case "wasn't":
		return []string{"was", "not"}, true
	case "weren't":
		return []string{"were", "not"}, true
	case "hasn't":
		return []string{"has", "not"}, true
	case "haven't":
		return []string{"have", "not"}, true
	case "hadn't":
		return []string{"had", "not"}, true
	case "doesn't":
		return []string{"does", "not"}, true
	case "didn't":
		return []string{"did", "not"}, true
	case "couldn't":
		return []string{"could", "not"}, true
	case "shouldn't":
		return []string{"should", "not"}, true
	case "wouldn't":
		return []string{"would", "not"}, true
	case "let's":
		return []string{"let", "us"}, true
	default:
		return nil, false
	}
}

func greetingWrapper(tok string) bool {
	switch tok {
	case "hello", "hi", "hey", "yo", "greetings", "please",
		"assistant", "pasu", "there":
		return true
	default:
		return false
	}
}

func courtesyPhrases() [][]string {
	return [][]string{
		{"hello"},
		{"hi"},
		{"hey"},
		{"yo"},
		{"greetings"},
		{"good", "morning"},
		{"good", "afternoon"},
		{"good", "evening"},
		{"good", "night"},
		{"thanks"},
		{"thank", "you"},
		{"thank", "you", "very", "much"},
		{"thanks", "so", "much"},
		{"how", "are", "you"},
		{"how", "are", "you", "doing"},
		{"how", "is", "your", "day"},
		{"how", "is", "it", "going"},
		{"how", "do", "you", "do"},
		{"what", "is", "up"},
		{"nice", "to", "meet", "you"},
		{"pleased", "to", "meet", "you"},
		{"good", "to", "see", "you"},
		{"great", "to", "see", "you"},
		{"glad", "to", "meet", "you"},
		{"lovely", "to", "meet", "you"},
		{"happy", "to", "meet", "you"},
		{"just", "saying", "hi"},
		{"just", "saying", "hello"},
		{"can", "you", "hear", "me"},
		{"are", "you", "there"},
		{"test"},
		{"testing"},
		{"ping"},
	}
}

func peelGreetingTokens(tokens []string) []string {
	for {
		if courtesyMatch(tokens) {
			return nil
		}
		before := len(tokens)
		tokens = peelCourtesyEdges(tokens)
		tokens = peelGreetingWrappers(tokens)
		if len(tokens) == before || len(tokens) == 0 {
			return tokens
		}
	}
}

func peelGreetingWrappers(tokens []string) []string {
	for len(tokens) > 0 && greetingWrapper(tokens[0]) {
		tokens = dropFirstToken(tokens)
	}
	for len(tokens) > 0 && greetingWrapper(tokens[len(tokens)-1]) {
		tokens = dropLastToken(tokens)
	}
	return tokens
}

func peelCourtesyEdges(tokens []string) []string {
	if prefix := longestCourtesyPrefix(tokens); len(prefix) > 0 && len(prefix) < len(tokens) {
		tokens = tokens[len(prefix):]
	}
	if suffix := longestCourtesySuffix(tokens); len(suffix) > 0 && len(suffix) < len(tokens) {
		tokens = tokens[:len(tokens)-len(suffix)]
	}
	return tokens
}

func greetingOnlyTokens(tokens []string) bool {
	if len(tokens) == 0 {
		return true
	}
	if courtesyMatch(tokens) {
		return true
	}
	for _, left := range courtesyPhrases() {
		if !hasTokenPrefix(tokens, left) || len(left) == len(tokens) {
			continue
		}
		if courtesyMatch(tokens[len(left):]) {
			return true
		}
	}
	return false
}

func courtesyMatch(tokens []string) bool {
	for _, phrase := range courtesyPhrases() {
		if tokenEqual(tokens, phrase) {
			return true
		}
	}
	return false
}

func longestCourtesyPrefix(tokens []string) []string {
	var best []string
	for _, phrase := range courtesyPhrases() {
		if hasTokenPrefix(tokens, phrase) && len(phrase) > len(best) {
			best = phrase
		}
	}
	return best
}

func longestCourtesySuffix(tokens []string) []string {
	var best []string
	for _, phrase := range courtesyPhrases() {
		if hasTokenSuffix(tokens, phrase) && len(phrase) > len(best) {
			best = phrase
		}
	}
	return best
}

func hasTokenPrefix(tokens, prefix []string) bool {
	if len(tokens) < len(prefix) {
		return false
	}
	return tokenEqual(tokens[:len(prefix)], prefix)
}

func hasTokenSuffix(tokens, suffix []string) bool {
	if len(tokens) < len(suffix) {
		return false
	}
	return tokenEqual(tokens[len(tokens)-len(suffix):], suffix)
}

func tokenEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i, tok := range a {
		if tok != b[i] {
			return false
		}
	}
	return true
}

func dropFirstToken(tokens []string) []string {
	out := make([]string, 0, len(tokens))
	skip := true
	for _, tok := range tokens {
		if skip {
			skip = false
			continue
		}
		out = append(out, tok)
	}
	return out
}

func dropLastToken(tokens []string) []string {
	if len(tokens) == 0 {
		return tokens
	}
	return tokens[:len(tokens)-1]
}

// derivedKinds maps one objective to the bounded specialist stages used when
// a proposal has no explicit stage list. Keyword matches keep their existing
// order. An ordinary multi-word office objective that matches none of those
// keywords becomes a draft, so the same request always yields the same plan
// shape. Greetings and conversational filler stay unmatched.
func derivedKinds(objective string, pinned bool) []StageKind {
	keyword := planKinds(objective)
	kinds := slices.Clone(keyword)
	if pinned && !slices.Contains(kinds, DocumentSummary) {
		kinds = append([]StageKind{DocumentSummary}, kinds...)
	}
	if len(keyword) == 0 && ordinaryObjective(objective) && !slices.Contains(kinds, Draft) {
		kinds = append(kinds, Draft)
	}
	return kinds
}

func defaultStage(kind StageKind) (title, output string) {
	switch kind {
	case DocumentSummary:
		return "Summary", "assistant-summary.md"
	case SchedulingProposal:
		return "Scheduling proposal", "assistant-schedule.md"
	default:
		return "Draft", "assistant-draft.md"
	}
}

// validOutputName reports whether name is a safe artifact file name.
func validOutputName(name string) bool {
	if name == "" || len(name) > domain.PasuAssistantNameMaxChars {
		return false
	}
	return !strings.ContainsAny(name, "/\\\x00") &&
		!strings.ContainsFunc(name, unicode.IsControl)
}

// checkPin verifies one stage's pinned input: the pair belongs to one visible
// file version inside the plan's matter. A token also needs files:read.
func (s *Service) checkPin(ctx context.Context, p domain.Principal, matter *domain.ID, fileID, versionID *domain.ID) error {
	if fileID == nil && versionID == nil {
		return nil
	}
	if fileID == nil || versionID == nil {
		return domain.Invalid("input_file_id", "provide the input file and version together")
	}
	if matter == nil {
		return domain.Invalid("input_file_id", "a pinned input needs the plan's matter")
	}
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, fileRead) {
		return domain.Forbidden("missing Pasu assistant scope: " + fileRead)
	}
	f, err := s.Files.Get(ctx, p, *fileID)
	if err != nil {
		return err
	}
	if f.TrashedAt != nil || f.Library || f.MatterID == nil || *f.MatterID != *matter {
		return domain.NotFound("input file")
	}
	v, err := s.Files.Version(ctx, p, *fileID, *versionID)
	if err != nil {
		return err
	}
	if v.Quarantined {
		return domain.NotFound("input file")
	}
	return nil
}

// normalizeStages validates one proposed stage list and assigns fresh ids.
// Positions are 1..N; dependencies may only point at an earlier position, so
// the graph is acyclic by construction.
func (s *Service) normalizeStages(ctx context.Context, p domain.Principal, matter *domain.ID, drafts []StageDraft) ([]PlanStage, error) {
	if len(drafts) == 0 || len(drafts) > domain.PasuAssistantMaxStages {
		return nil, domain.Invalid("stages", "provide 1 to 6 stages")
	}
	out := make([]PlanStage, 0, len(drafts))
	for i, d := range drafts {
		position := i + 1
		if !validKind(d.Kind) {
			return nil, domain.Invalid("stages", "a stage kind is document_summary, scheduling_proposal or draft")
		}
		defTitle, defOutput := defaultStage(d.Kind)
		title, ok := clean(d.Title, domain.PasuAssistantTitleMaxChars)
		if !ok {
			return nil, domain.Invalid("stages", "a stage title is invalid")
		}
		if title == "" {
			title = defTitle
		}
		instructions, ok := clean(d.Instructions, domain.PasuAssistantTextMaxChars)
		if !ok {
			return nil, domain.Invalid("stages", "stage instructions are invalid")
		}
		output := strings.TrimSpace(d.OutputName)
		if output == "" {
			output = defOutput
		}
		if !validOutputName(output) {
			return nil, domain.Invalid("stages", "an output name is invalid")
		}
		requires := true
		if d.RequiresAssignment != nil {
			requires = *d.RequiresAssignment
		}
		st := PlanStage{
			Position: position, Kind: d.Kind, Title: title, Instructions: instructions,
			OutputName: output, InputFileID: d.InputFileID, InputVersionID: d.InputVersionID,
			ReviewRequired: d.ReviewRequired, RequiresAssignment: requires, DependsOn: []int{},
		}
		for _, dep := range d.DependsOn {
			if dep < domain.PasuTaskInitialVersion || dep >= position || slices.Contains(st.DependsOn, dep) {
				return nil, domain.Invalid("stages", "a dependency names an earlier stage position only, without duplicates")
			}
			st.DependsOn = append(st.DependsOn, dep)
		}
		slices.Sort(st.DependsOn)
		if err := s.checkPin(ctx, p, matter, st.InputFileID, st.InputVersionID); err != nil {
			return nil, err
		}
		id, err := domain.NewID()
		if err != nil {
			return nil, err
		}
		st.ID = id
		out = append(out, st)
	}
	return out, nil
}

// insertStages writes one normalized stage list and its dependency rows.
func (s *Service) insertStages(ctx context.Context, planID domain.ID, stages []PlanStage) error {
	for _, st := range stages {
		if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO pasu_assistant_plan_stages
			(id,plan_id,position,kind,title,instructions,output_name,input_file_id,input_version_id,review_required,requires_assignment)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			st.ID, planID, st.Position, string(st.Kind), st.Title, st.Instructions, st.OutputName,
			st.InputFileID, st.InputVersionID, flagInt(st.ReviewRequired), flagInt(st.RequiresAssignment)); err != nil {
			return err
		}
	}
	for _, st := range stages {
		for _, dep := range st.DependsOn {
			if _, err := s.q(ctx).ExecContext(ctx, `INSERT INTO pasu_assistant_stage_deps (stage_id,depends_on)
				VALUES ($1,$2)`, st.ID, stages[dep-1].ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// Propose turns one bounded office objective into a reviewable scoped plan.
// Staff edit the proposal and decide once; nothing here runs or effects.
func (s *Service) Propose(ctx context.Context, p domain.Principal, in ProposeInput) (Plan, error) {
	if err := authorize(p, planWrite); err != nil {
		return Plan{}, err
	}
	objective, ok := clean(in.Objective, domain.PasuAssistantTextMaxChars)
	if !ok || objective == "" {
		return Plan{}, domain.Invalid("objective", "enter an objective up to 4000 characters")
	}
	title, ok := clean(in.Title, domain.PasuAssistantTitleMaxChars)
	if !ok {
		return Plan{}, domain.Invalid("title", "enter a title up to 250 characters")
	}
	if title == "" {
		title = truncateRunes(objective, domain.PasuAssistantTitleMaxChars)
	}
	matter := in.MatterID
	if matter != nil {
		if err := s.allowMatter(ctx, p, matter); err != nil {
			return Plan{}, err
		}
		if s.RequireNewMatter == nil {
			return Plan{}, errors.New("pasu: new matter policy is unavailable")
		}
		if err := s.RequireNewMatter(ctx, *matter); err != nil {
			return Plan{}, err
		}
	}
	drafts := in.Stages
	pinned := in.InputFileID != nil || in.InputVersionID != nil
	if len(drafts) == 0 {
		kinds := derivedKinds(objective, pinned)
		if len(kinds) == 0 {
			return Plan{}, domain.Invalid("objective", "describe the work, pin an input file, or provide the stage list")
		}
		drafts = make([]StageDraft, 0, len(kinds))
		for _, kind := range kinds {
			d := StageDraft{Kind: kind}
			if pinned && kind == DocumentSummary {
				d.InputFileID, d.InputVersionID = in.InputFileID, in.InputVersionID
			}
			drafts = append(drafts, d)
		}
	} else if pinned {
		drafts = slices.Clone(drafts)
		assigned := false
		for i := range drafts {
			if drafts[i].Kind == DocumentSummary && drafts[i].InputFileID == nil && drafts[i].InputVersionID == nil {
				drafts[i].InputFileID, drafts[i].InputVersionID = in.InputFileID, in.InputVersionID
				assigned = true
			}
		}
		if !assigned {
			for i := range drafts {
				if drafts[i].InputFileID == nil && drafts[i].InputVersionID == nil {
					drafts[i].InputFileID, drafts[i].InputVersionID = in.InputFileID, in.InputVersionID
					break
				}
			}
		}
	}
	stages, err := s.normalizeStages(ctx, p, matter, drafts)
	if err != nil {
		return Plan{}, err
	}
	id, err := domain.NewID()
	if err != nil {
		return Plan{}, err
	}
	var out Plan
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		at := s.Now().UnixMicro()
		plan, err := scanPlan(s.q(ctx).QueryRowContext(ctx, `INSERT INTO pasu_assistant_plans
			(id,matter_id,created_by,created_at,updated_at,title,objective) VALUES ($1,$2,$3,$4,$4,$5,$6) RETURNING `+planColumns,
			id, matter, p.UserID, at, title, objective))
		if err != nil {
			return err
		}
		out = plan
		if err := s.insertStages(ctx, id, stages); err != nil {
			return err
		}
		return s.record(ctx, p, "pasu_assistant_plan", id, "created", "", "true")
	})
	if err != nil {
		return Plan{}, err
	}
	out.Stages = stages
	return out, nil
}

// Get reads one plan with its stages and, once started, its run progress.
func (s *Service) Get(ctx context.Context, p domain.Principal, raw domain.ID) (Plan, error) {
	if err := authorize(p, planRead); err != nil {
		return Plan{}, err
	}
	id, err := idFor("plan_id", raw)
	if err != nil {
		return Plan{}, domain.NotFound("plan")
	}
	plan, err := s.plan(ctx, id, false)
	if err != nil {
		return Plan{}, err
	}
	if err := s.allowMatter(ctx, p, plan.MatterID); err != nil {
		return Plan{}, err
	}
	stages, err := s.stagesOf(ctx, id)
	if err != nil {
		return Plan{}, err
	}
	plan.Stages = stages
	run, err := s.runForPlan(ctx, id)
	if err != nil {
		return Plan{}, err
	}
	plan.Run = run
	return plan, nil
}

// List pages plans newest first. Every staff caller sees firm plans; a plan
// with a matter stays behind that matter's visibility rule.
func (s *Service) List(ctx context.Context, p domain.Principal, rawCursor domain.ID, limit int) (pasutasks.Page[Plan], error) {
	if err := authorize(p, planRead); err != nil {
		return pasutasks.Page[Plan]{}, err
	}
	if limit < domain.APIPageSizeMin || limit > domain.APIPageSizeCeiling {
		return pasutasks.Page[Plan]{}, domain.Invalid("limit", "choose a limit from 1 to 10000")
	}
	cursor, err := idFor("cursor", rawCursor)
	if err != nil && rawCursor != "" {
		return pasutasks.Page[Plan]{}, err
	}
	rows, err := audit.QueryRows(ctx, s.q(ctx), scanPlan, `SELECT `+planColumns+` FROM pasu_assistant_plans
		WHERE ($1='' OR id<$1) ORDER BY id DESC LIMIT $2`, cursor, limit+1)
	if err != nil {
		return pasutasks.Page[Plan]{}, err
	}
	page := pasutasks.Page[Plan]{Data: []Plan{}, Page: pasutasks.PageInfo{Limit: limit}}
	if len(rows) > limit {
		rows = rows[:limit]
		next := rows[limit-1].ID
		page.Page.NextCursor = &next
	}
	matters := map[domain.ID]bool{}
	for _, plan := range rows {
		if plan.MatterID != nil && !matters[*plan.MatterID] {
			matters[*plan.MatterID] = s.allowMatter(ctx, p, plan.MatterID) == nil
		}
		if plan.MatterID != nil && !matters[*plan.MatterID] {
			continue
		}
		stages, err := s.stagesOf(ctx, plan.ID)
		if err != nil {
			return pasutasks.Page[Plan]{}, err
		}
		plan.Stages = stages
		run, err := s.runForPlan(ctx, plan.ID)
		if err != nil {
			return pasutasks.Page[Plan]{}, err
		}
		plan.Run = run
		page.Data = append(page.Data, plan)
	}
	return page, nil
}

// Edit replaces a proposed plan's stage list before its one decision. Editing
// needs the current version and never touches an accepted or rejected plan.
func (s *Service) Edit(ctx context.Context, p domain.Principal, raw domain.ID, in EditInput) (Plan, error) {
	if err := authorize(p, planWrite); err != nil {
		return Plan{}, err
	}
	id, err := idFor("plan_id", raw)
	if err != nil {
		return Plan{}, domain.NotFound("plan")
	}
	if in.Version < domain.PasuTaskInitialVersion {
		return Plan{}, domain.Invalid("version", "provide the plan's current version")
	}
	var out Plan
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		plan, err := s.plan(ctx, id, true)
		if err != nil {
			return err
		}
		if err := s.allowMatter(ctx, p, plan.MatterID); err != nil {
			return err
		}
		if plan.State != "proposed" {
			return domain.Conflict("a decided plan cannot be edited")
		}
		if plan.Version != in.Version {
			return domain.Conflict("plan changed; read the current version and retry")
		}
		// Revalidate pins against the plan's own matter.
		stages, err := s.normalizeStages(ctx, p, plan.MatterID, in.Stages)
		if err != nil {
			return err
		}
		title := plan.Title
		if t, ok := clean(in.Title, domain.PasuAssistantTitleMaxChars); ok && t != "" {
			title = t
		}
		objective := plan.Objective
		if o, ok := clean(in.Objective, domain.PasuAssistantTextMaxChars); ok && o != "" {
			objective = o
		}
		if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_plans
			SET title=$1,objective=$2,updated_at=$3,version=version+1 WHERE id=$4`,
			title, objective, s.Now().UnixMicro(), id); err != nil {
			return err
		}
		if _, err := s.q(ctx).ExecContext(ctx, `DELETE FROM pasu_assistant_stage_deps WHERE stage_id IN
			(SELECT id FROM pasu_assistant_plan_stages WHERE plan_id=$1)`, id); err != nil {
			return err
		}
		if _, err := s.q(ctx).ExecContext(ctx, `DELETE FROM pasu_assistant_plan_stages WHERE plan_id=$1`, id); err != nil {
			return err
		}
		if err := s.insertStages(ctx, id, stages); err != nil {
			return err
		}
		if err := s.record(ctx, p, "pasu_assistant_plan", id, "edited", "", "true"); err != nil {
			return err
		}
		out, err = s.plan(ctx, id, false)
		if err != nil {
			return err
		}
		return s.stages(ctx, &out)
	})
	if err != nil {
		return Plan{}, err
	}
	return out, nil
}

func (s *Service) stages(ctx context.Context, p *Plan) error {
	stages, err := s.stagesOf(ctx, p.ID)
	if err != nil {
		return err
	}
	p.Stages = stages
	return nil
}

// Decide takes the plan's one decision. Accept creates exactly one canonical
// Pasu task per stage that requires assignment, in position order, inside the
// same transaction; reject closes the proposal. A decided plan is final.
func (s *Service) Decide(ctx context.Context, p domain.Principal, raw domain.ID, in DecisionInput) (Plan, error) {
	if err := authorize(p, planWrite); err != nil {
		return Plan{}, err
	}
	id, err := idFor("plan_id", raw)
	if err != nil {
		return Plan{}, domain.NotFound("plan")
	}
	if in.Version < domain.PasuTaskInitialVersion {
		return Plan{}, domain.Invalid("version", "provide the plan's current version")
	}
	if in.Decision != "accept" && in.Decision != "reject" {
		return Plan{}, domain.Invalid("decision", "choose accept or reject")
	}
	var out Plan
	err = audit.WithTx(ctx, s.Pool, func(ctx context.Context) error {
		if in.Decision == "accept" {
			if err := s.requireBots(ctx); err != nil {
				return err
			}
		}
		plan, err := s.plan(ctx, id, true)
		if err != nil {
			return err
		}
		if err := s.allowMatter(ctx, p, plan.MatterID); err != nil {
			return err
		}
		if plan.State != "proposed" {
			return domain.Conflict("this plan was already decided")
		}
		if plan.Version != in.Version {
			return domain.Conflict("plan changed; read the current version and retry")
		}
		stages, err := s.stagesOf(ctx, id)
		if err != nil {
			return err
		}
		for i := range stages {
			st := &stages[i]
			if in.Decision == "accept" && st.RequiresAssignment {
				description := st.Instructions
				if description == "" {
					description = "Bounded assistant stage: " + string(st.Kind)
				}
				task, err := s.Tasks.Create(ctx, p, pasutasks.Draft{MatterID: plan.MatterID, Title: st.Title, Description: description})
				if err != nil {
					return err
				}
				st.TaskID = &task.ID
				if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_plan_stages SET task_id=$1 WHERE id=$2`,
					task.ID, st.ID); err != nil {
					return err
				}
			}
		}
		state := "rejected"
		if in.Decision == "accept" {
			state = "accepted"
		}
		if _, err := s.q(ctx).ExecContext(ctx, `UPDATE pasu_assistant_plans
			SET state=$1,decided_by=$2,decided_at=$3,updated_at=$3,version=version+1 WHERE id=$4`,
			state, p.UserID, s.Now().UnixMicro(), id); err != nil {
			return err
		}
		if err := s.record(ctx, p, "pasu_assistant_plan", id, "state", "proposed", state); err != nil {
			return err
		}
		out, err = s.plan(ctx, id, false)
		if err != nil {
			return err
		}
		out.Stages = stages
		return nil
	})
	if err != nil {
		return Plan{}, err
	}
	return out, nil
}

// CanReplayPlan authorizes a stored write receipt's replay against the
// plan's current access using the original write operation's scope.
func (s *Service) CanReplayPlan(ctx context.Context, p domain.Principal, raw domain.ID) error {
	if err := authorize(p, planWrite); err != nil {
		return err
	}
	id, err := idFor("plan_id", raw)
	if err != nil {
		return domain.NotFound("plan")
	}
	plan, err := s.plan(ctx, id, false)
	if err != nil {
		return err
	}
	return s.allowMatter(ctx, p, plan.MatterID)
}
