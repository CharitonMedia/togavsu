package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasuconnect"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// The Connections page: which outside services Pasu may use, with which tools, and for whom.
// An administrator decides all of it. A key goes in and never comes out.

// pasuConnectBack is where a service's sign-in page sends the administrator afterwards.
const pasuConnectBack = "/pasu/connections/signed-in"

func (a *App) pasuConnectRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/pasu/connections", a.pasuConnections)
	m.HandleFunc("POST /api/v1/pasu/connections", a.pasuConnectionAdd)
	m.HandleFunc("PATCH /api/v1/pasu/connections/{connection_id}", a.pasuConnectionEdit)
	m.HandleFunc("DELETE /api/v1/pasu/connections/{connection_id}", a.pasuConnectionRemove)
	m.HandleFunc("POST /api/v1/pasu/connections/{connection_id}/look", a.pasuConnectionLook)
	m.HandleFunc("POST /api/v1/pasu/connections/{connection_id}/sign-in", a.pasuConnectionSignIn)
	m.HandleFunc("GET /api/v1/pasu/connections/{connection_id}/uses", a.pasuConnectionUses)
	m.HandleFunc("GET /api/v1/pasu/chat/connections", a.pasuChatConnections)
	m.HandleFunc("PUT /api/v1/pasu/chat/conversations/{conversation_id}/connections", a.pasuChatConnectionsPut)
	m.HandleFunc("GET "+pasuConnectBack, a.pasuConnectionSignedIn)
}

// PasuConnect lets a test play the services on this machine.
type PasuConnect struct {
	Loopback bool
	Pacer    pasuconnect.PacerURLs
}

func (a *App) openPasuConnect(cfg Config) *pasuconnect.Service {
	return &pasuconnect.Service{Now: a.now, Pacer: cfg.PasuConnect.Pacer, Wire: pasuconnect.Wire{Roots: cfg.PasuTLSRoots, Loopback: cfg.PasuConnect.Loopback},
		Rows: func(ctx context.Context) (*settings.SealingStore, error) {
			var rows settings.Store = db.SettingsStore{DB: a.Pool, Dialect: "postgres"}
			if tx := audit.Tx(ctx, a.Pool); tx != nil {
				rows = db.SettingsInTx(tx, "postgres")
			}
			return settings.NewSealingStore(rows, a.setupKey, pasuconnect.Secret)
		}}
}

type pasuToolView struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	About string `json:"about"`
	// Reads says that it only looks things up, and Labeled that the service says so itself.
	Reads   bool  `json:"reads"`
	Labeled bool  `json:"labeled"`
	On      bool  `json:"on"`
	Cents   int64 `json:"cents"`
}

type pasuConnectView struct {
	ID         string              `json:"id"`
	Card       string              `json:"card"`
	Kind       string              `json:"kind"`
	Name       string              `json:"name"`
	About      string              `json:"about"`
	Address    string              `json:"address"`
	Private    bool                `json:"private"`
	Auth       string              `json:"auth"`
	Ready      bool                `json:"ready"`
	Problem    string              `json:"problem"`
	Everyone   bool                `json:"everyone"`
	Users      []domain.ID         `json:"users"`
	ClientInfo bool                `json:"client_info"`
	Tools      []pasuToolView      `json:"tools"`
	Privacy    pasuconnect.Privacy `json:"privacy"`
	// Spent is what the service billed this quarter, in cents, for one that charges by use.
	Spent int64 `json:"spent_cents"`
}

func (a *App) pasuConnectViewOf(c pasuconnect.Connection) pasuConnectView {
	v := pasuConnectView{ID: c.ID, Card: c.Card, Kind: c.Kind, Name: c.Name, About: c.About, Private: c.Private, Auth: c.Auth, Ready: c.Ready, Problem: c.Problem,
		Everyone: c.Everyone, Users: c.Users, ClientInfo: c.ClientInfo, Tools: []pasuToolView{}, Privacy: c.Privacy, Spent: c.Spent[pasuconnect.Quarter(a.now())]}
	if u, err := url.Parse(c.URL); err == nil {
		v.Address = u.Host + strings.TrimSuffix(u.Path, "/") // an address can carry a key after that
	}
	if v.Users == nil {
		v.Users = []domain.ID{}
	}
	for _, t := range c.Tools {
		v.Tools = append(v.Tools, pasuToolView{Name: t.Name, Title: t.Shown(), About: t.About, Reads: t.Reads(), Labeled: t.SaysReads, On: t.On, Cents: t.Cents})
	}
	return v
}

