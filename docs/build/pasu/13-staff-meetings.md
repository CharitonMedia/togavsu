# Staff meetings

A bot listens to a meeting in the room and puts each assignment on the board for whoever has to do it.

- **Sound in:** `web/static/pasu-meeting-sound.js` records pieces of about a minute, cut between two sentences. Each piece is kept in the browser (IndexedDB) from its first seconds until the server has it. `PUT /api/v1/pasu/meetings/{meeting_id}/pieces/{piece}` takes one; sending it again changes nothing.
- **Hearing:** `internal/doctender/meeting.go` sends each piece to the model for recordings, with the round of names in front of it. Models count voices anew in every answer, so whoever speaks in the round under some name is the same one in the piece (`pasumeeting.Place`).
- **Reading:** `internal/pasumeeting` knows nothing of sound. It takes lines with a time and a voice, from wherever they come, asks for the assignments, and takes nothing in the answer on trust: a quote has to be in the lines, a name has to have been said or be the speaker's own, and a day has to be one. What doesn't hold makes a maybe.
- **Cards:** `internal/core/pasu_meeting_work.go` makes ordinary office tasks as whoever started the meeting. Starting it is that person's yes, for that one meeting. A task that a person changed since only gets a comment.
- **Keeping:** a meeting is a sealed settings row under `pasu.private.meetings.`. The sound goes as soon as it is words, the round at the end. There is no migration.
- **What can go wrong:** a model that doesn't answer is asked again for two days. A page that is gone for 45 minutes ends the meeting, and sound that comes later takes it up again.

Tests: `internal/pasumeeting`, `TestPGPasuMeeting` (core), and `TestMeetingInBrowser` with `qc/meeting-page.mjs`.
