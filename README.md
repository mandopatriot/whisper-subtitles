# Whisper Subtitles

A [HolyArrs](https://github.com/HolyArrs/HolyArrs) plugin that writes
subtitles from the video's audio and lines up saved subtitles with the
speech, using your own [Whisper Pro ASR](https://github.com/ventura8/Whisper-Pro-ASR)
server.

It does two jobs with one Whisper server, and only one piece of audio goes
to the server at a time. Writing a subtitle goes before syncing one.

It needs HolyArrs 1.3.23 or later: 1.3.11 brought plugin subtitle sites,
and 1.3.23 lets a sync fix change its shift partway, which syncing a
subtitle made for another cut needs.

## Subtitles written from the audio

Add a subtitle site of kind **Plugin** with the address
`plugin://whisper-subtitles`. HolyArrs then searches it like any other site.

- **What is offered.** One subtitle for each wanted language spoken in one of
  the video's audio tracks. Commentary and audio description are never
  offered. Searching reads only the video's header and never calls Whisper.
- **Untagged tracks.** A dialogue track with no language tag is offered once
  Whisper has heard which language it is. The first search for it asks for
  a check and offers nothing for that track; the check runs after every
  transcription and sync, sending 30-second pieces from the middle of the
  video to the server's `/detect-language` one at a time (never more than 30
  seconds: Whisper Pro ASR's INTEL-WHISPER engine hangs on longer language
  checks). The first piece that names a language with a confidence of 0.9
  or more settles it; after one that is unsure or heard no speech the next
  goes, up to three, and a language at least two of them name at 0.8 or
  more is taken. A later search
  (or **Look for subtitles**) then offers it. A language a tagged dialogue
  track in the same file already has is never taken for an untagged one,
  since that is most likely another mix of the same dialogue. A check that
  named no language is tried again after 7 days; checks are kept in the
  plugin's data folder.
- **How it is written.** When HolyArrs picks an offer, the plugin sends the
  track to Whisper in 90-second pieces (with 15 seconds more on each side, so
  speech across a cut is heard whole), always with the track's language. The
  smallest track in that language is used, so a lossy track goes before a
  lossless one. Pieces stop at 64 MiB, so a lossless track is sent in shorter
  pieces. The SRT is built from Whisper's timed segments: at most two lines
  of 42 characters and 7 seconds per line, split at word timings when the
  server gives them. A line that must be split ends after the last sentence
  end that leaves it at least a third full, else after the last clause mark
  (comma, semicolon, colon or dash), else where the limits fall; its two
  lines wrap after such a mark when that is at most 8 characters less
  balanced, and a segment that needs more than one line is split into lines
  of about equal length, so no word is left alone. A line the next one
  follows within a second is joined to it when both fit one line of the
  subtitle (two rows of 42 characters, 7 seconds); otherwise
  lines show at least 1 second when there is room, and always keep 84 ms
  between them (the next one starting a little later if it must).
- **Silence.** Every `/asr` upload asks the server to skip silence before decoding
  (`vad_filter`, which Whisper Pro ASR runs with Silero VAD). The plugin
  can't find silence itself without decoding the audio, so pieces are still
  uploaded whole. A server that refuses the option gets the request again
  without it, and none of it from then on until the plugin restarts.
- **What is left out.** Segments Whisper marks as likely not speech: a
  `no_speech_prob` above 0.6 together with an `avg_logprob` below -1.0
  (Whisper's own silence rule), or a `no_speech_prob` above 0.9 on its own.
  Low confidence alone never removes a line, since it can be real speech that
  is hard to hear. Lines of only punctuation, such as ".". A line that is
  only "you", "thank", "thank you", "thanks for watching" or "thank you for
  watching" and starts within 250 ms of a piece's start or a 30-second mark
  inside it, where Whisper makes them up (the same words anywhere else are
  kept). A line Whisper repeats three or more times in a row is
  kept once. A video over 20 minutes with fewer than 10 lines heard gets no
  subtitle.
- **What HolyArrs does with it.** It marks the file *Written from the audio*,
  uses it only when no subtitle made by a person passes, and replaces it when
  a person's subtitle turns up later. The plugin never writes into your
  Library.
- **Restarts.** Each finished piece and each finished subtitle is kept in the
  plugin's data folder (subtitles for 7 days, at most 200 and 100 MB
  together), so a restart of the plugin or of HolyArrs picks up where it
  stopped.

## Sync

When HolyArrs saves or upgrades a subtitle, the plugin cuts twelve 90 second
pieces of the video's sound (away from the end credits), asks your Whisper
server what is said and when, and matches that against the subtitle's lines.
Where neighbouring pieces disagree and one side has too few pieces to tell,
it listens to more (see below).
If the subtitle is early, late, or made for another frame rate, and the
pieces agree, it uses HolyArrs's own Sync fix. The old file goes to the
holding folder and History shows the change. If it is not sure, it leaves
the subtitle alone and logs why.

### Another cut

A subtitle made for another cut of the video, such as the extended edition,
the theatrical one, or a recording with the ads taken out, is right by one
shift in one part and by another after a scene the two cuts don't share.
When three or more pieces in a row agree on one shift and three or more on
another, the plugin sends HolyArrs a break where the shift changes. One
piece that disagrees with its neighbours never makes a break, and two
shifts closer than the minimum (0.3 seconds with word timings, 1 second with
phrase timings) count as one. Where only two pieces in a row heard enough,
because the pieces around them were quiet, the plugin listens to an extra
piece in that stretch: if it agrees, it is the third; if it hears another
shift, or no extra piece hears enough, the subtitle is left alone. A
stretch that two or more of its own pieces contradict is never given a
shift they don't hear; the subtitle is left alone instead.

Breaks close together, such as the ad breaks in a subtitle timed for a TV
broadcast, can leave a part between them with only one or two of the
twelve pieces. Where two neighbouring runs of agreeing pieces disagree and
either has fewer than three, the plugin listens to an extra piece in the
widest stretch between them that no piece has heard, and again, until each
run has three, no stretch is left that holds a piece without overlapping
another, a round of extra pieces hears nothing, or 12 were added. A part
needs about 4½ minutes for three separate pieces, so a shorter one (such as
a short recap) still can't be one, and its subtitle is left alone. A
subtitle with a recap the video doesn't have is left alone too, since its
lines would go before the start. A video whose pieces all agree is heard in
the usual twelve.

Breaks also work together with a frame-rate change, such as a 25 fps
subtitle of another cut: the shifts are measured after the frame-rate
change, and the change and the breaks are sent together. As for a
frame-rate change alone, it must explain two more pieces than anything
without one, with at least six agreeing. Small, even steps across three or
more parts that one straight line would explain are a steady drift from a
frame rate the plugin doesn't try, not breaks, and are left alone.

To find where the shift changes, it listens to more pieces between the two,
halving the stretch each time, until the pieces have heard the whole stretch
between the last line heard at one shift and the first heard at the next.
When a piece in the middle hears nothing new, the next one listens to the
widest stretch not heard yet, from its start. A piece that hears no speech
at all, or only sound such as music or a battle that Whisper can't place in
a language, counts as heard: nothing is said there at either shift. Speech
Whisper is sure is another language doesn't. It uses up
to 5 pieces for one break, or, for a longer quiet stretch, enough to hear
all of it plus one, at most 12. Where the video has a scene the subtitle
lacks, the break goes in the widest gap between the lines there. Where the
subtitle has a scene the video lacks, HolyArrs leaves out its lines, so the
break goes right after them, unless a gap between two lines there is long
enough to take the whole difference, as an ad break is: then the break goes
after that gap and no line is left out. Either way, lines that are only sound notes,
such as (SIGHS) or [door slams], just before the break move with the part
they lead into, unless that would leave out a line heard in the audio. A line
the plugin heard in the audio is never left out or moved by the wrong shift:
if every place would do that, or a piece in between hears three or more
lines agreeing on a third shift, the subtitle is left alone. A line Whisper didn't
make out can still be left out, if it falls inside a stretch where the
subtitle has more than the video.

The log line for each break says how many lines between the last one heard
before it and the first one heard after it were unconfirmed at either
shift: no piece matched them, often because Whisper didn't make them out.
The break goes among those by the gap rules alone, so they may carry the
wrong shift; with 5 or more, a second line names the stretch to check by
eye.

Waiting syncs are kept in the plugin's data folder (language checks too,
for at most 180 days), so a restart picks them up again; one cut off by the restart runs again from its start. A sync
stopped by the time limit or by the Whisper server not answering in time is
tried again by itself, after 30 minutes and then after 2 hours, and then
given up. A subtitle that was checked and left alone is not tried again.

