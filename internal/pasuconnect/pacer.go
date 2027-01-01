package pasuconnect

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // PACER's own codes are made with it (RFC 6238)
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PACER's case search, as its own guides describe it. It bills each page of results, so every
// search waits for a person's yes. Nothing here reads a docket or a document: those cost more.

const (
	pacerAddress = "https://pcl.uscourts.gov/pcl-public-api/rest"
	pacerLogin   = "https://pacer.login.uscourts.gov/services/cso-auth"

	toolFindCases  = "find_cases"
	toolFindPeople = "find_people"
)

// Login is how a firm gets into PACER.
type Login struct {
	Name     string `json:"name"`
	Password string `json:"password"`
	// Secret makes the sign-in codes, for an account that asks for them.
	Secret     string `json:"secret,omitempty"`
	ClientCode string `json:"client_code,omitempty"`
	// Redaction is the firm's own statement that it follows the redaction rules, which PACER
	// asks of an account that can file.
	Redaction bool `json:"redaction,omitempty"`
}

func pacerTools() []Tool {
	field := func(about string) map[string]any { return map[string]any{"type": "string", "description": about} }
	list := func(about string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": about}
	}
	page := map[string]any{"type": "integer", "description": "Which page of results, from 1. Each page is billed. Leave out for the first."}
	kinds := map[string]any{"type": "string", "enum": []string{"ap", "bk", "cr", "cv", "mdl"}, "description": "ap appeals, bk bankruptcy, cr criminal, cv civil, mdl multidistrict"}
	schema := func(props map[string]any) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"type": "object", "properties": props})
		return raw
	}
	return []Tool{
		{Name: toolFindCases, Title: "Find federal cases", SaysReads: true, Cents: domain.PacerPageCents,
			About: "Searches cases in every federal court by number, title or date. Gives up to 54 cases a page, with the court, number, title and dates. It reads no dockets or documents.",
			Schema: schema(map[string]any{"case_number": field("Such as 2:25-cv-00041"), "case_title": field("How the title starts, such as Smith v."),
				"jurisdiction": kinds, "courts": list("PACER court IDs, such as moedc, mowdc, moebke"), "filed_from": field("YYYY-MM-DD"), "filed_to": field("YYYY-MM-DD"), "page": page})},
		{Name: toolFindPeople, Title: "Find a person or company in federal court", SaysReads: true, Cents: domain.PacerPageCents,
			About: "Searches the parties of cases in every federal court by name. For a company, give its name as last_name. Gives up to 54 a page.",
			Schema: schema(map[string]any{"last_name": field("Last name, or a company's name. Needed."), "first_name": field("First name"), "middle_name": field("Middle name"),
				"exact": map[string]any{"type": "boolean", "description": "Only this exact name"}, "jurisdiction": kinds, "courts": list("PACER court IDs, such as moedc, mowdc, moebke"),
				"year_from": field("First year, such as 2020"), "year_to": field("Last year"), "page": page})},
	}
}

// PacerURLs are where PACER is. A test plays it somewhere else.
type PacerURLs struct{ Login, Search string }

func (p PacerURLs) login() string  { return cmp.Or(p.Login, pacerLogin) }
func (p PacerURLs) search() string { return cmp.Or(p.Search, pacerAddress) }

// pacerSignIn gets a token for the searches that follow.
func (s *Service) pacerSignIn(ctx context.Context, private bool, in Login) (string, error) {
	u, err := url.Parse(s.Pacer.login())
	if err != nil {
		return "", err
	}
	body := map[string]any{"loginId": in.Name, "password": in.Password}
	if in.ClientCode != "" {
		body["clientCode"] = in.ClientCode
	}
	if in.Redaction {
		body["redactFlag"] = "1"
	}
	if in.Secret != "" {
		code, err := timeCode(in.Secret, s.Now())
		if err != nil {
			return "", err
		}
		body["otpCode"] = code
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	res, err := s.Wire.send(ctx, http.MethodPost, u, private, domain.ConnectHelloWait, http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}}, raw, nil)
	if err != nil {
		return "", err
	}
	var out struct {
		Token  string `json:"nextGenCSO"`
		Result string `json:"loginResult"`
		Why    string `json:"errorDescription"`
	}
	if json.Unmarshal(res.body, &out) != nil {
		return "", Problem{ProblemAnswer, "PACER didn't answer the sign-in properly. Try again later."}
	}
	switch {
	case out.Result == "0" && out.Token != "":
		return out.Token, nil
	case out.Result == "1":
		return "", Problem{ProblemKey, "This account can file, so PACER wants your statement about redaction. Tick that box and try again."}
	case out.Result == "13" && in.Secret == "":
		return "", Problem{ProblemKey, "PACER refused the username or password. If the account asks for a code from an app, add its setup key as well."}
	}
	return "", Problem{ProblemKey, "PACER refused the sign-in: " + cut(plain(cmp.Or(out.Why, "no reason given")), domain.ConnectFieldChars)}
}

// timeCode is the six digits that an authenticator app would show now.
func timeCode(secret string, now time.Time) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(secret, " ", ""), "-", ""), "=")))
	if err != nil || len(key) == 0 {
		return "", domain.Invalid("secret", "That isn't the setup key of an authenticator app. It is letters A to Z and digits 2 to 7.")
	}
	mac := hmac.New(sha1.New, key)
	_ = binary.Write(mac, binary.BigEndian, now.Unix()/domain.PacerCodeSeconds)
	sum := mac.Sum(nil)
	at := sum[len(sum)-1] & 0x0f
	n := (binary.BigEndian.Uint32(sum[at:]) & math.MaxInt32) % uint32(math.Pow10(domain.PacerCodeDigits))
	return fmt.Sprintf("%0*d", domain.PacerCodeDigits, n), nil
}

