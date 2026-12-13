package practice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

type overlappingWallStore struct {
	*Durable
	begins                    atomic.Int32
	writes                    atomic.Int32
	writing, waiting, proceed chan struct{}
}

func (s *overlappingWallStore) Begin(ctx context.Context) (context.Context, func(error) error) {
	if s.begins.Add(1) == 2 {
		close(s.waiting)
	}
	return s.Durable.Begin(ctx)
}

func (s *overlappingWallStore) ReplaceWalls(ctx context.Context, matter domain.ID, rows []domain.MatterWall) error {
	if s.writes.Add(1) == 1 {
		close(s.writing)
		<-s.proceed
	}
	return s.Durable.ReplaceWalls(ctx, matter, rows)
}

// The second PUT reaches the unit while the first has authorized but not written.
// It must wait for that commit and then authorize against the replacement wall. No wall
// keeps out a signed-in admin, so the second admin, dropped from the wall by the first
// PUT, is still allowed and writes after the first.
func TestMatterWallConcurrentPut(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	d, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := New(d, nil)
	first, second := person(tid(1), domain.RoleAdmin), person(tid(2), domain.RoleAdmin)
	putUser(t, d.Memory, first, "First Admin")
	putUser(t, d.Memory, second, "Second Admin")
	area := makeArea(t, svc, first, "Synthetic wall")
	matter := makeMatter(t, svc, first, area, "Concurrent wall", "")
	if err := svc.SetWall(ctx, first, matter.ID, []domain.ID{first.UserID, second.UserID}); err != nil {
		t.Fatal(err)
	}
	store := &overlappingWallStore{Durable: d, writing: make(chan struct{}), waiting: make(chan struct{}), proceed: make(chan struct{})}
	h, err := NewHandler(New(store, nil), "", func(r *http.Request) (domain.Principal, error) {
		if r.Header.Get("Actor") == "second" {
			return second, nil
		}
		return first, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	beforeAudit := count(t, pool, `SELECT count(*) FROM audit_log`)
	beforeEvents := len(d.Events())
	call := func(actor string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", "/api/v1/matters/"+string(matter.ID)+"/wall", strings.NewReader(`{"user_ids":["`+string(first.UserID)+`"]}`))
		r.Header.Set("Actor", actor)
		w := httptest.NewRecorder()
		h.Routes().ServeHTTP(w, r)
		return w
	}
	firstDone, secondDone := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { firstDone <- call("first") }()
	<-store.writing
	go func() { secondDone <- call("second") }()
	<-store.waiting
	close(store.proceed)
	if r := <-firstDone; r.Code != http.StatusOK {
		t.Fatalf("first PUT: %d %s", r.Code, r.Body)
	}
	if r := <-secondDone; r.Code != http.StatusOK {
		t.Fatalf("second PUT by an admin off the wall: %d %s", r.Code, r.Body)
	}
	if store.writes.Load() != 2 {
		t.Fatalf("writes: %d", store.writes.Load())
	}
	if count(t, pool, `SELECT count(*) FROM audit_log`) < beforeAudit+1 || len(d.Events()) < beforeEvents+1 {
		t.Fatal("the PUTs wrote no audit or events")
	}
	if ws := d.Walls(matter.ID); len(ws) != 1 || ws[0].UserID != first.UserID {
		t.Fatalf("wall: %+v", ws)
	}
}
