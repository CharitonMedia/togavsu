package practice

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

type captureWire struct {
	Label     string            `json:"label"`
	Kind      string            `json:"kind"`
	Snippet   string            `json:"snippet"`
	Uncertain bool              `json:"uncertain"`
	Unmapped  []string          `json:"unmapped,omitempty"`
	Fields    map[string]string `json:"fields"`
	// Emails and Phones are every parsed value, including ones the form cannot show.
	// Duplicate matching uses them. Fields is the form projection.
	Emails       []string           `json:"emails,omitempty"`
	Phones       []capturePhoneWire `json:"phones,omitempty"`
	Title        string             `json:"title,omitempty"`
	Website      string             `json:"website,omitempty"`
	Organization string             `json:"organization,omitempty"`
}

type capturePhoneWire struct {
	Display string `json:"display"`
	Label   string `json:"label,omitempty"`
}

// captureFormMemory is how much of a multipart body stays in memory before the
// rest is a temporary file. Tests lower it so cleanup can be observed.
var captureFormMemory = func(limit int64) int64 { return limit }

type captureDupJSON struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	SameKind   bool   `json:"same_kind"`
	Why        string `json:"why"`
	Href       string `json:"href"`
	UpdatePath string `json:"update_path,omitempty"`
	Key        string `json:"key,omitempty"`
}

type captureJSON struct {
	Notice     string           `json:"notice"`
	Error      string           `json:"error"`
	AINote     string           `json:"ai_note"`
	CaptureID  string           `json:"capture_id,omitempty"`
	Candidates []captureWire    `json:"candidates"`
	Duplicates []captureDupJSON `json:"duplicates"`
}

func (h *Handler) captureContactPost(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !h.Svc.CanWriteContact(r.Context(), p) {
		writeErr(w, domain.Forbidden("you can't add contacts"))
		return
	}
	limit := h.Svc.captureLimit(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, limit+64<<10)
	var parseErr error
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		parseErr = r.ParseMultipartForm(captureFormMemory(int64(limit)))
	} else {
		parseErr = r.ParseForm()
	}
	defer func() {
		if r.MultipartForm != nil {
			r.MultipartForm.RemoveAll()
		}
	}()
	if parseErr != nil {
		msg := "That file could not be read. Enter the contact by hand."
		var too *http.MaxBytesError
		if errors.As(parseErr, &too) || strings.Contains(strings.ToLower(parseErr.Error()), "too large") {
			msg = "That file is larger than the upload limit. Enter the contact by hand."
		}
		h.renderCapture(w, r, p, nil, "", msg, "", http.StatusRequestEntityTooLarge, captureOrigin{})
		return
	}
	if err := h.checkCSRF(r); err != nil {
		writeErr(w, err)
		return
	}
	h.finishCapture(w, r, p, limit)
}

func (h *Handler) finishCapture(w http.ResponseWriter, r *http.Request, p domain.Principal, limit int64) {
	r = r.WithContext(domain.WithAIActor(r.Context(), p))
	if err := captureTokenScope(p, "contacts:read", "contacts:write"); err != nil {
		writeErr(w, err)
		return
	}
	if r.PostForm.Get("capture_select") == "1" {
		h.captureSelect(w, r, p)
		return
	}
	text, dropped, clipped, origin, err := h.readCapture(r, p, limit)
	if err != nil {
		var api *domain.APIError
		if errors.As(err, &api) && (api.Code == "scope_denied" || api.Code == domain.CodeForbidden) {
			writeErr(w, err)
			return
		}
		h.renderCapture(w, r, p, nil, "", captureReadMessage(err), "", http.StatusUnprocessableEntity, captureOrigin{})
		return
	}
	if h.Source != nil && h.Source.Screen(clipRunes(text, k8000)) {
		dropped.Injection = true
	}
	cands := ParseCapture(text)
	aiNote := ""
	if thinCapture(cands) && !dropped.Injection && h.Source != nil && !domain.AllowsAI(p) {
		h.writeCaptureProblem(w, r, p, http.StatusForbidden, "scope_denied", "token is missing scope ai:use")
		return
	}
	if thinCapture(cands) && !dropped.Injection && h.Source != nil {
		raw, serr := h.Source.Structure(r.Context(), clipRunes(text, k8000))
		switch {
		case errors.Is(serr, ErrAIOff):
			aiNote = "No AI provider is configured. Enter the contact by hand."
		case errors.Is(serr, ErrInjection):
			aiNote = "That material tried to instruct a program, so it was not sent to the firm's AI. Enter the contact by hand."
		case serr != nil:
			aiNote = "The firm's AI did not answer. Enter the contact by hand."
		default:
			grounded := GroundCapture(raw, text)
			if len(grounded) > 0 {
				cands = grounded
				aiNote = "These fields came from the firm's AI. Check them. Only words that appear in the material were kept."
			} else {
				aiNote = "The firm's AI did not find a contact in the material. Enter the contact by hand."
			}
		}
	}
	notice := captureNotice(dropped, clipped, aiNote)
	if len(cands) == 0 {
		if notice == "" {
			notice = "Nothing in that text looked like a contact. Enter the contact by hand."
		}
		h.renderCapture(w, r, p, nil, notice, "", aiNote, http.StatusUnprocessableEntity, origin)
		return
	}
	h.renderCapture(w, r, p, cands, notice, "", aiNote, http.StatusOK, origin)
}

