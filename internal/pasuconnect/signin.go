package pasuconnect

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Signing in on a service's own site (OAuth). The administrator signs in there, in their own
// browser, and Togavsu gets a token that it keeps sealed. It never sees the password.

// secret is what gets Togavsu in. It is sealed in a row of its own and never shown again.
type secret struct {
	Key string `json:"key,omitempty"`
	// Token and Refresh come from a sign-in. Token is also PACER's, between searches.
	Token   string `json:"token,omitempty"`
	Refresh string `json:"refresh,omitempty"`
	Until   int64  `json:"until,omitempty"`
	Client  client `json:"client"`
	Login   Login  `json:"login"`
}

// client is how the service knows Togavsu.
type client struct {
	ID       string `json:"id,omitempty"`
	Secret   string `json:"secret,omitempty"`
	Basic    bool   `json:"basic,omitempty"`
	Issuer   string `json:"issuer,omitempty"`
	TokenURL string `json:"token_url,omitempty"`
	Resource string `json:"resource,omitempty"`
	Own      bool   `json:"own,omitempty"` // the administrator gave it
}

// pending is a sign-in between leaving for the service's page and coming back from it.
type pending struct {
	connection string
	actor      domain.ID
	verifier   string
	back       string
	client     client
	until      time.Time
}

type signInServer struct {
	Issuer       string   `json:"issuer"`
	Authorize    string   `json:"authorization_endpoint"`
	Token        string   `json:"token_endpoint"`
	Register     string   `json:"registration_endpoint"`
	Proofs       []string `json:"code_challenge_methods_supported"`
	TokenMethods []string `json:"token_endpoint_auth_methods_supported"`
	Scopes       []string `json:"scopes_supported"`
}

var noSignIn = Problem{ProblemSignIn, "This service doesn't say how to sign in, so it needs a key instead."}

// fetch reads one small JSON document of the service's sign-in. Away from the firm's own
// network it has to be a public https address, whatever the service says.
func (s *Service) fetch(ctx context.Context, c Connection, at string, into any) bool {
	u, err := url.Parse(at)
	if err != nil || !s.nearby(c, u) {
		return false
	}
	res, err := s.Wire.send(ctx, http.MethodGet, u, c.Private, domain.ConnectHelloWait, http.Header{"Accept": {"application/json"}}, nil, nil)
	return err == nil && res.status == http.StatusOK && json.Unmarshal(res.body, into) == nil
}

// nearby allows an address that a service names: any public one for a public service, and for
// one on the firm's network only the same computer.
func (s *Service) nearby(c Connection, u *url.URL) bool {
	own, err := url.Parse(c.URL)
	return err == nil && u.User == nil && u.Host != "" && (!c.Private && u.Scheme == "https" || c.Private && u.Hostname() == own.Hostname() && (u.Scheme == "https" || u.Scheme == own.Scheme))
}

// signInPlace finds where to sign in to a service, as the protocol says to look.
func (s *Service) signInPlace(ctx context.Context, c Connection) (signInServer, string, string, error) {
	nowhere := func() (signInServer, string, string, error) { return signInServer{}, "", "", noSignIn }
	u, err := url.Parse(c.URL)
	if err != nil {
		return nowhere()
	}
	ask := mcpServer{wire: s.Wire, url: u, private: c.Private, legacy: true}
	_, _ = ask.list(ctx) // it is turned away, and told where to go
	var about struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
		Scopes   []string `json:"scopes_supported"`
	}
	places := []string{u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource" + strings.TrimRight(u.Path, "/"), u.Scheme + "://" + u.Host + "/.well-known/oauth-protected-resource"}
	if at := inChallenge(ask.challenge, "resource_metadata"); at != "" {
		places = append([]string{at}, places...)
	}
	for _, at := range places {
		if s.fetch(ctx, c, at, &about) && len(about.Servers) > 0 {
			break
		}
	}
	issuer := u.Scheme + "://" + u.Host // an older server is its own place to sign in
	if len(about.Servers) > 0 {
		issuer = about.Servers[0]
	}
	if about.Resource == "" {
		about.Resource = c.URL
	} else if r, err := url.Parse(about.Resource); err != nil || !strings.EqualFold(r.Host, u.Host) {
		return nowhere() // a token for somewhere else
	}
	i, err := url.Parse(issuer)
	if err != nil {
		return nowhere()
	}
	root, path := i.Scheme+"://"+i.Host, strings.TrimRight(i.Path, "/")
	for _, at := range []string{root + "/.well-known/oauth-authorization-server" + path, root + "/.well-known/openid-configuration" + path, root + path + "/.well-known/openid-configuration"} {
		var place signInServer
		if !s.fetch(ctx, c, at, &place) || strings.TrimRight(place.Issuer, "/") != strings.TrimRight(issuer, "/") || !slices.Contains(place.Proofs, "S256") {
			continue
		}
		page, err := url.Parse(place.Authorize)
		if err != nil || !s.nearby(c, page) {
			continue
		}
		scope := inChallenge(ask.challenge, "scope")
		if scope == "" {
			scope = strings.Join(about.Scopes, " ")
		}
		return place, about.Resource, scope, nil
	}
	return nowhere()
}

