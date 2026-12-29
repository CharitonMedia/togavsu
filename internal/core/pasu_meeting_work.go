package core

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasumeeting"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// What a bot does with a meeting while the page keeps sending: hear each piece, read the new
// lines, put cards on the board, and at the end read it all once more. One turn at a time works
// on one meeting. Whatever fails is tried again, and nothing that was sent is let go before it
// is words.

// workOnPasuMeeting starts a turn, or has the one that runs look once more.
func (a *App) workOnPasuMeeting(id domain.ID) {
	at, _ := a.meetingWork.LoadOrStore(id, new(atomic.Int64))
	asked := at.(*atomic.Int64)
	if asked.Add(int64(oneTask)) > int64(oneTask) {
		return
	}
	go func() {
		for {
			seen := asked.Load()
			ctx, cancel := context.WithTimeout(context.Background(), domain.PasuMeetingWork)
			if err := a.pasuMeetingTurn(ctx, id); err != nil {
				log.Printf("core: meeting %s: %v", id, err)
			}
			cancel()
			if asked.CompareAndSwap(seen, int64(none)) {
				return
			}
		}
	}()
}

// runPasuMeetings looks every minute at the meetings that aren't done: one whose page is gone
// ends by itself, and one that waited for a model or for a restart goes on.
func (a *App) runPasuMeetings(ctx context.Context) {
	s, err := a.pasuMeetingRows(ctx)
	if err != nil {
		return
	}
	list, err := s.index(ctx, s.rows)
	if err != nil {
		log.Printf("core: meetings: %v", err)
		return
	}
	for _, e := range list {
		if e.State == pasuMeetingDone {
			continue
		}
		if e.State == pasuMeetingOn {
			_, err := a.changePasuMeeting(ctx, e.ID, func(_ context.Context, _ settings.Store, m *pasuMeeting) error {
				now := a.now()
				long := now.Sub(time.UnixMicro(m.StartedAt)) >= domain.PasuMeetingLong
				if m.State != pasuMeetingOn || !long && now.Sub(time.UnixMicro(m.SeenAt)) < domain.PasuMeetingSilence {
					return errPasuBotSkip
				}
				m.Alone = !long
				m.State, m.EndedAt = pasuMeetingEnding, domain.UnixMicroUTC(now)
				return nil
			})
			if err != nil && !errors.Is(err, errPasuBotSkip) {
				log.Printf("core: meeting %s: %v", e.ID, err)
			}
		}
		a.workOnPasuMeeting(e.ID)
	}
}

// pasuMeetingTurn does all that can be done now.
func (a *App) pasuMeetingTurn(ctx context.Context, id domain.ID) error {
	for ctx.Err() == nil {
		s, err := a.pasuMeetingRows(ctx)
		if err != nil {
			return err
		}
		m, err := s.get(ctx, s.rows, id)
		var gone *domain.APIError
		if errors.As(err, &gone) {
			return nil // deleted
		}
		if err != nil || m.State == pasuMeetingDone {
			return err
		}
		now := a.now()
		if m.TryAt > domain.UnixMicroUTC(now) {
			return nil // the minute tick comes back to it
		}
		over := now.Sub(time.UnixMicro(m.EndedAt))
		giveUp := m.State == pasuMeetingEnding && over > domain.PasuMeetingGiveUp
		at := slices.IndexFunc(m.Pieces, func(p pasuMeetingPiece) bool { return !p.Heard })
		unread := slices.IndexFunc(m.Lines, func(l pasumeeting.Line) bool { return !l.Read })
		switch {
		case at >= none && !giveUp:
			err = a.hearPasuMeeting(ctx, s, m, m.Pieces[at])
		case unread >= none && !giveUp:
			err = a.readPasuMeeting(ctx, m, m.Lines[max(unread-domain.PasuMeetingBefore, none):unread], m.Lines[unread:], false)
		case m.State == pasuMeetingOn:
			return nil
		case m.missing() > none && over < domain.PasuMeetingLate:
			return nil // the page still has some of it
		case len(m.Lines) > none && !giveUp:
			err = a.readPasuMeeting(ctx, m, nil, pasuMeetingWhole(m.Lines), true)
		default:
			err = a.endPasuMeeting(ctx, m, nil, nil)
		}
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.Join(err, a.holdPasuMeeting(ctx, m, err))
	}
	return ctx.Err()
}

// pasuMeetingWhole is as much of a meeting as one reading holds, the newest when it is too long;
// what is left out was read while it went on.
func pasuMeetingWhole(lines []pasumeeting.Line) []pasumeeting.Line {
	size := none
	for i := len(lines) - oneTask; i >= none; i-- {
		if size += len(lines[i].Text); size > domain.PasuMeetingReadChars {
			return lines[i+oneTask:]
		}
	}
	return lines
}