### Timing: words or phrases

- **Word timings give precise sync.** Whisper Pro ASR engines based on
  Faster-Whisper return a time for every word, and the plugin then fixes
  offsets from 0.3 seconds up.
- **Phrase timings are rougher.** Whisper Pro ASR's INTEL-WHISPER engine
  returns phrase timings only unless `INTEL_WORD_TIMESTAMPS=true` is set,
  and in testing those were off by up to half a second per file. With phrase
  timings, the plugin moves a subtitle only when it is off by 1 second or
  more, so a subtitle that is already right is never moved by the server's
  own error. Subtitles written from phrase timings can be up to half a second
  off too.

The plugin asks for word timings on every call and uses them whenever the
server sends them.

### What it checks

- Only subtitles HolyArrs saved (fetched or chosen by hand), beside the
  video, in SRT, VTT, ASS or SSA, never synced before, and not written from
  the audio.
- With **Check subtitles this plugin synced again** on, subtitles this
  plugin synced are checked once more: switching it on queues each one (in
  batches of up to 250, the rest as the queue empties, so events keep their
  room), and **Check these titles** includes them. HolyArrs records a plugin's sync
  like a person's, so the plugin keeps its own list (the newest 5,000) from
  version 1.2.0 on. Subtitles a person synced, or synced before 1.2.0, are
  never checked again. One found right (under the minimum shift) is left
  as it is.
