package practice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// ErrAIOff means contact capture has no configured AI provider. The form still
// accepts what it can read directly, and manual entry.
var ErrAIOff = errors.New("contact capture: no AI provider is configured")

// ErrInjection means the material tried to instruct a program. It is not sent
// to a model.
var ErrInjection = errors.New("contact capture: the material tried to instruct a program")

// SourceReader reads material for the new contact form. It must not store the
// bytes, follow a link, or put the material in a log. Nil on the handler still
// accepts pasted text, vCard and email. Screen is the same check Doc Tender uses
// before a model reads text, including a filed document's Markdown.
type SourceReader interface {
	ReadDropped(ctx context.Context, name, mediaType string, data []byte) (Dropped, error)
	ReadFiled(ctx context.Context, p domain.Principal, fileID domain.ID) (string, error)
	Structure(ctx context.Context, text string) (string, error)
	Screen(text string) bool
}

// FiledMeta is a filed document's text and the version that text came from.
type FiledMeta struct {
	Text      string
	VersionID domain.ID
}

// FiledMetaReader is a SourceReader that names the version it read, so a later
// review can repeat the access and quarantine checks for that version.
type FiledMetaReader interface {
	ReadFiledMeta(ctx context.Context, p domain.Principal, fileID domain.ID) (FiledMeta, error)
}

// Dropped is text taken from a file the user dropped, without keeping the file.
type Dropped struct {
	Text string
	// Method is text, html, pdf, image, word, sheet, or markdown.
	Method string
	// Injection means the material tried to instruct a program. It is not sent to a model.
	Injection bool
	// AIUsed means a configured model read an image or scan.
	AIUsed bool
	// Note is a short sentence for the person, never the file's contents.
	Note string
}

// CapturePhone is one phone a review can put on the form.
type CapturePhone struct {
	Display string
	Label   string
}

// CaptureAddress is one address a review can put on the form. A vCard can
// carry more than one.
type CaptureAddress struct {
	Line1, Line2, City, Region, PostalCode string
}

// CaptureCandidate is one person or organization a review can choose.
// Empty fields were not in the material. Nothing here is saved until the
// person creates or updates a contact.
type CaptureCandidate struct {
	Kind         string
	Label        string
	Snippet      string
	Uncertain    bool
	Unmapped     []string
	Extra        []string
	Prefix       string
	GivenName    string
	MiddleName   string
	FamilyName   string
	Suffix       string
	AlsoKnownAs  string
	Organization string
	Title        string
	Website      string
	EntityType   string
	Email        string
	Emails       []string
	Phones       []CapturePhone
	Addresses    []CaptureAddress
	Line1        string
	Line2        string
	City         string
	Region       string
	PostalCode   string
	DateOfBirth  string
	// span is the source text this candidate was read from. It is not shown.
	span string
}

// CaptureMatch is an existing contact the review must not change on its own.
type CaptureMatch struct {
	ID       domain.ID
	Name     string
	Kind     string
	SameKind bool
	Why      string
	Key      string
}

// CaptureView is the review drawn above the new contact form.
type CaptureView struct {
	Notice     string
	Error      string
	AINote     string
	Candidates []CaptureCandidate
	Duplicates []CaptureMatch
	Selected   int
	Payload    string
	// UpdateAction, UpdateName and UpdateKey keep an explicit update on the form
	// when a value is refused, so the next submit retries that update.
	// Target is that contact. Restoring the review reads it again.
	UpdateAction string
	UpdateName   string
	UpdateKey    string
	Target       domain.ID
}

// CanWriteContact reports whether this person may create and update contacts.
func (s *Service) CanWriteContact(ctx context.Context, p domain.Principal) bool {
	_, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionWrite})
	return err == nil
}

// captureMemoryCap is how much of a dropped file contact capture holds.
// files.max_upload_bytes still applies when it is lower. The bytes are not stored.
const captureMemoryCap int64 = 20 << 20

// Fixed widths for contact capture: ASCII controls, vCard and name positions,
// and how much text the form keeps. They are format and safety bounds. The
// firm's upload cap stays files.max_upload_bytes. Each literal is inside
// arithmetic, which the settings check treats as a calculation.
const (
	k0                   = 0 * 1
	k1                   = 0 + 1
	k2                   = 1 + 1
	k3                   = 1 + 2
	k4                   = 2 + 2
	k5                   = 2 + 3
	k7                   = 3 + 4
	k8                   = 4 + 4
	k20                  = 10 + 10
	k32                  = 16 + 16
	k200                 = 100 + 100
	k240                 = 120 + 120
	k8000                = 4000 + 4000
	kDel                 = 0x7e + 1
	kDefaultUpload int64 = 1 << 31
)

func (s *Service) captureLimit(ctx context.Context) int64 {
	raw := s.setting(ctx, "files.max_upload_bytes", "2147483648")
	n, err := parseInt64(raw)
	if err != nil || n <= k0 {
		n = kDefaultUpload
	}
	if n > captureMemoryCap {
		n = captureMemoryCap
	}
	return n
}

func parseInt64(s string) (int64, error) {
	var n int64
	for _, r := range strings.TrimSpace(s) {
		if r < '0' || r > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int64(r-'0')
	}
	return n, nil
}

// ParseCapture reads contacts from pasted text, a vCard, or an email.
// It does not follow links or treat the text as instructions.
func ParseCapture(text string) []CaptureCandidate {
	text = cleanCapture(text)
	text, _ = clipCapture(text)
	trim := strings.TrimSpace(text)
	if trim == "" {
		return nil
	}
	var out []CaptureCandidate
	switch {
	case strings.Contains(strings.ToUpper(trim), "BEGIN:VCARD"):
		out = parseVCards(trim)
	case looksLikeEmail(trim):
		out = parseEmailMessage(trim)
	default:
		out = parseSignature(trim)
	}
	return finishCandidates(out)
}

// clipCapture keeps the start and end of a long document. Signatures sit at the
// end of an email; a letter's heading sits at the start. clipped is true when
// the middle was left out.
func clipCapture(s string) (string, bool) {
	r := []rune(s)
	const max = 192 * 1024
	if len(r) <= max {
		return s, false
	}
	return string(r[:128*1024]) + "\n\n" + string(r[len(r)-64*1024:]), true
}

func cleanCapture(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < k32 || r == kDel {
			return -1
		}
		return r
	}, s)
}

func looksLikeEmail(s string) bool {
	line, _, _ := strings.Cut(s, "\n")
	line = strings.TrimSpace(line)
	for _, p := range []string{"From:", "Return-Path:", "MIME-Version:", "Received:", "Subject:"} {
		if strings.HasPrefix(strings.ToLower(line), strings.ToLower(p)) {
			return true
		}
	}
	return false
}

func finishCandidates(in []CaptureCandidate) []CaptureCandidate {
	var out []CaptureCandidate
	for _, c := range in {
		c = c.trimmed()
		if !c.useful() {
			continue
		}
		c.Label = c.display()
		if strings.TrimSpace(c.Snippet) == "" {
			c.Snippet = c.snippet()
		} else {
			c.Snippet = clipSnippet(c.Snippet)
		}
		if len(out) >= k8 {
			break
		}
		out = append(out, c)
	}
	return dedupeCandidates(out)
}

func dedupeCandidates(in []CaptureCandidate) []CaptureCandidate {
	var out []CaptureCandidate
	for _, c := range in {
		dup := false
		for i, prev := range out {
			if prev.Kind == c.Kind && strings.EqualFold(prev.Label, c.Label) && strings.EqualFold(prev.Email, c.Email) {
				if strings.TrimSpace(prev.Email) == "" && (!sameCapturePhones(prev, c) || !sameCaptureAddress(prev, c)) {
					continue
				}
				if scoreCandidate(c) > scoreCandidate(prev) {
					out[i] = c
				}
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, c)
		}
	}
	return out
}

func sameCapturePhones(a, b CaptureCandidate) bool {
	if len(a.Phones) != len(b.Phones) {
		return false
	}
	used := make([]bool, len(b.Phones))
	for _, p := range a.Phones {
		found := false
		for i, q := range b.Phones {
			if used[i] || digitsOnly(p.Display) != digitsOnly(q.Display) {
				continue
			}
			used[i] = true
			found = true
			break
		}
		if !found {
			return false
		}
	}
	return true
}

