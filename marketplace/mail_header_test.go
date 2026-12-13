package marketplace

import (
	"net/mail"
	"strings"
	"testing"
	"time"
)

func TestMailHeaderHasDateAndMessageID(t *testing.T) {
	from := &mail.Address{Address: "togavsu@example.com"}
	to := &mail.Address{Address: "author@example.org"}
	now := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	head, err := mailHeader(from, to, "Verify your marketplace email", now)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := mail.ReadMessage(strings.NewReader(head + "\r\nbody\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := msg.Header.Date()
	if err != nil || !got.Equal(now) {
		t.Fatalf("Date = %v, %v; want %v", got, err, now)
	}
	id := msg.Header.Get("Message-ID")
	if !strings.HasPrefix(id, "<") || !strings.HasSuffix(id, "@example.com>") || len(id) < 20 {
		t.Fatalf("Message-ID = %q", id)
	}
	other, _ := mailHeader(from, to, "x", now)
	if m2, _ := mail.ReadMessage(strings.NewReader(other + "\r\n")); m2.Header.Get("Message-ID") == id {
		t.Fatal("Message-ID repeated")
	}
	if msg.Header.Get("Subject") != "Verify your marketplace email" || msg.Header.Get("To") != "<author@example.org>" {
		t.Fatalf("header = %q", head)
	}
}
