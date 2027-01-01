package pasuconnect

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

const (
	rowPrefix = "pasu.private.connect."
	rowList   = rowPrefix + "list"
)

func secretRow(id string) string { return rowPrefix + "secret." + id }
func usesRow(id string) string   { return rowPrefix + "uses." + id }

// Secret selects the rows that are sealed: all of them, since a name alone can say a lot.
func Secret(key string) bool { return strings.HasPrefix(key, rowPrefix) }

// Service keeps the firm's connections and uses them.
type Service struct {
	// Rows opens the sealed settings rows.
	Rows  func(context.Context) (*settings.SealingStore, error)
	Now   func() time.Time
	Wire  Wire
	Pacer PacerURLs

	mu      sync.Mutex
	waiting map[string]pending
	turns   sync.Map // connection ID -> *sync.Mutex, for what may not happen twice at once
}

// List reads the connections, in the order they were added.
func (s *Service) List(ctx context.Context) ([]Connection, error) {
	rows, err := s.Rows(ctx)
	if err != nil {
		return nil, err
	}
	return list(ctx, rows)
}

func list(ctx context.Context, rows settings.Store) ([]Connection, error) {
	out := []Connection{}
	raw, found, err := rows.Get(ctx, rowList)
	if err != nil || !found {
		return out, err
	}
	err = json.Unmarshal([]byte(raw), &out)
	return out, err
}

// Get reads one connection.
func (s *Service) Get(ctx context.Context, id string) (Connection, error) {
	all, err := s.List(ctx)
	if err != nil {
		return Connection{}, err
	}
	for _, c := range all {
		if c.ID == id {
			return c, nil
		}
	}
	return Connection{}, domain.NotFound("connection")
}

// open reads a connection with what gets Togavsu in.
func (s *Service) open(ctx context.Context, id string) (Connection, secret, error) {
	c, err := s.Get(ctx, id)
	if err != nil {
		return c, secret{}, err
	}
	var key secret
	rows, err := s.Rows(ctx)
	if err != nil {
		return c, key, err
	}
	raw, found, err := rows.Get(ctx, secretRow(id))
	if err == nil && found {
		err = json.Unmarshal([]byte(raw), &key)
	}
	return c, key, err
}

func (s *Service) keep(ctx context.Context, actor domain.ID, id string, key secret) error {
	rows, err := s.Rows(ctx)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(key)
	if err != nil {
		return err
	}
	return rows.Put(ctx, secretRow(id), string(raw), s.Now(), actor)
}

// edit changes one connection while nobody else can.
func (s *Service) edit(ctx context.Context, actor domain.ID, id string, change func(*Connection) error) (Connection, error) {
	var out Connection
	err := s.write(ctx, actor, func(all []Connection) ([]Connection, error) {
		at := slices.IndexFunc(all, func(c Connection) bool { return c.ID == id })
		if at < none {
			return nil, domain.NotFound("connection")
		}
		if err := change(&all[at]); err != nil {
			return nil, err
		}
		out = all[at]
		return all, nil
	})
	return out, err
}

func (s *Service) write(ctx context.Context, actor domain.ID, change func([]Connection) ([]Connection, error)) error {
	rows, err := s.Rows(ctx)
	if err != nil {
		return err
	}
	return rows.Transact(ctx, func(tx settings.Store) error {
		all, err := list(ctx, tx)
		if err != nil {
			return err
		}
		if all, err = change(all); err != nil {
			return err
		}
		raw, err := json.Marshal(all)
		if err != nil {
			return err
		}
		return tx.Put(ctx, rowList, string(raw), s.Now(), actor)
	})
}

// New is what an administrator gives to add a connection.
type New struct {
	Card    string `json:"card"`
	Name    string `json:"name"`
	Address string `json:"address"`
	Auth    string `json:"auth"`
	Key     string `json:"key"`
	// Header and Prefix are for a service that wants its key somewhere unusual.
	Header      string `json:"key_header"`
	Prefix      string `json:"key_prefix"`
	PrivacyLink string `json:"privacy_link"`
	AppID       string `json:"app_id"`
	AppSecret   string `json:"app_secret"`
	Login       *Login `json:"login"`
}

