package dashboard

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

type fakeUsers map[domain.ID]domain.User

func (f fakeUsers) Get(_ context.Context, id domain.ID) (domain.User, error) {
	u, ok := f[id]
	if !ok {
		return domain.User{}, repository.ErrNotFound
	}
	return u, nil
}

func (f fakeUsers) Update(_ context.Context, u domain.User) error { f[u.ID] = u; return nil }

type fakeRecorder struct{ rows []audit.Change }

func (r *fakeRecorder) Record(_ context.Context, _ domain.Principal, c audit.Change) (domain.AuditEntry, error) {
	r.rows = append(r.rows, c)
	return domain.AuditEntry{}, nil
}

func (r *fakeRecorder) Atomic(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

type fakeTokens struct {
	IdentityAPI
	views []identity.TokenView
}

func (f fakeTokens) ListTokens(context.Context, identity.Caller) ([]identity.TokenView, error) {
	return f.views, nil
}

func (f fakeTokens) GetToken(_ context.Context, _ identity.Caller, id domain.ID) (identity.TokenView, error) {
	for _, v := range f.views {
		if v.ID == id {
			return v, nil
		}
	}
	return identity.TokenView{}, domain.NotFound("api token")
}

func (f fakeTokens) RevokeToken(context.Context, identity.Caller, domain.ID) error { return nil }

func accountsFixture(t *testing.T) (*Accounts, fakeUsers, *fakeRecorder) {
	t.Helper()
	users := fakeUsers{}
	for id, roles := range map[domain.ID]string{"adm": `["admin"]`, "att": `["attorney"]`, "stf": `["staff"]`} {
		users[id] = domain.User{Meta: domain.Meta{ID: id}, Name: string(id), Email: string(id) + "@firm.example", Roles: roles, Active: true}
	}
	rec := &fakeRecorder{}
	a := &Accounts{Users: users, Audit: rec, Profiles: NewMemory(), List: func(context.Context) ([]domain.User, error) {
		var out []domain.User
		for _, u := range users {
			out = append(out, u)
		}
		return out, nil
	}}
	return a, users, rec
}

var (
	pAdmin = domain.Principal{UserID: "adm", Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	pStaff = domain.Principal{UserID: "stf", Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
)

func TestUpdateUserRulesAndAudit(t *testing.T) {
	ctx := context.Background()
	a, users, rec := accountsFixture(t)
	phone, rate := "314-555-0100", int64(25050)
	if _, err := a.UpdateUser(ctx, pStaff, "att", UserInput{Phone: &phone}); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("staff edited a user: %v", err)
	}
	if _, err := a.UpdateUser(ctx, pAdmin, "att", UserInput{Phone: &phone, RateCents: &rate}); err != nil {
		t.Fatal(err)
	}
	// Regression: the phone was stored before it was set (Codex round 4 work).
	if pr, ok, _ := a.Profiles.Profile(ctx, "att"); !ok || pr.Phone != phone {
		t.Fatalf("phone not stored: %+v", pr)
	}
	if users["att"].DefaultHourlyRateCents != 25050 || len(rec.rows) != 2 {
		t.Fatalf("rate %d, audit rows %+v", users["att"].DefaultHourlyRateCents, rec.rows)
	}
	bar := "12345"
	if _, err := a.UpdateUser(ctx, pAdmin, "stf", UserInput{BarNumber: &bar}); !isCode(err, domain.CodeValidation) {
		t.Fatalf("bar number on a staff user: %v", err)
	}
	staffOnly := []domain.Role{domain.RoleStaff}
	if _, err := a.UpdateUser(ctx, pAdmin, "adm", UserInput{Roles: &staffOnly}); !isCode(err, domain.CodeConflict) {
		t.Fatalf("the last admin lost the role: %v", err)
	}
	if err := a.DeactivateUser(ctx, pAdmin, "adm"); !isCode(err, domain.CodeValidation) {
		t.Fatalf("admin deactivated themselves: %v", err)
	}
	if err := a.DeactivateUser(ctx, pAdmin, "stf"); err != nil || users["stf"].Active {
		t.Fatalf("deactivate: %v", err)
	}
	if err := a.DeactivateUser(ctx, pAdmin, "nobody"); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestAccountFormParsing(t *testing.T) {
	for in, want := range map[string]int64{"250": 25000, "250.5": 25050, "$250.05": 25005, "0": 0} {
		if got, err := parseDollars(in); err != nil || got != want {
			t.Errorf("parseDollars(%q) = %d, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "-1", "2.555", "abc", "1.", "."} {
		if _, err := parseDollars(in); err == nil {
			t.Errorf("parseDollars(%q) accepted", in)
		}
	}
	if dollars(25050) != "250.50" || dollars(25005) != "250.05" || dollars(30000) != "300.00" {
		t.Error("dollars")
	}
	if _, err := ParseRoleList([]string{"partner"}); err == nil {
		t.Error("unknown role accepted")
	}
	if _, err := ParseRoleList(nil); err == nil {
		t.Error("no roles accepted")
	}
	if checkPhone("<script>") == nil || checkPhone("+1 (314) 555-0101 x2") != nil || checkInitials("A1") == nil || checkInitials("ABCD") == nil {
		t.Error("phone or initials rule")
	}
}

func TestPictureIsSniffedAndCapped(t *testing.T) {
	ctx := context.Background()
	a, _, _ := accountsFixture(t)
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{[]byte("<svg/>"), []byte("GIF89a......"), make([]byte, fixed.PictureMaxBytes+1)} {
		if err := a.SetPicture(ctx, pStaff, bad); !isCode(err, domain.CodeValidation) {
			t.Fatalf("picture accepted: %v", err)
		}
	}
	if err := a.SetPicture(ctx, pStaff, buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if _, ct, err := a.Picture(ctx, pAdmin, "stf"); err != nil || ct != "image/png" {
		t.Fatalf("picture: %q %v", ct, err)
	}
	client := domain.Principal{UserID: "cli", Roles: []domain.Role{domain.RoleClient}, Source: domain.SourceUI}
	if _, _, err := a.Picture(ctx, client, "stf"); err == nil {
		t.Fatal("a client user read a staff picture")
	}
}

func TestMyTokensAreOwnOnly(t *testing.T) {
	ctx := context.Background()
	a, _, _ := accountsFixture(t)
	a.Identity = fakeTokens{views: []identity.TokenView{{ID: "t1", UserID: "adm", Name: "mine"}, {ID: "t2", UserID: "stf", Name: "theirs"}}}
	mine, err := a.MyTokens(ctx, pAdmin)
	if err != nil || len(mine) != 1 || mine[0].Name != "mine" {
		t.Fatalf("admin's own list: %+v %v", mine, err)
	}
	if err := a.RevokeToken(ctx, pAdmin, "t2", true); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("revoked another user's token from My profile: %v", err)
	}
	if err := a.RevokeToken(ctx, pStaff, "t2", false); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("staff used the admin revoke: %v", err)
	}
	if err := a.RevokeToken(ctx, pAdmin, "t2", false); err != nil {
		t.Fatalf("admin revoke: %v", err)
	}
}

// gatedUsers is fakeUsers behind a lock, with a hook on the first read of one user.
type gatedUsers struct {
	mu    sync.Mutex
	m     map[domain.ID]domain.User
	hook  domain.ID
	onGet func()
}

func (g *gatedUsers) Get(_ context.Context, id domain.ID) (domain.User, error) {
	g.mu.Lock()
	u, ok := g.m[id]
	fire := g.onGet
	if id == g.hook && fire != nil {
		g.onGet = nil
	} else {
		fire = nil
	}
	g.mu.Unlock()
	if fire != nil {
		fire()
	}
	if !ok {
		return domain.User{}, repository.ErrNotFound
	}
	return u, nil
}

func (g *gatedUsers) Update(_ context.Context, u domain.User) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.m[u.ID] = u
	return nil
}

func (g *gatedUsers) get(id domain.ID) domain.User {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.m[id]
}

type nopRecorder struct{}

func (r *nopRecorder) Record(context.Context, domain.Principal, audit.Change) (domain.AuditEntry, error) {
	return domain.AuditEntry{}, nil
}

func (r *nopRecorder) Atomic(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

// Codex PR #35 round 6: UpdateMe read the users row outside the lock the admin writes
// take, then wrote it back whole, undoing a deactivation that landed in between. The
// hook starts the deactivation right after UpdateMe's read and gives it time to finish;
// with the lock it waits, then applies to the row UpdateMe wrote.
func TestUpdateMeKeepsConcurrentDeactivation(t *testing.T) {
	ctx := context.Background()
	g := &gatedUsers{m: map[domain.ID]domain.User{
		"adm": {Meta: domain.Meta{ID: "adm"}, Name: "adm", Roles: `["admin"]`, Active: true},
		"att": {Meta: domain.Meta{ID: "att"}, Name: "Ada", Roles: `["attorney"]`, Active: true},
	}}
	a := &Accounts{Users: g, Audit: &nopRecorder{}, Profiles: NewMemory(), List: func(context.Context) ([]domain.User, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		var out []domain.User
		for _, u := range g.m {
			out = append(out, u)
		}
		return out, nil
	}}
	done := make(chan error, 1)
	g.hook = "att"
	g.onGet = func() {
		go func() { done <- a.DeactivateUser(ctx, pAdmin, "att") }()
		select {
		case err := <-done:
			done <- err
		case <-time.After(150 * time.Millisecond):
		}
	}
	self := domain.Principal{UserID: "att", Roles: []domain.Role{domain.RoleAttorney}, Source: domain.SourceUI}
	name := "Ada Renamed"
	if _, err := a.UpdateMe(ctx, self, &name, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if u := g.get("att"); u.Active || u.Name != "Ada Renamed" {
		t.Fatalf("profile save and deactivation: active=%v name=%q", u.Active, u.Name)
	}
}

type countingIdentity struct {
	IdentityAPI
	calls int
}

func (c *countingIdentity) CreateUser(context.Context, identity.Caller, identity.NewUser) (domain.User, error) {
	c.calls++
	return domain.User{}, nil
}

// Codex PR #35 round 6: the add form's phone is checked before identity creates the user.
func TestCreateUserChecksPhoneFirst(t *testing.T) {
	a, _, _ := accountsFixture(t)
	id := &countingIdentity{}
	a.Identity = id
	name, email, phone := "Olive", "olive@firm.example", "call me"
	roles := []domain.Role{domain.RoleStaff}
	_, err := a.CreateUser(context.Background(), pAdmin, UserInput{Name: &name, Email: &email, Roles: &roles, Password: "synthetic-password-1", Phone: &phone})
	if !isCode(err, domain.CodeValidation) || id.calls != 0 {
		t.Fatalf("bad phone on add: err=%v identity calls=%d", err, id.calls)
	}
}

// txKey marks a ctx that is inside lockingRecorder's transaction.
type txKey struct{}

// lockingRecorder models Postgres row locks: a transaction holds rowLock from start
// to commit, so a second transaction that touches the same row (here the unique email
// index entry) waits for the first. A nested Atomic joins the open transaction, as
// audit.WithTx does.
type lockingRecorder struct {
	nopRecorder
	rowLock sync.Mutex
}

func (r *lockingRecorder) Atomic(ctx context.Context, fn func(context.Context) error) error {
	if ctx.Value(txKey{}) != nil {
		return fn(ctx)
	}
	r.rowLock.Lock()
	defer r.rowLock.Unlock()
	return fn(context.WithValue(ctx, txKey{}, true))
}

// insertingIdentity inserts the new user into g and runs onCreate inside the create
// transaction, after the insert.
type insertingIdentity struct {
	IdentityAPI
	g        *gatedUsers
	onCreate func()
}

func (c *insertingIdentity) CreateUser(_ context.Context, _ identity.Caller, nu identity.NewUser) (domain.User, error) {
	enc, _ := domain.MarshalRoles(nu.Roles)
	u := domain.User{Meta: domain.Meta{ID: "new"}, Name: nu.Name, Email: nu.Email, Roles: enc, Active: true}
	if err := c.g.Update(context.Background(), u); err != nil {
		return domain.User{}, err
	}
	if c.onCreate != nil {
		c.onCreate()
	}
	return u, nil
}

// Codex PR #35 round 7: CreateUser opened its transaction and then took mu through the
// nested UpdateUser, while UpdateUser takes mu and then opens a transaction. An admin
// edit that took mu while the create's transaction was open then waited on the
// create's row lock, and the create waited on mu: both hung. The hook starts that edit
// while the create's transaction is open and lets it run until it reaches the users
// row read (which comes after mu). With one lock order the edit waits on mu instead.
func TestCreateUserAndConcurrentEditDoNotDeadlock(t *testing.T) {
	ctx := context.Background()
	g := &gatedUsers{m: map[domain.ID]domain.User{
		"adm": {Meta: domain.Meta{ID: "adm"}, Name: "adm", Roles: `["admin"]`, Active: true},
		"att": {Meta: domain.Meta{ID: "att"}, Name: "Ada", Email: "ada@firm.example", Roles: `["attorney"]`, Active: true},
	}}
	ident := &insertingIdentity{g: g}
	a := &Accounts{Identity: ident, Users: g, Audit: &lockingRecorder{}, Profiles: NewMemory(), List: func(context.Context) ([]domain.User, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		var out []domain.User
		for _, u := range g.m {
			out = append(out, u)
		}
		return out, nil
	}}
	edited := make(chan error, 1)
	reached := make(chan struct{})
	g.hook = "att"
	g.onGet = func() { close(reached) }
	ident.onCreate = func() {
		email := "x@firm.example"
		go func() {
			_, err := a.UpdateUser(ctx, pAdmin, "att", UserInput{Email: &email})
			edited <- err
		}()
		select {
		case <-reached:
		case <-time.After(150 * time.Millisecond):
		}
	}
	created := make(chan error, 1)
	go func() {
		name, email := "Xavier", "x@firm.example"
		roles := []domain.Role{domain.RoleStaff}
		rate := int64(20000)
		_, err := a.CreateUser(ctx, pAdmin, UserInput{Name: &name, Email: &email, Roles: &roles, Password: "synthetic-password-1", RateCents: &rate})
		created <- err
	}()
	deadline := time.After(5 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case err := <-created:
			if err != nil {
				t.Fatalf("create: %v", err)
			}
		case err := <-edited:
			if err != nil {
				t.Fatalf("edit: %v", err)
			}
		case <-deadline:
			t.Fatal("create and a concurrent admin edit deadlocked on mu and the create transaction")
		}
	}
	if u := g.get("new"); u.DefaultHourlyRateCents != 20000 {
		t.Fatalf("new user's rate: %d", u.DefaultHourlyRateCents)
	}
	if u := g.get("att"); u.Email != "x@firm.example" {
		t.Fatalf("edit not applied: %q", u.Email)
	}
}

// gatedProfiles runs onRead once, right after the first Profile read of hook, so a test
// can start a second writer between a caller's read and its write.
type gatedProfiles struct {
	*Memory
	mu     sync.Mutex
	hook   domain.ID
	onRead func()
}

func (g *gatedProfiles) Profile(ctx context.Context, user domain.ID) (Profile, bool, error) {
	pr, ok, err := g.Memory.Profile(ctx, user)
	g.mu.Lock()
	fire := g.onRead
	if user == g.hook {
		g.onRead = nil
	} else {
		fire = nil
	}
	g.mu.Unlock()
	if fire != nil {
		fire()
	}
	return pr, ok, err
}

// startAndWait runs fn in the background and gives it time to finish; with the lock the
// fix takes it blocks instead, and the result is still delivered on done.
func startAndWait(done chan error, fn func() error) {
	go func() { done <- fn() }()
	select {
	case err := <-done:
		done <- err
	case <-time.After(150 * time.Millisecond):
	}
}

func profileRaceFixture(t *testing.T) (*Accounts, *gatedProfiles, []byte) {
	t.Helper()
	g := &gatedUsers{m: map[domain.ID]domain.User{
		"adm": {Meta: domain.Meta{ID: "adm"}, Name: "adm", Roles: `["admin"]`, Active: true},
		"stf": {Meta: domain.Meta{ID: "stf"}, Name: "Sam", Roles: `["staff"]`, Active: true},
	}}
	prof := &gatedProfiles{Memory: NewMemory()}
	a := &Accounts{Users: g, Audit: &nopRecorder{}, Profiles: prof}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return a, prof, buf.Bytes()
}

// Codex PR #35 round 8: SetPicture read the user_profiles row without the lock and
// wrote it back whole, undoing a phone or initials save that landed in between.
func TestSetPictureKeepsConcurrentProfileSave(t *testing.T) {
	ctx := context.Background()
	a, prof, pic := profileRaceFixture(t)
	phone, inits := "+1 314 555 0101", "SM"
	done := make(chan error, 1)
	prof.hook = "stf"
	prof.onRead = func() {
		startAndWait(done, func() error { _, err := a.UpdateMe(ctx, pStaff, nil, &phone, &inits); return err })
	}
	if err := a.SetPicture(ctx, pStaff, pic); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	pr, _, _ := prof.Memory.Profile(ctx, "stf")
	if pr.Phone != phone || pr.Initials != inits || pr.PictureType != "image/png" {
		t.Fatalf("picture upload and profile save: phone=%q initials=%q picture=%q", pr.Phone, pr.Initials, pr.PictureType)
	}

	// The admin's phone edit, racing the user's upload, survives too.
	adminPhone := "+1 314 555 0199"
	prof.onRead = func() {
		startAndWait(done, func() error {
			_, err := a.UpdateUser(ctx, pAdmin, "stf", UserInput{Phone: &adminPhone})
			return err
		})
	}
	if err := a.SetPicture(ctx, pStaff, pic); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if pr, _, _ := prof.Memory.Profile(ctx, "stf"); pr.Phone != adminPhone || pr.PictureType != "image/png" {
		t.Fatalf("picture upload and admin phone edit: phone=%q picture=%q", pr.Phone, pr.PictureType)
	}
}

// Codex PR #35 round 8: a Remove picture that lands while UpdateMe or the admin's phone
// edit holds its earlier read of the row stays removed.
func TestRemovedPictureSurvivesConcurrentPhoneSaves(t *testing.T) {
	ctx := context.Background()
	a, prof, pic := profileRaceFixture(t)
	remove := func() error { return a.SetPicture(ctx, pStaff, nil) }
	for _, tc := range []struct {
		name string
		save func(phone string) error
	}{
		{"my profile", func(ph string) error { _, err := a.UpdateMe(ctx, pStaff, nil, &ph, nil); return err }},
		{"admin phone", func(ph string) error { _, err := a.UpdateUser(ctx, pAdmin, "stf", UserInput{Phone: &ph}); return err }},
	} {
		if err := a.SetPicture(ctx, pStaff, pic); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		prof.hook = "stf"
		prof.onRead = func() { startAndWait(done, remove) }
		phone := "+1 314 555 01" + map[string]string{"my profile": "11", "admin phone": "22"}[tc.name]
		if err := tc.save(phone); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if pr, _, _ := prof.Memory.Profile(ctx, "stf"); pr.Phone != phone || pr.PictureType != "" || len(pr.Picture) != 0 {
			t.Fatalf("%s: phone=%q picture=%q (%d bytes)", tc.name, pr.Phone, pr.PictureType, len(pr.Picture))
		}
	}
}

type emailChangeIdentity struct {
	IdentityAPI
	guard     error
	passwords []string
}

func (e *emailChangeIdentity) GuardEmailChange(context.Context, domain.ID) error { return e.guard }

func (e *emailChangeIdentity) CheckPassword(_ context.Context, _ identity.Caller, current string) error {
	e.passwords = append(e.passwords, current)
	if current != "right password" {
		return domain.Unauthenticated("wrong email or password")
	}
	return nil
}

// The email change request checks the demo guard, then the current password, and only
// then sends the token. A wrong password gets the Change password form's message.
func TestRequestEmailChangeChecksGuardThenPassword(t *testing.T) {
	a, _, _ := accountsFixture(t)
	id := &emailChangeIdentity{}
	a.Identity = id
	sent := 0
	a.EmailChange = func(_ context.Context, _ domain.Principal, email string) (string, error) {
		sent++
		return email, nil
	}
	ctx := context.Background()
	if _, err := a.RequestEmailChange(ctx, pStaff, "stf.next@firm.example", "wrong"); err == nil || err.Error() != domain.Forbidden("the current password is not correct").Error() || sent != 0 {
		t.Fatalf("wrong password: err=%v sent=%d", err, sent)
	}
	if got, err := a.RequestEmailChange(ctx, pStaff, " stf.next@firm.example ", "right password"); err != nil || got != "stf.next@firm.example" || sent != 1 {
		t.Fatalf("right password: %q %v sent=%d", got, err, sent)
	}
	id.guard, id.passwords = domain.Forbidden("locked in the demo"), nil
	if _, err := a.RequestEmailChange(ctx, pStaff, "stf.next@firm.example", "wrong"); err == nil || err.Error() != id.guard.Error() || len(id.passwords) != 0 || sent != 1 {
		t.Fatalf("demo guard: err=%v passwords=%v sent=%d", err, id.passwords, sent)
	}
}
