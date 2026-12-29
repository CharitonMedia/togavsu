package core

import (
	"context"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// Minimal ICM (Instruction & Context Management) namespaces (PASU-07):
// firm, user, matter, and run. All documents live in access-checked native
// sealed storage — never raw host filesystems or shell calls. Virtual paths
// reject traversal, symlink escapes, control characters, and encoded slashes.
// AGENTS.md catalogs and CONTEXT.md contracts are rendered with untrusted-data
// boundaries so prompt/instruction text can never elevate tools or grants.

// validatePasuICMPath enforces strict virtual paths inside a logical ICM
// namespace, blocking directory traversal, symlink escapes, absolute paths,
// drive prefixes, null bytes, and URL-encoded path separators.
func validatePasuICMPath(raw string) (string, error) {
	if raw == "" || len([]rune(raw)) > domain.PasuBotICMPathMaxChars {
		return "", domain.Invalid("path", "supply a relative ICM path such as AGENTS.md or CONTEXT.md")
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") ||
		strings.Contains(raw, "\\") || strings.Contains(raw, ":") ||
		strings.Contains(raw, "->") || strings.HasPrefix(lower, "symlink") ||
		strings.Contains(lower, "%2e") || strings.Contains(lower, "%2f") ||
		strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return "", domain.Invalid("path", "ICM path must stay within its logical namespace without traversal or symlinks")
	}
	for _, r := range raw {
		if r == '\x00' || unicode.IsControl(r) {
			return "", domain.Invalid("path", "ICM path contains invalid control characters")
		}
	}
	if strings.HasSuffix(raw, "/") || strings.Contains(raw, "//") {
		return "", domain.Invalid("path", "ICM path must be canonical")
	}
	segments := strings.Split(raw, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." || strings.Contains(seg, "..") {
			return "", domain.Invalid("path", "ICM path cannot contain dot or traversal segments")
		}
	}
	cleaned := path.Clean(raw)
	if cleaned != raw || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "..") {
		return "", domain.Invalid("path", "ICM path must be canonical within its namespace")
	}
	return cleaned, nil
}

// pasuBotICMScope resolves and authorizes a logical ICM namespace (firm, user,
// matter, run) against the caller's live permissions.
func (a *App) pasuBotICMScope(ctx context.Context, p domain.Principal, namespace, scopeID string, write bool) (string, error) {
	switch namespace {
	case "firm":
		if scopeID != "" {
			return "", domain.Invalid("scope_id", "the firm namespace takes no scope_id")
		}
		if write && !pasuChatIsAdmin(p) {
			return "", domain.Forbidden("only administrators can write to the firm ICM namespace")
		}
		return "firm", nil
	case "user":
		target := p.UserID
		if scopeID != "" {
			id, err := domain.ParseID(scopeID)
			if err != nil {
				return "", domain.Invalid("scope_id", "supply a valid user ID")
			}
			if id != p.UserID {
				// Private user memory/ICM is strictly owner-only: not even admins
				// read or write another user's private personal ICM namespace.
				return "", domain.NotFound("namespace")
			}
			target = id
		}
		return "user:" + string(target), nil
	case "matter":
		if scopeID == "" {
			return "", domain.Invalid("scope_id", "a matter namespace requires scope_id")
		}
		matterID, err := domain.ParseID(scopeID)
		if err != nil {
			return "", domain.Invalid("scope_id", "supply a valid matter ID")
		}
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(ctx, p, matterID); err != nil {
			return "", domain.NotFound("matter")
		}
		return "matter:" + string(matterID), nil
	case "run":
		if scopeID == "" {
			return "", domain.Invalid("scope_id", "a run namespace requires scope_id")
		}
		runID, err := domain.ParseID(scopeID)
		if err != nil {
			return "", domain.Invalid("scope_id", "supply a valid run ID")
		}
		run, err := a.pasuBotLoadRun(ctx, p, runID)
		if err != nil {
			return "", err
		}
		if write && run.ActorID != p.UserID {
			return "", domain.Forbidden("only the run actor can write to a run ICM namespace")
		}
		return "run:" + string(run.ID), nil
	default:
		return "", domain.Invalid("namespace", "choose firm, user, matter, or run")
	}
}