// holdPasuMeeting says what a meeting waits for, and when it is tried again: soon at first, and
// later every ten minutes.
func (a *App) holdPasuMeeting(ctx context.Context, m pasuMeeting, cause error) error {
	_, err := a.changePasuMeeting(ctx, m.ID, func(_ context.Context, _ settings.Store, m *pasuMeeting) error {
		m.Fails++
		wait := min(time.Duration(m.Fails*m.Fails)*domain.PasuMeetingRetry, domain.PasuMeetingRetryMax)
		m.TryAt = domain.UnixMicroUTC(a.now().Add(wait))
		var why doctender.Refusal
		m.Problem = "The model didn't answer. Nothing is lost: what was said is kept, and it is tried again."
		if errors.As(cause, &why) {
			m.Problem = "The model didn't answer. " + strings.ReplaceAll(why.Error(), " Try again in a few minutes.", "") + " What was said is kept, and it is tried again."
		}
		return nil
	})
	return err
}

// hearPasuMeeting turns one piece into lines.
func (a *App) hearPasuMeeting(ctx context.Context, s *pasuMeetingRows, m pasuMeeting, piece pasuMeetingPiece) error {
	sound := func(p pasuMeetingPiece) ([]byte, error) {
		raw, found, err := s.rows.Get(ctx, pasuMeetingSoundKey(m.ID, p.N))
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, doctender.ErrNoSound
		}
		data, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return nil, doctender.ErrNoSound
		}
		return a.DocTender.MeetingSound(ctx, p.Name, data, domain.PasuMeetingPiece)
	}
	staff, err := a.pasuMeetingStaff(ctx)
	if err != nil {
		return err
	}
	var names []string
	for _, p := range staff {
		names = append(names, p.Name)
	}
	var round []byte
	if first := m.piece(pasuMeetingRound); first != nil && piece.N != pasuMeetingRound && len(m.Spans) > none {
		if round, err = sound(*first); err != nil && !errors.Is(err, doctender.ErrNoSound) {
			return err
		}
	}
	var heard []pasumeeting.Heard
	var lead time.Duration
	pcm, err := sound(piece)
	if err == nil {
		var got doctender.Response
		if got, lead, err = a.DocTender.HearMeeting(ctx, round, pcm, names); err != nil {
			return err
		}
		for _, g := range got.Segments {
			heard = append(heard, pasumeeting.Heard{Start: g.Start, End: g.End, Speaker: g.Speaker, Text: g.Text})
		}
	} else if !errors.Is(err, doctender.ErrNoSound) {
		return err
	}
	_, err = a.changePasuMeeting(ctx, m.ID, func(ctx context.Context, tx settings.Store, m *pasuMeeting) error {
		p := m.piece(piece.N)
		if p == nil || p.Heard {
			return errPasuBotSkip // the person ended it without waiting
		}
		p.Heard, m.Problem, m.Fails, m.TryAt = true, "", none, int64(none)
		if piece.N == pasuMeetingRound {
			m.Spans, m.Voices = pasumeeting.Introductions(heard, staff)
			for _, h := range heard {
				m.Lines = append(m.Lines, pasumeeting.Line{At: piece.At + h.Start, Voice: h.Speaker, Text: h.Text, Read: true})
			}
		} else {
			m.Lines = append(m.Lines, pasumeeting.Place(heard, m.Spans, lead.Seconds(), piece.At)...)
		}
		// New lines stay after those that were read, also when a piece came late.
		slices.SortStableFunc(m.Lines, func(x, y pasumeeting.Line) int {
			if x.Read != y.Read {
				if x.Read {
					return -oneTask
				}
				return oneTask
			}
			return cmp.Compare(x.At, y.At)
		})
		if piece.N == pasuMeetingRound && len(m.Spans) > none {
			return nil // it goes along with every piece, until the end
		}
		return tx.Delete(ctx, pasuMeetingSoundKey(m.ID, piece.N))
	})
	if errors.Is(err, errPasuBotSkip) {
		return nil
	}
	return err
}