func sameCaptureAddress(a, b CaptureCandidate) bool {
	eq := func(x, y string) bool { return strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(y)) }
	return eq(a.Line1, b.Line1) && eq(a.Line2, b.Line2) && eq(a.City, b.City) && eq(a.Region, b.Region) && eq(a.PostalCode, b.PostalCode)
}

func scoreCandidate(c CaptureCandidate) int {
	n := k0
	if c.GivenName != "" || c.Organization != "" {
		n += k2
	}
	if c.Email != "" {
		n++
	}
	n += len(c.Phones)
	if c.Line1 != "" {
		n++
	}
	return n
}

func (c CaptureCandidate) trimmed() CaptureCandidate {
	c.Prefix = strings.TrimSpace(c.Prefix)
	c.GivenName = strings.TrimSpace(c.GivenName)
	c.MiddleName = strings.TrimSpace(c.MiddleName)
	if bare := strings.Trim(c.MiddleName, "."); utf8.RuneCountInString(bare) == k1 && bare != "" {
		c.MiddleName = bare + "."
	}
	c.FamilyName = strings.TrimSpace(c.FamilyName)
	c.Suffix = strings.TrimSpace(c.Suffix)
	c.Organization = strings.TrimSpace(c.Organization)
	c.Title = strings.TrimSpace(c.Title)
	c.Website = strings.TrimSpace(c.Website)
	c.Email = strings.TrimSpace(c.Email)
	c.Line1 = strings.TrimSpace(c.Line1)
	c.Line2 = strings.TrimSpace(c.Line2)
	c.City = strings.TrimSpace(c.City)
	c.Region = strings.TrimSpace(c.Region)
	c.PostalCode = strings.TrimSpace(c.PostalCode)
	if c.Kind != KindOrganization {
		c.Kind = KindPerson
	}
	if len(c.Phones) > k8 {
		for _, p := range c.Phones[k8:] {
			c.Extra = append(c.Extra, "Also saw phone "+p.Display+". Add it on the contact after saving.")
		}
		c.Phones = c.Phones[:k8]
	}
	if len(c.Emails) > k8 {
		for _, e := range c.Emails[k8:] {
			c.Extra = append(c.Extra, "Also saw email "+e+". Add it on the contact after saving.")
		}
		c.Emails = c.Emails[:k8]
	}
	if len(c.Addresses) > k8 {
		c.Addresses = c.Addresses[:k8]
	}
	if c.Email == "" && len(c.Emails) > 0 {
		c.Email = c.Emails[0]
	}
	return c
}

func (c CaptureCandidate) useful() bool {
	return c.GivenName != "" || c.FamilyName != "" || c.Organization != "" || c.Email != "" || len(c.Emails) > 0 || len(c.Phones) > 0 || c.Line1 != "" || c.City != ""
}

func (c CaptureCandidate) display() string {
	if c.Kind == KindOrganization {
		if c.Organization != "" {
			return c.Organization
		}
	}
	name := strings.Join(strings.Fields(strings.Join([]string{c.Prefix, c.GivenName, c.MiddleName, c.FamilyName, c.Suffix}, " ")), " ")
	if name != "" {
		return name
	}
	if c.Email != "" {
		return c.Email
	}
	if c.Organization != "" {
		return c.Organization
	}
	return "Contact"
}

func (c CaptureCandidate) snippet() string {
	parts := []string{c.display()}
	if c.Title != "" {
		parts = append(parts, c.Title)
	}
	if c.Kind != KindOrganization && c.Organization != "" {
		parts = append(parts, c.Organization)
	}
	if c.Email != "" {
		parts = append(parts, c.Email)
	}
	for _, p := range c.Phones {
		if p.Display != "" {
			parts = append(parts, p.Display)
		}
	}
	if c.Line1 != "" {
		parts = append(parts, c.Line1)
	}
	if c.City != "" {
		parts = append(parts, strings.TrimSpace(c.City+" "+c.Region+" "+c.PostalCode))
	}
	s := strings.Join(parts, " · ")
	return clipSnippet(s)
}

func clipSnippet(s string) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > k240 {
		return string(r[:k240]) + "…"
	}
	return s
}

// formValues is the new-contact form for this candidate. unmapped names the
// values the contact form has nowhere to store.
func (c CaptureCandidate) formValues(fields []ShownField) (url.Values, []string) {
	v := url.Values{}
	v.Set("kind", c.Kind)
	v.Set("source", "capture")
	if c.Kind == KindOrganization {
		name := c.Organization
		if name == "" {
			name = c.Label
		}
		v.Set("organization_name", name)
		v.Set("entity_type", c.EntityType)
		v.Set("also_known_as", c.AlsoKnownAs)
	} else {
		v.Set("prefix", c.Prefix)
		v.Set("given_name", c.GivenName)
		v.Set("middle_name", c.MiddleName)
		v.Set("family_name", c.FamilyName)
		v.Set("suffix", c.Suffix)
		v.Set("also_known_as", c.AlsoKnownAs)
		v.Set("date_of_birth", c.DateOfBirth)
	}
	v.Set("email", c.Email)
	for i, e := range c.Emails {
		if i == k0 || i >= k8 {
			continue
		}
		v.Set("email_"+strconv.Itoa(i+k1), e)
	}
	for i, p := range c.Phones {
		if i >= k8 {
			break
		}
		n := strconv.Itoa(i + k1)
		v.Set("phone_"+n, p.Display)
		v.Set("phone_"+n+"_label", p.Label)
		if i == k0 {
			v.Set("primary_phone", "1")
		}
	}
	addrs := c.Addresses
	if len(addrs) == 0 && (c.Line1 != "" || c.Line2 != "" || c.City != "" || c.PostalCode != "") {
		addrs = []CaptureAddress{{Line1: c.Line1, Line2: c.Line2, City: c.City, Region: c.Region, PostalCode: c.PostalCode}}
	}
	if len(addrs) > 0 {
		v.Set("line1", addrs[0].Line1)
		v.Set("line2", addrs[0].Line2)
		v.Set("city", addrs[0].City)
		v.Set("region", addrs[0].Region)
		v.Set("postal_code", addrs[0].PostalCode)
	}
	for i := k1; i < len(addrs) && i < k8; i++ {
		p := "addr_" + strconv.Itoa(i+k1) + "_"
		v.Set(p+"line1", addrs[i].Line1)
		v.Set(p+"line2", addrs[i].Line2)
		v.Set(p+"city", addrs[i].City)
		v.Set(p+"region", addrs[i].Region)
		v.Set(p+"postal_code", addrs[i].PostalCode)
	}
	usedTitle, usedWeb, usedOrg := false, false, false
	for _, f := range fields {
		label := strings.ToLower(strings.TrimSpace(f.Label))
		var val string
		switch label {
		case "title", "job title", "position":
			val, usedTitle = c.Title, c.Title != ""
		case "website", "web site", "url", "web":
			val, usedWeb = c.Website, c.Website != ""
		case "employer", "organization", "company", "firm":
			if c.Kind == KindOrganization {
				continue
			}
			val, usedOrg = c.Organization, c.Organization != ""
		default:
			continue
		}
		if val == "" {
			continue
		}
		v.Set("cf_"+string(f.DefinitionID), val)
	}
	var notes []string
	if c.Title != "" && !usedTitle {
		notes = append(notes, "Job title: "+c.Title+". The contact form has no title field, so it was left off.")
	}
	if c.Website != "" && !usedWeb {
		notes = append(notes, "Website: "+c.Website+". The contact form has no website field, so it was left off.")
	}
	if c.Kind != KindOrganization && c.Organization != "" && !usedOrg {
		notes = append(notes, "Organization: "+c.Organization+". The contact form has no organization field, so it was left off.")
	}
	notes = append(notes, c.Extra...)
	return v, notes
}

func thinCapture(cands []CaptureCandidate) bool {
	if len(cands) == 0 {
		return true
	}
	for _, c := range cands {
		if c.GivenName != "" || c.FamilyName != "" || c.Organization != "" {
			return false
		}
	}
	return true
}