- A subtitle put back with HolyArrs's undo of a Sync fix is never synced
  again on the plugin's own, not by an event, a retry, a re-check or
  **Check these titles**: the log says a person undid its sync. Use
  HolyArrs's Sync fix to sync it by hand. It is told apart by the held copy
  an undo deletes, so a new download, an upgrade, or the same subtitle saved
  again is checked as usual. Fixes from before HolyArrs 1.3.27 can't be
  undone and aren't affected.
- Shows scoring at or above 96, and movies at or above 86, are trusted and
  skipped (both can be changed).
- Subtitles in another language than the sound are skipped.
- The audio track in the subtitle's language is used, a lossy one before a
  lossless one, leaving out commentary and audio description tracks. Its
  language is sent to the server.

## When the Whisper server is away

If the server can't be reached, nothing fails. That is a refused
connection or a name that doesn't resolve, or a lost connection, a 403 or
a 502, 503 or 504 while `GET /asr` fails too. (Through HolyArrs's proxy a
stopped server shows up as an empty 403 or a reset connection, never as
refused.) Then uploads stop, the plugin tries `GET /asr` every 30 seconds,
and both writing and syncing carry on as soon as it answers. The log says
once when it went away and once when it is back. A subtitle being written
keeps its finished pieces, and fails only if the server is still away when
HolyArrs stops waiting for it (an hour after it asked). A server that took
an upload and never answered is different, and so is a 502, 503 or 504
while `GET /asr` answers at once (the server is up but busy): uploads then
pause for 5 minutes, doubling up to an hour. A subtitle being written
waits out the pause and goes on, keeping its pieces; it fails only if the
pause would run past HolyArrs's hour. A sync stops and is tried again
later, and so is one that lost windows to the connection and then had too
few windows to decide: it is not counted as left alone.

## Status page

Open the plugin's card on the **Plugins** page to see its status page.
Only the owner can open it, and it is read only. It shows:

- **The Whisper server:** up, busy (it didn't answer an upload in time, and
  uploads pause for a while) or away (it can't be reached, and the plugin
  checks again every 30 seconds), and what it is doing now: writing a
  subtitle, syncing one or checking a language. The address is not shown.
- **The queue:** syncs waiting and running, subtitles waiting to be written
  and the one being written, and language checks waiting.