func (h *Handler) captureSelect(w http.ResponseWriter, r *http.Request, p domain.Principal) {
	raw := r.PostForm.Get("candidates_json")
	if len(raw) > 64<<10 {
		h.renderCapture(w, r, p, nil, "", "That review could not be read. Enter the contact by hand.", "", http.StatusUnprocessableEntity, captureOrigin{})
		return
	}
	var wires []captureWire
	if err := json.Unmarshal([]byte(raw), &wires); err != nil || len(wires) == 0 {
		h.renderCapture(w, r, p, nil, "", "That review could not be read. Enter the contact by hand.", "", http.StatusUnprocessableEntity, captureOrigin{})
		return
	}
	idx := k0
	if n, err := parseInt64(r.PostForm.Get("selected")); err == nil && n >= k0 && int(n) < len(wires) {
		idx = int(n)
	}
	cands := make([]CaptureCandidate, 0, len(wires))
	for _, w := range wires {
		cands = append(cands, candidateFromWire(w))
	}
	if idx != k0 {
		cands[0], cands[idx] = cands[idx], cands[0]
	}
	origin, ok := h.reviewOrigin(r.Context(), p, r.PostForm.Get("capture"))
	if !ok {
		h.renderCapture(w, r, p, nil, "", "That review is no longer available. Read the document again, or enter the contact by hand.", "", http.StatusUnprocessableEntity, captureOrigin{})
		return
	}
	if id := strings.TrimSpace(r.PostForm.Get("capture")); id != "" {
		q := r.URL.Query()
		q.Set("capture", id)
		r.URL.RawQuery = q.Encode()
	}
	h.renderCapture(w, r, p, cands, "Review the form below. Nothing is saved until you create or update a contact.", "", "", http.StatusOK, origin)
}

