package core

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/supervisor"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// setTick saves c's own choice for one row of the Notifications panel on My settings.
func setTick(c *client, kind string, inApp, email bool) {
	c.t.Helper()
	c.must(http.StatusOK, "PUT", "/api/v1/me/notification-preferences", map[string]any{
		"items": []map[string]any{{"kind": kind, "in_app": inApp, "email": email}}})
}

func bellHas(c *client, words string) int {
	c.t.Helper()
	return strings.Count(c.must(http.StatusOK, "GET", "/api/v1/notifications", nil).body, words)
}

func mailed(f *fakeSMTP, to, words string) int {
	n := 0
	for _, m := range f.to(to) {
		if strings.Contains(m.Data, words) {
			n++
		}
	}
	return n
}

// The Deadline reminders ticks decide where a deadline reminder goes, and the in-app one is
// in the bell.
func TestPGDeadlineReminderTicks(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	matter, _ := d.matter("Rivera Dissolution", "", nil)
	due := time.Now().In(d.app.Calendar.Zone(ctx)).AddDate(0, 0, 1).Format(time.DateOnly)
	deadline := func(title, user string) string {
		return str(t, d.admin.must(http.StatusCreated, "POST", "/api/v1/deadlines", map[string]any{
			"title": title, "matter_id": matter, "due_on": due, "responsible_user_id": user}).json, "id")
	}
	run := func() {
		t.Helper()
		if _, err := d.app.Calendar.RunReminders(ctx); err != nil {
			t.Fatal(err)
		}
	}
	const sam = "sam@firm.example"
	check := func(title string, bell, mail int) {
		t.Helper()
		if n := bellHas(d.staff, title+" is due "); n != bell {
			t.Errorf("%s: %d in the bell, want %d", title, n, bell)
		}
		if n := strings.Count(d.staff.must(http.StatusOK, "GET", "/calendar", nil).body, `<span class="muted">`+title+" is due "); n != bell {
			t.Errorf("%s: %d in the Reminders panel, want %d", title, n, bell)
		}
		if n := mailed(d.smtp, sam, "Subject: Deadline: "+title); n != mail {
			t.Errorf("%s: %d mails, want %d", title, n, mail)
		}
	}

	// Someone who has ticked nothing gets the firm's default: both.
	first := deadline("Answer", d.staffID)
	run()
	run()
	check("Answer", 1, 1)

	setTick(d.staff, "deadline_reminder", true, false)
	deadline("Bell only", d.staffID)
	run()
	check("Bell only", 1, 0)

	setTick(d.staff, "deadline_reminder", false, true)
	deadline("Mail only", d.staffID)
	run()
	check("Mail only", 0, 1)

	setTick(d.staff, "deadline_reminder", false, false)
	deadline("Neither", d.staffID)
	run()
	check("Neither", 0, 0)

	// The ticks are for deadlines. An event reminder follows its own days.
	start := time.Now().Add(20 * time.Hour).UTC()
	event := str(t, d.admin.must(http.StatusCreated, "POST", "/api/v1/calendar-events", map[string]any{"title": "Mediation", "kind": "other",
		"starts_at": start.Format(time.RFC3339), "ends_at": start.Add(time.Hour).Format(time.RFC3339), "attendee_user_ids": []string{d.staffID}}).json, "id")
	run()
	if n := bellHas(d.staff, "Mediation is on "); n != 1 {
		t.Errorf("event reminder: %d in the bell", n)
	}

	// Ticked again while it is still due, the reminder comes, once, and nothing that went
	// before is sent a second time.
	setTick(d.staff, "deadline_reminder", true, true)
	run()
	run()
	check("Neither", 1, 1)
	check("Answer", 1, 1)

	// A deleted deadline or event leaves no link to a page that is gone.
	d.admin.must(http.StatusNoContent, "DELETE", "/api/v1/deadlines/"+first, nil)
	d.admin.must(http.StatusNoContent, "DELETE", "/api/v1/calendar-events/"+event, nil)
	if bellHas(d.staff, "Answer is due ") != 0 || bellHas(d.staff, "Mediation is on ") != 0 || bellHas(d.staff, "Neither is due ") != 1 {
		t.Error("the bell kept a deleted record's reminder, or lost another's")
	}

	// The firm's default is what someone without a choice of their own follows.
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/notifications.defaults", map[string]any{
		"value": `{"email":["trust_flag"],"email_locked":["trust_flag"],"in_app":["deadline_reminder"]}`})
	deadline("Firm default", d.attyID)
	run()
	if bellHas(d.atty, "Firm default is due ") != 1 || mailed(d.smtp, attyEmail, "Firm default") != 0 {
		t.Error("the attorney did not follow the firm's default")
	}
}