// inChallenge reads one value of a WWW-Authenticate header.
func inChallenge(header, name string) string {
	m := regexp.MustCompile(`(?i)\b` + name + `="([^"]*)"`).FindStringSubmatch(header)
	for i, part := range m {
		if i > none {
			return part
		}
	}
	return ""
}

func random() string { return rand.Text() + rand.Text() }

// StartSignIn gives the page where the administrator signs in. back is the address on the
// firm's own site that the service sends them to afterwards.
func (s *Service) StartSignIn(ctx context.Context, actor domain.ID, id, back string) (string, error) {
	c, key, err := s.open(ctx, id)
	if err != nil {
		return "", err
	}
	if c.Auth != AuthSignIn {
		return "", domain.Conflict("This connection doesn't use a sign-in.")
	}
	place, resource, scope, err := s.signInPlace(ctx, c)
	if err != nil {
		return "", err
	}
	known := key.Client
	if !known.Own {
		if known, err = s.introduce(ctx, c, place, back); err != nil {
			return "", err
		}
	}
	known.Issuer, known.TokenURL, known.Resource = place.Issuer, place.Token, resource
	state, verifier := random(), random()
	sum := sha256.Sum256([]byte(verifier))
	s.mu.Lock()
	for k, p := range s.waiting {
		if s.Now().After(p.until) {
			delete(s.waiting, k)
		}
	}
	if s.waiting == nil {
		s.waiting = map[string]pending{}
	}
	s.waiting[state] = pending{connection: id, actor: actor, verifier: verifier, back: back, client: known, until: s.Now().Add(domain.ConnectSignInWait)}
	s.mu.Unlock()
	page, err := url.Parse(place.Authorize)
	if err != nil {
		return "", noSignIn
	}
	q := page.Query()
	for k, v := range map[string]string{"response_type": "code", "client_id": known.ID, "redirect_uri": back, "state": state, "code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]),
		"code_challenge_method": "S256", "resource": resource, "scope": scope} {
		if v != "" {
			q.Set(k, v)
		}
	}
	page.RawQuery = q.Encode()
	return page.String(), nil
}

// introduce tells the service about Togavsu, so that its page can name who asks.
func (s *Service) introduce(ctx context.Context, c Connection, place signInServer, back string) (client, error) {
	u, err := url.Parse(place.Register)
	if place.Register == "" || err != nil || !s.nearby(c, u) {
		return client{}, Problem{ProblemSignIn, "This service wants to know Togavsu first. Make an app on its site, with this address to come back to: " + back + ". Then add the connection again with that app's ID."}
	}
	raw, err := json.Marshal(map[string]any{"client_name": "Togavsu", "redirect_uris": []string{back}, "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": "none", "application_type": "web"})
	if err != nil {
		return client{}, err
	}
	res, err := s.Wire.send(ctx, http.MethodPost, u, c.Private, domain.ConnectHelloWait, http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}}, raw, nil)
	if err != nil {
		return client{}, err
	}
	var out struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
		Method string `json:"token_endpoint_auth_method"`
	}
	if res.status >= http.StatusMultipleChoices || json.Unmarshal(res.body, &out) != nil || out.ID == "" {
		return client{}, Problem{ProblemSignIn, "The service wouldn't let Togavsu ask for a sign-in. Try again later, or use a key."}
	}
	return client{ID: out.ID, Secret: out.Secret, Basic: out.Secret != "" && (out.Method == "" || out.Method == "client_secret_basic")}, nil
}