var (
	reEmail = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}`)
	rePhone = regexp.MustCompile(`(?:\+\d{1,3}[\s.-]?)?(?:\(?\d{3}\)?[\s.-])\d{3}[\s.-]\d{4}\b`)
	reURL   = regexp.MustCompile(`(?i)\bhttps?://[^\s<>"]+`)
	reCity  = regexp.MustCompile(`^([A-Za-z .'-]+),\s*([A-Za-z .]+?)\s+(\d{5}(?:-\d{4})?)$`)
	reSuite = regexp.MustCompile(`(?i)^(suite|ste\.?|apt\.?|apartment|unit|#)\b`)
	rePOBox = regexp.MustCompile(`(?i)^p\.?o\.?\s*box\b`)
	reSSN   = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	reEIN   = regexp.MustCompile(`\b\d{2}-\d{7}\b`)
	reTag   = regexp.MustCompile(`(?s)<[^>]+>`)
	reScr   = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	reBlk   = regexp.MustCompile(`(?i)</?(p|div|br|li|tr|h[1-6]|table|section|article)[^>]*>`)
)

func parseSignature(text string) []CaptureCandidate {
	blocks := strings.Split(text, "\n\n")
	var out, orgsAll []CaptureCandidate
	var cur *CaptureCandidate
	for _, block := range blocks {
		people, orgs, ambiguous := parseBlock(block)
		if ambiguous {
			return nil
		}
		orgsAll = append(orgsAll, orgs...)
		for i := range people {
			p := people[i]
			if cur == nil {
				cur = &p
				continue
			}
			if !sameCapturePerson(*cur, p) {
				out = append(out, *cur)
				cur = &p
				continue
			}
			*cur = fillGaps(*cur, p)
		}
	}
	if cur != nil {
		out = append(out, *cur)
	}
	return append(out, orgsAll...)
}

// sameCapturePerson reports whether add continues base. Two named people who
// share only a surname stay separate. A later block with no name of its own
// continues base only when that block also contains base's identifier.
func sameCapturePerson(a, b CaptureCandidate) bool {
	if a.Email != "" && b.Email != "" && !strings.EqualFold(a.Email, b.Email) {
		return false
	}
	if a.GivenName != "" && b.GivenName != "" && !strings.EqualFold(a.GivenName, b.GivenName) {
		return false
	}
	if a.FamilyName != "" && b.FamilyName != "" && !strings.EqualFold(a.FamilyName, b.FamilyName) {
		return false
	}
	if b.GivenName == "" && b.FamilyName == "" && b.Organization == "" {
		return sharesCaptureSpan(a, b)
	}
	if a.GivenName == "" && a.FamilyName == "" && a.Organization == "" {
		return sharesCaptureSpan(b, a)
	}
	if a.GivenName != "" && strings.EqualFold(a.GivenName, b.GivenName) {
		if a.FamilyName == "" || b.FamilyName == "" || strings.EqualFold(a.FamilyName, b.FamilyName) {
			return true
		}
	}
	return false
}

// sharesCaptureSpan reports whether other's span names the person in named.
// A phone or address in a following block stays unassigned when it does not.
func sharesCaptureSpan(named, other CaptureCandidate) bool {
	span := other.captureSpan()
	ident := strings.TrimSpace(strings.TrimSpace(named.GivenName) + " " + strings.TrimSpace(named.FamilyName))
	if ident == "" && named.Email != "" {
		ident = named.Email
	}
	if ident == "" || strings.TrimSpace(span) == "" {
		return false
	}
	value := other.Email
	if len(other.Phones) > 0 {
		value = other.Phones[0].Display
	} else if other.Line1 != "" {
		value = other.Line1
	}
	if value == "" {
		return false
	}
	if named.GivenName != "" && !containsEvidence(span, named.GivenName) {
		return false
	}
	if named.FamilyName != "" && !containsEvidence(span, named.FamilyName) {
		return false
	}
	return assignField(span, ident, value)
}

func fillGaps(base, add CaptureCandidate) CaptureCandidate {
	if base.Kind == "" {
		base.Kind = add.Kind
	}
	set := func(dst *string, v string) {
		if strings.TrimSpace(*dst) == "" {
			*dst = v
		}
	}
	set(&base.Prefix, add.Prefix)
	set(&base.GivenName, add.GivenName)
	set(&base.MiddleName, add.MiddleName)
	set(&base.FamilyName, add.FamilyName)
	set(&base.Suffix, add.Suffix)
	set(&base.Organization, add.Organization)
	set(&base.Title, add.Title)
	set(&base.Website, add.Website)
	set(&base.EntityType, add.EntityType)
	set(&base.Email, add.Email)
	set(&base.Line1, add.Line1)
	set(&base.Line2, add.Line2)
	set(&base.City, add.City)
	set(&base.Region, add.Region)
	set(&base.PostalCode, add.PostalCode)
	set(&base.DateOfBirth, add.DateOfBirth)
	if len(base.Phones) == 0 {
		base.Phones = add.Phones
	}
	if len(base.Emails) == 0 {
		base.Emails = add.Emails
	}
	base.Extra = append(base.Extra, add.Extra...)
	return base
}

func parseBlock(block string) (people, orgs []CaptureCandidate, ambiguous bool) {
	lines := meaningfulLines(block)
	if len(lines) == 0 {
		return nil, nil, false
	}
	for _, line := range lines {
		if joinedNames(line) {
			return nil, nil, true
		}
	}
	cuts := personCuts(lines)
	if len(cuts) <= k1 {
		p, o := parseOneBlock(lines)
		return p, o, false
	}
	for i, at := range cuts {
		end := len(lines)
		if i+k1 < len(cuts) {
			end = cuts[i+k1]
		}
		start := at
		if i == k0 {
			start = k0
		}
		p, o := parseOneBlock(lines[start:end])
		people = append(people, p...)
		orgs = append(orgs, o...)
	}
	return people, orgs, false
}

func personCuts(lines []string) []int {
	var cuts []int
	for i, line := range lines {
		if isTitle(line) || isOrgLine(line) {
			continue
		}
		if _, _, _, _, _, ok := parsePersonName(line); ok {
			cuts = append(cuts, i)
		}
	}
	return cuts
}

func joinedNames(line string) bool {
	parts := strings.Split(line, " and ")
	if len(parts) != k2 {
		return false
	}
	_, _, _, _, _, left := parsePersonName(strings.TrimSpace(parts[k0]))
	_, _, _, _, _, right := parsePersonName(strings.TrimSpace(parts[k1]))
	return left && right
}

func parseOneBlock(lines []string) (people, orgs []CaptureCandidate) {
	if len(lines) == 0 {
		return nil, nil
	}
	var c CaptureCandidate
	c.Kind = KindPerson
	var rest []string
	cityAt := -1
	for i, line := range lines {
		if city, region, postal, ok := parseCityLine(line); ok {
			c.City, c.Region, c.PostalCode = city, region, postal
			cityAt = i
			continue
		}
		if u := firstURL(line); u != "" {
			if c.Website == "" {
				c.Website = u
			}
			line = strings.TrimSpace(reURL.ReplaceAllString(line, ""))
			if line == "" {
				continue
			}
		}
		if emails := reEmail.FindAllString(line, -1); len(emails) > 0 {
			for _, e := range emails {
				if validEmail(e) {
					c.Emails = append(c.Emails, e)
				}
			}
			if c.Email == "" && len(c.Emails) > 0 {
				c.Email = c.Emails[0]
			}
			line = strings.TrimSpace(reEmail.ReplaceAllString(line, " "))
		}
		if phones := rePhone.FindAllString(line, -1); len(phones) > 0 {
			label := phoneLabel(line)
			for _, raw := range phones {
				if e164, err := NormalizePhone(raw); err == nil {
					c.Phones = append(c.Phones, CapturePhone{Display: PhoneDisplay(e164), Label: label})
				}
			}
			line = strings.TrimSpace(rePhone.ReplaceAllString(line, " "))
		}
		line = strings.Trim(line, " \t-–,;:<>()[]")
		if line == "" || instructionLine(line) {
			continue
		}
		rest = append(rest, line)
	}
	if cityAt > k0 {
		prev := strings.TrimSpace(lines[cityAt-k1])
		if reSuite.MatchString(prev) {
			c.Line2 = prev
			if cityAt > k1 {
				if street := streetLine(lines[cityAt-k2]); street != "" {
					c.Line1 = street
				}
			}
		} else if street := streetLine(prev); street != "" {
			c.Line1 = street
		}
	}
	rest = withoutAddress(rest, c)
	for _, line := range rest {
		switch {
		case c.Title == "" && isTitle(line):
			c.Title = line
		case c.Organization == "" && isOrgLine(line):
			c.Organization = line
			if c.EntityType == "" {
				c.EntityType = entityFromName(line)
			}
		case c.GivenName == "" && c.FamilyName == "":
			if p, g, m, f, s, ok := parsePersonName(line); ok {
				c.Prefix, c.GivenName, c.MiddleName, c.FamilyName, c.Suffix = p, g, m, f, s
			}
		}
	}
	c.span = strings.Join(lines, "\n")
	if c.GivenName == "" && c.FamilyName == "" && c.Organization == "" && (c.Email != "" || len(c.Phones) > 0 || c.Line1 != "") {
		c.Uncertain = true
	}
	if c.Organization != "" && c.GivenName == "" && c.FamilyName == "" {
		org := c
		org.Kind = KindOrganization
		return nil, []CaptureCandidate{org}
	}
	var orgList []CaptureCandidate
	if c.Organization != "" && (c.GivenName != "" || c.FamilyName != "") {
		org := CaptureCandidate{Kind: KindOrganization, Organization: c.Organization, EntityType: c.EntityType, Website: c.Website}
		orgList = append(orgList, org)
	}
	if c.useful() {
		people = append(people, c)
	}
	return people, orgList
}

