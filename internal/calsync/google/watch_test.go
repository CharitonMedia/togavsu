package google_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/calsync/google"
)

func TestWatchChannelNotificationsAndStop(t *testing.T) {
	e := newEnv(t)
	ch, err := google.NewChannel()
	if err != nil || ch.ID == "" || ch.Token == "" || ch.ID == ch.Token {
		t.Fatalf("channel = %v %v", ch, err)
	}
	if _, err := e.c.Watch(ctx, firmCal, "http://togavsu.examplelaw.test/push", ch); kindOf(t, err) != google.KindInvalid || e.fake.Count("events.watch") != 0 {
		t.Fatalf("plain http address err = %v", err)
	}
	open, err := e.c.Watch(ctx, firmCal, publicAt, ch)
	if err != nil {
		t.Fatal(err)
	}
	if open.ID != ch.ID || open.Token != ch.Token || open.ResourceID == "" || open.ResourceURI == "" {
		t.Fatalf("open = %#v", open)
	}
	if !open.Expiration.After(start) {
		t.Fatalf("expiration = %v", open.Expiration)
	}
	var request struct {
		TTL        json.RawMessage            `json:"ttl"`
		Expiration json.RawMessage            `json:"expiration"`
		Params     map[string]json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(lastRequest(t, e.fake, "events.watch").Body, &request); err != nil {
		t.Fatal(err)
	}
	if request.TTL != nil || request.Expiration != nil || request.Params["ttl"] != nil {
		t.Fatal("client set a channel lifetime")
	}
	if _, err := e.c.Watch(ctx, firmCal, publicAt, ch); kindOf(t, err) != google.KindInvalid {
		t.Fatalf("reused channel id err = %v", err)
	}

	// The receiver: look up the channel by id, then check it.
	var got []google.Notification
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if google.NotificationChannelID(r.Header) != open.ID {
			http.Error(w, "unknown channel", http.StatusNotFound)
			return
		}
		n, err := google.ParseNotification(r.Header, open)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		got = append(got, n)
	})
	if _, err := e.fake.PutEvent(firmCal, fakeTimed("Outside", start, 30), jordan); err != nil {
		t.Fatal(err)
	}
	codes := e.fake.Deliver(handler)
	if fmt.Sprint(codes) != "[200 200]" || len(got) != 2 || got[0].State != "sync" || got[1].State != "exists" || got[1].MessageNumber != 2 || got[1].ResourceID != open.ResourceID {
		t.Fatalf("codes=%v got=%+v", codes, got)
	}

	if err := e.c.StopChannel(ctx, open); err != nil {
		t.Fatal(err)
	}
	if len(e.fake.Channels()) != 0 {
		t.Fatal("channel still open")
	}
	if err := e.c.StopChannel(ctx, open); err != nil {
		t.Fatalf("stopping a closed channel: %v", err)
	}
	e.fake.Fail("channels.stop", 500, "backendError", "Backend Error")
	if err := e.c.StopChannel(ctx, open); kindOf(t, err) != google.KindServer {
		t.Fatalf("stop 500 err = %v", err)
	}
}

func TestParseNotificationRefusesForgeries(t *testing.T) {
	ch := google.Channel{ID: "chan1", ResourceID: "res1", Token: "secret-channel-token", Expiration: start.Add(time.Hour)}
	good := func() http.Header {
		h := http.Header{}
		h.Set("X-Goog-Channel-ID", "chan1")
		h.Set("X-Goog-Channel-Token", "secret-channel-token")
		h.Set("X-Goog-Resource-ID", "res1")
		h.Set("X-Goog-Resource-State", "exists")
		h.Set("X-Goog-Message-Number", "7")
		return h
	}
	n, err := google.ParseNotification(good(), ch)
	if err != nil || n.State != "exists" || n.MessageNumber != 7 || n.ChannelID != "chan1" {
		t.Fatalf("good notice = %+v %v", n, err)
	}
	bad := map[string]func(http.Header){
		"wrong token":    func(h http.Header) { h.Set("X-Goog-Channel-Token", "guess") },
		"no token":       func(h http.Header) { h.Del("X-Goog-Channel-Token") },
		"wrong channel":  func(h http.Header) { h.Set("X-Goog-Channel-ID", "chan2") },
		"wrong resource": func(h http.Header) { h.Set("X-Goog-Resource-ID", "res2") },
		"bad state":      func(h http.Header) { h.Set("X-Goog-Resource-State", "update") },
		"bad number":     func(h http.Header) { h.Set("X-Goog-Message-Number", "x") },
	}
	for name, change := range bad {
		h := good()
		change(h)
		_, err := google.ParseNotification(h, ch)
		if !errors.Is(err, google.ErrBadNotification) {
			t.Fatalf("%s: err = %v", name, err)
		}
		if strings.Contains(err.Error(), "secret-channel-token") {
			t.Fatalf("%s: error quotes the token", name)
		}
	}
	// A channel with no token never validates anything.
	if _, err := google.ParseNotification(http.Header{"X-Goog-Channel-Id": {"chan1"}, "X-Goog-Resource-State": {"exists"}}, google.Channel{ID: "chan1"}); err == nil {
		t.Fatal("tokenless channel accepted a notice")
	}
}

func TestConnectionTestReadsWritesAndDeletes(t *testing.T) {
	e := newEnv(t)
	res, err := e.c.TestConnection(ctx, firmCal)
	if err != nil || !res.Read || !res.Wrote || !res.Deleted || !strings.Contains(res.Message, "The connection works") {
		t.Fatalf("result = %+v %v", res, err)
	}
	if len(e.fake.Events(firmCal)) != 0 {
		t.Fatal("test event left behind")
	}
	if lastRequest(t, e.fake, "events.list").Query.Get("maxResults") != "1" {
		t.Fatal("test read more than one event")
	}

	// Read fails.
	res, err = e.c.TestConnection(ctx, riley)
	if err == nil || res.Read || !strings.Contains(res.Message, "couldn't read this calendar") {
		t.Fatalf("unshared = %+v %v", res, err)
	}
	// Write fails.
	e.fake.AddCalendar("readonly@group.calendar.google.com", "Docket", zone, jordan)
	e.fake.Share("readonly@group.calendar.google.com", saEmail, "reader")
	res, err = e.c.TestConnection(ctx, "readonly@group.calendar.google.com")
	if err == nil || !res.Read || res.Wrote || !strings.Contains(res.Message, "couldn't write") || !strings.Contains(res.Message, saEmail) {
		t.Fatalf("read only = %+v %v", res, err)
	}
	// Delete fails: the admin is told to remove the test event by hand.
	e.fake.Fail("events.delete", 500, "backendError", "Backend Error")
	res, err = e.c.TestConnection(ctx, firmCal)
	if err == nil || !res.Wrote || res.Deleted || !strings.Contains(res.Message, "by hand") {
		t.Fatalf("delete fails = %+v %v", res, err)
	}
	left := e.fake.Events(firmCal)
	if len(left) != 1 || left[0].Summary != google.TestTitle || left[0].Transparency != "transparent" {
		t.Fatalf("left = %+v", left)
	}
}

func TestConnectionTestCleansUpWhenTheAnswerIsLost(t *testing.T) {
	e := newEnv(t)
	e.fake.LoseAnswer("events.insert")
	res, err := e.c.TestConnection(ctx, firmCal)
	if err == nil || res.Wrote {
		t.Fatalf("res = %+v %v", res, err)
	}
	if left := e.fake.Events(firmCal); len(left) != 0 {
		t.Fatalf("test event left behind: %+v", left)
	}
}