// readPasuMeeting has the model find the assignments in some lines, and puts them on the board.
// last is the reading of the whole meeting at its end.
func (a *App) readPasuMeeting(ctx context.Context, m pasuMeeting, before, lines []pasumeeting.Line, last bool) error {
	p, err := a.pasuSchedulePrincipal(ctx, m.OwnerID)
	if err != nil {
		return err
	}
	facts := pasumeeting.Meeting{Title: m.Title, Day: a.firmTime(ctx, time.UnixMicro(m.StartedAt)), Voices: m.Voices, Cards: m.Cards}
	if facts.Staff, err = a.pasuMeetingStaff(ctx); err != nil {
		return err
	}
	open, err := a.pasuTasksByDate(ctx, p, pasutasks.TaskQuery{State: "open"})
	if err != nil {
		return err
	}
	known := map[string]domain.ID{}
	for _, t := range open {
		if len(facts.Open) == domain.PasuMeetingOpenTasks || slices.ContainsFunc(m.Cards, func(c pasumeeting.Card) bool { return c.TaskID == t.ID }) {
			continue
		}
		k := pasumeeting.Known{Ref: pasuOfferTaskRef(t.ID), Title: t.Title, Due: t.DueOn}
		if at := slices.IndexFunc(facts.Staff, func(s pasumeeting.Person) bool { return t.AssigneeID != nil && s.ID == *t.AssigneeID }); at >= none {
			k.Who = facts.Staff[at].Name
		}
		known[k.Ref] = t.ID
		facts.Open = append(facts.Open, k)
	}
	ask := facts.Ask(before, lines)
	var answer pasumeeting.Answer
	for try := range 2 { // a model that answers in the wrong form mostly gets it right the next time
		text, err := a.DocTender.ReadMeeting(ctx, pasumeeting.System(last), ask)
		if err != nil {
			return err
		}
		if answer, err = pasumeeting.Parse(text); err == nil {
			break
		}
		if try > none {
			return err
		}
	}
	found := facts.Check(answer, slices.Concat(before, lines))
	if last {
		return a.endPasuMeeting(ctx, m, &found, known)
	}
	_, err = a.changePasuMeeting(ctx, m.ID, func(ctx context.Context, _ settings.Store, m *pasuMeeting) error {
		for i := range m.Lines {
			m.Lines[i].Read = true
		}
		// All lines are read now, so the clock alone orders them.
		slices.SortStableFunc(m.Lines, func(x, y pasumeeting.Line) int { return cmp.Compare(x.At, y.At) })
		m.Problem, m.Fails, m.TryAt = "", none, int64(none)
		return a.putPasuMeetingCards(ctx, p, m, facts, found, known)
	})
	return err
}

// endPasuMeeting closes a meeting with what the last reading found, and tells people. Sound that
// came since read was read keeps it open, because it would be dropped unheard.
func (a *App) endPasuMeeting(ctx context.Context, read pasuMeeting, found *pasumeeting.Found, known map[string]domain.ID) error {
	staff, err := a.pasuMeetingStaff(ctx)
	if err != nil {
		return err
	}
	var p domain.Principal
	if found != nil {
		if p, err = a.pasuSchedulePrincipal(ctx, read.OwnerID); err != nil {
			return err
		}
	}
	_, err = a.changePasuMeeting(ctx, read.ID, func(ctx context.Context, tx settings.Store, m *pasuMeeting) error {
		if m.State != pasuMeetingEnding || len(m.Pieces) != len(read.Pieces) {
			return errPasuBotSkip
		}
		if found != nil {
			facts := pasumeeting.Meeting{Staff: staff, Voices: m.Voices}
			if err := a.putPasuMeetingCards(ctx, p, m, facts, *found, known); err != nil {
				return err
			}
			m.Summary = found.Summary
		}
		m.State, m.Problem, m.Fails, m.TryAt = pasuMeetingDone, "", none, int64(none)
		if err := dropPasuMeetingSound(ctx, tx, m); err != nil {
			return err
		}
		return a.tellPasuMeeting(ctx, m) // with the end or not at all
	})
	if errors.Is(err, errPasuBotSkip) {
		return nil
	}
	return err
}

func pasuMeetingSeconds(at float64) time.Duration {
	return time.Duration(at * float64(domain.PasuMeetingPiece/domain.PasuMeetingPieceMaxSeconds))
}

// pasuMeetingWords is what a card says of where it comes from.
func (a *App) pasuMeetingWords(ctx context.Context, m *pasuMeeting, facts pasumeeting.Meeting, quote, by string, at float64) string {
	when := a.firmTime(ctx, time.UnixMicro(m.StartedAt).Add(pasuMeetingSeconds(at)))
	out := m.Title + ", " + when.Format("January 2, 3:04 PM") + "."
	if quote != "" {
		if who := facts.Speaker(by); who != "" {
			out += "\n" + who + ": “" + quote + "”"
		} else {
			out += "\n“" + quote + "”"
		}
	}
	return out + "\n" + pasuMeetingPath + string(m.ID) + "#at-" + fmt.Sprint(int(at))
}