// Add asks the service what it can do and keeps the connection. Of a firm's own server nothing
// is on yet. One that wants a sign-in is kept as not ready, until that is done.
func (s *Service) Add(ctx context.Context, actor domain.ID, in New) (Connection, error) {
	c := Connection{Card: in.Card, Name: plain(in.Name), Auth: in.Auth, Header: "Authorization", Prefix: "Bearer ", CreatedAt: s.Now().UnixMicro(), Everyone: true}
	card, ready := CardOf(in.Card)
	if ready {
		c.Kind, c.URL, c.Auth, c.About, c.Privacy = card.kind, card.url, card.Auth, card.About, card.Privacy
		c.Name, c.Prefix = cmp.Or(c.Name, card.Name), cmp.Or(card.prefix, c.Prefix)
		if c.Kind == KindPacer {
			c.URL = s.Pacer.search()
		}
	} else {
		if in.Card != "" {
			return c, domain.NotFound("service")
		}
		c.Card, c.Kind, c.URL = "own", KindMCP, strings.TrimSpace(in.Address)
		if in.Header != "" {
			if !headerName(in.Header) {
				return c, domain.Invalid("key_header", "That can't be the name of a header.")
			}
			c.Header, c.Prefix = in.Header, in.Prefix
		}
		var err error
		if c.Privacy.Link, err = PolicyLink(in.PrivacyLink); err != nil {
			return c, err
		}
	}
	if !slices.Contains([]string{AuthNone, AuthKey, AuthSignIn, AuthPacer}, c.Auth) || c.Auth == AuthPacer && !ready {
		return c, domain.Invalid("auth", "Say how Togavsu gets in.")
	}
	key := secret{Key: strings.TrimSpace(in.Key)}
	if c.Auth == AuthKey && key.Key == "" {
		return c, domain.Invalid("key", "Paste the key.")
	}
	if strings.ContainsAny(key.Key+in.Prefix, "\r\n") || strings.ContainsAny(key.Key, " \t") {
		return c, domain.Invalid("key", "A key has no spaces. Copy it again.")
	}
	if in.AppID != "" {
		key.Client = client{ID: strings.TrimSpace(in.AppID), Secret: strings.TrimSpace(in.AppSecret), Own: true}
	}
	if c.Auth == AuthPacer {
		if in.Login == nil || in.Login.Name == "" || in.Login.Password == "" {
			return c, domain.Invalid("login", "Type your PACER username and password.")
		}
		key.Login = *in.Login
	}
	u, err := address(c.URL)
	if err != nil {
		return c, err
	}
	c.URL = u.String()
	if _, c.Private, err = s.Wire.peers(ctx, u); err != nil {
		return c, err
	}
	if c.Name == "" {
		c.Name = u.Hostname()
	}
	c.Name = cut(c.Name, domain.ConnectNameChars)
	if c.Auth != AuthSignIn {
		if err := s.look(ctx, &c, &key); err != nil {
			return c, err
		}
		c.Ready = true
		for i := range c.Tools {
			c.Tools[i].On = slices.Contains(card.on, c.Tools[i].Name)
		}
	}
	err = s.write(ctx, actor, func(all []Connection) ([]Connection, error) {
		used := func(field func(Connection) string, v string) bool {
			return slices.ContainsFunc(all, func(x Connection) bool { return strings.EqualFold(field(x), v) })
		}
		if used(func(x Connection) string { return x.Name }, c.Name) {
			return nil, domain.Conflict("There is a connection named " + c.Name + " already. Give this one another name.")
		}
		c.ID = IDFor(c.Name, func(id string) bool { return used(func(x Connection) string { return x.ID }, id) })
		return append(all, c), nil
	})
	if err != nil {
		return c, err
	}
	return c, s.keep(ctx, actor, c.ID, key)
}

// look asks a service what it can do now.
func (s *Service) look(ctx context.Context, c *Connection, key *secret) error {
	u, err := address(c.URL)
	if err != nil {
		return err
	}
	var tools []Tool
	switch c.Kind {
	case KindPacer:
		if key.Token, err = s.pacerSignIn(ctx, c.Private, key.Login); err != nil { // signing in costs nothing
			return err
		}
		tools = pacerTools()
	case KindAPI:
		_, tools, err = s.describe(ctx, c, u)
	default:
		m := s.server(*c, *key, u)
		m.legacy = false
		if tools, err = m.tools(ctx); err == nil {
			c.Legacy = m.legacy
			break
		}
		var why Problem
		if !errors.As(err, &why) || why.Kind != ProblemOther || c.Kind == KindMCP && len(c.Tools) > 0 {
			break
		}
		var title string
		if title, tools, err = s.describe(ctx, c, u); err == nil {
			c.Kind, c.About = KindAPI, title
		}
	}
	if err != nil {
		return err
	}
	c.Tools, c.Problem, c.CheckedAt = keepChoices(c.Tools, tools), "", s.Now().UnixMicro()
	return nil
}