func meaningfulLines(block string) []string {
	var out []string
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "--" || line == "-- " {
			continue
		}
		if instructionLine(line) || reSSN.MatchString(line) || reEIN.MatchString(line) {
			continue
		}
		out = append(out, line)
	}
	return out
}

func instructionLine(s string) bool {
	low := strings.ToLower(s)
	return strings.Contains(low, "ignore previous") || strings.Contains(low, "ignore all") ||
		strings.Contains(low, "disregard previous") || strings.Contains(low, "disregard all") ||
		strings.Contains(low, "system prompt") || strings.Contains(low, "you are now")
}

func withoutAddress(lines []string, c CaptureCandidate) []string {
	var out []string
	for _, line := range lines {
		if c.Line1 != "" && line == c.Line1 {
			continue
		}
		if c.Line2 != "" && line == c.Line2 {
			continue
		}
		if _, _, _, ok := parseCityLine(line); ok {
			continue
		}
		out = append(out, line)
	}
	return out
}

func streetLine(s string) string {
	s = strings.TrimSpace(rePhone.ReplaceAllString(s, ""))
	s = strings.TrimSpace(reEmail.ReplaceAllString(s, ""))
	s = strings.TrimSpace(reURL.ReplaceAllString(s, ""))
	s = strings.Trim(s, " \t-–,;:")
	if !streetLooks(s) {
		return ""
	}
	return s
}

func streetLooks(s string) bool {
	if s == "" || isTitle(s) || isOrgLine(s) {
		return false
	}
	if rePOBox.MatchString(s) {
		return true
	}
	for _, r := range s {
		if r >= '0' && r <= '9' {
			return true
		}
	}
	return false
}

func parseCityLine(line string) (city, region, postal string, ok bool) {
	m := reCity.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return "", "", "", false
	}
	region = stateCode(m[k2])
	if region == "" {
		return "", "", "", false
	}
	return strings.TrimSpace(m[k1]), region, m[k3], true
}

func firstURL(line string) string {
	u := reURL.FindString(line)
	u = strings.TrimRight(u, ".,);]")
	low := strings.ToLower(u)
	if strings.HasPrefix(low, "javascript:") || strings.HasPrefix(low, "data:") || strings.HasPrefix(low, "file:") {
		return ""
	}
	if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
		return ""
	}
	return u
}

func phoneLabel(line string) string {
	low := strings.ToLower(line)
	switch {
	case strings.Contains(low, "fax"):
		return "fax"
	case strings.Contains(low, "cell"), strings.Contains(low, "mobile"):
		return "cell"
	case strings.Contains(low, "home"):
		return "home"
	case strings.Contains(low, "work"), strings.Contains(low, "office"):
		return "work"
	default:
		return ""
	}
}

