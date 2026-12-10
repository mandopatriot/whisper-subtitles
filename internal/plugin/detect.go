package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"whisper-subtitles/internal/media"
)

// Untagged audio tracks. A track with no language tag gets an offer once
// Whisper has heard which language it is: windows from the middle of the
// video are sent to /detect-language one by one. The first that names a
// language at detectSureConfidence or more settles it; otherwise all three
// are sent, and a language at least detectAgree of them name, each at
// detectMinConfidence or more, is taken.
// A search never waits for this: it asks for a check and answers without
// the track, and a later search offers it. Checks go to the server after
// every transcription and sync (prioDetect), one at a time.
const (
	detectWindows = 3
	detectAgree   = 2
	// detectWindowMs is the audio one check window sends: the middle 30 s
	// of a usual window. Whisper detects a language from 30 s anyway, and
	// Whisper Pro ASR's INTEL-WHISPER engine never returns from
	// detect_language given more (ventura8/Whisper-Pro-ASR#30, fixed by
	// PR #31, not merged as of 2026-12-05): its fallback hands the engine
	// the whole upload, which hung the server on a 90 s window.
	detectWindowMs      = 30_000
	detectMinConfidence = fitLangProbMin // as sure as a sync window must be
	// detectSureConfidence settles a check with one window: the first that
	// answers this sure ends it, and the others are sent only after a window
	// that is unsure, heard no speech or failed.
	detectSureConfidence = 0.9
	// detectRetry is when a track no check could name is checked again.
	detectRetry     = 7 * 24 * time.Hour
	detectMaxTracks = 4  // untagged tracks checked in one file
	detectMaxQueued = 64 // checks waiting; more are asked again later
	detectMaxKept   = 2000
	// detectMaxAge drops a check this old even under detectMaxKept: its
	// file has most likely been replaced or removed since.
	detectMaxAge = 180 * 24 * time.Hour
	detectFile   = "detections.json"
)

// detectASR is the Whisper call a check makes.
type detectASR interface {
	DetectLanguage(ctx context.Context, path string) (string, float64, error)
}

// detectKey names one track of one version of a video file.
type detectKey struct {
	Folder, Path string
	Size, MTime  int64 // MTime in Unix seconds, as an offer key has it
	Track        uint64
}

func (k detectKey) String() string {
	return fmt.Sprintf("%s\x00%s\x00%d\x00%d\x00%d", k.Folder, k.Path, k.Size, k.MTime, k.Track)
}

// detection is a check's outcome: Lang is "" when no language was sure.
type detection struct {
	Lang       string  `json:"lang,omitempty"`
	Confidence float64 `json:"confidence"`
	At         int64   `json:"at"` // Unix seconds
}

type detectJob struct {
	key   detectKey
	full  string // the video's path on disk
	track media.Track
}

// langDetector checks untagged tracks' languages and remembers them in the
// data folder.
type langDetector struct {
	dataDir string
	asr     detectASR
	queue   *asrQueue
	open    func(path string) (video, io.Closer, error)
	logf    func(format string, args ...any)
	now     func() time.Time

	mu      sync.Mutex
	known   map[string]detection
	pending map[string]bool
	jobs    chan detectJob
}

func newLangDetector(dataDir string, asr detectASR, q *asrQueue, open func(string) (video, io.Closer, error), logf func(string, ...any)) *langDetector {
	d := &langDetector{dataDir: dataDir, asr: asr, queue: q, open: open, logf: logf, now: time.Now,
		known: map[string]detection{}, pending: map[string]bool{}, jobs: make(chan detectJob, detectMaxQueued)}
	if b, err := os.ReadFile(filepath.Join(dataDir, detectFile)); err == nil {
		if err := json.Unmarshal(b, &d.known); err != nil {
			logf("%s: %v; checks start over", detectFile, err)
			d.known = map[string]detection{}
		}
	}
	d.mu.Lock()
	if d.dropOldLocked() > 0 {
		d.saveLocked()
	}
	d.mu.Unlock()
	return d
}