// The Replenishment requests ticks decide where the lead attorney hears of one.
func TestPGReplenishmentTicks(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	matter, client := d.matter("Estate of Harlow", "", nil)
	ask := func() {
		t.Helper()
		amount := int64(500)
		if _, err := d.app.Trust.CreateReplenishment(ctx, domain.Principal{UserID: domain.ID(d.adminID), Roles: []domain.Role{domain.RoleAdmin}},
			trust.ReplenishmentInput{MatterID: domain.ID(matter), ClientID: domain.ID(client), AmountCents: &amount}, ""); err != nil {
			t.Fatal(err)
		}
	}
	queued := func() (n int) {
		t.Helper()
		if err := d.app.Pool.QueryRowContext(ctx, `SELECT count(*) FROM core.mail_outbox WHERE kind = 'replenishment_request' AND to_address = $1 AND body LIKE '%https://firm.example/trust/replenishment#%'`, attyEmail).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, c := range []struct {
		inApp, email, set bool
		bell, mail        int
	}{{bell: 1}, {set: true, email: true, bell: 1, mail: 1}, {set: true, bell: 1, mail: 1}, {set: true, inApp: true, bell: 2, mail: 1}} {
		if c.set {
			setTick(d.atty, "replenishment", c.inApp, c.email)
		}
		ask()
		if bell, mail := bellHas(d.atty, "Replenishment requested"), queued(); bell != c.bell || mail != c.mail {
			t.Fatalf("%+v: %d in the bell and %d mails so far", c, bell, mail)
		}
	}
}

// The Update failures ticks decide which admins get the mail and the bell, and a mail that
// is tried again doesn't ring the bell twice.
func TestPGUpdateFailureTicks(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	ctx := context.Background()
	d.app.supervisorMailOutbox = filepath.Join(t.TempDir(), "supervisor-mail.jsonl")
	outbox := supervisor.OpenOutbox(d.app.supervisorMailOutbox)
	say := func(subject string) {
		t.Helper()
		if err := outbox.Notify(ctx, subject, "The current version is still running."); err != nil {
			t.Fatal(err)
		}
	}
	drain := func() {
		t.Helper()
		if _, err := d.app.drainSupervisorMail(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check := func(subject string, bell, mail int) {
		t.Helper()
		if b, m := bellHas(d.admin, subject), mailed(d.smtp, adminEmail, "Subject: "+subject); b != bell || m != mail {
			t.Errorf("%s: %d in the bell and %d mails, want %d and %d", subject, b, m, bell, mail)
		}
	}
	say("Update stopped: one")
	drain()
	check("Update stopped: one", 1, 1)

	setTick(d.admin, "update_failure", false, true)
	say("Update stopped: two")
	drain()
	check("Update stopped: two", 0, 1)

	setTick(d.admin, "update_failure", true, false)
	say("Update stopped: three")
	drain()
	check("Update stopped: three", 1, 0)

	setTick(d.admin, "update_failure", false, false)
	say("Update stopped: four")
	say("Restore needs attention: five")
	drain()
	check("Update stopped: four", 0, 0)
	check("Restore needs attention: five", 0, 1) // not an update: every admin gets the mail
	if left, err := outbox.List(); err != nil || len(left) != 0 {
		t.Fatalf("notices left: %+v %v", left, err)
	}

	setTick(d.admin, "update_failure", true, true)
	port := d.smtp.port()
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_port", map[string]any{"value": 1})
	say("Update stopped: six")
	drain()
	check("Update stopped: six", 1, 0)
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/mail.smtp_port", map[string]any{"value": port})
	drain()
	check("Update stopped: six", 1, 1)
	if n := bellHas(d.staff, "Update stopped"); n != 0 {
		t.Errorf("staff got %d update notices", n)
	}
}
