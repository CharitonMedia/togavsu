package doctender

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// A staff meeting is heard while it goes on, in pieces of about a minute. Each piece is sent
// with the introduction round in front of it, so that the answer has one name for a person in
// both, and a pause between them, so that no line runs from one into the other.

// ErrNoSound means that a piece can't be read as sound, now or later.
var ErrNoSound = errors.New("doctender: there is no sound in it")

// meetingPause is longer than wire().SpeechPauseSeconds, at which a line ends.
const meetingPause = 2 * secondUnit

// CanHearMeetings reports whether this core can read what browsers record.
func (s *Service) CanHearMeetings() bool { return s.d.Media != nil }

// MeetingRoute is which models hear a meeting and read it.
func (s *Service) MeetingRoute(ctx context.Context) (hears, reads Route, err error) {
	if hears, err = s.d.Models.Route(ctx, TaskTranscription, false); err == nil {
		reads, err = s.d.Models.Route(ctx, JobMeeting, false)
	}
	return hears, reads, err
}

// MeetingSound turns what a browser recorded into the plain sound that every model takes.
func (s *Service) MeetingSound(ctx context.Context, name string, data []byte, most time.Duration) ([]byte, error) {
	if s.d.Media == nil {
		return nil, errors.New("this core has no ffmpeg to read a recording with")
	}
	dir, err := os.MkdirTemp("", "meeting-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "piece"+filepath.Ext(name))
	if err := os.WriteFile(file, data, os.ModePerm&^0o177); err != nil {
		return nil, err
	}
	wav, err := s.d.Media.Audio(ctx, file, zeroDuration, most)
	var refused *exec.ExitError
	if errors.As(err, &refused) && ctx.Err() == nil {
		return nil, ErrNoSound
	}
	if err != nil {
		return nil, err
	}
	pcm := soundOf(wav)
	if len(pcm) == zero {
		return nil, ErrNoSound
	}
	return pcm, nil
}

// soundOf takes the samples out of a WAV. One that ffmpeg wrote to a pipe doesn't know its own
// length, so what is there counts and not what the header says.
func soundOf(wav []byte) []byte {
	at := three * four // "RIFF", a length and "WAVE"
	for at+eight <= len(wav) {
		size := int(binary.LittleEndian.Uint32(wav[at+four:]))
		body := at + eight
		if string(wav[at:at+four]) == "data" {
			end := min(body+size, len(wav))
			return wav[body : end-(end-body)%two]
		}
		at = body + size + size%two
	}
	return nil
}

// SoundLength is how long samples from MeetingSound last.
func SoundLength(pcm []byte) time.Duration {
	return time.Duration(float64(len(pcm)) / float64(wire().SpeechSampleRate*two) * float64(secondUnit))
}

// HearMeeting transcribes one piece, with the introduction round in front when there is one.
// lead is how much of the answer's time that takes.
func (s *Service) HearMeeting(ctx context.Context, round, piece []byte, names []string) (resp Response, lead time.Duration, err error) {
	sound := piece
	if len(round) > zero {
		lead = SoundLength(round) + meetingPause
		pause := make([]byte, int(meetingPause/secondUnit)*wire().SpeechSampleRate*two)
		sound = append(append(append(make([]byte, zero, len(round)+len(pause)+len(piece)), round...), pause...), piece...)
	}
	rate := uint32(wire().SpeechSampleRate)
	wav := wavBytes(wavFormat{AudioFormat: uint16(one), Channels: uint16(one), SampleRate: rate, ByteRate: rate * uint32(two), BlockAlign: uint16(two), BitsPerSample: uint16(two * eight)}, sound)
	resp, err = s.d.Models.Call(ctx, Request{Task: TaskTranscription, Terms: names, Parts: []Part{{MediaType: "audio/wav", Name: "meeting.wav", Data: wav}}})
	if err != nil || len(resp.Segments) > zero || resp.Text == "" {
		return resp, lead, err
	}
	if lead > zeroDuration { // a model that gives no times can't tell the round from the rest
		return s.HearMeeting(ctx, nil, piece, names)
	}
	resp.Segments = []Segment{{Text: resp.Text}}
	return resp, lead, nil
}

// ReadMeeting asks for the assignments in what was said.
func (s *Service) ReadMeeting(ctx context.Context, system, ask string) (string, error) {
	resp, err := s.d.Models.Call(ctx, Request{Task: JobMeeting, System: system, Parts: []Part{{Text: ask}}, JSON: true})
	return resp.Text, err
}