// pacerAsk turns what Pasu wrote into what PACER takes. Nothing else is passed on.
func pacerAsk(t Tool, with map[string]any) (string, map[string]any, string, error) {
	text := func(name string) string { s, _ := with[name].(string); return strings.TrimSpace(s) }
	out := map[string]any{}
	put := func(to, from string) {
		if v := text(from); v != "" {
			out[to] = v
		}
	}
	var courts []string
	many, _ := with["courts"].([]any)
	for _, c := range many {
		if s, ok := c.(string); ok && s != "" {
			courts = append(courts, s)
		}
	}
	if len(courts) > 0 {
		out["courtId"] = courts
	}
	put("jurisdictionType", "jurisdiction")
	page := "0" // PACER counts from zero
	if n, ok := with["page"].(float64); ok && n > float64(one) && n < math.MaxInt16 {
		page = strconv.Itoa(int(n) - 1)
	}
	if t.Name == toolFindPeople {
		for to, from := range map[string]string{"lastName": "last_name", "firstName": "first_name", "middleName": "middle_name", "caseYearFrom": "year_from", "caseYearTo": "year_to"} {
			put(to, from)
		}
		if out["lastName"] == nil {
			return "", nil, "", Problem{ProblemAnswer, "PACER needs a last name, or a company's name."}
		}
		if yes, _ := with["exact"].(bool); yes {
			out["exactNameMatch"] = true
		}
		return "/parties/find", out, page, nil
	}
	for to, from := range map[string]string{"caseNumberFull": "case_number", "caseTitle": "case_title", "dateFiledFrom": "filed_from", "dateFiledTo": "filed_to"} {
		put(to, from)
	}
	if out["caseNumberFull"] == nil && out["caseTitle"] == nil {
		return "", nil, "", Problem{ProblemAnswer, "PACER needs a case number, or how the title starts."}
	}
	return "/cases/find", out, page, nil
}

func (s *Service) usePacer(ctx context.Context, c Connection, key *secret, t Tool, with map[string]any) (Back, error) {
	path, ask, page, err := pacerAsk(t, with)
	if err != nil {
		return Back{}, err
	}
	u, err := url.Parse(s.Pacer.search() + path + "?page=" + page)
	if err != nil {
		return Back{}, err
	}
	raw, err := json.Marshal(ask)
	if err != nil {
		return Back{}, err
	}
	fresh := key.Token == ""
	for {
		if key.Token == "" {
			if key.Token, err = s.pacerSignIn(ctx, c.Private, key.Login); err != nil {
				return Back{}, err
			}
		}
		h := http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}}
		h.Set("X-NEXT-GEN-CSO", key.Token)
		if key.Login.ClientCode != "" {
			h.Set("X-CLIENT-CODE", key.Login.ClientCode)
		}
		res, err := s.Wire.send(ctx, http.MethodPost, u, c.Private, domain.ConnectWait, h, raw, nil)
		if err != nil {
			return Back{}, err
		}
		if next := res.header.Get("X-NEXT-GEN-CSO"); next != "" {
			key.Token = next
		}
		switch {
		case res.status == http.StatusUnauthorized && !fresh: // the token ran out
			key.Token, fresh = "", true
			continue
		case res.status == http.StatusNotAcceptable || res.status == http.StatusBadRequest:
			return Back{}, Problem{ProblemAnswer, "PACER didn't understand that search. Check the case number, the dates and the court."}
		case res.status >= http.StatusMultipleChoices:
			return Back{}, Problem{ProblemAnswer, "PACER answered with an error. Try again later."}
		}
		return pacerBack(res.body)
	}
}

type pacerCase struct {
	Court  string `json:"courtId"`
	Number string `json:"caseNumberFull"`
	Title  string `json:"caseTitle"`
	Filed  string `json:"dateFiled"`
	Closed string `json:"effectiveDateClosed"`
	Nature string `json:"natureOfSuit"`
}

func (c pacerCase) line() string {
	out := c.Court + " " + c.Number + ", " + c.Title
	for _, part := range []struct{ name, value string }{{"filed", c.Filed}, {"closed", c.Closed}, {"nature of suit", c.Nature}} {
		if part.value != "" {
			out += ", " + part.name + " " + part.value
		}
	}
	return out
}

func pacerBack(raw []byte) (Back, error) {
	var in struct {
		Receipt struct {
			Fee any `json:"searchFee"`
		} `json:"receipt"`
		Page struct {
			Number int64 `json:"number"`
			Pages  int64 `json:"totalPages"`
			Total  int64 `json:"totalElements"`
		} `json:"pageInfo"`
		Content []struct {
			pacerCase
			Last  string     `json:"lastName"`
			First string     `json:"firstName"`
			Role  string     `json:"partyRole"`
			Case  *pacerCase `json:"courtCase"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return Back{}, Problem{ProblemAnswer, "PACER's answer makes no sense to Togavsu. It may have been billed."}
	}
	lines := []string{fmt.Sprintf("%d found. Page %d of %d.", in.Page.Total, in.Page.Number+1, max(in.Page.Pages, int64(one)))}
	for _, c := range in.Content {
		line := c.line()
		if c.Case != nil {
			line = strings.TrimSpace(c.First+" "+c.Last) + " (" + c.Role + "): " + c.Case.line()
		}
		lines = append(lines, "- "+line)
	}
	back := Back{Text: strings.Join(lines, "\n")}
	// The receipt is the price, never Togavsu's own sum.
	if fee, err := strconv.ParseFloat(strings.TrimPrefix(strings.TrimSpace(fmt.Sprint(in.Receipt.Fee)), "$"), 64); err == nil {
		back.Cents, back.Billed = int64(math.Round(fee*100)), true
	}
	return back, nil
}