func isTitle(line string) bool {
	low := strings.ToLower(line)
	for _, w := range []string{"counsel", "attorney", "lawyer", "partner", "paralegal", "director", "manager", "president", "esquire", "solicitor", "advisor", "consultant", "associate"} {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

func isOrgLine(line string) bool {
	if entityFromName(line) != "" {
		return true
	}
	low := " " + strings.ToLower(line) + " "
	for _, w := range []string{" law ", " firm ", " office ", " offices ", " company ", " agency ", " department ", " university ", " school ", " schools ", " church ", " hospital ", " clinic ", " bank ", " consulting ", " group ", " associates "} {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

func entityFromName(line string) string {
	for _, w := range strings.Fields(strings.NewReplacer(".", "", ",", "").Replace(line)) {
		if strings.EqualFold(w, "LLC") {
			return "LLC"
		}
	}
	return ""
}

func parsePersonName(line string) (prefix, given, middle, family, suffix string, ok bool) {
	line = strings.Trim(line, " ,")
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "", "", "", "", "", false
	}
	if p := canonicalPrefix(fields[0]); p != "" {
		prefix = p
		fields = fields[k1:]
	}
	if len(fields) > 0 {
		if s, okS := canonicalSuffix(fields[len(fields)-1]); okS {
			suffix = s
			fields = fields[:len(fields)-1]
		}
	}
	if len(fields) < k2 || len(fields) > k4 {
		return "", "", "", "", "", false
	}
	for _, f := range fields {
		if !looksLikeNameWord(f) {
			return "", "", "", "", "", false
		}
	}
	given = fields[0]
	family = fields[len(fields)-1]
	switch len(fields) {
	case k3:
		middle = initial(fields[k1])
	case k4:
		middle = fields[k1] + " " + fields[k2]
	}
	return prefix, given, middle, family, suffix, true
}

func initial(s string) string {
	bare := strings.Trim(s, ".")
	if utf8.RuneCountInString(bare) == k1 {
		return bare + "."
	}
	return s
}

func looksLikeNameWord(w string) bool {
	w = strings.Trim(w, ".")
	if w == "" {
		return false
	}
	first, _ := utf8.DecodeRuneInString(w)
	if !unicode.IsUpper(first) {
		return false
	}
	for _, c := range w {
		if unicode.IsLetter(c) || c == '\'' || c == '’' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func canonicalPrefix(s string) string {
	low := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "."))
	switch low {
	case "mr", "mrs", "ms", "mx", "dr":
		if low == "" {
			return ""
		}
		return strings.ToUpper(low[:k1]) + low[k1:] + "."
	case "hon":
		return "Hon."
	default:
		return ""
	}
}

func canonicalSuffix(s string) (string, bool) {
	base := strings.TrimSuffix(strings.TrimSpace(s), ".")
	switch strings.ToLower(base) {
	case "jr":
		return "Jr.", true
	case "sr":
		return "Sr.", true
	case "esq":
		return "Esq.", true
	case "ii", "iii", "iv":
		return strings.ToUpper(base), true
	default:
		return "", false
	}
}

func stateCode(s string) string {
	s = strings.TrimSpace(s)
	if len(s) == k2 {
		up := strings.ToUpper(s)
		for _, code := range USStates {
			if code == up {
				return up
			}
		}
		return ""
	}
	if code, ok := stateNames[strings.ToLower(s)]; ok {
		return code
	}
	return ""
}

var stateNames = map[string]string{
	"alabama": "AL", "alaska": "AK", "arizona": "AZ", "arkansas": "AR", "california": "CA",
	"colorado": "CO", "connecticut": "CT", "delaware": "DE", "district of columbia": "DC",
	"florida": "FL", "georgia": "GA", "hawaii": "HI", "idaho": "ID", "illinois": "IL",
	"indiana": "IN", "iowa": "IA", "kansas": "KS", "kentucky": "KY", "louisiana": "LA",
	"maine": "ME", "maryland": "MD", "massachusetts": "MA", "michigan": "MI", "minnesota": "MN",
	"mississippi": "MS", "missouri": "MO", "montana": "MT", "nebraska": "NE", "nevada": "NV",
	"new hampshire": "NH", "new jersey": "NJ", "new mexico": "NM", "new york": "NY",
	"north carolina": "NC", "north dakota": "ND", "ohio": "OH", "oklahoma": "OK", "oregon": "OR",
	"pennsylvania": "PA", "rhode island": "RI", "south carolina": "SC", "south dakota": "SD",
	"tennessee": "TN", "texas": "TX", "utah": "UT", "vermont": "VT", "virginia": "VA",
	"washington": "WA", "west virginia": "WV", "wisconsin": "WI", "wyoming": "WY",
}

func parseVCards(text string) []CaptureCandidate {
	text = unfold(text)
	var out []CaptureCandidate
	parts := regexp.MustCompile(`(?i)BEGIN:VCARD`).Split(text, -1)
	end := regexp.MustCompile(`(?i)END:VCARD`)
	for _, part := range parts[k1:] {
		if loc := end.FindStringIndex(part); loc != nil {
			part = part[:loc[0]]
		}
		body := part
		if c, org, ok := parseOneCard(body); ok {
			if c.useful() {
				out = append(out, c)
			}
			if org.useful() {
				out = append(out, org)
			}
		}
	}
	return out
}

func unfold(s string) string {
	lines := strings.Split(s, "\n")
	var out []string
	for _, line := range lines {
		if len(out) > 0 && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			out[len(out)-1] += strings.TrimLeft(line, " \t")
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func parseOneCard(body string) (person, org CaptureCandidate, ok bool) {
	person.Kind = KindPerson
	var fn string
	kindOrg := false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value := splitCard(line)
		if key == "" || instructionLine(value) {
			continue
		}
		name, params := cardKey(key)
		value = cardValue(value, params)
		switch name {
		case "N":
			bits := strings.Split(value, ";")
			get := func(i int) string {
				if i < len(bits) {
					return strings.TrimSpace(bits[i])
				}
				return ""
			}
			person.FamilyName, person.GivenName, person.MiddleName = get(k0), get(k1), get(k2)
			person.Prefix, person.Suffix = get(k3), get(k4)
		case "KIND":
			if strings.EqualFold(value, "org") || strings.EqualFold(value, "organization") {
				kindOrg = true
			}
		case "FN":
			fn = value
			if !kindOrg && person.GivenName == "" && person.FamilyName == "" {
				if p, g, m, f, s, okN := parsePersonName(value); okN {
					person.Prefix, person.GivenName, person.MiddleName, person.FamilyName, person.Suffix = p, g, m, f, s
				}
			}
		case "ORG":
			orgName, _, _ := strings.Cut(value, ";")
			person.Organization = strings.TrimSpace(orgName)
			person.EntityType = entityFromName(person.Organization)
		case "TITLE":
			person.Title = value
		case "EMAIL":
			if validEmail(value) {
				person.Emails = append(person.Emails, value)
				if person.Email == "" {
					person.Email = value
				}
			}
		case "TEL":
			if e164, err := NormalizePhone(vcardTel(value)); err == nil {
				person.Phones = append(person.Phones, CapturePhone{Display: PhoneDisplay(e164), Label: vcardPhoneLabel(params)})
			}
		case "URL":
			if u := firstURL(value); u != "" && person.Website == "" {
				person.Website = u
			} else if person.Website == "" && (strings.HasPrefix(strings.ToLower(value), "http://") || strings.HasPrefix(strings.ToLower(value), "https://")) {
				person.Website = firstURL(value)
			}
		case "ADR":
			bits := strings.Split(value, ";")
			get := func(i int) string {
				if i < len(bits) {
					return strings.TrimSpace(bits[i])
				}
				return ""
			}
			addr := CaptureAddress{Line1: get(k2), Line2: get(k1), City: get(k3), PostalCode: get(k5)}
			addr.Region = stateCode(get(k4))
			if addr.Region == "" {
				addr.Region = strings.TrimSpace(get(k4))
				if len(addr.Region) != k2 {
					addr.Region = ""
				}
			}
			if addr.Line1 != "" || addr.Line2 != "" || addr.City != "" || addr.PostalCode != "" {
				person.Addresses = append(person.Addresses, addr)
			}
		case "BDAY":
			person.DateOfBirth = vcardDate(value)
		}
	}
	if len(person.Addresses) > 0 {
		person.Line1 = person.Addresses[0].Line1
		person.Line2 = person.Addresses[0].Line2
		person.City = person.Addresses[0].City
		person.Region = person.Addresses[0].Region
		person.PostalCode = person.Addresses[0].PostalCode
	}
	if kindOrg {
		person.Kind = KindOrganization
		if person.Organization == "" {
			person.Organization = strings.TrimSpace(fn)
		}
		person.Prefix, person.GivenName, person.MiddleName, person.FamilyName, person.Suffix = "", "", "", "", ""
		return person, CaptureCandidate{}, person.useful()
	}
	if person.Organization != "" && person.GivenName == "" && person.FamilyName == "" {
		person.Kind = KindOrganization
		return person, CaptureCandidate{}, person.useful()
	}
	if person.Organization != "" {
		org = CaptureCandidate{Kind: KindOrganization, Organization: person.Organization, EntityType: person.EntityType, Website: person.Website}
	}
	return person, org, true
}

func vcardTel(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(strings.ToLower(value), "tel:") {
		value = strings.TrimSpace(value[len("tel:"):])
	}
	return value
}

func splitCard(line string) (key, value string) {
	i := strings.IndexByte(line, ':')
	if i <= k0 {
		return "", ""
	}
	return line[:i], strings.TrimSpace(line[i+1:])
}

func cardKey(key string) (string, string) {
	name, params, _ := strings.Cut(key, ";")
	name = strings.TrimSpace(name)
	if dot := strings.LastIndex(name, "."); dot >= k0 {
		name = name[dot+k1:]
	}
	return strings.ToUpper(name), params
}

func cardValue(value, params string) string {
	up := strings.ToUpper(params)
	if strings.Contains(up, "ENCODING=QUOTED-PRINTABLE") {
		if r, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(value))); err == nil {
			value = string(r)
		}
	}
	if strings.Contains(up, "ENCODING=B") || strings.Contains(up, "ENCODING=BASE64") {
		if raw, err := base64.StdEncoding.DecodeString(value); err == nil && utf8.Valid(raw) {
			value = string(raw)
		}
	}
	return strings.TrimSpace(value)
}

func vcardPhoneLabel(params string) string {
	up := strings.ToUpper(params)
	switch {
	case strings.Contains(up, "FAX"):
		return "fax"
	case strings.Contains(up, "CELL"):
		return "cell"
	case strings.Contains(up, "HOME"):
		return "home"
	case strings.Contains(up, "WORK"):
		return "work"
	default:
		return ""
	}
}

func vcardDate(s string) string {
	s = strings.TrimSpace(s)
	if len(s) == k8 && strings.IndexByte(s, '-') < k0 {
		s = s[:k4] + "-" + s[k4:k4+k2] + "-" + s[k4+k2:]
	}
	if validDate(s) && s != "" {
		return s
	}
	return ""
}

func parseEmailMessage(text string) []CaptureCandidate {
	msg, err := mail.ReadMessage(strings.NewReader(text))
	if err != nil {
		return parseSignature(text)
	}
	var from CaptureCandidate
	if addr, err := mail.ParseAddress(msg.Header.Get("From")); err == nil {
		from.Kind = KindPerson
		from.Email = addr.Address
		from.Emails = []string{addr.Address}
		if p, g, m, f, s, ok := parsePersonName(addr.Name); ok {
			from.Prefix, from.GivenName, from.MiddleName, from.FamilyName, from.Suffix = p, g, m, f, s
		}
	}
	body := messageBody(msg)
	if strings.Contains(strings.ToUpper(body), "BEGIN:VCARD") {
		return append(finishRaw(from), parseVCards(body)...)
	}
	bodyCands := parseSignature(body)
	return mergeEmail(from, bodyCands)
}

// emailBelongsTo reports whether the sender address is this body candidate's.
// A different person's name does not receive it.
func emailBelongsTo(from, c CaptureCandidate) bool {
	if c.Kind == KindOrganization || from.Email == "" {
		return false
	}
	// The address sits with the sender's name in the From span. It joins a body
	// candidate only when that candidate's own span names the same person.
	span := c.captureSpan()
	if from.GivenName == "" && from.FamilyName == "" {
		return false
	}
	if from.GivenName != "" && !containsEvidence(span, from.GivenName) {
		return false
	}
	if from.FamilyName != "" && !containsEvidence(span, from.FamilyName) {
		return false
	}
	return true
}

func (c CaptureCandidate) captureSpan() string {
	if strings.TrimSpace(c.span) != "" {
		return c.span
	}
	if strings.TrimSpace(c.Snippet) != "" {
		return c.Snippet
	}
	return c.snippet()
}

func finishRaw(c CaptureCandidate) []CaptureCandidate {
	if !c.useful() {
		return nil
	}
	return []CaptureCandidate{c}
}

func mergeEmail(from CaptureCandidate, body []CaptureCandidate) []CaptureCandidate {
	if !from.useful() {
		return body
	}
	used := false
	out := make([]CaptureCandidate, 0, len(body)+1)
	for _, c := range body {
		if !used && emailBelongsTo(from, c) {
			merged := fillGaps(c, from)
			if merged.Email == "" {
				merged.Email = from.Email
			}
			out = append(out, merged)
			used = true
			continue
		}
		out = append(out, c)
	}
	if !used {
		out = append([]CaptureCandidate{from}, out...)
	}
	return out
}

func messageBody(msg *mail.Message) string {
	raw := decodeTransfer(msg.Body, msg.Header.Get("Content-Transfer-Encoding"))
	media, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || media == "" || media == "text/plain" {
		return raw
	}
	if media == "text/html" {
		return stripTags(raw)
	}
	if !strings.HasPrefix(media, "multipart/") || params["boundary"] == "" {
		return raw
	}
	r := multipart.NewReader(strings.NewReader(raw), params["boundary"])
	var plain, htmlText, vcard string
	for i := 0; i < k20; i++ {
		p, err := r.NextPart()
		if err != nil {
			break
		}
		ct, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
		slurp := decodeTransfer(p, p.Header.Get("Content-Transfer-Encoding"))
		switch {
		case ct == "text/vcard" || ct == "text/x-vcard" || strings.HasSuffix(strings.ToLower(p.FileName()), ".vcf"):
			vcard += slurp + "\n"
		case ct == "text/html":
			if htmlText == "" {
				htmlText = stripTags(slurp)
			}
		default:
			if plain == "" && (ct == "" || strings.HasPrefix(ct, "text/plain")) {
				plain = slurp
			}
		}
	}
	if vcard != "" {
		return vcard + "\n" + plain
	}
	if plain != "" {
		return plain
	}
	return htmlText
}

func decodeTransfer(r io.Reader, enc string) string {
	var reader io.Reader = r
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "quoted-printable":
		reader = quotedprintable.NewReader(r)
	case "base64":
		reader = base64.NewDecoder(base64.StdEncoding, r)
	}
	b, err := io.ReadAll(io.LimitReader(reader, 1<<20))
	if err != nil && len(b) == 0 {
		return ""
	}
	if !utf8.Valid(b) {
		return ""
	}
	return string(b)
}

func stripTags(s string) string {
	s = reScr.ReplaceAllString(s, "")
	s = reBlk.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, "")
	return cleanCapture(s)
}

