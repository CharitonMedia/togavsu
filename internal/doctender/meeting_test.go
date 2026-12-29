package doctender

import (
	"bytes"
	"context"
	"testing"
	"time"
)

// meetingEar answers with set segments, and keeps what it was sent.
type meetingEar struct {
	Models
	answers []Response
	sent    []Request
}

func (e *meetingEar) Call(_ context.Context, req Request) (Response, error) {
	e.sent = append(e.sent, req)
	next := e.answers[0]
	e.answers = e.answers[1:]
	return next, nil
}

func TestHearMeetingPutsTheRoundInFront(t *testing.T) {
	second := wire().SpeechSampleRate * two
	round, piece := bytes.Repeat([]byte{1}, 3*second), bytes.Repeat([]byte{2}, 5*second)
	ear := &meetingEar{answers: []Response{
		{Text: "x", Segments: []Segment{{Start: 0, End: 2, Speaker: "Speaker 1", Text: "I'm Dana."}, {Start: 6, End: 7, Speaker: "Speaker 1", Text: "I'll do it."}}},
		{Text: "I'm Dana. I'll do it."}, {Text: "I'll do it."},
	}}
	s := &Service{d: Deps{Models: ear}}
	got, lead, err := s.HearMeeting(t.Context(), round, piece, []string{"Dana Reyes"})
	if err != nil || lead != 5*time.Second || len(got.Segments) != 2 {
		t.Fatalf("%v %v %+v", err, lead, got)
	}
	sound := soundOf(ear.sent[0].Parts[0].Data)
	if len(sound) != 10*second || !bytes.Equal(sound[:3*second], round) || sound[4*second] != 0 || !bytes.Equal(sound[5*second:], piece) || ear.sent[0].Terms[0] != "Dana Reyes" {
		t.Fatalf("sent %d bytes of sound", len(sound))
	}
	// A model without times can't tell the round from the rest, so it hears the piece alone.
	got, lead, err = s.HearMeeting(t.Context(), round, piece, nil)
	if err != nil || lead != 0 || len(got.Segments) != 1 || got.Segments[0].Text != "I'll do it." || len(soundOf(ear.sent[2].Parts[0].Data)) != 5*second {
		t.Fatalf("%v %v %+v", err, lead, got)
	}
}

func TestSoundOfAPipedWAV(t *testing.T) {
	wav := append([]byte("RIFF\xff\xff\xff\xffWAVELIST\x02\x00\x00\x00abdata\xff\xff\xff\xff"), 1, 2, 3, 4, 5)
	if got := soundOf(wav); !bytes.Equal(got, []byte{1, 2, 3, 4}) {
		t.Fatalf("%v", got)
	}
	if soundOf([]byte("RIFF")) != nil || SoundLength(make([]byte, wire().SpeechSampleRate*two)) != time.Second {
		t.Fatal("length")
	}
}