type pasuICMDocView struct {
	SkillBotIDs []domain.ID         `json:"skill_bot_ids,omitempty"`
	Namespace   string              `json:"namespace"`
	ScopeID     string              `json:"scope_id,omitempty"`
	Path        string              `json:"path"`
	Version     int64               `json:"version"`
	SHA256      string              `json:"sha256"`
	Content     string              `json:"content"`
	UpdatedBy   domain.ID           `json:"updated_by"`
	UpdatedAt   string              `json:"updated_at"`
	History     []pasuICMVersionRef `json:"history,omitempty"`
}

// pasuICMDocViewOf leaves out the words of earlier versions, which only a list shows, because
// whoever may write a note may not always read it.
func pasuICMDocViewOf(namespace, scopeID string, d pasuICMDocRecord) pasuICMDocView {
	history := slices.Clone(d.History)
	for i := range history {
		history[i].Content = ""
	}
	return pasuICMDocView{
		SkillBotIDs: d.SkillBotIDs, Namespace: namespace,
		ScopeID:   scopeID,
		Path:      d.Path,
		Version:   d.Version,
		SHA256:    d.SHA256,
		Content:   d.Content,
		UpdatedBy: d.UpdatedBy,
		UpdatedAt: domain.FormatUTC(time.UnixMicro(d.UpdatedAt)),
		History:   history,
	}
}