func pasuConnectErr(err error) error {
	var why pasuconnect.Problem
	if errors.As(err, &why) {
		field := "address"
		if why.Kind == pasuconnect.ProblemKey {
			field = "key"
		}
		return domain.Invalid(field, why.Text)
	}
	return err
}

func (a *App) pasuConnections(w http.ResponseWriter, r *http.Request) {
	if _, err := a.aiAdmin(r); err != nil {
		writeErr(w, err)
		return
	}
	all, err := a.connect.List(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	views := []pasuConnectView{}
	for _, c := range all {
		views = append(views, a.pasuConnectViewOf(c))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"cards": pasuconnect.Cards(), "connections": views, "waived_cents": domain.PacerWaivedCents})
}

// pasuConnectChange runs one change of an administrator's and answers with the connection.
func (a *App) pasuConnectChange(w http.ResponseWriter, r *http.Request, what string, into any, change func(context.Context, domain.Principal) (pasuconnect.Connection, error)) {
	actor, err := a.aiAdmin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if into != nil {
		if _, err := strictPasuJSON(r, into); err != nil {
			writeErr(w, err)
			return
		}
	}
	c, err := change(r.Context(), actor)
	if err != nil {
		writeErr(w, pasuConnectErr(err))
		return
	}
	a.notePasuConnection(r.Context(), actor, c, what)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, a.pasuConnectViewOf(c))
}

// notePasuConnection puts a change in the audit log, without an address or a key.
func (a *App) notePasuConnection(ctx context.Context, actor domain.Principal, c pasuconnect.Connection, what string) {
	on := none
	for _, t := range c.Tools {
		if t.On {
			on++
		}
	}
	state, _ := json.Marshal(map[string]any{"name": c.Name, "tools_on": on, "everyone": c.Everyone, "people": len(c.Users), "client_info": c.ClientInfo})
	_, _ = a.Audit.Record(context.WithoutCancel(ctx), actor, audit.Change{Entity: "pasu_connection", EntityID: domain.ID(c.ID), Field: what, New: string(state), Reason: "pasu.connection_changed"})
}

func (a *App) pasuConnectionAdd(w http.ResponseWriter, r *http.Request) {
	var in pasuconnect.New
	a.pasuConnectChange(w, r, "added", &in, func(ctx context.Context, actor domain.Principal) (pasuconnect.Connection, error) {
		return a.connect.Add(ctx, actor.UserID, in)
	})
}

func (a *App) pasuConnectionEdit(w http.ResponseWriter, r *http.Request) {
	var in pasuconnect.Change
	a.pasuConnectChange(w, r, "changed", &in, func(ctx context.Context, actor domain.Principal) (pasuconnect.Connection, error) {
		if in.Users != nil {
			for _, id := range *in.Users {
				if u, err := a.Users.Get(ctx, id); err != nil || !u.Active {
					return pasuconnect.Connection{}, domain.Invalid("users", "Choose people who work here.")
				}
			}
		}
		return a.connect.Edit(ctx, actor.UserID, r.PathValue("connection_id"), in)
	})
}

func (a *App) pasuConnectionLook(w http.ResponseWriter, r *http.Request) {
	a.pasuConnectChange(w, r, "looked_at", nil, func(ctx context.Context, actor domain.Principal) (pasuconnect.Connection, error) {
		return a.connect.Look(ctx, actor.UserID, r.PathValue("connection_id"))
	})
}

func (a *App) pasuConnectionRemove(w http.ResponseWriter, r *http.Request) {
	a.pasuConnectChange(w, r, "removed", nil, func(ctx context.Context, actor domain.Principal) (pasuconnect.Connection, error) {
		c, err := a.connect.Get(ctx, r.PathValue("connection_id"))
		if err != nil {
			return c, err
		}
		return c, a.connect.Remove(ctx, actor.UserID, c.ID)
	})
}