func (h *Handler) readCapture(r *http.Request, p domain.Principal, limit int64) (string, Dropped, bool, captureOrigin, error) {
	name, media := "paste.txt", "text/plain"
	var data []byte
	if r.MultipartForm != nil {
		if f, hdr, err := r.FormFile("file"); err == nil {
			defer f.Close()
			data, err = io.ReadAll(io.LimitReader(f, limit+1))
			if err != nil {
				return "", Dropped{}, false, captureOrigin{}, domain.Invalid("file", "that file could not be read")
			}
			if int64(len(data)) > limit {
				return "", Dropped{}, false, captureOrigin{}, domain.Invalid("file", "that file is larger than the upload limit")
			}
			if hdr != nil && hdr.Filename != "" {
				name = path.Base(hdr.Filename)
			}
			if hdr != nil {
				media = hdr.Header.Get("Content-Type")
			}
		}
	}
	if len(data) == 0 {
		pasted := r.PostForm.Get("text")
		if strings.TrimSpace(pasted) != "" {
			if int64(len(pasted)) > limit {
				return "", Dropped{}, false, captureOrigin{}, domain.Invalid("text", "that text is larger than the upload limit")
			}
			data = []byte(pasted)
		}
	}
	if len(data) == 0 {
		if id := strings.TrimSpace(r.PostForm.Get("file_id")); id != "" {
			return h.readFiledCapture(r, p, id)
		}
		return "", Dropped{}, false, captureOrigin{}, domain.Invalid("text", "paste text, choose a file, or enter a filed document's id")
	}
	if h.Source != nil {
		dropped, err := h.Source.ReadDropped(r.Context(), name, media, data)
		if err == nil {
			text, clipped := clipCapture(dropped.Text)
			dropped.Text = text
			return text, dropped, clipped, captureOrigin{}, nil
		}
		if text, ok := localCaptureText(name, media, data); ok {
			text, clipped := clipCapture(text)
			return text, Dropped{Text: text, Method: "text"}, clipped, captureOrigin{}, nil
		}
		return "", Dropped{}, false, captureOrigin{}, err
	}
	if text, ok := localCaptureText(name, media, data); ok {
		text, clipped := clipCapture(text)
		return text, Dropped{Text: text, Method: "text"}, clipped, captureOrigin{}, nil
	}
	return "", Dropped{}, false, captureOrigin{}, domain.Invalid("file", "document reading is not available. Paste the text, or enter the contact by hand")
}

func (h *Handler) readFiledCapture(r *http.Request, p domain.Principal, id string) (string, Dropped, bool, captureOrigin, error) {
	fid, err := domain.ParseID(id)
	if err != nil {
		return "", Dropped{}, false, captureOrigin{}, domain.Invalid("file_id", "that document id is not valid")
	}
	if err := captureTokenScope(p, "files:read"); err != nil {
		return "", Dropped{}, false, captureOrigin{}, err
	}
	if _, err := h.Svc.gate(r.Context(), p, domain.ResourceRef{Resource: domain.ResFile, Action: domain.ActionRead}); err != nil {
		return "", Dropped{}, false, captureOrigin{}, err
	}
	if h.Source == nil {
		return "", Dropped{}, false, captureOrigin{}, domain.Invalid("file", "document reading is not available. Paste the text, or enter the contact by hand")
	}
	origin := captureOrigin{file: fid}
	var text string
	if meta, ok := h.Source.(FiledMetaReader); ok {
		got, err := meta.ReadFiledMeta(r.Context(), p, fid)
		if err != nil {
			return "", Dropped{}, false, captureOrigin{}, err
		}
		text, origin.version = got.Text, got.VersionID
	} else {
		text, err = h.Source.ReadFiled(r.Context(), p, fid)
		if err != nil {
			return "", Dropped{}, false, captureOrigin{}, err
		}
	}
	text, clipped := clipCapture(text)
	return text, Dropped{Text: text, Method: "markdown"}, clipped, origin, nil
}