// result gives what is known of k: ok is false while no check has answered,
// or a check that named no language is older than detectRetry.
func (d *langDetector) result(k detectKey) (detection, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, ok := d.known[k.String()]
	if ok && r.Lang == "" && d.now().Sub(time.Unix(r.At, 0)) > detectRetry {
		return detection{}, false
	}
	return r, ok
}

// ask queues a check of k unless one is waiting or running. It never
// blocks: with detectMaxQueued waiting, the next search asks again.
func (d *langDetector) ask(k detectKey, full string, t media.Track) {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := k.String()
	if d.pending[id] {
		return
	}
	select {
	case d.jobs <- detectJob{k, full, t}:
		d.pending[id] = true
	default:
	}
}

// waiting is how many checks wait or run.
func (d *langDetector) waiting() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.pending)
}

// run checks queued tracks one at a time until ctx ends.
func (d *langDetector) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-d.jobs:
			r, err := d.check(ctx, j)
			d.mu.Lock()
			delete(d.pending, j.key.String())
			if err == nil {
				d.known[j.key.String()] = r
				d.saveLocked()
			}
			d.mu.Unlock()
			switch {
			case ctx.Err() != nil:
				return
			case err != nil:
				// Not kept: the next search asks again.
				d.logf("language check of %s, track %d: %v", j.key.Path, j.key.Track, err)
			case r.Lang == "":
				d.logf("language check of %s, track %d: no language was sure enough (%d of %d windows at %.2f or more needed); checked again after %s",
					j.key.Path, j.key.Track, detectAgree, detectWindows, detectMinConfidence, detectRetry)
			default:
				d.logf("language check of %s, track %d: %s (%.2f)", j.key.Path, j.key.Track, r.Lang, r.Confidence)
			}
		}
	}
}

// detectStarts picks detectWindows of the usual window starts from the
// middle of the video, away from openings and credits: windows 4, 7 and 10
// of 12.
func detectStarts(durMs int64) []int64 {
	st := media.WindowStarts(durMs)
	if len(st) < detectWindows {
		return st
	}
	out := make([]int64, 0, detectWindows)
	for i := range detectWindows {
		out = append(out, st[(i+1)*len(st)/(detectWindows+1)])
	}
	return out
}

// check sends j's windows and votes. A window that fails or answers below
// detectMinConfidence has no vote; an error is returned only when no window
// got an answer at all (the server away or stuck), so the check is asked
// again rather than remembered.
func (d *langDetector) check(ctx context.Context, j detectJob) (detection, error) {
	v, closer, err := d.open(j.full)
	if err != nil {
		return detection{}, err
	}
	defer closer.Close()
	durMs, err := windowDur(j.track)
	if err != nil {
		return detection{At: d.now().Unix()}, nil // too large to send: never sure
	}
	durMs = min(durMs, detectWindowMs)
	votes := map[string][]float64{}
	answered := 0
	var lastErr error
	for i, st := range detectStarts(v.Duration()) {
		// The middle of the usual window, or of what the video has of it.
		st += max(0, (min(media.WindowMs, v.Duration()-st)-durMs)/2)
		lang, conf, err := d.window(ctx, fmt.Sprintf("language check of %s, track %d, window %d of %d", j.key.Path, j.key.Track, i+1, detectWindows), v, j.track, st, durMs)
		if ctx.Err() != nil {
			return detection{}, ctx.Err()
		}
		if errors.Is(err, errASRTimeout) {
			// The server is stuck on it: send it nothing more, and don't
			// ask again before detectRetry, or every search would.
			d.logf("language check of %s, track %d: Whisper gave no answer in time (%v); no more windows sent, and checked again after %s",
				j.key.Path, j.key.Track, err, detectRetry)
			return detection{At: d.now().Unix()}, nil
		}
		if err != nil {
			lastErr = err
			continue
		}
		answered++
		if conf >= detectSureConfidence {
			// Sure enough on its own: the other windows aren't sent.
			return detection{Lang: lang, Confidence: conf, At: d.now().Unix()}, nil
		}
		if conf >= detectMinConfidence {
			votes[lang] = append(votes[lang], conf)
		}
	}
	if answered == 0 {
		return detection{}, fmt.Errorf("no window got an answer: %w", lastErr)
	}
	langs := make([]string, 0, len(votes))
	for l := range votes {
		langs = append(langs, l)
	}
	sort.Slice(langs, func(a, b int) bool {
		if len(votes[langs[a]]) != len(votes[langs[b]]) {
			return len(votes[langs[a]]) > len(votes[langs[b]])
		}
		return langs[a] < langs[b]
	})
	r := detection{At: d.now().Unix()}
	if len(langs) > 0 && len(votes[langs[0]]) >= detectAgree && (len(langs) == 1 || len(votes[langs[1]]) < len(votes[langs[0]])) {
		sum := 0.0
		for _, c := range votes[langs[0]] {
			sum += c
		}
		r.Lang, r.Confidence = langs[0], sum/float64(len(votes[langs[0]]))
	}
	return r, nil
}