func (a *App) pasuConnectionSignIn(w http.ResponseWriter, r *http.Request) {
	actor, err := a.aiAdmin(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	host := a.domainName
	if host == "" {
		host = r.Host
	}
	scheme := "https://"
	if a.connect.Wire.Loopback {
		scheme, host = "http://", r.Host
	}
	page, err := a.connect.StartSignIn(r.Context(), actor.UserID, r.PathValue("connection_id"), scheme+host+pasuConnectBack)
	if err != nil {
		writeErr(w, pasuConnectErr(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"url": page})
}

// pasuConnectionSignedIn is where the service's page sends the administrator back to. Only the
// one who started the sign-in can finish it.
func (a *App) pasuConnectionSignedIn(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	to := url.Values{"tab": {settings.TabConnections}}
	actor, err := a.aiAdmin(r)
	if err == nil {
		var id string
		if id, err = a.connect.FinishSignIn(r.Context(), actor.UserID, r.URL.Query()); id != "" {
			to.Set("connection", id)
		}
		if err == nil {
			if c, getErr := a.connect.Get(r.Context(), id); getErr == nil {
				a.notePasuConnection(r.Context(), actor, c, "signed_in")
			}
		}
	}
	if err != nil {
		to.Set("signed_in", "no") // the page says why, never the address: anyone can write one
	}
	http.Redirect(w, r, "/admin?"+to.Encode(), http.StatusSeeOther)
}

func (a *App) pasuConnectionUses(w http.ResponseWriter, r *http.Request) {
	if _, err := a.aiAdmin(r); err != nil {
		writeErr(w, err)
		return
	}
	c, err := a.connect.Get(r.Context(), r.PathValue("connection_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	uses, err := a.connect.Uses(r.Context(), c.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	type view struct {
		At      string          `json:"at"`
		User    string          `json:"user"`
		Tool    string          `json:"tool"`
		Sent    json.RawMessage `json:"sent"`
		Problem string          `json:"problem"`
		Cents   int64           `json:"cents"`
	}
	names, out := map[domain.ID]string{}, []view{}
	for _, use := range uses {
		if _, ok := names[use.User]; !ok {
			names[use.User] = "Someone who left"
			if u, err := a.Users.Get(r.Context(), use.User); err == nil {
				names[use.User] = u.Name
			}
		}
		sent := json.RawMessage(use.Sent)
		if !json.Valid(sent) { // a long one is cut
			sent, _ = json.Marshal(map[string]string{"words": use.Sent})
		}
		out = append(out, view{At: domain.FormatUTC(time.UnixMicro(use.At)), User: names[use.User], Tool: use.Tool, Sent: sent, Problem: use.Problem, Cents: use.Cents})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"uses": out})
}

// ------------------------------------------------------------ in a chat

type pasuChatConnectionView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	About string `json:"about"`
	On    bool   `json:"on"`
	// Asks says that Pasu shows the words first in this chat.
	Asks bool `json:"asks"`
}

// pasuChatConnections lists what Pasu may use for this person, and what is off in this chat.
func (a *App) pasuChatConnections(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, err := a.principal(r)
	if err == nil {
		err = a.pasuChatGuard(ctx, p, false)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	var rec pasuChatRecord
	if id := r.URL.Query().Get("conversation_id"); id != "" {
		if rec, _, err = a.pasuChatLoadRecord(ctx, p, domain.ID(id)); err != nil {
			writeErr(w, err)
			return
		}
	}
	a.writePasuChatConnections(w, r, p, rec)
}

func (a *App) writePasuChatConnections(w http.ResponseWriter, r *http.Request, p domain.Principal, rec pasuChatRecord) {
	all, err := a.connect.List(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	private := false
	if rec.ID != "" {
		class, err := a.pasuChatEffectiveClass(r.Context(), p, rec, int64(none))
		// A chat whose bot is paused can't be asked anything now, but it can still be read.
		var known *domain.APIError
		if err != nil && (!errors.As(err, &known) || known.Code != domain.CodeConflict) {
			writeErr(w, err)
			return
		}
		private = err != nil || class == inference.Protected
	}
	views := []pasuChatConnectionView{}
	for _, c := range all {
		if c.For(p.UserID) {
			views = append(views, pasuChatConnectionView{ID: c.ID, Name: c.Name, About: c.About, On: !slices.Contains(rec.ConnectionsOff, c.ID), Asks: private && !c.ClientInfo})
		}
	}
	manage := ""
	if pasuChatIsAdmin(p) {
		manage = "/admin?tab=" + settings.TabConnections
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"connections": views, "manage": manage})
}

func (a *App) pasuChatConnectionsPut(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, err := a.principal(r)
	if err == nil {
		err = a.pasuChatGuard(ctx, p, true)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Off []string `json:"off"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if len(in.Off) > domain.ConnectToolsMax || slices.ContainsFunc(in.Off, func(id string) bool { return len(id) > domain.ConnectFieldChars }) {
		writeErr(w, domain.Invalid("off", "name the connections to turn off in this chat"))
		return
	}
	id := pasuID(r, "conversation_id")
	if _, kind, err := a.pasuChatLoadRecord(ctx, p, id); err != nil {
		writeErr(w, err)
		return
	} else if kind != pasuChatOwner {
		writeErr(w, domain.Forbidden("only the conversation owner can change what it may use"))
		return
	}
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	saved, err := rows.mutate(ctx, p.UserID, id, func(c *pasuChatRecord) ([]domain.ID, error) {
		c.ConnectionsOff = in.Off
		return nil, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	a.writePasuChatConnections(w, r, p, *saved)
}