- **Recent syncs:** the newest 50, each with its outcome (synced, would sync
  with **Check only** on, left alone and why, or failed), the shift, any
  frame-rate change, the breaks, and the most lines unconfirmed at any one
  break. Five or more are flagged as worth checking by eye.
- **Recent transcriptions:** the newest 50, with how many lines each got
  and how long it took, or why it failed.
- **The data folder:** its size, and how much each part takes. A part, or
  the whole folder, with over 5,000 files and folders shows as "at least",
  since the page stops counting there.

It names files only: no folder, server address or token, and messages
pass through a filter that takes those out first. The page loads its data
again every 15 seconds while it is open, for 10 minutes; after that,
open it again. It follows your device's light or dark setting, since
HolyArrs doesn't tell plugin pages its own.

Version 1.4.0 added the page, so updating to it asks once for **Can add
pages and tools** (`pages.add`). HolyArrs keeps the plugin stopped until
you approve it on the Plugins page, so no syncing or writing happens in
between.

## Setup

1. Approve the Library folders that hold your movies and shows (read only).
2. Set the Whisper server address, such as `http://whisper.example.lan:9000`,
   and add the same name and port under **Also allow your own server**.
3. For subtitles written from the audio, add a subtitle site of kind
   **Plugin** with the address `plugin://whisper-subtitles`. Its
   **Downloads per day** caps how many it writes.
4. Turn on **Check only** for a first run of sync: it logs what it would
   change and changes nothing.
5. To check titles by hand, list their ids in **Check these titles** and save.
6. After updating the plugin, turn on **Check subtitles this plugin synced
   again** to check what it synced before with the newer rules.
7. Approve **Can add pages and tools** for the status page (asked once
   when updating to 1.4.0).

**Write subtitles from the audio** and **Line up saved subtitles** turn each
job off on its own.

MKV and WebM files are read today; other containers get no offer and are
skipped by sync with a log line.

## Recommended limits

The manifest asks HolyArrs for these caps, all within its defaults, so
installing or updating never asks you to approve them. You can change them
for the plugin on the Plugins page; yours always win.

| Limit | Set to | HolyArrs's default | Measured peak |
| --- | --- | --- | --- |
| Memory | 384 MiB | 512 MiB | 20.4 MiB |
| CPUs | 1 | 1 | 0.39 of a core |
| Processes | 64 | 256 | 11 threads |
| Open files | 256 | 1024 | 10 |

Measured on HolyArrs 1.3.32 with plugin 1.3.1, sampling the plugin's
process twice a second: a sync with two breaks and a transcription of a
45-minute episode (a 470 MB file with AAC 5.1 audio), against Whisper Pro
ASR's INTEL-WHISPER engine. Sync is the busy part for the processor: it
reads and matches; for a transcription the work is on the Whisper server.

What the memory holds: one answer from Whisper at a time while it is read
(at most 16 MiB), one piece of the video (at most 16 MiB), and a finished
subtitle (at most 8 MB, with its base64 copy while it is sent). A sync also
keeps the words of each window it heard until it is done: the 12 usual
windows, up to 12 more where pieces disagree, and the probes that place a
break. A 90-second window of real speech is a few hundred words, about
20 KB, so even 4 syncs at once (**Jobs at once**) keep a few MB. Only a
broken server answering with thousands of words per window could go past
the cap; HolyArrs then stops the plugin and starts it again. The plugin
keeps its own memory target at 256 MiB, below the cap, so it collects
garbage well before reaching it.

The processor figure is for one job at a time. With **Jobs at once** above
1, syncs share the one core while they read and match, so each takes a
little longer; uploads to Whisper go one at a time either way. Processes
counts threads, which Go adds while files are read.

The caps need cgroups v2 that HolyArrs may write to; in Docker's default
setup they are not applied, and the log says so at start.

## Code

Besides the README, licence and security policy, the root keeps only what
HolyArrs's catalog reads or builds there: `holyarrs-plugin.json`, `go.mod`,
the icon and a small `main.go`, which the catalog builds with `go build .`. The plugin itself is in `internal/plugin`, and the Matroska
and WebM reader in `internal/media`. Run the tests with `go test ./...`.

## Licence

AGPL-3.0