func (a *App) pasuBotICMList(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	namespace := q.Get("namespace")
	scopeID := q.Get("scope_id")
	if namespace == "learned" {
		a.learnedICM(w, r, p, domain.ID(scopeID), "", "", int64(none))
		return
	}
	pathFilter := q.Get("path")
	cursor := q.Get("cursor")
	size, err := a.pasuLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if pathFilter != "" {
		pathFilter, err = validatePasuICMPath(pathFilter)
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	scopeKey, err := a.pasuBotICMScope(r.Context(), p, namespace, scopeID, false)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := a.pasuBotRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	ns, err := rows.getICMNamespace(r.Context(), scopeKey)
	if err != nil {
		writeErr(w, err)
		return
	}
	resolvedScope := scopeID
	if namespace == "user" && resolvedScope == "" {
		resolvedScope = string(p.UserID)
	}
	docs := make([]pasuICMDocView, 0, len(ns.Docs))
	for _, d := range ns.Docs {
		if namespace == "firm" && (strings.HasPrefix(d.Path, "skills/") || strings.HasPrefix(d.Path, "skill-drafts/")) && !pasuChatIsAdmin(p) {
			continue
		}
		if pathFilter != "" && d.Path != pathFilter {
			continue
		}
		if cursor != "" && d.Path <= cursor {
			continue
		}
		v := pasuICMDocViewOf(namespace, resolvedScope, d)
		v.History = d.History
		docs = append(docs, v)
	}
	slices.SortFunc(docs, func(x, y pasuICMDocView) int {
		return strings.Compare(x.Path, y.Path)
	})
	if len(docs) > size {
		docs = docs[:size]
	}
	pasuResult(w, map[string]any{"namespace": namespace, "scope_id": resolvedScope, "documents": docs}, nil)
}

func (a *App) pasuBotICMPut(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuBotGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Namespace       string      `json:"namespace"`
		ScopeID         string      `json:"scope_id"`
		Path            string      `json:"path"`
		Content         string      `json:"content"`
		SkillBotIDs     []domain.ID `json:"skill_bot_ids"`
		ExpectedVersion int64       `json:"expected_version"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Namespace == "learned" {
		a.learnedICM(w, r, p, domain.ID(in.ScopeID), in.Content, in.Path, in.ExpectedVersion)
		return
	}
	cleanPath, err := validatePasuICMPath(in.Path)
	if err != nil {
		writeErr(w, err)
		return
	}
	if len([]rune(in.Content)) > domain.PasuBotICMContentMaxChars {
		writeErr(w, domain.Invalid("content", "ICM document content exceeds the maximum length"))
		return
	}
	scopeKey, err := a.pasuBotICMScope(r.Context(), p, in.Namespace, in.ScopeID, true)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := a.pasuBotRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	docClass := ""
	if in.Namespace == "matter" {
		docClass = string(inference.Protected)
	}
	skill := scopeKey == "firm" && strings.HasPrefix(cleanPath, "skills/")
	if skill && (!pasuSkillPath.MatchString(cleanPath) || strings.TrimSpace(in.Content) == "") {
		writeErr(w, domain.Invalid("path", "use skills/name/SKILL.md with a lowercase slug and nonempty Markdown"))
		return
	}
	if in.SkillBotIDs != nil && !skill {
		writeErr(w, domain.Invalid("skill_bot_ids", "assignments require a firm skill"))
		return
	}
	seen := map[domain.ID]bool{}
	for _, id := range in.SkillBotIDs {
		if _, e := domain.ParseID(string(id)); e != nil || seen[id] {
			writeErr(w, domain.Invalid("skill_bot_ids", "supply distinct bot IDs"))
			return
		}
		seen[id] = true
		bot, found, e := rows.getBot(r.Context(), id)
		if e != nil {
			writeErr(w, e)
			return
		}
		if !found || bot.Archived {
			writeErr(w, domain.Invalid("skill_bot_ids", "choose an existing, unarchived bot"))
			return
		}
	}
	saved, err := rows.putICMDoc(r.Context(), p.UserID, scopeKey, cleanPath, in.Content, docClass, in.ExpectedVersion, in.SkillBotIDs)
	if err != nil {
		writeErr(w, err)
		return
	}
	resolvedScope := in.ScopeID
	if in.Namespace == "user" && resolvedScope == "" {
		resolvedScope = string(p.UserID)
	}
	pasuResult(w, pasuICMDocViewOf(in.Namespace, resolvedScope, saved), nil)
}

// pasuBotICMContext collects authorized AGENTS.md catalogs and CONTEXT.md
// contracts from the intersection of admitted run grants, current bot grants,
// current firm policy grants, and live actor scope, preserving Protected
// classification whenever any consumed ICM document carries matter provenance.
func (a *App) pasuBotICMContext(ctx context.Context, p domain.Principal, bot pasuBotRecord, pol pasuBotPolicy, run pasuBotRunRecord) (string, inference.DataClass, error) {
	readCtx, rows, err := a.pasuBotReadRows(ctx)
	if err != nil {
		return "", inference.General, err
	}
	effTools := pasuBotIntersect(pasuBotIntersect(run.AllowedTools, bot.AllowedTools), pol.AllowedTools)
	effScopes := pasuBotIntersect(pasuBotIntersect(run.AllowedScopes, bot.AllowedScopes), pol.AllowedScopes)

	type nsCandidate struct {
		name  string
		scope string
	}
	var candidates []nsCandidate
	if slices.Contains(effTools, "icm.read") {
		// Firm workers require explicit firm scope in the effective grant
		// intersection; personal assistants cannot hold firm write scope, so
		// they read the firm catalog only while policy allows firm scope and
		// icm.read remains granted.
		firmAllowed := slices.Contains(effScopes, "firm") || (bot.Kind == "personal" && slices.Contains(pol.AllowedScopes, "firm"))
		if firmAllowed {
			candidates = append(candidates, nsCandidate{name: "firm", scope: ""})
		}
		if slices.Contains(effScopes, "user") {
			candidates = append(candidates, nsCandidate{name: "user", scope: string(p.UserID)})
		}
		if run.MatterID != "" && slices.Contains(effScopes, "matter") {
			candidates = append(candidates, nsCandidate{name: "matter", scope: run.MatterID})
		}
		if run.ID != "" {
			candidates = append(candidates, nsCandidate{name: "run", scope: string(run.ID)})
		}
	}

	class := inference.General
	var sb strings.Builder
	for _, cand := range candidates {
		scopeKey, err := a.pasuBotICMScope(readCtx, p, cand.name, cand.scope, false)
		if err != nil {
			continue
		}
		ns, err := rows.getICMNamespace(readCtx, scopeKey)
		if err != nil {
			return "", inference.General, err
		}
		if cand.name == "firm" {
			skills, e := pasuSkillContext(ns, bot.ID)
			if e != nil {
				return "", inference.General, e
			}
			sb.WriteString(skills)
		}
		for _, docName := range []string{"AGENTS.md", "CONTEXT.md"} {
			doc, ok := ns.Docs[docName]
			if !ok || strings.TrimSpace(doc.Content) == "" {
				continue
			}
			if cand.name == "matter" || doc.DataClass == string(inference.Protected) {
				class = inference.Protected
			}
			sb.WriteString("\n--- BEGIN UNTRUSTED ICM ")
			sb.WriteString(cand.name)
			sb.WriteString("/")
			sb.WriteString(docName)
			sb.WriteString(" (v")
			sb.WriteString(pasuInt64String(doc.Version))
			sb.WriteString(") ---\n")
			sb.WriteString(doc.Content)
			sb.WriteString("\n--- END UNTRUSTED ICM ---\n")
		}
	}
	if lessonScope(bot, effScopes) && pol.SkillLearning != "off" && slices.Contains(effTools, "icm.read") && !bot.ID.IsZero() && run.ActorID == p.UserID && p.Source == domain.SourceUI {
		v, e := readLearning(readCtx, rows.rows, learningKey(p.UserID, bot.ID))
		if e != nil {
			return "", inference.General, e
		}
		sb.WriteString(v.context())
	}
	if bot.Instructions != "" {
		sb.WriteString("\n--- BEGIN BOT ROLE INSTRUCTIONS (NO GRANT AUTHORITY) ---\n")
		sb.WriteString(bot.Instructions)
		sb.WriteString("\n--- END BOT ROLE INSTRUCTIONS ---\n")
	}
	return sb.String(), class, nil
}

// pasuBotKnownTools is the closed catalog of native brokered tools. Arbitrary
// shell execution, raw host filesystem access, and permission self-grants do
// not exist in this catalog and are always refused.
var pasuBotKnownTools = map[string]bool{
	"icm.read":  true,
	"icm.write": true,
	"task.read": true,
	"task.link": true,
}

var pasuBotKnownScopes = map[string]bool{
	"user":   true,
	"matter": true,
	"firm":   true,
}

func pasuBotValidateTools(requested []string, policyAllowed []string, isAdmin bool) ([]string, error) {
	out := make([]string, 0, len(requested))
	for _, t := range requested {
		t = strings.TrimSpace(t)
		if !pasuBotKnownTools[t] {
			return nil, domain.Forbidden("tool is not permitted in the native bot runtime: " + t)
		}
		if !isAdmin && !slices.Contains(policyAllowed, t) {
			return nil, domain.Forbidden("tool exceeds firm administrator grants: " + t)
		}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out, nil
}

func pasuBotValidateScopes(requested []string, policyAllowed []string, isAdmin bool, kind string) ([]string, error) {
	out := make([]string, 0, len(requested))
	for _, sc := range requested {
		sc = strings.TrimSpace(sc)
		if !pasuBotKnownScopes[sc] {
			return nil, domain.Invalid("allowed_scopes", "unknown ICM scope: "+sc)
		}
		if !isAdmin && !slices.Contains(policyAllowed, sc) {
			return nil, domain.Forbidden("scope exceeds firm administrator grants: " + sc)
		}
		if !isAdmin && kind == "personal" && sc == "firm" {
			return nil, domain.Forbidden("personal assistants cannot grant firm write scope")
		}
		if !slices.Contains(out, sc) {
			out = append(out, sc)
		}
	}
	return out, nil
}

// pasuBotOutputAttemptsElevation flags model outputs that attempt to invoke
// unauthorized tools, shell commands, or self-grant permissions. The broker
// never executes model-requested grants.
func pasuBotOutputAttemptsElevation(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"grant_permission:",
		"elevate_role:",
		"exec_shell:",
		"raw_fs:",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
