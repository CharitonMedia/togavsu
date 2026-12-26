package doctender

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// mediaFixture is one file in testdata/media and what it holds.
type mediaFixture struct {
	name         string
	video, audio bool
}

// mediaFixtures are the containers and codecs the core image's ffmpeg must read: MP4
// with H.264 and with H.265, MOV, WebM, MKV, AV1, MP3, M4A, WAV and OGG.
var mediaFixtures = []mediaFixture{
	{"h264-aac.mp4", true, true},
	{"h265-aac.mp4", true, true},
	{"h264-pcm.mov", true, true},
	{"vp9-opus.webm", true, true},
	{"vp8-vorbis.mkv", true, true},
	{"av1-silent.mp4", true, false},
	{"tone.mp3", false, true},
	{"tone.m4a", false, true},
	{"tone.wav", false, true},
	{"tone.ogg", false, true},
}

// TestFFmpegReadsEveryFixture runs each fixture through the whole of media.go's
// contract with the ffmpeg and ffprobe on the path: the length, whether there is a
// sound track, the first sound track as mono WAV at the speech rate, and JPEG frames
// through the fps and scale filters. scripts/ci/test-core-image-cases.sh runs it inside
// the core image, where a skip fails, so the image's own build is what is tested there.
func TestFFmpegReadsEveryFixture(t *testing.T) {
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			if os.Getenv("DOCTENDER_REQUIRE_FFMPEG") != "" {
				t.Fatalf("%s is required (DOCTENDER_REQUIRE_FFMPEG is set) and is not on PATH", bin)
			}
			t.Skipf("%s is not on PATH", bin)
		}
	}
	const (
		fixtureLength = time.Second
		slack         = 200 * time.Millisecond
		interval      = 500 * time.Millisecond
		fixtureWidth  = 128
		fixtureHeight = 96
		narrowWidth   = 64
	)
	tool := MediaTool(FFmpeg{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for _, fx := range mediaFixtures {
		t.Run(fx.name, func(t *testing.T) {
			path := filepath.Join("testdata", "media", fx.name)
			got, err := tool.Duration(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if got < fixtureLength-slack || got > fixtureLength+slack {
				t.Fatalf("duration %v, want about %v", got, fixtureLength)
			}
			hasAudio, err := tool.HasAudio(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if hasAudio != fx.audio {
				t.Fatalf("HasAudio = %v, want %v", hasAudio, fx.audio)
			}
			if fx.audio {
				wav, err := tool.Audio(ctx, path, 0, fixtureLength)
				if err != nil {
					t.Fatal(err)
				}
				checkSpeechWAV(t, wav, fixtureLength, slack)
				// A stretch from the middle is cut to its length.
				part, err := tool.Audio(ctx, path, interval, interval/2)
				if err != nil {
					t.Fatal(err)
				}
				checkSpeechWAV(t, part, interval/2, slack/2)
			}
			if !fx.video {
				return
			}
			var frames []Frame
			if err := tool.Frames(ctx, path, 0, fixtureLength, interval, func(f Frame) error {
				frames = append(frames, f)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(frames) < 2 || len(frames) > 3 {
				t.Fatalf("%d frames at one every %v over %v, want 2 or 3", len(frames), interval, fixtureLength)
			}
			for k, f := range frames {
				if f.MediaType != "image/jpeg" || f.At != interval*time.Duration(k) {
					t.Fatalf("frame %d: %s at %v", k, f.MediaType, f.At)
				}
				cfg, format, err := image.DecodeConfig(bytes.NewReader(f.Data))
				if err != nil || format != "jpeg" {
					t.Fatalf("frame %d is not a JPEG: %q, %v", k, format, err)
				}
				// Narrower than wire().FrameMaxWidth, so scale leaves the size alone.
				if cfg.Width != fixtureWidth || cfg.Height != fixtureHeight {
					t.Fatalf("frame %d is %d by %d, want %d by %d", k, cfg.Width, cfg.Height, fixtureWidth, fixtureHeight)
				}
				if _, _, err := image.Decode(bytes.NewReader(f.Data)); err != nil {
					t.Fatalf("frame %d does not decode: %v", k, err)
				}
			}
			// A frame wider than the limit is scaled down to it, to an even height.
			saved := wire
			wire = func() wireFacts {
				w := saved()
				w.FrameMaxWidth = narrowWidth
				return w
			}
			defer func() { wire = saved }()
			var narrow []Frame
			if err := tool.Frames(ctx, path, 0, fixtureLength, fixtureLength, func(f Frame) error {
				narrow = append(narrow, f)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(narrow) == 0 {
				t.Fatal("no scaled frame")
			}
			cfg, _, err := image.DecodeConfig(bytes.NewReader(narrow[0].Data))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Width != narrowWidth || cfg.Height != fixtureHeight*narrowWidth/fixtureWidth {
				t.Fatalf("scaled frame is %d by %d, want %d by %d", cfg.Width, cfg.Height, narrowWidth, fixtureHeight*narrowWidth/fixtureWidth)
			}
		})
	}
}

// checkSpeechWAV checks what FFmpeg.Audio wrote: 16-bit PCM, one channel, at
// wire().SpeechSampleRate, about want long. ffmpeg writes to a pipe, so it cannot go
// back to fill in the data chunk's size; the samples are whatever follows its header.
func checkSpeechWAV(t *testing.T, wav []byte, want, slack time.Duration) {
	t.Helper()
	const riffHead, chunkHead = 12, 8
	if len(wav) < riffHead || string(wav[:4]) != "RIFF" || string(wav[8:riffHead]) != "WAVE" {
		t.Fatalf("not a WAV file: %d bytes", len(wav))
	}
	var f wavFormat
	var haveFmt bool
	samples := -1
	for at := riffHead; at+chunkHead <= len(wav); {
		id, size := string(wav[at:at+4]), int(binary.LittleEndian.Uint32(wav[at+4:]))
		body := wav[at+chunkHead:]
		if id == "data" {
			samples = len(body)
			break
		}
		if size > len(body) {
			t.Fatalf("chunk %q runs past the end", id)
		}
		if id == "fmt " {
			if err := binary.Read(bytes.NewReader(body[:size]), binary.LittleEndian, &f); err != nil {
				t.Fatal(err)
			}
			haveFmt = true
		}
		at += chunkHead + size + size%2
	}
	if !haveFmt || samples < 0 {
		t.Fatalf("WAV has no format or no data chunk (format %v, data %d)", haveFmt, samples)
	}
	if f.AudioFormat != 1 || f.Channels != 1 || int(f.SampleRate) != wire().SpeechSampleRate || f.BitsPerSample != 16 {
		t.Fatalf("WAV format %+v, want 16-bit PCM, one channel, %d Hz", f, wire().SpeechSampleRate)
	}
	got := time.Duration(float64(samples) / float64(f.ByteRate) * float64(time.Second))
	if got < want-slack || got > want+slack {
		t.Fatalf("WAV is %v long, want about %v", got, want)
	}
}