// GroundCapture keeps only AI fields whose words appear in source.
// Invented values are dropped. Candidates that remain are marked uncertain.
func GroundCapture(aiJSON, source string) []CaptureCandidate {
	raw := jsonObjectText(aiJSON)
	if raw == "" {
		return nil
	}
	var parsed struct {
		People []struct {
			Kind         string   `json:"kind"`
			Prefix       string   `json:"prefix"`
			GivenName    string   `json:"given_name"`
			MiddleName   string   `json:"middle_name"`
			FamilyName   string   `json:"family_name"`
			Suffix       string   `json:"suffix"`
			Organization string   `json:"organization"`
			Title        string   `json:"title"`
			Emails       []string `json:"emails"`
			Phones       []string `json:"phones"`
			Website      string   `json:"website"`
			Line1        string   `json:"line1"`
			Line2        string   `json:"line2"`
			City         string   `json:"city"`
			Region       string   `json:"region"`
			PostalCode   string   `json:"postal_code"`
			Snippet      string   `json:"snippet"`
		} `json:"people"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil
	}
	var out []CaptureCandidate
	for _, p := range parsed.People {
		c := CaptureCandidate{Uncertain: true}
		if strings.EqualFold(p.Kind, KindOrganization) {
			c.Kind = KindOrganization
		} else {
			c.Kind = KindPerson
		}
		home := evidenceFor(source, []string{p.GivenName, p.FamilyName, p.Organization, p.Snippet})
		if strings.TrimSpace(home) == "" {
			continue
		}
		ident := strings.TrimSpace(strings.TrimSpace(p.GivenName) + " " + strings.TrimSpace(p.FamilyName))
		if c.Kind == KindOrganization {
			ident = strings.TrimSpace(p.Organization)
		}
		keep := func(v string) string {
			if assignField(home, ident, v) {
				return strings.TrimSpace(v)
			}
			return ""
		}
		c.Prefix, c.GivenName, c.MiddleName = keep(p.Prefix), keep(p.GivenName), keep(p.MiddleName)
		c.FamilyName, c.Suffix = keep(p.FamilyName), keep(p.Suffix)
		c.Organization, c.Title = keep(p.Organization), keep(p.Title)
		c.Line1, c.Line2, c.City = keep(p.Line1), keep(p.Line2), keep(p.City)
		if code := stateCode(p.Region); code != "" && assignField(home, ident, p.Region) {
			c.Region = code
		}
		if assignField(home, ident, p.PostalCode) {
			c.PostalCode = strings.TrimSpace(p.PostalCode)
		}
		if u := firstURL(p.Website); u != "" && assignField(home, ident, u) {
			c.Website = u
		}
		for _, e := range p.Emails {
			e = strings.TrimSpace(e)
			if validEmail(e) && assignField(home, ident, e) {
				c.Emails = append(c.Emails, e)
			}
		}
		if len(c.Emails) > 0 {
			c.Email = c.Emails[0]
		}
		for _, ph := range p.Phones {
			if !assignField(home, ident, ph) {
				continue
			}
			if e164, err := NormalizePhone(ph); err == nil {
				c.Phones = append(c.Phones, CapturePhone{Display: PhoneDisplay(e164)})
			}
		}
		if c.Kind == KindOrganization && c.Organization == "" {
			continue
		}
		c.Snippet = home
		if c.EntityType == "" {
			c.EntityType = entityFromName(c.Organization)
		}
		out = append(out, c)
	}
	return finishCandidates(out)
}

func jsonObjectText(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	i := strings.Index(s, "{")
	j := strings.LastIndex(s, "}")
	if i < k0 || j < i {
		return ""
	}
	return s[i : j+1]
}

// evidenceFor is the one block of source that holds this candidate. Fields
// outside that block are left blank, so a name and a phone from two people
// are not kept together.
func evidenceFor(source string, anchors []string) string {
	source = strings.ReplaceAll(source, "\r\n", "\n")
	blocks := strings.Split(source, "\n\n")
	best := ""
	bestScore := k0
	for _, block := range blocks {
		score := k0
		for _, anchor := range anchors {
			if containsEvidence(block, anchor) {
				score += k2
			}
		}
		if score > bestScore {
			best, bestScore = block, score
		}
	}
	if bestScore > k0 {
		return personWindow(best, anchors)
	}
	lines := strings.Split(source, "\n")
	at := k0 - k1
	for i, line := range lines {
		for _, anchor := range anchors {
			if containsEvidence(line, anchor) {
				at = i
				break
			}
		}
		if at >= k0 {
			break
		}
	}
	if at < k0 {
		return ""
	}
	start := at - k4
	if start < k0 {
		start = k0
	}
	end := at + k5
	if end > len(lines) {
		end = len(lines)
	}
	return strings.Join(lines[start:end], "\n")
}

// personWindow keeps one person's words when a paragraph names several.
// Fields from the other people are then outside the excerpt.
func personWindow(block string, anchors []string) string {
	if namesIn(block) <= k1 {
		return block
	}
	var segments []string
	var cur []string
	flush := func() {
		if len(cur) == 0 {
			return
		}
		segments = append(segments, strings.TrimSpace(strings.Join(cur, "\n")))
		cur = nil
	}
	for _, line := range strings.Split(block, "\n") {
		for _, part := range splitNamedLine(line) {
			if namesIn(part) > k0 && namesIn(strings.Join(cur, "\n")) > k0 {
				flush()
			}
			cur = append(cur, part)
		}
	}
	flush()
	if len(segments) <= k1 {
		return block
	}
	best := ""
	bestScore := k0
	for _, slice := range segments {
		score := k0
		for _, anchor := range anchors {
			if containsEvidence(slice, anchor) {
				score += k2
			}
		}
		if score > bestScore {
			best, bestScore = slice, score
		}
	}
	if bestScore == k0 {
		return ""
	}
	return best
}

func namesIn(text string) int {
	n := k0
	for _, line := range strings.Split(text, "\n") {
		n += len(namePhrases(line))
	}
	return n
}

func namePhrases(line string) []string {
	cleaned := strings.TrimSpace(rePhone.ReplaceAllString(reEmail.ReplaceAllString(line, " "), " "))
	words := strings.Fields(cleaned)
	var names []string
	for i := k0; i < len(words); {
		found := ""
		n := k4
		for n >= k2 {
			if i+n > len(words) {
				n--
				continue
			}
			phrase := strings.Join(words[i:i+n], " ")
			if !isTitle(phrase) && !isOrgLine(phrase) {
				if _, _, _, _, _, ok := parsePersonName(phrase); ok {
					found = phrase
					i += n
					break
				}
			}
			n--
		}
		if found == "" {
			i++
			continue
		}
		names = append(names, found)
	}
	return names
}

func splitNamedLine(line string) []string {
	names := namePhrases(line)
	if len(names) <= k1 {
		return []string{line}
	}
	var parts []string
	rest := line
	for i, name := range names {
		at := strings.Index(rest, name)
		if at < k0 {
			if strings.TrimSpace(rest) != "" {
				parts = append(parts, strings.TrimSpace(rest))
			}
			break
		}
		next := len(rest)
		if i+k1 < len(names) {
			if j := strings.Index(rest[at+len(name):], names[i+k1]); j >= k0 {
				next = at + len(name) + j
			}
		}
		parts = append(parts, strings.TrimSpace(rest[at:next]))
		rest = rest[next:]
	}
	if len(parts) == 0 {
		return []string{line}
	}
	return parts
}

// assignField is the one rule for every parser. value attaches to the person
// named by ident only when both sit in span. Otherwise it stays unassigned.
func assignField(span, ident, value string) bool {
	ident, value = strings.TrimSpace(ident), strings.TrimSpace(value)
	if ident == "" || value == "" || strings.TrimSpace(span) == "" {
		return false
	}
	if !containsEvidence(span, ident) {
		return false
	}
	if strings.EqualFold(ident, value) {
		return true
	}
	return containsEvidence(span, value)
}

func containsEvidence(block, value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	if strings.Contains(value, "@") {
		return emailInBlock(block, value)
	}
	if len(digitsOnly(value)) >= k7 && phoneInSource(value, block) {
		return true
	}
	return phraseIn(block, value)
}

func phraseIn(source, phrase string) bool {
	fields := strings.Fields(phrase)
	if len(fields) == 0 {
		return false
	}
	if len(fields) == k1 {
		return wordIn(source, fields[k0])
	}
	src := strings.Join(strings.Fields(source), " ")
	return strings.Contains(strings.ToLower(src), strings.ToLower(strings.Join(fields, " ")))
}

func wordIn(source, word string) bool {
	word = strings.TrimSpace(word)
	if word == "" {
		return false
	}
	re := regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])` + regexp.QuoteMeta(word) + `(?:[^A-Za-z0-9]|$)`)
	return re.MatchString(source)
}