func (s *Service) describe(ctx context.Context, c *Connection, u *url.URL) (string, []Tool, error) {
	// The description is public as a rule, so the key stays home.
	res, err := s.Wire.send(ctx, http.MethodGet, u, c.Private, domain.ConnectHelloWait, http.Header{"Accept": {"application/json"}}, nil, nil)
	if err != nil {
		return "", nil, err
	}
	title, base, tools, err := readAPI(res.body, u)
	if err != nil {
		return "", nil, err
	}
	if !strings.EqualFold(base.Hostname(), u.Hostname()) && c.Private {
		return "", nil, Problem{ProblemAddress, "The description sends Togavsu to another computer than the one you gave, so it stopped."}
	}
	c.Base = base.String()
	return title, tools, nil
}

func (s *Service) server(c Connection, key secret, u *url.URL) *mcpServer {
	m := &mcpServer{wire: s.Wire, url: u, private: c.Private, header: c.Header, legacy: c.Legacy}
	switch {
	case c.Auth == AuthKey:
		m.key = c.Prefix + key.Key
	case c.Auth == AuthSignIn && key.Token != "":
		m.header, m.key = "Authorization", "Bearer "+key.Token
	}
	return m
}

// Look asks a connection again what it can do. Choices stay. What is new, or describes itself
// differently, is off until someone looks at it.
func (s *Service) Look(ctx context.Context, actor domain.ID, id string) (Connection, error) {
	c, key, err := s.open(ctx, id)
	if err != nil {
		return c, err
	}
	if err = s.renew(ctx, actor, c, &key); err == nil {
		err = s.look(ctx, &c, &key)
	}
	problem := Words(err)
	saved, editErr := s.edit(ctx, actor, id, func(x *Connection) error {
		if x.Problem = problem; err != nil {
			return nil
		}
		x.Kind, x.About = c.Kind, c.About // after a sign-in, this is the first look
		x.Tools, x.Legacy, x.Base, x.CheckedAt, x.Ready = keepChoices(x.Tools, c.Tools), c.Legacy, c.Base, c.CheckedAt, true
		return nil
	})
	return saved, cmp.Or(err, editErr)
}

// Words is a failure as a person may read it, or nothing when there is none.
func Words(err error) string {
	var why Problem
	var known *domain.APIError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &why):
		return why.Text
	case errors.As(err, &known):
		return known.Error()
	}
	return "It didn't answer. Try again in a moment."
}

// Change is what an administrator can change about a connection. Nil leaves a thing as it is.
type Change struct {
	Name        *string      `json:"name"`
	Everyone    *bool        `json:"everyone"`
	Users       *[]domain.ID `json:"users"`
	ClientInfo  *bool        `json:"client_info"`
	PrivacyLink *string      `json:"privacy_link"`
	Key         string       `json:"key"`
	Login       *Login       `json:"login"`
	// On lists the tools that Pasu may use, and Looks those of them that only look something up
	// though the service doesn't say so.
	On    *[]string `json:"on"`
	Looks *[]string `json:"looks"`
}