// window cuts one window to a file in the data folder, sends it to
// /detect-language through the queue and removes the file.
func (d *langDetector) window(ctx context.Context, name string, v video, t media.Track, startMs, durMs int64) (string, float64, error) {
	f, err := newWindowFile(d.dataDir)
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(f.Name())
	win, err := v.Extract(t, startMs, durMs, uploadCapBytes, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return "", 0, err
	case win.Blocks == 0:
		return "", 0, fmt.Errorf("no audio at %d ms", startMs)
	}
	var lang string
	var conf float64
	err = d.queue.send(ctx, prioDetect, nil, nil, func() error {
		var err error
		lang, conf, err = d.asr.DetectLanguage(withUploadName(ctx, name), f.Name())
		return err
	})
	if errors.Is(err, errASRTimeout) {
		d.logf("Whisper gave no answer in time; no uploads for %s: %v", d.queue.timedOut(), err)
	}
	return lang, conf, err
}

// dropOldLocked forgets checks older than detectMaxAge and says how many it
// dropped; d.mu must be held.
func (d *langDetector) dropOldLocked() int {
	n := 0
	for id, r := range d.known {
		if d.now().Sub(time.Unix(r.At, 0)) > detectMaxAge {
			delete(d.known, id)
			n++
		}
	}
	return n
}

// saveLocked writes the known checks younger than detectMaxAge, the newest
// detectMaxKept; d.mu must be held.
func (d *langDetector) saveLocked() {
	d.dropOldLocked()
	if len(d.known) > detectMaxKept {
		ids := make([]string, 0, len(d.known))
		for id := range d.known {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(a, b int) bool { return d.known[ids[a]].At > d.known[ids[b]].At })
		for _, id := range ids[detectMaxKept:] {
			delete(d.known, id)
		}
	}
	b, err := json.Marshal(d.known)
	if err == nil {
		err = writeFileAtomic(d.dataDir, detectFile, b)
	}
	if err != nil {
		d.logf("saving %s: %v", detectFile, err)
	}
}

// untaggedLanguage is what search and make use: the language heard in
// track t of the video at key, when a check named one that no tagged
// dialogue track in tracks already has (that would most likely be another
// mix of the same dialogue). why says what stands in the way otherwise.
func (d *langDetector) untaggedLanguage(k detectKey, tracks []media.Track) (lang string, known bool, why string) {
	r, ok := d.result(k)
	switch {
	case !ok:
		return "", false, "its language hasn't been checked yet"
	case r.Lang == "":
		return "", true, "Whisper wasn't sure of its language"
	case media.TaggedDialogueLanguage(tracks, r.Lang):
		return "", true, fmt.Sprintf("Whisper hears %s, which a tagged track already has: most likely another mix of the same dialogue", r.Lang)
	}
	return r.Lang, true, ""
}
