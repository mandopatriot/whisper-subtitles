# How it works

HolySubtitles does two jobs with one Whisper server: it writes subtitles from
the audio, and it lines up saved subtitles with the speech. Only one piece of
audio goes to the server at a time, and writing a subtitle goes before syncing
one.

It needs HolyArrs 1.3.23 or later: 1.3.11 brought plugin subtitle sites,
and 1.3.23 lets a sync fix change its shift partway, which syncing a
subtitle made for another cut needs.

- [Subtitles written from the audio](#subtitles-written-from-the-audio)
- [Sync](#sync)
  - [Little speech](#little-speech)
  - [Another cut](#another-cut)
  - [When a sync is tried again](#when-a-sync-is-tried-again)
  - [Timing: words or phrases](#timing-words-or-phrases)
  - [What it checks](#what-it-checks)
- [When the Whisper server is away](#when-the-whisper-server-is-away)
- [Check a title from its menu](#check-a-title-from-its-menu)
- [Status page](#status-page)
  - [Reports](#reports)
  - [Fit score](#fit-score)
  - [Refreshing from the list](#refreshing-from-the-list)

## Subtitles written from the audio

Add a subtitle site of kind **Plugin** with the address
`plugin://whisper-subtitles`. HolyArrs then searches it like any other site,
and the site's **Downloads a day** caps how many subtitles it writes.

- **What is offered.** One subtitle for each wanted language spoken in one of
  the video's audio tracks. Commentary, audio description and an isolated
  score aren't offered, nor is Irish, Kurdish or Esperanto, which Whisper
  doesn't have. Bokmål and Norwegian are one language to it, so a track marked
  as either is offered for both. The plugin knows a commentary and the like by
  the track's flags, or by a word in its name in about 35 languages
  (Commentary, Kommentar, Audiodescripción, AD and the like). One marked by
  neither can still be offered. A language with only such tracks counts as one the video
  doesn't have. A track marked for the hard of hearing is used like any other.
  Searching reads only the video's header and never calls Whisper.
- **Untagged tracks.** A dialogue track with no language tag is offered once
  Whisper has heard which language it is. The first search for it asks for
  a check and offers nothing for that track. The check waits until no
  transcription or sync is waiting for the server. Then it sends 30-second
  pieces from the middle of the video to the server's `/detect-language`, one
  at a time. They are never longer, since Whisper Pro ASR's INTEL-WHISPER
  engine hangs on longer language checks. A server says how sure it is with a
  confidence from 0 to 1. The first piece that names a language with 0.9
  or more settles it. After one that is unsure or heard no speech the next
  goes, up to three, and a language at least two of them name at 0.8 or
  more is taken. A confidence of exactly 1 doesn't settle it alone either:
  the INTEL-WHISPER engine can't tell how sure it is and always says 1.
  Once the language is known, the next search (or **Look for subtitles**)
  offers the track. A server that names the language with no confidence
  (subgen) can't settle a check: after its first such answer the plugin
  says so once in the log and sends no more checks until it restarts, so
  untagged tracks aren't offered with it. A language a tagged dialogue
  track in the same file already has is never taken for an untagged one,
  since that is most likely another mix of the same dialogue. A check that
  named no language is tried again after 7 days. When the server says it is
  busy, the next search asks again. When it gives no answer and can't say why,
  the check is tried again after 6 hours, and from then on every 7 days. The
  results are kept in the plugin's data folder for at most 180 days. A check
  still waiting at a restart isn't kept: the next search asks for it again.
- **How it is written.** When HolyArrs picks an offer, the plugin sends the
  track to Whisper in pieces of about 90 seconds, always with the track's
  language. Each has 15 seconds more on each side, so speech across a cut is
  heard whole. A piece ends in the widest pause Whisper heard within 7 seconds of
  its 90-second mark. Whisper hears the speech around a cut twice and can
  split it into other segments the second time, so one that reaches across the
  cut adds only the words the piece before didn't have. When two or more words
  that both pieces heard still end up in neither one's lines, the log says how
  many and where. A piece ends early where the video is damaged, and the next
  one starts after it, so only those seconds are missing. The status page and
  the subtitle's report say where. With more than a tenth of the video
  damaged, no subtitle is written.
- **Which track.** When several tracks have the language, the smallest is
  used: by stated bitrate when every such track states one, else by codec,
  the usually smaller first (a lossy one before a lossless one), then fewer
  channels. When the file marks exactly one track as default, mono and stereo
  ones beside it are left out first, since they are often commentaries nothing
  else gives away. When that one is mono or stereo itself, it is the one used.
  Pieces stop at 64 MiB, so a track over about 4.5 Mb/s, as some lossless ones
  are, is sent in shorter pieces.
- **How its lines are made.** The SRT is built from Whisper's timed segments
  (a segment is one phrase). Each line has at most
  two rows of 42 characters and stays at most 7 seconds. A longer segment is
  split, at word timings when the
  server gives them. A line's text is always the segment's own, since
  some servers strip the words' spaces. WhisperX leaves out a word it can't
  time, such as a number; that one takes the time between its neighbours.
  A line that must be split ends after the last sentence end that leaves it
  at least a third full. Without one it ends after the last comma, semicolon,
  colon or dash, else where the limits fall. Its two rows break after such a
  mark too, when that makes the longer row at most 8 characters longer. A
  segment that needs more than one line is split into lines of about equal
  length, so a word is seldom left alone. Two lines less than a second apart
  are joined when both fit in one. A line shows for at least 1 second when
  there is room. There are always 84 ms between two lines, even if the next
  one then starts a little later.
  With word timings a line starts with its first word when that is said
  before its segment starts, once the line before is over and has been up for
  a second. A first word more than a second before the next doesn't count:
  Whisper often gives it the wrong time. A line also stays 0.3 seconds after
  its last word, unless the next line or other speech comes sooner.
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
  watching", when it starts within 250 ms of a piece's start or a 30-second mark
  inside it. Whisper makes them up there; the same words anywhere else are
  kept. A line Whisper repeats three or more times in a row is
  kept once. A video over 20 minutes with fewer than 10 lines heard gets no
  subtitle.
- **What HolyArrs does with it.** It marks the file *Written from the audio*,
  uses it only when no subtitle made by a person passes, and replaces it when
  a person's subtitle turns up later. With a translator set up in HolyArrs,
  HolyArrs translates first when it can. The plugin never writes into your
  Library.
- **Restarts.** Each finished piece and each finished subtitle is kept in the
  plugin's data folder, so a restart of the plugin or of HolyArrs
  picks up where it stopped. So does HolyArrs's next try after one that failed,
  which can come a day or a week later. Subtitles are kept for 15 days, at
  most 200 and 100 MB together. The pieces of an unfinished one are kept for
  15 days after it was last worked on, for at most 50 subtitles. Pieces in
  which the server heard nothing at all are asked for again after 2 days.
- **Films with almost no speech.** They get no subtitle, and the plugin
  remembers that for 15 days as long as the video and the Whisper server's
  address stay the same.
- **What can still go wrong.** Whisper now and then writes a scene twice, the
  first time some seconds too early. With a server that sends no word times, a
  short line where two pieces meet can appear twice. When parts of the audio
  track are missing, without the file being damaged, what comes after the hole
  is heard, and written, too early.

## Sync

When HolyArrs saves or upgrades a subtitle, the plugin cuts twelve pieces of
90 seconds from the video's sound, away from the end credits (a short video
gets fewer, see below). It asks your Whisper
server what is said and when, and matches that against the subtitle's lines.
HTML codes in a subtitle, such as `&lrm;` or `&amp;`, are read as what they
stand for.
Where neighbouring pieces disagree and one side has too few pieces to tell,
it listens to more (see [Another cut](#another-cut)). It also does in a film
with [little speech](#little-speech).
If the subtitle is early, late, or made for another frame rate, and the
pieces agree, it uses HolyArrs's own Sync fix. The old file goes to the
holding folder and History shows the change. If it is not sure, it leaves
the subtitle alone and logs why. A line the subtitle holds twice within 0.1
seconds, as an .ass file does for its outline, counts as one line. Words that
come back later in much the same way are not used, since they could be either.

A video under 18 minutes is heard from its start to its last sixth, in
pieces that start at least 30 seconds apart. Pieces that overlap hear some
lines twice; each line counts for one piece only. A fix needs five pieces
that agree, so a video under 4:12 is never fixed. A short video is also left
alone when more than a quarter of the subtitle's lines come after the last
one heard at the new timing: too little was heard to say that it holds to
the end.

Sync pieces ask the server not to isolate vocals (`clean_audio=false`). A
sync only needs to place the speech, and with
`ENABLE_VOCAL_SEPARATION=true` Whisper Pro ASR otherwise separates the voices
on each upload: about 8 to 9 s more per 90 s piece, which makes a sync check
roughly three times slower. Subtitles written from the audio don't send
it, so they follow the server's own setting. A server that refuses the
option gets the upload again without it, and sync sends no `clean_audio`
from then on, until the plugin restarts.

### Little speech

A fix needs five pieces that hear the same shift (six for a frame-rate
change), and three quarters of the pieces that count, those with three or
more matched lines. In a film with little speech too few pieces may count,
even when they agree. Where at least three agree, with that share, and only
the number falls short, the plugin listens to one more piece at a time, at
most four. Each goes where the subtitle has the most lines, in a stretch of
the film where no piece has backed the shift yet, and the lines are looked
for at the shift the others heard. It stops once enough pieces agree. If a
new piece hears another shift, or four aren't enough, the subtitle is left
alone.

That is rare: of 47 films and episodes in testing it concerned one film.
Such a check takes up to a third longer.

### Another cut

A subtitle can be made for another cut of the video, such as the extended
edition, the theatrical one, or a recording with the ads taken out. Then one
part needs one shift, and the part after a scene the two cuts don't share
needs another.
Breaks are fixed only with word timings. Phrase timings place them too
roughly: in testing they fixed 2 of 11 subtitles with two breaks, and left
one with 42% of its lines more than a second out. With phrase timings, a
subtitle whose pieces are heard at different shifts is left alone, and the
log names the parts; it is never given one shift for all of them.
When three or more pieces in a row agree on one shift and three or more on
another, the plugin sends HolyArrs a break where the shift changes. One
piece that disagrees with its neighbours never makes a break, with one
exception: the first or the last piece with matched lines, when the
fix would leave its lines clearly worse off. That end may be right already.
Clearly worse is a second or more further off than now, or now under a second
off and then a second or more, at least half a second worse. With word timings
that end then gets a break of its own and stays exactly as it is, and the rest is fixed. So
does a long quiet end, where each piece heard only a line or two: four lines
or more, most of which agree, are enough to leave it as it is. Where the break
can't be placed, the subtitle is left alone. It is also left alone when the
piece next to an end that stays disagrees as well. With phrase timings, or a
frame-rate change, which moves every line, it is left alone when an end would
get a second or more further off. An end that is a second off already can still
get up to a second worse, for the rest that is put right.

Two shifts closer than the minimum (0.3 seconds with word timings, 1 second with
phrase timings) count as one. Where only two pieces in a row heard enough,
because the pieces around them were quiet, the plugin listens to an extra
piece in that stretch: if it agrees, it is the third; if it hears another
shift, or no extra piece hears enough, the subtitle is left alone. Two at the
start or the end that need no shift don't need a third, since nothing is moved
there. Where there is no room for an extra piece between those already heard,
or those heard too little, one may overlap them. Then only lines said where no
piece has listened yet count, and three of them have to be heard at that shift.

A first or last part that starts less than 0.65 seconds early stays as it is (no
frame-rate change), as a whole subtitle does: people's subtitles often show a
line a little before it is said. When no part is left to move, the subtitle counts as in sync.

A last part that does move is checked to its end. When more than 10% of the
lines come after the last one heard at its shift, the plugin listens there
again, to at most two pieces. A few lines in each of several pieces count
together: four or more at that shift, and more than were heard elsewhere. If a
piece hears the last lines a second or more from it, or more than 15% are still
unheard at it, the subtitle is left alone. Between the two the fix is sent, and
the log says so. These pieces and the overlapping ones are at most three for
one check. A
stretch that two or more of its own pieces contradict is never given a
shift they don't hear; the subtitle is left alone instead.

A subtitle that needs no fix is not always right to the end. Five or more
lines of its first or last piece may be heard two seconds or more off, or two
or more pieces may hear lines that lie over 10 minutes away. Then the log and
the report say only part of it is in sync, and nothing is sent.

Breaks close together, such as the ad breaks in a subtitle timed for a TV
broadcast, can leave a part between them with only one or two of the
twelve pieces. Where two neighbouring runs of agreeing pieces disagree and
either has fewer than three, the plugin listens to an extra piece in the
widest stretch between them that no piece has heard. It goes on until each
run has three, or no stretch is left that holds a piece without overlapping
another. It also stops when a round of extra pieces hears nothing, after 12
of them, or after 6 rounds. A part
needs about 4½ minutes for three separate pieces, so a shorter one (such as
a short recap) still can't be one, and its subtitle is left alone. A
subtitle with a recap the video doesn't have is left alone too, since its
lines would go before the start. A video where enough pieces
agree is heard in the usual twelve.

Breaks also work together with a frame-rate change, such as a 25 fps
subtitle of another cut: the shifts are measured after the frame-rate
change, and the change and the breaks are sent together. As for a frame-rate
change alone, it must explain two more pieces than anything without one,
with at least six agreeing. Frame rates as close as 24 and 23.976 can
explain as many pieces: then the one the pieces are heard closer to is
taken. One odd piece between pieces that agree on a frame rate doesn't make
it breaks either, unless the breaks are heard closer. Small, even steps
across three or more parts that one straight line would explain are a steady
drift from a frame rate the plugin doesn't try, not breaks, and are left
alone.

To find where the shift changes, it listens to more pieces between the two
and halves the stretch each time. It goes on until the pieces have heard the
whole stretch between the last line at one shift and the first at the next.
A line that is the only one heard at its shift there may be misheard, so the
stretch past it is heard too.
When a piece in the middle hears nothing new, the next one listens to the
widest stretch not heard yet, from its start. A piece that hears no speech
at all, or only sound such as music or a battle that Whisper can't place in
a language, counts as heard: nothing is said there at either shift. When
three or more of its lines match the subtitle at one of the two shifts, it
counts as speech, however unsure Whisper is of the language. Speech
Whisper is sure is another language doesn't. It uses up
to 5 pieces for one break, or, for a longer quiet stretch, enough to hear
all of it plus one, at most 12. The stretch past a lone line has up to 12
of its own, on each side of the break. Where the video has a scene the subtitle
lacks, the break goes in the widest gap between the lines there. Where the
subtitle has a scene the video lacks, HolyArrs leaves out its lines, so the
break goes right after them. A gap between two lines there can be long
enough to take the whole difference, as an ad break is. Then the break goes
after that gap and no line is left out. Either way, lines that are only sound notes,
such as (SIGHS) or [door slams], just before the break move with the part
they lead into, unless that would leave out a line heard in the audio. A line
the plugin heard in the audio is never left out or moved by the wrong shift
(except one or two misheard ones, below). If every place would do that, or if a
piece in between hears three or more
lines agreeing on a third shift, the subtitle is left alone. It is also left alone
when five or more lines there, songs and sound notes aside, lie where the pieces
heard no speech at all: the shift could change anywhere among them. The same goes for
a scene in another language. When the pieces that heard words, but none of the
lines, hold five or more of them together, the one with the most is sent once
more without the audio track's language to find that out, and another one only
when that leaves it open, four at most. A line Whisper didn't
make out can still be left out, if it falls inside a stretch where the
subtitle has more than the video.

Whisper doesn't split speech as the subtitle does: two lines can come back
as one phrase, or one line as two. So for a line near a break, the plugin looks
at when the line's own first words come. That tells its shift where the two are
1.2 seconds or more apart and the words make it clear. Otherwise it goes by where
the phrase starts and ends. If a line heard at one shift then falls on the
other's side, the subtitle is left alone, unless it is a single misheard one
(below).

Whisper now and then gives a line's words the wrong time. One or two lines
heard at the other shift among many at their own, never two in a row, are
taken as misheard when the shifts are a second or more apart. The same goes
for nearer shifts when both are larger than the distance between them, as in
a subtitle 2.5 seconds late whose second half is half a second later still:
either shift then brings such a line nearer its speech. A line near a break
that doesn't match well enough to be sure, and is found only by its own first
words or its phrase, counts less: one of these can be taken as misheard, when
two or more lines between it and the break were heard at the other shift. With
a second line that disagrees, the subtitle is left alone. The log names them,
and the report counts them as unsure.

The usual pieces stop before the credits. In a subtitle with breaks where
more than 5% of the lines come after the last line heard, up to three more
pieces listen there. Two or more that agree on another shift are a part of
their own. With one alone at a shift a second or more away, the subtitle is
left alone, unless its lines are better left as they are (above). One 0.3 to 1
second off doesn't count, since closing songs read like that. Where Whisper
fails on a piece there or gives no answer in time, the check goes on without
it. When the connection is lost on one, or it comes back without word timings,
the check stops and is tried again later. Of the up to two further pieces
(above), a lost one stops the check only while more than 15% of the lines are
unheard at the last part's shift.

The opening is checked the same way when more than 5% of the lines come
before the first line heard at the first part's shift, with up to three more
pieces. When a piece there hears its lines a second or more from that shift,
the opening gets a break of its own: it stays as it is where that is better,
and moves by its own shift where three pieces agree on it. If that can't be
done and the opening is right as it is, the subtitle is left alone, so no
right opening is moved. An opening that is off too moves with the first part,
but only when the whole fix helps enough. The number of lines a second or more
off must at least halve, with the whole opening counted as off. The status page
and the report then say which lines may be wrong, from when to when and by how
much. When one of the pieces is lost, or comes back without word timings, the
sync is tried again later. Lines nothing can make out, such as over a battle or in another
language, move with the first part.

The log line for each break says how many lines between the last one heard
before it and the first one heard after it were unconfirmed at either
shift: no piece matched them, often because Whisper didn't make them out.
The break goes among those by the gap rules alone, so they may carry the
wrong shift; with 5 or more, a second line names the stretch to check by
eye.

### When a sync is tried again

Waiting syncs are kept in the plugin's data folder, so a restart picks
them up again. One cut off by the restart runs again from its start.

These are tried again by themselves, after 30 minutes and then after 2 hours,
and then given up:

- a sync stopped by the time limit, or by the Whisper server or HolyArrs
  failing (a full disk there, too)
- one whose video couldn't be read for a while
- one whose Library folder is away or empty as it starts, such as a NAS that
  is off
- one that runs while HolyArrs moves its title to another Library folder
- one that lost pieces it can't do without (see [When the Whisper server is
  away](#when-the-whisper-server-is-away))
- each subtitle of a long show that its check didn't reach within the time
  limit. When that leaves hundreds, they are queued 250 at a time, and none is
  dropped.

A subtitle that was checked and left alone is not tried again. A video
renamed in HolyArrs while its sync waits is still checked, under its new name.
HolyArrs takes 600 calls a minute from a plugin; a sync that meets that limit
waits for the next minute and goes on.

### Timing: words or phrases

- **Word timings give precise sync.** When the server returns a time for
  every word, the plugin fixes lines late by 0.3 seconds or more, and,
  where one shift fixes them and at both ends of a subtitle with
  [breaks](#another-cut) (no frame-rate change), lines early by 0.65
  seconds or more: people's subtitles often show a line a little before it
  is spoken, and in testing correct ones read up to 0.6 seconds early. Servers built on Faster-Whisper return them (Whisper Pro
  ASR's FASTER-WHISPER engine, whisper-asr-webservice with
  `ASR_ENGINE=faster_whisper`), and so does
  Whisper Pro ASR's INTEL-WHISPER engine in builds that have
  `INTEL_WORD_TIMESTAMPS`, once it is set to `true`.
- **Whisper's word times run early.** Whisper engines that time words by
  lining their attention up with the audio (DTW: Faster-Whisper,
  openai-whisper, Whisper Pro ASR's INTEL-WHISPER) put every word a little
  before it is spoken: about 0.17 seconds with large-v3, 0.08 with
  large-v3-turbo. Whisper Pro ASR adds its model's own amount back and says
  so (`word_lead_corrected_sec`), and the plugin takes those words as they
  are. Any other server's words it moves 0.17 seconds later, since the answer
  doesn't name the model, so with turbo there they end up about 0.09 seconds
  late. That way a correct subtitle is left alone and a late one is moved by
  the right amount. Parakeet's own word times are left as they are.
- **WhisperX's word times run late.** WhisperX lines its words up with a
  separate alignment model, which puts them late. On 10 subtitles
  (whisper-asr-webservice with `ASR_ENGINE=whisperx`, large-v3) they read a
  median 0.16 seconds later than corrected Faster-Whisper, 7 of the 10
  between 0.13 and 0.19 seconds. Portuguese read 0.09 seconds; Korean and
  one quiet film read about 0.3. The plugin moves aligned words 0.15
  seconds earlier. Diarized words a server marks `word_timing: align` (not
  measured) are moved the same way.
- **How the plugin tells.** It goes by the server's `word_timing` field when
  one is sent, answer by answer. For `mixed` (a Parakeet answer partly
  timed by its Whisper companion), each segment moves by its own mark.
  Answers without the field share one decision per check, made from those
  answers alone: first by `word_lead_corrected_sec` (only DTW servers send
  it), otherwise by the words: WhisperX's `score` field means alignment;
  Parakeet's times usually move in 80 ms steps; DTW times usually fall on
  Whisper's 20 ms steps and aligned ones don't. When the words can't tell
  (too few, or a mix), DTW is assumed. The log says what it decided, once
  per check.
- **Phrase timings are rougher.** Without word timings the plugin times
  whole phrases, which in testing were off by up to half a second per file.
  It then moves a subtitle only when it is off by 1 second or more, so a
  subtitle that is already right is never moved by the server's own error.
  subgen sends phrases only (it times them by words but leaves the words
  out of its answer), so it is read this way too, but closer. On 7
  subtitles (3 films, 4 episodes; subgen's whisper.cpp image,
  large-v3-turbo-q5_0) its phrases read within 0.22 seconds of
  Faster-Whisper's word timings, 0.07 seconds at the median, with no lean
  either way. Shifts of 1.2 and 2.5 seconds were all fixed to within
  0.02 seconds. So when every piece of a check came from subgen, a
  subtitle whose lines come 0.5 seconds late or more is moved, and one
  whose lines come early from 0.65 seconds, as with word timings. Parts of the
  video still count as one unless their shifts differ by 1 second, since
  one or two pieces of a film can read 0.8 seconds off the rest. The
  plugin knows subgen by its answer: a language code with no confidence,
  no length, and phrases with nothing but their times and text. Another
  phrase-only server that answers in that same shape gets the 0.5 second
  minimum too.
  Subtitles subgen writes start earlier than its phrases read for sync:
  its whisper.cpp segments run back to back with no gap, so a
  line that follows a pause starts in the silence before it. On one episode
  30% of written lines started more than half a second early, and the median
  line was 0.31 seconds off.
  Subtitles written from other servers' phrase timings can be up to half a
  second off too.

The plugin asks for word timings on every call and uses them whenever the
server sends them. When most pieces of a check have them, one that came back
without counts as lost, as a server can answer after a crash: the others
decide, and a check that can't do without it is tried again later. When half
the pieces or more have none, the whole check is timed by phrases.

### Subtitles that don't fit the speech

Before it syncs, the plugin compares the subtitle with the speech in the
pieces it already heard, so it costs no extra uploads. It reads the
subtitle with the shift and frame-rate change the sync would make, so one
that only needs a sync looks normal. When too few pieces agree on a shift,
it reads the subtitle as it is and doesn't judge whether it ends early.
For a subtitle made for another cut, each stretch is read with the shift
of its part. A piece counts when Whisper heard it in the subtitle's
language, at least 80% sure (as sync counts it), and heard at least 20
words there. With fewer than 4 such
pieces (a film with little dialogue) there's too little to judge, and
the sync goes on as usual. A subtitle in another language than the audio
is never judged: it has no audio track in its language, or no piece is
heard in its language, and it is left alone as for sync.

A subtitle doesn't fit the speech when:

- **it ends early:** no line covers 2 or more pieces after its last line,
  or 1 piece there that heard 60 or more words. One doesn't count when
  another piece there heard nobody: a song in long credits looks like that.
  A piece counts as covered when the subtitle's words within 3 s of what was
  heard are at least a fifth as many as the words heard.
  Before it says so, the plugin sends two of those pieces (or the only one)
  again without the language of the audio track, and the others only when that
  leaves it open. A song in another language would otherwise come back as words
  in the film's. Croatian, Serbian and Bosnian, both kinds of Norwegian,
  Indonesian and Malay, and Hindi and Urdu count as one here, since Whisper
  mixes them up.
- **it is too sparse:** all its lines hold under a quarter as many words
  as were heard. A subtitle HolyArrs marks as forced is never checked this
  way, or any other way here.
- **it doesn't match the speech:** in 3 or more covered pieces, under 10% of
  the segments heard match one of its lines, and too few pieces agree on any
  shift. The plugin looks through the whole subtitle, so one more than 10
  minutes off still matches. One whose pieces hear it in sync is this
  video's, however freely it is worded. This is a
  subtitle in the wrong language, or for another film or episode. A
  translation (HolyArrs's own, or a site's machine translation) is never
  judged this way: its wording isn't the speech's. Nor is one that may
  follow another version than the audio heard, such as an English subtitle
  that translates the Japanese original beside a freely worded English dub.
  The plugin asks HolyArrs which language the title was made in: when that
  isn't the language heard, or HolyArrs doesn't know and the video has audio
  in another language, the subtitle is left as it is, without a fit score.
  The same goes for one that matches a little more, up to a third of the
  segments, when too few pieces agree on a shift.

Such a subtitle is not synced. The log and the status page say why, with
the numbers. With **Turn down subtitles that don't fit the speech** on,
HolyArrs can turn it down and look for another, which can be one written from
the audio. [Settings](SETTINGS.md#turn-down-subtitles-that-dont-fit-the-speech)
says which ones.

The check runs on the subtitles a sync checks (see below). Checks that
start on their own skip a subtitle trusted by its score; **Check these
titles** and a title's menu check ignore the score, so they check it too. The
pieces leave out the end credits. So a subtitle that stops in about the last
tenth of the video (the last sixth of a short one) may not be caught.

Measured on 10 real subtitles (English, Portuguese and Korean) with word
and with phrase timings, each also cut short, thinned out and given another
language's or film's text. None of the 100 good or borderline cases was
flagged (as is, shifted, another
frame rate, another cut, one line in three kept). Every subtitle
thinned to one line in 25, cut at half way, or given other text was.
Cut at 80%, 8 of 10 were. None of 12 subtitles HolyArrs fetched from
sites (3 of them hearing-impaired) was flagged.

### What it checks

- Only subtitles HolyArrs saved (fetched or chosen by hand), beside an MKV,
  MK3D or WebM video, in SRT, VTT, ASS or SSA, never synced before, and not
  written from the audio.
- With **Check subtitles this plugin synced again** on, those this plugin
  synced are checked once more (see
  [Settings](SETTINGS.md#check-subtitles-this-plugin-synced-again)). They are
  queued in batches of up to 250, the rest as the queue empties, so new
  subtitles keep their room. HolyArrs records a plugin's sync
  like a person's, so the plugin keeps its own list from
  version 1.2.0 on. One found right (under the minimum shift) is left
  as it is, and so is another subtitle that has taken its place since.
- A subtitle put back with HolyArrs's undo of a Sync fix is never synced
  again on the plugin's own, not by an event, a retry, a re-check or
  **Check these titles**: the log says a person undid its sync. Use
  HolyArrs's Sync fix to sync it by hand. It stays so when HolyArrs cleans
  the subtitle afterwards. It is told apart by the held copy an undo deletes,
  so a new download, an upgrade, or the same subtitle saved again over the
  synced one is checked as usual. Fixes from before HolyArrs 1.3.27 can't be
  undone and aren't affected.
- A machine translation (HolyArrs's own, or a site's) is checked and
  reported, but never synced. HolyArrs replaces one once it finds a subtitle
  a person made, and it never replaces a subtitle with a Sync fix, so a sync
  would keep the translation for good. The status page says how far off it
  is. To keep it, re-time it yourself with HolyArrs's Sync fix. One that an
  earlier version synced stays as it is.
- Shows scoring at or above 96, and movies at or above 97 (86 for scores
  HolyArrs saved before 1.4.0), are trusted and skipped (all three can be
  changed; see [Score thresholds](SETTINGS.md#score-thresholds)).
- Subtitles in another language than the sound are skipped, and so are those
  in a language Whisper doesn't have (Irish, Kurdish, Esperanto). Norwegian and
  Bokmål count as one language, Nynorsk as another.
- Japanese, Chinese (Cantonese too), Thai, Lao, Khmer and Burmese
  subtitles can be written from the audio, but aren't checked, synced or
  turned down: these languages put no spaces between words, so a line
  can't be matched to the speech yet. The log says so, and no audio is
  sent. It takes both the subtitle's language and its script. Either more
  than half of its letters are of such a script, or a tenth of them are and
  more than half of its lines on screen have a row that is mostly in it, as
  with a translation in a row of its own. Tags don't count, and lines that
  start together count as one. A subtitle marked as Japanese but mostly in
  Latin letters is checked as usual.
- The same word written with other letters still matches. An accent kept
  as its own character after the letter, as in some Vietnamese subtitles,
  counts as the accented letter, and Serbian in its Latin alphabet
  matches Serbian in its Cyrillic one: HolyArrs calls both Serbian, and
  Whisper answers in either. Reports show Serbian in Latin letters.
- The audio track in the subtitle's language is used, the smallest if
  there are more (chosen as for [writing](#subtitles-written-from-the-audio)),
  leaving out commentary and audio description tracks. Its language is sent
  to the server. If no track is tagged with that language, an untagged one
  is used, and the language Whisper hears decides whether the subtitle is
  checked.

## When the Whisper server is away

If the server can't be reached, nothing fails. These count as away:

- a refused or lost connection, or a name that doesn't resolve
- a 401 (the server wants an API key, or another one than you set) or a 403
- a 404 or a web page (a reverse proxy's answer for a stopped server)
- a 429, 502, 503 or 504 while `GET /asr` fails too

(Through HolyArrs's proxy a stopped server shows up as an empty 403 or a reset
connection, never as refused.) Then uploads stop. The plugin tries `GET /asr`
every 30 seconds while an upload waits, and both writing and syncing carry on
as soon as it answers. The log says
once when it went away and once when it is back. A subtitle being written
keeps its finished pieces, and fails only if the server is still away when
HolyArrs stops waiting for it (an hour after it asked). An upload that went
out three times and left the server away each time is not sent again, since
it may be what crashes it: a sync counts it as a lost window, and a subtitle
being written fails. A server that took
an upload and never answered is different, and so is a 429, 502, 503 or 504
while `GET /asr` answers at once (the server is up but busy): uploads then
pause for 5 minutes, doubling up to an hour. A subtitle being written
waits out the pause and goes on, keeping its pieces; it fails only if the
pause would run past HolyArrs's hour. One whose Library folder is away as it
starts waits for the folder just as long. A sync stops and is [tried again
later](#when-a-sync-is-tried-again). So is one that lost windows to the
connection, a server error or the disk and then had too few to decide, or
lost them where no other piece tells the shift: at the start, at the end, or
two in a row. It is not
counted as left alone. When the last try fails too, nothing is sent;
**Check now** starts it afresh. A piece that gets no answer for any other
reason, such as a damaged part of the video or an upload the server refuses,
stops the fix in the same places. Another try would hear no more, so the
subtitle is then left alone. A piece without any audio in it, such as after
the end of the audio track, doesn't count.

An upload gets 9 minutes and 40 seconds to be sent and answered, since
HolyArrs ends a plugin's connection after 10 minutes. When that runs
out, the plugin first reads the server's `GET /status` (Whisper Pro ASR has
it) to see why. If the server is busy with another client's work, the plugin
closes the connection and sends the upload again at once, with no pause in
between. (A language check gets 3 minutes and isn't sent again: the next search
asks for it.) The server is busy when this upload is listed as queued behind
another client's task. It is also busy when another client's task of at least
10 minutes of audio is running (a whole film sent by Bazarr, say), beside this
upload or ahead of it. The
upload has to stand in the server's queue when that film ends: a program with a
list sends its next one seconds later. The log names the other task by file
name and length only: `Whisper server busy with a long job (Old Mill Road
(1999).mkv, 1h44m10s of audio), sending it again to stay in its queue; this
upload has waited 9m40s, at most 1h15m0s`.

The wait has limits. An upload waits 75 minutes at most in all, counting
every time it is sent. If it is still unanswered then, it times out, and the
usual pause follows. Waiting can't help when more than 10 minutes of other
clients' work is always ahead of it, such as two programs that each send film
after film: every upload then joins the end of the queue and is ended before
its turn. HolyArrs's hour for a subtitle being written and the plugin's job
limit still apply.

An upload is never kept waiting just for being slow. An idle server, and one
with no `/status` (other Whisper servers), time out at 9 minutes and 40
seconds. One that by then had nothing but this upload gets it once more, since
the other work may just have ended, and times out if that happens again: a
server that needs longer for one piece of two minutes is too slow for this
plugin. Only the task list at the start of `/status` is read; the history of
finished tasks after it is never downloaded.

## Check a title from its menu

On HolyArrs 1.4.0 and newer, the **More** menu of each movie and show in
the Library has **Check this title's subtitles**. It opens a page with
the title's name and a **Check now** button, which queues every subtitle
HolyArrs saved for that title for a check, as **Check these titles** does:
the score threshold doesn't apply, and every other rule does. The status
page shows how each one went, and the log says
`title 42 (Tin Harbor): its subtitles are queued for a check from its menu`.

- Only the button queues anything; opening or reloading the page doesn't.
- A title already waiting or being checked isn't queued again, and one
  queued in the last 10 minutes answers that it already was. A check of one
  of its subtitles alone doesn't count: **Check now** still queues them all.
- At most 10 presses of **Check now** or **Check** an hour are taken,
  across all titles, so a page left looping can't fill the queue or keep
  the Whisper server busy. Opening the page isn't counted: it only reads
  the title, its subtitles and, for a show, its episodes from HolyArrs.
- Only a plain title id that HolyArrs names as a movie or show is queued.
- Only the owner sees it, unless the owner lets others in, as for the
  [status page](#status-page).
- These limits are kept in the plugin's data folder, so a restart doesn't
  lift them.
- With **Line up saved subtitles** off, or no Whisper server address that
  can be used, the page says so and queues nothing.

Under **One at a time**, the page also lists the title's subtitles, each
it can check with its own **Check** button. For a show that is every
episode's, in episode order and named like `S01E04 · Undertow` (up to 500;
**Check now** covers any past that), so one episode can be checked
without the whole show: HolyArrs offers plugin pages on a movie's or
show's menu, not an episode's (asked for in HolyArrs/HolyArrs#2516). Each
subtitle shows its language, such as `English · hearing impaired`; the
full file names show on hover. The episode names come from HolyArrs's
episode list (`GET /api/v1/titles/{id}/episodes`, under `library.read`);
without it, a row is named by its video's Version when the title has
several, or else by the video's file name. A title with one Version never
shows its name ("Main" tells nothing apart). Recent syncs on the status
page and each report are named the same way, such as
`Night Ferry · S01E04 · Undertow`, from the same HolyArrs routes; each
title's names are kept 10 minutes. A subtitle that can't be
checked has no **Check** button and a tag saying why: HolyArrs didn't
save it, its timing was already changed, or it was written from the
audio. One that is already queued, or was queued from the page in the
last 10 minutes, says so instead. Reading the list queues nothing. A **Check** press counts toward
the same 10 an hour, and the same subtitle asked for again within 10
minutes answers that it already was. The log says
`title 7, file 70, Film/Film.en.srt (checked by hand): queued for a check from its title's page`.

Older HolyArrs refuse a menu page, so the plugin leaves it out there and
says so once in the log; use **Check these titles** instead.

## Status page

Open the plugin's card under **Add-ons** (the **Plugins** page before HolyArrs 1.4.0) to see its status page.
Only the owner can open it, unless the owner lets admins or everyone in
(HolyArrs 1.4.0 and newer). People with an age limit see it only when the owner
also lets kids in. It is read only, unless **Refresh subtitles
that fit badly** is on (see [Refreshing from the
list](#refreshing-from-the-list)). On HolyArrs 1.4.1 and
newer the owner can also put it in the sidebar, with its **In the
sidebar** switch in the plugin's details. It goes in **Activity**, after
Downloads and History, and can be moved from there. It shows:

- **The Whisper server:** up, busy or away, and what it is doing now: writing a
  subtitle, syncing one or checking a language. Busy means that it didn't
  answer an upload in time, and uploads pause for a while. Away means that it
  can't be reached or wants an API key. The plugin then checks again every 30
  seconds while an upload waits. While nothing is uploaded, the open page asks
  the server itself (`GET /asr`), at most every 30 seconds. No answer within 2
  seconds shows as **No answer**, as some servers answer nothing while they
  work for another program. Without a server address, or with one that
  can't be used, it says so. The address is not shown.
- **The queue:** syncs waiting and running, subtitles waiting to be written
  and the one being written, and language checks waiting. When more than
  500 syncs wait, the oldest are put off until there is room: they come after
  everything else, and the page says how many. As that can take days, such a
  check still shifts a subtitle that is off, but one that doesn't fit the
  speech is only reported, never turned down. When more than 2,000 are
  put off, the oldest are dropped, and for a week the page says how many. What
  a long show left at its time limit doesn't count toward that.
- **Recent syncs:** the newest 50, each with the shift, any
  frame-rate change, the breaks, and the most lines unconfirmed at any one
  break. Five or more are flagged as worth checking by eye. The outcome is one
  of these: synced, would sync (with **Check only** on), left alone and why,
  doesn't fit the speech, turned down, would turn down, written again, or
  failed, saying so when it isn't tried again. A sync that may
  have moved the opening wrong says which lines and by how much (see [Another
  cut](#another-cut)). On HolyArrs
  1.4.0 and newer, selecting a subtitle's name opens its title in the
  Library, and **Report** opens the subtitle's newest report (see
  [Reports](#reports)). A check that ended before it heard anything has
  none, so its row has no **Report**.
- **Could do with a refresh:** the subtitles whose [fit score](#fit-score)
  is under 70, lowest first: the 20 lowest, and **Show all** for up to 100.
  It leaves out checks that failed and subtitles turned down or written again
  since, and those without a score: too little speech was heard, or an older
  version of the plugin (up to 2.1.5) found that it hardly matched, which
  counts only once it is checked again. One that HolyArrs replaced or
  removed leaves the list the next time the plugin reads its title, such as
  when HolyArrs saves another. Each
  shows its language, who made it (from a site, machine-made, chosen by
  hand, or written from the audio), HolyArrs's own score when it has one,
  how sure the fit score is, what took off the most points, and, on
  HolyArrs 1.4.0 and newer, **Report**. A subtitle checked more than once
  counts by its newest check. The list changes nothing unless **Refresh
  subtitles that fit badly** is on (see [Refreshing from the
  list](#refreshing-from-the-list)).
- **Recent transcriptions:** the newest 50, with how many lines each got
  and how long it took, or why it failed.
- **The data folder:** its size, and how much each part takes. Sync
  reports are the plugin's notes on each subtitle it checked: where each
  piece still was after the sync, the numbers it decided by, and, with
  word timings, the furthest 50 lines still more than 0.3 s early or late
  (with up to 70 characters of each one's text). With phrase timings only
  pieces are measured. It keeps the newest 500, one per subtitle and those
  of written subtitles included, and an
  index of their scores (about 300 bytes each) for the list. A part, or
  the whole folder, with over 5,000 files and folders shows as "at least",
  since the page stops counting there.

It names titles, episodes and files, never a folder's path, the server's
address or a token: messages pass through a filter that takes those out
first. A message can still hold an approved folder's name, such as
`movies`, or the server's bare host name, as in a certificate or name
lookup error. The page loads its data
again every 15 seconds while you look at it, for 9½ minutes; after that,
open it again. On HolyArrs 1.4.0 and newer it says beside the time of its last
update when the plugin doesn't answer, as during a restart. On older ones the
whole page is reloaded, and can't say so.

On HolyArrs 1.4.0 and newer the page wears the theme you picked in
HolyArrs, light or dark, its colours and font, and changes with it. It
loads its style and script as files of its own and updates in place. Older
versions block a plugin page's own files, so there the page carries
everything in itself, reloads to update, and follows your device's light
or dark setting. It does the same on 1.4.0 and newer if its script file
fails to load.

The page needs **Can add pages and tools** (`pages.add`), which you approve
when you install the plugin. An update from a plugin version before 1.4.0 asks
for it on the plugin's card. Until you approve, the older version keeps running.

### Reports

On HolyArrs 1.4.0 and newer, each check that hears its windows keeps a
report, which shows what you would otherwise check by eye in a player.
One report is kept per subtitle, its newest check's: **Report** on the
newest row of a subtitle under recent syncs opens it, and a title's
**Check this title's subtitles** page shows the newest 10 of its
subtitles' reports.
A report shows:

- **A timeline** of the video with each piece heard, coloured by how far
  the subtitle still is there after the fix: within 0.3 s, within 1 s, or
  more. Grey means nothing was measured: no line matched, another
  language, or a lost piece. Breaks show as dashed lines, and lines still
  off as dots. Hover over a piece or dot for its numbers.
- **The fix** sent (or that would be, with **Check only**), the timing
  used, and how much of the video was heard, such as "18 of 101 minutes".
  It samples the video, like a careful spot check; it doesn't cover all
  of it.
- **The numbers the sync decided by**, beside what it needs: agreeing
  windows, matched lines that fit, spread.
- **With word timings,** how many matched lines are within 0.3 s and 1 s
  of the speech after the fix. With phrase timings only pieces are
  measured, since phrase starts can be off by up to 0.5 s.
- **Spots to check,** by time: lines still more than 0.3 s early or late
  (with their text), pieces still more than 1 s off, and breaks.

A subtitle written from the audio keeps a report too, one per video and
language (its newest): on HolyArrs 1.4.0 and newer, **Report** on a
written row under recent transcriptions opens it. It shows the pieces heard along the video and the
spots worth reading:

- **Lowercase streams:** three or more lines in a row, each of three or
  more words with no capital and no `. , ! ? ; :`, as when Whisper started
  a piece mid-sentence and ran on. Scripts without capitals (Korean,
  Arabic) never count.
- **With word timings, lines run together:** a pause of more than 2 s
  between two words of one line, so two things said apart share a line.
- **With word timings, words held over 2 s:** often text placed over a
  silence.
- **What was left out** while writing: segments dropped as not speech,
  and fillers at a piece's edge, per piece.

When the same video also has a subtitle a person made, in any language, the
plugin compares the two once HolyArrs has saved the written one. It goes by
timing alone, so the language doesn't matter. It adds to the report:

- **Lines run together:** a written line over three or more of the
  person's lines, or over two more than 2 s apart.
- **Dialogue missing:** a 30 s stretch where the person's subtitle has
  four or more lines and the written one at most a quarter as many.
- **Notes over speech:** a written line marked ♪ where the person's lines
  at that time have no notes.

Forced subtitles and other written ones are never used. With
no subtitle a person made, whether dialogue was dropped can't be judged,
and the report says so.

Reports hold short excerpts of the lines, and everyone who can open the
status page can read them.

### Fit score

Each report carries a score out of 100 for how well the subtitle sits on
the speech the plugin heard, after the sync it sent (or would send, with
**Check only**). HolyArrs's own score says how well a subtitle's release
matches the video, which predicts its timing; this one measures the
timing, so the two show side by side. A subtitle HolyArrs scores high and
this one low is the right release with bad timing, or the wrong language
or episode. Points come off for:

- **Timing still off,** window by window, averaged: none up to 0.15 s, 10
  at 0.3 s, 40 at 1 s and 60 at 2 s or more, in straight lines between.
  With word timings a window up to 0.65 s early counts as 0.3 s off, since
  sync leaves those alone. With phrase timings the first 0.3 s off counts
  for nothing, since phrase starts can be off by up to 0.5 s.
- **Lines over a second off,** with word timings: half a point for each
  percent of lines past 10%, at most 20.
- **Windows that disagree** with the rest: up to 20, for their share. One
  that matched only one or two lines and disagrees isn't counted here or for
  the timing: something said twice in a film can match the other place.
- **Lines unsure at a break:** one each, at most 10.
- **What the integrity check found:** 40 for stopping early, 40 for far
  too few lines, and 5 for each stretch of speech with no line before the
  end (at most 20). A subtitle that doesn't match the speech scores 0.
- **A part that isn't in sync,** in a subtitle that is otherwise left alone
  as right: it scores 60 at most.

A subtitle written from the audio is timed to the speech already, so its
score counts what a reader trips over, per hour of video (a video under half
an hour counts as half an hour). Each lowercase stream costs 2, each line run
together 1, and each word held over a silence 2, each kind at most 15.
With a subtitle a person made to compare with, it also loses 2 for each
30 s of missing dialogue, per hour too, at most 20. One written from fewer
than 4 pieces is too short for a score.

Forced subtitles hold only some lines on purpose and get no score. How
sure the score is shows beside it and is never folded in. It is
**sure** with 8 or more windows heard in the language and lines matched in
6 or more, and **check again** with fewer. (For one that doesn't match the
speech, where few lines can match, the 8 windows are enough.) With under 4
windows heard, or lines matched in under 3 (another episode can share a
song), there is
no score: a film with little speech isn't a bad subtitle, only one that
can't be judged. Windows that disagree lower the score, not the sureness:
a subtitle made for another frame rate disagrees with itself for sure.

The weights were tuned on the 42 titles of the word-timing tests (1,840
checks of their subtitles and 11 shifted, frame-rate and break versions):
subtitles left within 0.3 s of the speech scored 81 or more, released ones
left a little early 72 or more, none of them listed, and ones left over a
second off 53 or less. That leaves out four titles whose released subtitle
couldn't be placed for sure. Written ones, on 12 titles, scored 73 to 100.

### Refreshing from the list

With **Refresh subtitles that fit badly** on, some subtitles on the list get a
button. [Settings](SETTINGS.md#refresh-subtitles-that-fit-badly) says which
ones, what the buttons do, and how many a day they change.

**Write again** shows only while writing is on. The new offer has a new name
each time (`v2:…:g1`, `g2`, …), since HolyArrs never takes a turned-down offer
for the video again. The plugin writes it afresh, reusing nothing from
before. If `state.json` is damaged, the plugin reads from its reports
which names are used up.

**Refresh the lowest** passes over any that are gone since or that it has to
leave as they are, for a reason below. Before acting the plugin asks HolyArrs for
the title's subtitles. It goes ahead only if the subtitle is still there, is the one
it checked (or that check's sync), and is the kind the button is for. The
file must also still hold what it held then, so a subtitle you repaired or
replaced by hand stays. A subtitle checked by an older version, which
didn't note that, has to be checked again first; one the plugin wrote goes
by the file's time instead, as those are never checked.
Otherwise it says why and leaves the subtitle as it is. Pressed once more
for the same subtitle, such as on a page opened before, it says that it was
already turned down. **Write again**
also leaves it while the Whisper server can't be reached, since no new one
could be written.

The limit of 10 in any 24 hours is kept across restarts.
When HolyArrs is slow, a press starts no further subtitle after 6 seconds
and says so, since HolyArrs waits 10 seconds for the page. Each
action shows under recent syncs.

40 is far below the list's 70. Every check of the 42-title tests that
scored under 40 with the plugin sure had most of its lines over a second
off: 114 of the 1,840, all shifted, frame-rate or break versions, never a
released subtitle as it was.