// Edit changes a connection. A new key has to work before it takes the place of the old one.
func (s *Service) Edit(ctx context.Context, actor domain.ID, id string, in Change) (Connection, error) {
	c, key, err := s.open(ctx, id)
	if err != nil {
		return c, err
	}
	fresh := false
	if in.Key = strings.TrimSpace(in.Key); in.Key != "" {
		if c.Auth != AuthKey || strings.ContainsAny(in.Key, " \t\r\n") {
			return c, domain.Invalid("key", "A key has no spaces. Copy it again.")
		}
		key.Key, fresh = in.Key, true
	}
	if in.Login != nil {
		if c.Auth != AuthPacer || in.Login.Name == "" || in.Login.Password == "" {
			return c, domain.Invalid("login", "Type your PACER username and password.")
		}
		key.Login, key.Token, fresh = *in.Login, "", true
	}
	link := c.Privacy.Link
	if in.PrivacyLink != nil {
		if c.Card != "own" {
			return c, domain.Invalid("privacy_link", "This service comes with its policy.")
		}
		if link, err = PolicyLink(*in.PrivacyLink); err != nil {
			return c, err
		}
	}
	if fresh {
		if err := s.look(ctx, &c, &key); err != nil {
			return c, err
		}
		if err := s.keep(ctx, actor, id, key); err != nil {
			return c, err
		}
	}
	return s.edit(ctx, actor, id, func(x *Connection) error {
		if fresh {
			x.Problem, x.CheckedAt, x.Tools = "", c.CheckedAt, keepChoices(x.Tools, c.Tools)
		}
		if in.Name != nil {
			if x.Name = cut(plain(*in.Name), domain.ConnectNameChars); x.Name == "" {
				return domain.Invalid("name", "Give it a name.")
			}
		}
		for _, part := range []struct {
			to    *bool
			value *bool
		}{{&x.Everyone, in.Everyone}, {&x.ClientInfo, in.ClientInfo}} {
			if part.value != nil {
				*part.to = *part.value
			}
		}
		if in.Users != nil {
			x.Users = *in.Users
		}
		x.Privacy.Link = link
		for i := range x.Tools {
			if in.Looks != nil {
				x.Tools[i].Looks = slices.Contains(*in.Looks, x.Tools[i].Name)
			}
			if in.On != nil {
				x.Tools[i].On = slices.Contains(*in.On, x.Tools[i].Name)
			}
		}
		return nil
	})
}

// Remove forgets a connection, its key and its list of uses. What chats hold stays in them.
func (s *Service) Remove(ctx context.Context, actor domain.ID, id string) error {
	if err := s.write(ctx, actor, func(all []Connection) ([]Connection, error) {
		left := slices.DeleteFunc(slices.Clone(all), func(c Connection) bool { return c.ID == id })
		if len(left) == len(all) {
			return nil, domain.NotFound("connection")
		}
		return left, nil
	}); err != nil {
		return err
	}
	rows, err := s.Rows(ctx)
	if err != nil {
		return err
	}
	return errors.Join(rows.Delete(ctx, secretRow(id)), rows.Delete(ctx, usesRow(id)))
}

// Use is one line of what went out: who sent what, when, and what became of it. What came back
// stays in the chat.
type Use struct {
	At      int64     `json:"at"`
	User    domain.ID `json:"user"`
	Chat    domain.ID `json:"chat"`
	Tool    string    `json:"tool"`
	Sent    string    `json:"sent"`
	Problem string    `json:"problem,omitempty"`
	Cents   int64     `json:"cents,omitempty"`
}

// Uses reads what went out through a connection, the newest first.
func (s *Service) Uses(ctx context.Context, id string) ([]Use, error) {
	rows, err := s.Rows(ctx)
	if err != nil {
		return nil, err
	}
	out := []Use{}
	raw, found, err := rows.Get(ctx, usesRow(id))
	if err == nil && found {
		err = json.Unmarshal([]byte(raw), &out)
	}
	return out, err
}

// Quarter names the quarter that PACER bills a search in, by the clock in Washington.
func Quarter(at time.Time) string {
	if zone, err := time.LoadLocation("America/New_York"); err == nil {
		at = at.In(zone)
	}
	return fmt.Sprintf("%d-Q%d", at.Year(), (int(at.Month())-1)/domain.QuarterMonths+1)
}