// FinishSignIn takes what the service's page sent back, once, for the person who started it.
// What went wrong stays with the connection, for the page to say.
func (s *Service) FinishSignIn(ctx context.Context, actor domain.ID, q url.Values) (string, error) {
	id, err := s.finish(ctx, actor, q)
	if err != nil && id != "" {
		if _, noted := s.edit(ctx, actor, id, func(c *Connection) error { c.Problem = Words(err); return nil }); noted != nil {
			return id, noted
		}
	}
	return id, err
}

func (s *Service) finish(ctx context.Context, actor domain.ID, q url.Values) (string, error) {
	state := q.Get("state")
	s.mu.Lock()
	p, ok := s.waiting[state]
	delete(s.waiting, state)
	s.mu.Unlock()
	if !ok || p.actor != actor || s.Now().After(p.until) {
		return "", Problem{ProblemSignIn, "That sign-in took too long or was started somewhere else. Press Sign in again."}
	}
	if iss := q.Get("iss"); iss != "" && iss != p.client.Issuer {
		return p.connection, Problem{ProblemSignIn, "The answer came from another place than the sign-in went to, so Togavsu didn't use it."}
	}
	if q.Get("code") == "" {
		return p.connection, Problem{ProblemSignIn, "The sign-in was stopped on the service's page. Nothing is connected."}
	}
	c, key, err := s.open(ctx, p.connection)
	if err != nil {
		return p.connection, err
	}
	key.Client = p.client
	if err := s.token(ctx, c, &key, url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "redirect_uri": {p.back}, "code_verifier": {p.verifier}}); err != nil {
		return p.connection, err
	}
	if err := s.keep(ctx, actor, c.ID, key); err != nil {
		return p.connection, err
	}
	_, err = s.Look(ctx, actor, c.ID)
	return p.connection, err
}

// token asks for a token, with the code of a sign-in or to renew one.
func (s *Service) token(ctx context.Context, c Connection, key *secret, form url.Values) error {
	u, err := url.Parse(key.Client.TokenURL)
	if err != nil || !s.nearby(c, u) {
		return noSignIn
	}
	h := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Accept": {"application/json"}}
	if key.Client.Resource != "" {
		form.Set("resource", key.Client.Resource)
	}
	if key.Client.Basic {
		h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(key.Client.ID)+":"+url.QueryEscape(key.Client.Secret))))
	} else {
		form.Set("client_id", key.Client.ID)
		if key.Client.Secret != "" {
			form.Set("client_secret", key.Client.Secret)
		}
	}
	res, err := s.Wire.send(ctx, http.MethodPost, u, c.Private, domain.ConnectHelloWait, h, []byte(form.Encode()), nil)
	if err != nil {
		return err
	}
	var out struct {
		Token   string `json:"access_token"`
		Type    string `json:"token_type"`
		Refresh string `json:"refresh_token"`
		Seconds int64  `json:"expires_in"`
	}
	if res.status >= http.StatusInternalServerError {
		return Problem{ProblemAnswer, "The service couldn't finish the sign-in just now. Try again in a moment."}
	}
	if res.status != http.StatusOK || json.Unmarshal(res.body, &out) != nil || out.Token == "" || out.Type != "" && !strings.EqualFold(out.Type, "bearer") {
		return Problem{ProblemSignIn, "The sign-in has ended. An administrator has to sign in again."}
	}
	key.Token, key.Until = out.Token, int64(none)
	if out.Refresh != "" {
		key.Refresh = out.Refresh
	}
	if out.Seconds > int64(none) {
		key.Until = s.Now().Unix() + out.Seconds
	}
	return nil
}