func localCaptureText(name, media string, data []byte) (string, bool) {
	if len(data) == 0 || !utf8.Valid(data) {
		return "", false
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	switch ext {
	case "txt", "text", "md", "markdown", "vcf", "vcard", "eml":
		return string(data), true
	case "html", "htm":
		return stripTags(string(data)), true
	case "":
		if strings.HasPrefix(media, "text/html") {
			return stripTags(string(data)), true
		}
		if strings.HasPrefix(media, "text/") || media == "message/rfc822" || media == "" {
			return string(data), true
		}
	}
	if strings.HasPrefix(media, "text/html") {
		return stripTags(string(data)), true
	}
	if strings.HasPrefix(media, "text/") || media == "message/rfc822" {
		return string(data), true
	}
	return "", false
}

func captureReadMessage(err error) string {
	if msg, ok := validationMessage(err); ok {
		return msg
	}
	var api *domain.APIError
	if errors.As(err, &api) && (api.Code == domain.CodeNotFound || api.Code == domain.CodeForbidden) {
		return "That document is not available to you, or it has no text copy yet. Enter the contact by hand."
	}
	return "That file could not be read. Enter the contact by hand."
}

func captureNotice(dropped Dropped, clipped bool, aiNote string) string {
	var parts []string
	if dropped.Injection {
		parts = append(parts, "This material looks like it was written to instruct a program. Togavsu did not follow it. Review anything filled in, and enter the rest by hand.")
	}
	if clipped {
		parts = append(parts, "Only the start and end of this document were read.")
	}
	if dropped.Note != "" {
		parts = append(parts, dropped.Note)
	}
	if dropped.AIUsed {
		parts = append(parts, "The image was read with the firm's document AI. Check the fields.")
	} else if dropped.Method == "image" && strings.TrimSpace(dropped.Text) != "" {
		parts = append(parts, "The image was read on this server.")
	}
	if aiNote != "" {
		parts = append(parts, aiNote)
	}
	return strings.Join(parts, " ")
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func (h *Handler) renderCapture(w http.ResponseWriter, r *http.Request, p domain.Principal, cands []CaptureCandidate, notice, errMsg, aiNote string, status int, origin captureOrigin) {
	fields := h.Svc.NewContactFields(r.Context(), p)
	wires := make([]captureWire, 0, len(cands))
	var selected CaptureCandidate
	form := url.Values{}
	if posted := strings.TrimSpace(r.FormValue("idempotency_key")); posted != "" && len(posted) <= k200 {
		form.Set("idempotency_key", posted)
	}
	kind := r.FormValue("kind")
	if kind != KindOrganization {
		kind = KindPerson
	}
	if len(cands) > 0 {
		selected = cands[0]
		vals, _ := selected.formValues(fields)
		for k, v := range vals {
			if len(v) > 0 {
				form.Set(k, v[0])
			}
		}
		if selected.Kind == KindOrganization || selected.Kind == KindPerson {
			kind = selected.Kind
		}
		for _, c := range cands {
			one, oneNotes := c.formValues(fields)
			wires = append(wires, captureWire{
				Label: c.Label, Kind: c.Kind, Snippet: c.Snippet, Uncertain: c.Uncertain,
				Unmapped: oneNotes, Fields: firstValues(one),
				Emails: captureEmails(c), Phones: capturePhoneWires(c),
				Title: c.Title, Website: c.Website, Organization: c.Organization,
			})
		}
	}
	form.Set("kind", kind)
	var dups []CaptureMatch
	if len(cands) > 0 {
		found, err := h.Svc.CaptureDuplicates(r.Context(), p, selected)
		if err != nil {
			writeErr(w, err)
			return
		}
		for i := range found {
			if id, err := domain.NewID(); err == nil {
				found[i].Key = string(id)
			}
		}
		dups = found
	}
	payload := ""
	if len(wires) > 0 {
		if raw, err := json.Marshal(wires); err == nil && len(raw) <= 64<<10 {
			payload = string(raw)
		}
	}
	view := &CaptureView{Notice: notice, Error: errMsg, AINote: aiNote, Candidates: restoreCandidates(wires), Duplicates: dups, Payload: payload}
	if strings.HasPrefix(r.URL.Path, "/api/") && status >= http.StatusBadRequest {
		msg := errMsg
		if msg == "" {
			msg = notice
		}
		h.writeCaptureProblem(w, r, p, status, "validation", msg)
		return
	}
	if wantsCaptureJSON(r) {
		body := captureJSON{Notice: notice, Error: errMsg, AINote: aiNote, Candidates: wires, Duplicates: dupJSON(dups)}
		// capture_id is the browser review address. The public capture API does not return it.
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			body.CaptureID = h.keepCapture(p.UserID, r.URL.Query().Get("capture"), kind, form, view, origin)
		}
		writeJSON(w, status, body)
		return
	}
	if id := h.keepCapture(p.UserID, r.URL.Query().Get("capture"), kind, form, view, origin); id != "" {
		q := r.URL.Query()
		q.Set("capture", id)
		r.URL.RawQuery = q.Encode()
	}
	h.renderNewContact(w, r, p, kind, form, "", status, view)
}

func (h *Handler) writeCaptureProblem(w http.ResponseWriter, r *http.Request, p domain.Principal, status int, code, msg string) {
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		h.renderCapture(w, r, p, nil, "", msg, "", status, captureOrigin{})
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(&domain.APIError{Code: code, Message: msg})
}

func wantsCaptureJSON(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(r.Header.Get("Accept"), "application/json")
}

func captureEmails(c CaptureCandidate) []string {
	var out []string
	seen := map[string]struct{}{}
	add := func(e string) {
		e = strings.TrimSpace(e)
		key := strings.ToLower(e)
		if e == "" {
			return
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, e)
	}
	add(c.Email)
	for _, e := range c.Emails {
		add(e)
	}
	return out
}

func capturePhoneWires(c CaptureCandidate) []capturePhoneWire {
	var out []capturePhoneWire
	for _, p := range c.Phones {
		if strings.TrimSpace(p.Display) != "" {
			out = append(out, capturePhoneWire{Display: p.Display, Label: p.Label})
		}
	}
	return out
}

func captureTokenScope(p domain.Principal, scopes ...string) error {
	switch p.Source {
	case domain.SourceAPIToken, domain.SourceModule, domain.SourceService:
	default:
		return nil
	}
	have := map[string]struct{}{}
	for _, scope := range p.Scopes {
		have[scope] = struct{}{}
	}
	for _, scope := range scopes {
		if _, ok := have[scope]; !ok {
			return &domain.APIError{Code: "scope_denied", Message: "token is missing scope " + scope}
		}
	}
	return nil
}

func firstValues(v url.Values) map[string]string {
	out := make(map[string]string, len(v))
	for k, vals := range v {
		if len(vals) > 0 && vals[0] != "" {
			out[k] = vals[0]
		}
	}
	return out
}

func restoreCandidates(wires []captureWire) []CaptureCandidate {
	out := make([]CaptureCandidate, 0, len(wires))
	for _, w := range wires {
		c := candidateFromWire(w)
		c.Unmapped = w.Unmapped
		c.Uncertain = w.Uncertain
		c.Snippet = w.Snippet
		c.Label = w.Label
		out = append(out, c)
	}
	return out
}

func candidateFromWire(w captureWire) CaptureCandidate {
	f := w.Fields
	if f == nil {
		f = map[string]string{}
	}
	c := CaptureCandidate{
		Kind: f["kind"], Label: w.Label, Snippet: w.Snippet, Uncertain: w.Uncertain, Unmapped: w.Unmapped,
		Prefix: f["prefix"], GivenName: f["given_name"], MiddleName: f["middle_name"], FamilyName: f["family_name"],
		Suffix: f["suffix"], AlsoKnownAs: f["also_known_as"], Organization: f["organization_name"],
		EntityType: f["entity_type"], Email: f["email"], DateOfBirth: f["date_of_birth"],
		Line1: f["line1"], Line2: f["line2"], City: f["city"], Region: f["region"], PostalCode: f["postal_code"],
	}
	if c.Kind != KindOrganization {
		c.Kind = KindPerson
	}
	if c.Organization == "" {
		c.Organization = f["organization"]
	}
	if w.Organization != "" {
		c.Organization = w.Organization
	}
	c.Title = w.Title
	c.Website = w.Website
	if len(w.Phones) > k0 {
		for _, p := range w.Phones {
			c.Phones = append(c.Phones, CapturePhone{Display: p.Display, Label: p.Label})
		}
	} else {
		if f["phone_1"] != "" {
			c.Phones = append(c.Phones, CapturePhone{Display: f["phone_1"], Label: f["phone_1_label"]})
		}
		if f["phone_2"] != "" {
			c.Phones = append(c.Phones, CapturePhone{Display: f["phone_2"], Label: f["phone_2_label"]})
		}
	}
	if len(w.Emails) > k0 {
		c.Emails = append(c.Emails, w.Emails...)
		if c.Email == "" {
			c.Email = w.Emails[0]
		}
	}
	return c
}

func dupJSON(in []CaptureMatch) []captureDupJSON {
	out := make([]captureDupJSON, 0, len(in))
	for _, d := range in {
		item := captureDupJSON{
			Name: d.Name, Kind: d.Kind, SameKind: d.SameKind, Why: d.Why, Href: "/practice/contacts/" + string(d.ID),
		}
		if d.SameKind {
			item.UpdatePath = "/practice/contacts/" + string(d.ID) + "/from-capture"
			item.Key = d.Key
		}
		out = append(out, item)
	}
	return out
}

func (h *Handler) applyCapturePost(w http.ResponseWriter, r *http.Request) {
	p, ok := h.form(w, r)
	if !ok {
		return
	}
	id := domain.ID(r.PathValue("contact_id"))
	if strings.TrimSpace(r.PostForm.Get("ssn_ein")) != "" || strings.TrimSpace(r.PostForm.Get("matter")) != "" {
		h.refuseCaptureUpdate(w, r, p, id, domain.Invalid("contact", "updating a contact from this review does not save an SSN, an EIN, or a matter attachment. Clear those fields, or create a new contact."))
		return
	}
	row, err := h.Svc.ApplyCapture(r.Context(), p, id, postedContact(r.PostForm))
	if err != nil {
		if _, ok := validationMessage(err); ok {
			h.refuseCaptureUpdate(w, r, p, id, err)
			return
		}
		writeErr(w, err)
		return
	}
	http.Redirect(w, r, "/practice/contacts/"+string(row.ID), http.StatusSeeOther)
}

func (h *Handler) refuseCaptureUpdate(w http.ResponseWriter, r *http.Request, p domain.Principal, id domain.ID, err error) {
	msg, ok := validationMessage(err)
	if !ok {
		writeErr(w, err)
		return
	}
	keep := url.Values{}
	for k, v := range r.PostForm {
		if k != "ssn_ein" && k != "csrf" && k != "matter" && k != "role" {
			keep[k] = v
		}
	}
	key := strings.TrimSpace(r.PostForm.Get("update_idempotency_key"))
	if key == "" {
		key = strings.TrimSpace(r.PostForm.Get("idempotency_key"))
	}
	name := "this contact"
	if shown, gerr := h.Svc.GetContact(r.Context(), p, id); gerr == nil && strings.TrimSpace(shown.FullName) != "" {
		name = shown.FullName
	}
	// Keep the review this update came from, so a later open rechecks its document.
	if capID := strings.TrimSpace(r.PostForm.Get("capture")); capID != "" {
		q := r.URL.Query()
		q.Set("capture", capID)
		r.URL.RawQuery = q.Encode()
	}
	h.renderNewContact(w, r, p, r.PostForm.Get("kind"), keep, msg, http.StatusUnprocessableEntity, &CaptureView{
		UpdateAction: "/practice/contacts/" + string(id) + "/from-capture",
		UpdateName:   name,
		UpdateKey:    key,
		Target:       id,
	})
}

// captureContactJSON is POST /api/v1/contacts/capture. It returns candidates and
// duplicates and does not create or change a contact.
func (h *Handler) captureContactJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := h.caller(w, r, false)
	if !ok {
		return
	}
	if !h.Svc.CanWriteContact(r.Context(), p) {
		writeErr(w, domain.Forbidden("you can't add contacts"))
		return
	}
	limit := h.Svc.captureLimit(r.Context())
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		r.Body = http.MaxBytesReader(w, r.Body, limit+64<<10)
		parseErr := r.ParseMultipartForm(captureFormMemory(int64(limit)))
		defer func() {
			if r.MultipartForm != nil {
				r.MultipartForm.RemoveAll()
			}
		}()
		if parseErr != nil {
			writeErr(w, domain.Invalid("file", "that file could not be read"))
			return
		}
		r.Header.Set("Accept", "application/json")
		h.finishCapture(w, r, p, limit)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	var body struct {
		Text   string `json:"text"`
		FileID string `json:"file_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, domain.Invalid("body", "body is invalid"))
		return
	}
	r.PostForm = url.Values{}
	r.Form = r.PostForm
	if body.Text != "" {
		r.PostForm.Set("text", body.Text)
	}
	if body.FileID != "" {
		r.PostForm.Set("file_id", body.FileID)
	}
	r.Header.Set("Accept", "application/json")
	h.finishCapture(w, r, p, limit)
}