// Run uses one tool, once, for a person. Whoever calls it has asked that person first where
// that is needed. The use is on record before its answer is read.
func (s *Service) Run(ctx context.Context, user, chat domain.ID, id, tool string, with map[string]any) (Back, error) {
	held, _ := s.turns.LoadOrStore(id, &sync.Mutex{})
	turn, _ := held.(*sync.Mutex)
	c, err := s.Get(ctx, id)
	if err != nil {
		return Back{}, err
	}
	if c.Kind == KindPacer { // its token changes with every search
		turn.Lock()
		defer turn.Unlock()
	}
	t, ok := c.Tool(tool)
	if !ok || !t.On || !c.For(user) {
		return Back{}, domain.Forbidden("This connection isn't on for you any more.")
	}
	sent, err := json.Marshal(with)
	if err != nil {
		return Back{}, err
	}
	use := Use{At: s.Now().UnixMicro(), User: user, Chat: chat, Tool: t.Shown(), Sent: cut(string(sent), domain.ConnectSentChars)}
	back, err := s.run(ctx, turn, user, c, t, with)
	use.Problem, use.Cents = Words(err), back.Cents
	late := context.WithoutCancel(ctx)
	if noted := s.note(late, user, c.ID, use); noted != nil && err == nil {
		err = noted
	}
	if back.Cents > int64(none) || Words(err) != c.Problem {
		_, editErr := s.edit(late, user, id, func(x *Connection) error {
			if back.Cents > int64(none) {
				if x.Spent == nil {
					x.Spent = map[string]int64{}
				}
				x.Spent[Quarter(s.Now())] += back.Cents
			}
			var why Problem // only what an administrator can fix stays on the page
			if x.Problem = ""; errors.As(err, &why) && (why.Kind == ProblemKey || why.Kind == ProblemSignIn || why.Kind == ProblemAddress) {
				x.Problem = why.Text
			}
			return nil
		})
		err = cmp.Or(err, editErr)
	}
	back.Text = cut(strings.TrimSpace(back.Text), domain.ConnectBackChars)
	return back, err
}

func (s *Service) run(ctx context.Context, turn *sync.Mutex, user domain.ID, c Connection, t Tool, with map[string]any) (Back, error) {
	_, key, err := s.open(ctx, c.ID)
	if err != nil {
		return Back{}, err
	}
	if c.Kind == KindPacer {
		was := key.Token
		back, err := s.usePacer(ctx, c, &key, t, with)
		if key.Token != was {
			err = cmp.Or(err, s.keep(context.WithoutCancel(ctx), user, c.ID, key))
		}
		return back, err
	}
	if c.Auth == AuthSignIn {
		turn.Lock() // a token may be renewed once, not twice at the same time
		_, key, err = s.open(ctx, c.ID)
		if err == nil {
			err = s.renew(ctx, user, c, &key)
		}
		turn.Unlock()
		if err != nil {
			return Back{}, err
		}
	}
	if c.Kind == KindAPI {
		sent := ""
		switch c.Auth {
		case AuthKey:
			sent = c.Prefix + key.Key
		case AuthSignIn:
			sent = "Bearer " + key.Token
		}
		return useAPI(ctx, s.Wire, c, sent, t, with)
	}
	u, err := address(c.URL)
	if err != nil {
		return Back{}, err
	}
	back, err := s.server(c, key, u).use(ctx, t, with)
	var why Problem
	if c.Auth == AuthSignIn && errors.As(err, &why) && why.Kind == ProblemKey {
		return back, Problem{ProblemSignIn, "The sign-in has ended. An administrator has to sign in again."}
	}
	return back, err
}

// renew gets a new token when the one from the sign-in is about to run out.
func (s *Service) renew(ctx context.Context, actor domain.ID, c Connection, key *secret) error {
	if c.Auth != AuthSignIn || key.Token != "" && (key.Until == int64(none) || s.Now().Add(domain.ConnectTokenEarly).Unix() < key.Until) {
		return nil
	}
	if key.Refresh == "" {
		return Problem{ProblemSignIn, "The sign-in has ended. An administrator has to sign in again."}
	}
	if err := s.token(ctx, c, key, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {key.Refresh}}); err != nil {
		return err
	}
	return s.keep(context.WithoutCancel(ctx), actor, c.ID, *key)
}

func (s *Service) note(ctx context.Context, actor domain.ID, id string, use Use) error {
	rows, err := s.Rows(ctx)
	if err != nil {
		return err
	}
	return rows.Transact(ctx, func(tx settings.Store) error {
		uses := []Use{}
		raw, found, err := tx.Get(ctx, usesRow(id))
		if err != nil {
			return err
		}
		if found {
			if err := json.Unmarshal([]byte(raw), &uses); err != nil {
				return err
			}
		}
		uses = append([]Use{use}, uses...)
		if len(uses) > domain.ConnectLogRows {
			uses = uses[:domain.ConnectLogRows]
		}
		doc, err := json.Marshal(uses)
		if err != nil {
			return err
		}
		return tx.Put(ctx, usesRow(id), string(doc), s.Now(), actor)
	})
}