// putPasuMeetingCards does on the board what a reading found.
func (a *App) putPasuMeetingCards(ctx context.Context, p domain.Principal, m *pasuMeeting, facts pasumeeting.Meeting, found pasumeeting.Found, known map[string]domain.ID) error {
	for _, c := range found.Cards {
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		c.ID = id
		words := a.pasuMeetingWords(ctx, m, facts, c.Quote, c.By, c.At)
		if c.Again {
			if c.TaskID = known[c.Ref]; c.TaskID == "" {
				continue
			}
			if _, err := a.PasuTasks.Comment(ctx, p, c.TaskID, "It came up again. "+words); err != nil {
				return err
			}
			t, err := a.PasuTasks.Get(ctx, p, c.TaskID)
			if err != nil {
				return err
			}
			c.Version = t.Version
			m.Cards = append(m.Cards, c)
			continue
		}
		draft := pasutasks.Draft{Title: c.Title, DueOn: c.Due, Description: words, Untold: true}
		if c.Maybe() {
			draft.Lane, draft.Description = pasuMeetingLane, "Please check: "+c.Doubt()+"\n"+words
		}
		if c.Who != "" {
			draft.AssigneeID = &c.Who
		}
		t, err := a.PasuTasks.Create(ctx, p, draft)
		if err != nil {
			return err
		}
		c.TaskID, c.Version = t.ID, t.Version
		m.Cards = append(m.Cards, c)
	}
	for _, x := range found.Changes {
		if x.Card >= len(m.Cards) || m.Cards[x.Card].Off {
			continue
		}
		if err := a.changePasuMeetingCard(ctx, p, m, facts, &m.Cards[x.Card], x); err != nil {
			return err
		}
	}
	return nil
}

// changePasuMeetingCard follows what the meeting said later. A task that a person changed since,
// or that was there before the meeting, only gets a comment.
func (a *App) changePasuMeetingCard(ctx context.Context, p domain.Principal, m *pasuMeeting, facts pasumeeting.Meeting, c *pasumeeting.Card, x pasumeeting.Change) error {
	t, err := a.PasuTasks.Get(ctx, p, c.TaskID)
	if err != nil {
		return err
	}
	words := a.pasuMeetingWords(ctx, m, facts, x.Quote, x.By, x.At)
	if c.Again || t.Version != c.Version || t.State != "open" {
		_, err = a.PasuTasks.Comment(ctx, p, c.TaskID, "The meeting said more about this. "+words)
		return err
	}
	if x.Dropped {
		c.Why = strings.TrimSpace(c.Why + " Somebody may have called it off.")
		if _, err := a.PasuTasks.Comment(ctx, p, c.TaskID, "Somebody may have called this off. "+words); err != nil {
			return err
		}
	}
	if x.Who != "" {
		if t, err = a.PasuTasks.AssignUntold(ctx, p, t.ID, t.Version, &x.Who); err != nil {
			return err
		}
		c.Who, c.NoWho = x.Who, ""
	}
	edit := pasutasks.Edit{Version: t.Version}
	if x.Title != "" {
		edit.Title, c.Title = &x.Title, x.Title
	}
	if x.Due != "" {
		edit.DueOn, c.Due = &x.Due, x.Due
	}
	lane := "todo"
	if c.Maybe() {
		lane = pasuMeetingLane
	}
	if lane != t.Lane {
		edit.Lane = &lane
	}
	if edit.Title != nil || edit.DueOn != nil || edit.Lane != nil {
		if t, err = a.PasuTasks.Update(ctx, p, t.ID, edit); err != nil {
			return err
		}
	}
	c.Version = t.Version
	return nil
}

// tellPasuMeeting tells everybody once: those who got something how much, and whoever started
// it that it is written up. When a late piece has it written up again, only what is new or
// went to somebody else counts. A notice names no task, because one could name a client.
func (a *App) tellPasuMeeting(ctx context.Context, m *pasuMeeting) error {
	got, total, look, fresh := map[domain.ID]int{}, none, none, !m.Told
	m.Told = true
	for i := range m.Cards {
		c := &m.Cards[i]
		if c.Off || c.Again {
			continue
		}
		total++
		if c.Maybe() {
			look++
		}
		if c.Told == c.Holder() {
			continue
		}
		c.Told, fresh = c.Holder(), true
		if c.Who != "" && c.Who != m.OwnerID {
			got[c.Who]++
		}
	}
	tasks := func(n int) string {
		if n == oneTask {
			return "1 task"
		}
		return fmt.Sprintf("%d tasks", n)
	}
	for who, n := range got {
		if err := a.planNotify(ctx, []domain.ID{who}, pasuScheduleNoticeKind, "The meeting put "+tasks(n)+" on your board", pasuPath+"?view="+pasuMy, ""); err != nil {
			return err
		}
	}
	if !fresh {
		return nil
	}
	title := "The meeting is written up: " + tasks(total)
	if look > none {
		title += fmt.Sprintf(", %d to check", look)
	}
	return a.planNotify(ctx, []domain.ID{m.OwnerID}, pasuScheduleNoticeKind, title, pasuMeetingPath+string(m.ID), "")
}