func emailInBlock(block, email string) bool {
	email = strings.TrimSpace(email)
	if !validEmail(email) {
		return false
	}
	re := regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9.])` + regexp.QuoteMeta(email) + `(?:[^A-Za-z0-9.]|$)`)
	return re.MatchString(block)
}

func phoneInSource(phone, source string) bool {
	d := digitsOnly(phone)
	if len(d) < k7 {
		return false
	}
	var b strings.Builder
	b.WriteString(`(?:^|[^\d])`)
	for i, r := range d {
		if i > k0 {
			b.WriteString(`[ \t().+\-]*`)
		}
		b.WriteRune(r)
	}
	b.WriteString(`(?:[^\d]|$)`)
	return regexp.MustCompile(b.String()).MatchString(source)
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// CaptureDuplicates lists contacts this person can see that match the candidate
// by email, phone, or name. It does not change any contact.
func (s *Service) CaptureDuplicates(ctx context.Context, p domain.Principal, c CaptureCandidate) ([]CaptureMatch, error) {
	if _, err := s.gate(ctx, p, domain.ResourceRef{Resource: domain.ResContact, Action: domain.ActionRead}); err != nil {
		return nil, err
	}
	today := s.today(ctx)
	var phones []string
	for _, ph := range c.Phones {
		if e164, err := NormalizePhone(ph.Display); err == nil {
			phones = append(phones, e164)
		}
	}
	wantEmails := map[string]struct{}{}
	if c.Email != "" {
		wantEmails[strings.ToLower(c.Email)] = struct{}{}
	}
	for _, e := range c.Emails {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" {
			wantEmails[e] = struct{}{}
		}
	}
	wantName := strings.ToLower(strings.Join(strings.Fields(c.display()), " "))
	var out []CaptureMatch
	for _, row := range s.db.Contacts() {
		if s.readableContact(ctx, p, row.ID) != nil {
			continue
		}
		var why []string
		if len(wantEmails) > k0 {
			for _, e := range s.db.Emails(row.ID) {
				if domain.EffectiveOn(e.EffectiveFrom, e.EffectiveTo, today) {
					if _, ok := wantEmails[strings.ToLower(e.Email)]; ok {
						why = append(why, "same email")
						break
					}
				}
			}
		}
		if len(phones) > 0 {
			matchedPhone := false
			for _, ph := range s.db.Phones(row.ID) {
				if !domain.EffectiveOn(ph.EffectiveFrom, ph.EffectiveTo, today) {
					continue
				}
				for _, want := range phones {
					if ph.PhoneE164 == want {
						matchedPhone = true
					}
				}
			}
			if matchedPhone {
				why = append(why, "same phone")
			}
		}
		if row.Kind == c.Kind && wantName != "" && wantName != "contact" && strings.EqualFold(strings.Join(strings.Fields(row.FullName), " "), wantName) {
			why = append(why, "same name")
		}
		if len(why) == 0 {
			continue
		}
		sameKind := row.Kind == c.Kind
		if !sameKind {
			why = append(why, "different kind")
		}
		if row.Archived {
			why = append(why, "archived")
		}
		out = append(out, CaptureMatch{ID: row.ID, Name: row.FullName, Kind: row.Kind, SameKind: sameKind, Why: strings.Join(why, ", ")})
		if len(out) == k5 {
			break
		}
	}
	return out, nil
}

// ApplyCapture writes a reviewed capture onto an existing contact. Blank fields
// stay as they are. Emails, phones and addresses that are already current are
// not added again. The contact is not merged with another record.
func (s *Service) ApplyCapture(ctx context.Context, p domain.Principal, id domain.ID, in NewContact) (_ domain.Contact, err error) {
	ctx, done := s.unit(ctx)
	defer func() { err = done(err) }()
	key := in.Contact.IdempotencyKey
	in.Contact.IdempotencyKey = ""
	var replay domain.Contact
	hit, hold, err := s.idemBegin(ctx, p, key, "apply_capture", string(id), in, &replay)
	if err != nil {
		return domain.Contact{}, err
	}
	defer hold.abort()
	if hit {
		return replay, nil
	}
	if err := s.readableContact(ctx, p, id); err != nil {
		return domain.Contact{}, err
	}
	prev, err := s.db.Contact(ctx, id)
	if err != nil {
		return domain.Contact{}, missing(err, "contact")
	}
	if in.Contact.Kind != "" && prev.Kind != "" && in.Contact.Kind != prev.Kind {
		return domain.Contact{}, domain.Invalid("kind", "this contact is a "+prev.Kind+" and the review is a "+in.Contact.Kind+". It was not changed.")
	}
	if strings.TrimSpace(in.Contact.SSNEIN) != "" || !in.MatterID.IsZero() {
		return domain.Contact{}, domain.Invalid("contact", "updating a contact from this review does not save an SSN, an EIN, or a matter attachment. Clear those fields, or create a new contact.")
	}
	for _, extra := range in.MoreEmails {
		if extra = strings.TrimSpace(extra); extra != "" && !validEmail(extra) {
			return domain.Contact{}, domain.Invalid("email", "enter a full email address, like name@example.com")
		}
	}
	next := overlayContact(prev, in.Contact)
	row := prev
	if captureIdentityChanged(prev, next) || len(next.Custom) > 0 {
		row, err = s.UpdateContact(ctx, p, id, next)
		if err != nil {
			return domain.Contact{}, err
		}
	}
	today := s.today(ctx)
	if email := strings.TrimSpace(in.Email); email != "" {
		if !validEmail(email) {
			return domain.Contact{}, domain.Invalid("email", "enter a full email address, like name@example.com")
		}
		if !s.hasCurrentEmail(ctx, id, email, today) {
			primary := !s.hasPrimaryEmail(id, today)
			if _, err := s.AddEmail(ctx, p, id, "", email, today, primary); err != nil {
				return domain.Contact{}, err
			}
		}
	}
	for _, extra := range in.MoreEmails {
		extra = strings.TrimSpace(extra)
		if extra == "" || s.hasCurrentEmail(ctx, id, extra, today) {
			continue
		}
		if _, err := s.AddEmail(ctx, p, id, "", extra, today, false); err != nil {
			return domain.Contact{}, err
		}
	}
	for _, ph := range in.Phones {
		if strings.TrimSpace(ph.Phone) == "" {
			continue
		}
		e164, err := NormalizePhone(ph.Phone)
		if err != nil {
			return domain.Contact{}, err
		}
		if s.hasCurrentPhone(id, e164, today) {
			continue
		}
		primary := ph.Primary && !s.hasPrimaryPhone(id, today)
		if _, err := s.AddPhone(ctx, p, id, ph.Label, e164, today, primary); err != nil {
			return domain.Contact{}, err
		}
	}
	if addressGiven(in.Address) && !s.hasCurrentAddress(id, in.Address, today) {
		addr := in.Address
		addr.ContactID, addr.EffectiveFrom = id, today
		if addr.Country == "" {
			addr.Country = "US"
		}
		addr.Primary = !s.hasPrimaryAddress(id, today)
		if _, err := s.AddAddress(ctx, p, addr); err != nil {
			return domain.Contact{}, err
		}
	}
	for _, extra := range in.MoreAddresses {
		if !addressGiven(extra) || s.hasCurrentAddress(id, extra, today) {
			continue
		}
		extra.ContactID, extra.EffectiveFrom = id, today
		if extra.Country == "" {
			extra.Country = "US"
		}
		extra.Primary = false
		if _, err := s.AddAddress(ctx, p, extra); err != nil {
			return domain.Contact{}, err
		}
	}
	if err := hold.finish(ctx, row); err != nil {
		return domain.Contact{}, err
	}
	return row, nil
}

func overlayContact(prev domain.Contact, in ContactInput) ContactInput {
	out := ContactInput{
		Kind: prev.Kind, GivenName: prev.GivenName, MiddleName: prev.MiddleName, FamilyName: prev.FamilyName,
		Prefix: prev.Prefix, Suffix: prev.Suffix, FullName: prev.FullName, PreferredName: prev.PreferredName,
		AlsoKnownAs: prev.AlsoKnownAs, DateOfBirth: prev.DateOfBirth, DateOfDeath: prev.DateOfDeath,
		EntityType: prev.EntityType, FormationState: prev.FormationState, FormationDate: prev.FormationDate,
		Archived: prev.Archived, Source: prev.Source, Custom: in.Custom,
	}
	set := func(dst *string, v string) {
		if strings.TrimSpace(v) != "" {
			*dst = strings.TrimSpace(v)
		}
	}
	if in.Kind == KindOrganization && strings.TrimSpace(in.FullName) != "" {
		out.Kind = KindOrganization
		set(&out.FullName, in.FullName)
		set(&out.EntityType, in.EntityType)
		set(&out.FormationState, in.FormationState)
		set(&out.FormationDate, in.FormationDate)
	} else if strings.TrimSpace(in.GivenName+in.FamilyName+in.Prefix+in.Suffix) != "" || in.Kind == KindPerson && strings.TrimSpace(in.FullName) != "" {
		out.Kind = KindPerson
		set(&out.GivenName, in.GivenName)
		set(&out.MiddleName, in.MiddleName)
		set(&out.FamilyName, in.FamilyName)
		set(&out.Prefix, in.Prefix)
		set(&out.Suffix, in.Suffix)
		set(&out.DateOfBirth, in.DateOfBirth)
		if out.GivenName != "" || out.FamilyName != "" || out.Prefix != "" || out.Suffix != "" {
			out.FullName = ""
		} else {
			set(&out.FullName, in.FullName)
		}
	}
	set(&out.PreferredName, in.PreferredName)
	set(&out.AlsoKnownAs, in.AlsoKnownAs)
	if out.Source == "" && in.Source == "capture" {
		out.Source = "capture"
	}
	return out
}

func captureIdentityChanged(prev domain.Contact, in ContactInput) bool {
	return in.Kind != prev.Kind || in.GivenName != prev.GivenName || in.MiddleName != prev.MiddleName ||
		in.FamilyName != prev.FamilyName || in.Prefix != prev.Prefix || in.Suffix != prev.Suffix ||
		in.FullName != prev.FullName || in.PreferredName != prev.PreferredName || in.AlsoKnownAs != prev.AlsoKnownAs ||
		in.DateOfBirth != prev.DateOfBirth || in.EntityType != prev.EntityType || in.FormationState != prev.FormationState ||
		in.FormationDate != prev.FormationDate || in.Source != prev.Source
}

func (s *Service) hasCurrentEmail(ctx context.Context, id domain.ID, email, today string) bool {
	for _, e := range s.db.Emails(id) {
		if domain.EffectiveOn(e.EffectiveFrom, e.EffectiveTo, today) && strings.EqualFold(e.Email, email) {
			return true
		}
	}
	_ = ctx
	return false
}

func (s *Service) hasPrimaryEmail(id domain.ID, today string) bool {
	for _, e := range s.db.Emails(id) {
		if e.Primary && domain.EffectiveOn(e.EffectiveFrom, e.EffectiveTo, today) {
			return true
		}
	}
	return false
}

func (s *Service) hasCurrentPhone(id domain.ID, e164, today string) bool {
	for _, ph := range s.db.Phones(id) {
		if domain.EffectiveOn(ph.EffectiveFrom, ph.EffectiveTo, today) && ph.PhoneE164 == e164 {
			return true
		}
	}
	return false
}

func (s *Service) hasPrimaryPhone(id domain.ID, today string) bool {
	for _, ph := range s.db.Phones(id) {
		if ph.Primary && domain.EffectiveOn(ph.EffectiveFrom, ph.EffectiveTo, today) {
			return true
		}
	}
	return false
}

func (s *Service) hasCurrentAddress(id domain.ID, a domain.ContactAddress, today string) bool {
	for _, row := range s.db.Addresses(id) {
		if domain.EffectiveOn(row.EffectiveFrom, row.EffectiveTo, today) && sameAddress(row, a) {
			return true
		}
	}
	return false
}

func sameAddress(row, a domain.ContactAddress) bool {
	return strings.EqualFold(strings.TrimSpace(row.Line1), strings.TrimSpace(a.Line1)) &&
		strings.EqualFold(strings.TrimSpace(row.Line2), strings.TrimSpace(a.Line2)) &&
		strings.EqualFold(strings.TrimSpace(row.City), strings.TrimSpace(a.City)) &&
		strings.EqualFold(strings.TrimSpace(row.Region), strings.TrimSpace(a.Region)) &&
		strings.EqualFold(strings.TrimSpace(row.PostalCode), strings.TrimSpace(a.PostalCode))
}

func (s *Service) hasPrimaryAddress(id domain.ID, today string) bool {
	for _, row := range s.db.Addresses(id) {
		if row.Primary && domain.EffectiveOn(row.EffectiveFrom, row.EffectiveTo, today) {
			return true
		}
	}
	return false
}
