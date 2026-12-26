# Media fixtures

One second each, synthetic: ffmpeg's `testsrc` picture at 128 by 96 and 5 frames a second, and a 440 Hz `sine` tone. `media_fixtures_test.go` reads every file through `FFmpeg` in `media.go`, with the `ffmpeg` and `ffprobe` on the path; in the core image those are the image's own build.

| File | Container | Video | Audio |
| --- | --- | --- | --- |
| `h264-aac.mp4` | MP4 | H.264 | AAC |
| `h265-aac.mp4` | MP4 | H.265 | AAC |
| `h264-pcm.mov` | MOV | H.264 | PCM, 8 kHz |
| `vp9-opus.webm` | WebM | VP9 | Opus |
| `vp8-vorbis.mkv` | MKV | VP8 | Vorbis |
| `av1-silent.mp4` | MP4 | AV1 | none |
| `tone.mp3` | MP3 | | MP3 |
| `tone.m4a` | M4A | | AAC |
| `tone.wav` | WAV | | PCM, 8 kHz |
| `tone.ogg` | OGG | | Vorbis |

They were written by a full ffmpeg build, which has the encoders the image's build leaves out. To make them again, with `V='-f lavfi -i testsrc=size=128x96:rate=5:duration=1'`, `A='-f lavfi -i sine=frequency=440:sample_rate=16000:duration=1'` and `B='-map_metadata -1 -fflags +bitexact -flags:v +bitexact -flags:a +bitexact -pix_fmt yuv420p -shortest'`:

    ffmpeg $V $A -c:v libx264 -preset veryslow -crf 38 -c:a aac -b:a 16k -ac 1 $B h264-aac.mp4
    ffmpeg $V $A -c:v libx265 -preset slow -crf 40 -tag:v hvc1 -c:a aac -b:a 16k -ac 1 $B h265-aac.mp4
    ffmpeg $V $A -c:v libx264 -preset veryslow -crf 38 -c:a pcm_s16le -ar 8000 -ac 1 $B h264-pcm.mov
    ffmpeg $V $A -c:v libvpx-vp9 -b:v 0 -crf 55 -c:a libopus -ar 48000 -b:a 12k -ac 1 $B vp9-opus.webm
    ffmpeg $V $A -c:v libvpx -b:v 40k -c:a libvorbis -ar 16000 -q:a 0 -ac 1 $B vp8-vorbis.mkv
    ffmpeg $V -c:v libaom-av1 -cpu-used 6 -crf 55 -b:v 0 -map_metadata -1 -fflags +bitexact -pix_fmt yuv420p av1-silent.mp4
    ffmpeg $A -c:a libmp3lame -b:a 16k -ac 1 -map_metadata -1 -fflags +bitexact -id3v2_version 0 tone.mp3
    ffmpeg $A -c:a aac -b:a 16k -ac 1 -map_metadata -1 -fflags +bitexact tone.m4a
    ffmpeg $A -c:a pcm_s16le -ar 8000 -ac 1 -map_metadata -1 -fflags +bitexact tone.wav
    ffmpeg $A -c:a libvorbis -q:a 0 -ac 1 -map_metadata -1 -fflags +bitexact tone.ogg

The repository ignores `*.mp4` and `*.mov`, so add those four with `git add -f`.
