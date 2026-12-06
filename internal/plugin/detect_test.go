package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

func TestParseDetection(t *testing.T) {
	for _, c := range []struct {
		body string
		lang string
		conf float64
		ok   bool
	}{
		{`{"detected_language":"en","language":"en","confidence":0.97,"all_probabilities":{"en":0.97},"speech_duration":31.2}`, "en", 0.97, true},
		// whisper-asr-webservice: the name in detected_language, the code apart.
		{`{"detected_language":"english","language_code":"en","confidence":0.88}`, "en", 0.88, true},
		{`{"detected_language":"en","language":"en","confidence":0.0,"speech_duration":0.0}`, "en", 0, true}, // no speech
		{`{"detected_language":"english","confidence":0.9}`, "", 0, false},                                   // no code anywhere
		{`{"language":"en"}`, "", 0, false},
		{`{"language":"en","confidence":1.2}`, "", 0, false},
		{`not json`, "", 0, false},
	} {
		lang, conf, err := parseDetection([]byte(c.body))
		if (err == nil) != c.ok || lang != c.lang || conf != c.conf {
			t.Errorf("%s: %q %v %v", c.body, lang, conf, err)
		}
		if err != nil && !errors.Is(err, ErrASR) {
			t.Errorf("%s: %v is not ErrASR", c.body, err)
		}
	}
}

// The window goes to /detect-language as audio_file, with no query; the
// answer is read as above.
func TestDetectLanguageRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/detect-language" || r.URL.RawQuery != "" {
			t.Errorf("request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil || len(r.MultipartForm.File["audio_file"]) != 1 {
			t.Errorf("multipart: %v", err)
		}
		fmt.Fprint(w, `{"detected_language":"fr","language":"fr","confidence":0.93}`)
	}))
	defer srv.Close()
	lang, conf, err := newWhisper(srv.URL).DetectLanguage(context.Background(), windowFile(t, []byte("mka")))
	if err != nil || lang != "fr" || conf != 0.93 {
		t.Fatalf("%q %v %v", lang, conf, err)
	}
}

// Windows 4, 7 and 10 of the usual 12: the middle of the video.
func TestDetectStarts(t *testing.T) {
	st := media.WindowStarts(100 * 60_000)
	got := detectStarts(100 * 60_000)
	if fmt.Sprint(got) != fmt.Sprint([]int64{st[3], st[6], st[9]}) {
		t.Errorf("%v, want windows 4, 7 and 10 of %v", got, st)
	}
}

// fakeDetect answers each call in turn.
type fakeDetect struct {
	mu      sync.Mutex
	answers []detectAnswer
	calls   int
}

type detectAnswer struct {
	lang string
	conf float64
	err  error
}

func (f *fakeDetect) DetectLanguage(ctx context.Context, path string) (string, float64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if _, err := os.Stat(path); err != nil {
		return "", 0, fmt.Errorf("window file missing during upload: %v", err)
	}
	a := f.answers[(f.calls-1)%len(f.answers)]
	return a.lang, a.conf, a.err
}

func newTestDetector(t *testing.T, asr detectASR) (*langDetector, *syncBuf) {
	t.Helper()
	log := &syncBuf{}
	av := newFilmAV(100 * 60_000)
	d := newLangDetector(t.TempDir(), asr, newASRQueue(),
		func(string) (video, io.Closer, error) { return av, io.NopCloser(nil), nil },
		func(f string, a ...any) { fmt.Fprintf(log, f+"\n", a...) })
	return d, log
}

// Two of three windows at 0.8 or more must agree; silence (confidence 0)
// and a window that fails have no vote; with no answer at all the check
// is an error, asked again later.
func TestDetectVotes(t *testing.T) {
	// Under detectSureConfidence, so every window is sent and they vote.
	en, fr := detectAnswer{"en", 0.85, nil}, detectAnswer{"fr", 0.88, nil}
	silent, low := detectAnswer{"en", 0, nil}, detectAnswer{"en", 0.79, nil}
	lost := detectAnswer{"", 0, errASRLost}
	for _, c := range []struct {
		name    string
		answers []detectAnswer
		want    string
		err     bool
	}{
		{"all three", []detectAnswer{en, en, en}, "en", false},
		{"two of three", []detectAnswer{en, fr, en}, "en", false},
		{"one each", []detectAnswer{en, fr, silent}, "", false},
		{"silence", []detectAnswer{silent, silent, silent}, "", false},
		{"under the floor", []detectAnswer{low, low, en}, "", false},
		{"a window lost", []detectAnswer{lost, en, en}, "en", false},
		{"no answer", []detectAnswer{lost, lost, lost}, "", true},
		// A window the server got stuck on ends the check, remembered as not
		// sure, so no search asks again before detectRetry.
		{"stuck", []detectAnswer{{"", 0, errASRTimeout}, en, en}, "", false},
	} {
		d, _ := newTestDetector(t, &fakeDetect{answers: c.answers})
		r, err := d.check(context.Background(), detectJob{key: detectKey{Path: "Film.mkv", Track: 2}, full: "x", track: engTrack()})
		if (err != nil) != c.err || r.Lang != c.want {
			t.Errorf("%s: %+v %v, want %q", c.name, r, err, c.want)
		}
		if !c.err && r.At == 0 {
			t.Errorf("%s: no time", c.name)
		}
	}
	stuck := &fakeDetect{answers: []detectAnswer{{"", 0, errASRTimeout}, en, en}}
	d, _ := newTestDetector(t, stuck)
	if _, err := d.check(context.Background(), detectJob{full: "x", track: engTrack()}); err != nil || stuck.calls != 1 {
		t.Errorf("stuck: %v after %d calls, want no error after 1", err, stuck.calls)
	}
	d, _ = newTestDetector(t, &fakeDetect{answers: []detectAnswer{en, en, en}})
	if r, _ := d.check(context.Background(), detectJob{full: "x", track: engTrack()}); r.Confidence != 0.85 {
		t.Errorf("confidence %v, want the mean 0.85", r.Confidence)
	}
}

// A check runs through the queue at the lowest priority, is kept in the
// data folder across starts, and one that named nothing is asked again
// after detectRetry.
func TestDetectRunKeepRetry(t *testing.T) {
	if detectWindows != 3 || detectAgree != 2 || detectMinConfidence != 0.8 || detectRetry != 7*24*time.Hour || detectMaxTracks != 4 {
		t.Fatal("3 windows, 2 agreeing at 0.8, retried after 7 days, 4 tracks")
	}
	fd := &fakeDetect{answers: []detectAnswer{{"", 0, nil}}}
	d, log := newTestDetector(t, fd)
	k := detectKey{Folder: "movies", Path: "Film.mkv", Size: 10, MTime: 20, Track: 2}
	d.ask(k, "x", engTrack())
	d.ask(k, "x", engTrack()) // already waiting: not twice
	if len(d.jobs) != 1 {
		t.Fatalf("%d checks queued, want 1", len(d.jobs))
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { d.run(ctx); close(done) }()
	waitFor(t, "the check", func() bool { _, ok := d.result(k); return ok })
	waitFor(t, "its log line", func() bool { return strings.Contains(log.String(), "no language was sure enough") })
	cancel()
	<-done
	if fd.calls != detectWindows {
		t.Errorf("%d uploads, want %d", fd.calls, detectWindows)
	}
	if !strings.Contains(log.String(), "no language was sure enough") {
		t.Errorf("log %s", log)
	}
	again := newLangDetector(d.dataDir, fd, newASRQueue(), d.open, d.logf)
	if r, ok := again.result(k); !ok || r.Lang != "" {
		t.Errorf("after a restart: %+v %v", r, ok)
	}
	again.now = func() time.Time { return time.Now().Add(detectRetry + time.Hour) }
	if _, ok := again.result(k); ok {
		t.Error("a check that named nothing is still known after detectRetry")
	}
	// A language found is kept past detectRetry (until detectMaxAge, when
	// the file is saved or loaded).
	again.known[k.String()] = detection{Lang: "en", Confidence: 0.9, At: time.Now().Add(-detectRetry - time.Hour).Unix()}
	if r, ok := again.result(k); !ok || r.Lang != "en" {
		t.Errorf("found language: %+v %v", r, ok)
	}
}

func TestASRQueueDetectLast(t *testing.T) {
	q := newASRQueue()
	hold, err := q.acquire(context.Background(), prioSync)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	start := func(name string, p asrPrio, queued int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := q.acquire(context.Background(), p)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			release()
		}()
		waitQueued(t, q, p, queued)
	}
	start("detect", prioDetect, 1)
	start("sync", prioSync, 1)
	start("make", prioMake, 1)
	hold()
	wg.Wait()
	if fmt.Sprint(order) != "[make sync detect]" {
		t.Errorf("order %v", order)
	}
	if prioDetect.String() != "a language check" {
		t.Errorf("%q", prioDetect.String())
	}
}

// An untagged track: the first search asks for a check and offers nothing;
// once the check names the language asked for, a search offers it.
// Commentary and audio description are never checked.
func TestSearchUntaggedChecked(t *testing.T) {
	und := track(3, "und", "A_AAC", 0)
	r := newSearchRig(t, und,
		media.Track{Number: 4, Audio: true, Enabled: true, CodecID: "A_AC3", Commentary: true},
		media.Track{Number: 5, Audio: true, Enabled: true, CodecID: "A_AC3", Name: "Audio Description"})
	d, _ := newTestDetector(t, &fakeDetect{answers: []detectAnswer{{"en", 0.9, nil}}})
	r.s.detect = d
	if got := r.langs(); len(got) != 0 {
		t.Fatalf("first search offers %v", got)
	}
	if !strings.Contains(r.log.String(), "being checked") || len(d.jobs) != 1 {
		t.Fatalf("no check asked (%d queued): %s", len(d.jobs), r.log)
	}
	if j := <-d.jobs; j.track.Number != 3 {
		t.Errorf("checked track %d, want the untagged dialogue track 3", j.track.Number)
	}
	k := detectKey{Folder: "movies", Path: r.ask.Path, Size: r.fi.Size(), MTime: r.fi.ModTime().Unix(), Track: 3}
	d.known[k.String()] = detection{Lang: "en", Confidence: 0.9, At: time.Now().Unix()}
	o := r.s.search(context.Background(), r.ask)
	want := offerKey{Track: 3, Lang: "en", Size: r.fi.Size(), MTime: r.fi.ModTime().Unix()}.String()
	if len(o) != 1 || o[0].Key != want || o[0].Language != "en" {
		t.Fatalf("offers %+v, want %s", o, want)
	}
	// Asked for another language: no offer, and nothing checked again.
	r.ask.Languages = []string{"fr"}
	if got := r.langs(); len(got) != 0 || len(d.jobs) != 0 {
		t.Errorf("French: offers %v, %d checks", got, len(d.jobs))
	}
	// Not sure: no offer, and the reason is logged.
	d.known[k.String()] = detection{At: time.Now().Unix()}
	r.ask.Languages = []string{"en"}
	if got := r.langs(); len(got) != 0 || !strings.Contains(r.log.String(), "wasn't sure of its language") {
		t.Errorf("not sure: offers %v, log %s", got, r.log)
	}
}

// A language a tagged dialogue track already has is most likely another
// mix of the same dialogue: never the untagged track's language.
func TestUntaggedLanguageTaggedMix(t *testing.T) {
	d, _ := newTestDetector(t, &fakeDetect{answers: []detectAnswer{{"en", 0.9, nil}}})
	k := detectKey{Path: "Film.mkv", Track: 2}
	d.known[k.String()] = detection{Lang: "fr", Confidence: 0.9, At: time.Now().Unix()}
	tracks := []media.Track{track(1, "fre", "A_AC3", 0), track(2, "und", "A_AAC", 0)}
	if got, known, why := d.untaggedLanguage(k, tracks); got != "" || !known || !strings.Contains(why, "another mix") {
		t.Errorf("%q %v %q", got, known, why)
	}
	// A French commentary is not dialogue: it doesn't count.
	tracks[0].Commentary = true
	if got, _, _ := d.untaggedLanguage(k, tracks); got != "fr" {
		t.Errorf("with only a commentary in French: %q", got)
	}
}

// A make of an untagged track needs the plugin's own check to agree.
func TestMakeUntagged(t *testing.T) {
	und := engTrack()
	und.Language = "und"
	for _, c := range []struct {
		name   string
		detect bool
		lang   string
		want   string // "" for a made subtitle
	}{
		{"checked English", true, "en", ""},
		{"checked French", true, "fr", "not en by the plugin's check"},
		{"not checked", true, "", "hasn't been checked"},
		{"no detector", false, "", "no language tag"},
	} {
		r := newMakeRig(t, 5*60_000)
		r.av.tracks = []media.Track{und}
		if c.detect {
			d, _ := newTestDetector(t, &fakeDetect{answers: []detectAnswer{{"en", 0.9, nil}}})
			fi, _ := os.Stat(filepath.Join(r.lib, r.req.Path))
			if c.lang != "" {
				k := detectKey{Folder: r.req.Folder, Path: r.req.Path, Size: fi.Size(), MTime: fi.ModTime().Unix(), Track: und.Number}
				d.known[k.String()] = detection{Lang: c.lang, Confidence: 0.9, At: time.Now().Unix()}
			}
			r.m.detect = d
		}
		b, err := r.run()
		switch {
		case c.want == "" && (err != nil || len(b) == 0):
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (!errors.Is(err, errMakeRule) || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// A check sends 30 s windows, the middle of the usual ones: never more,
// since INTEL-WHISPER's detect_language hangs on longer audio.
func TestDetectWindowsAre30s(t *testing.T) {
	if detectWindowMs != 30_000 {
		t.Fatal("30 s windows")
	}
	av := newFilmAV(100 * 60_000)
	d := newLangDetector(t.TempDir(), &fakeDetect{answers: []detectAnswer{{"en", 0.85, nil}}}, newASRQueue(),
		func(string) (video, io.Closer, error) { return av, io.NopCloser(nil), nil }, func(string, ...any) {})
	if _, err := d.check(context.Background(), detectJob{full: "x", track: engTrack()}); err != nil {
		t.Fatal(err)
	}
	starts := detectStarts(100 * 60_000)
	if len(av.reads) != detectWindows {
		t.Fatalf("%d reads", len(av.reads))
	}
	for i, r := range av.reads {
		if r.dur != 30_000 || r.from != starts[i]+30_000 {
			t.Errorf("window %d: from %d for %d ms, want from %d for 30000", i+1, r.from, r.dur, starts[i]+30_000)
		}
	}
}

// The first window at 0.9 or more settles the check: nothing more is sent.
// After one that is unsure, or heard no speech, the next window goes.
func TestDetectStopsWhenSure(t *testing.T) {
	if detectSureConfidence != 0.9 {
		t.Fatal("0.9 settles a check")
	}
	sure := &fakeDetect{answers: []detectAnswer{{"en", 0.97, nil}, {"fr", 0.99, nil}}}
	d, _ := newTestDetector(t, sure)
	r, err := d.check(context.Background(), detectJob{full: "x", track: engTrack()})
	if err != nil || r.Lang != "en" || r.Confidence != 0.97 || sure.calls != 1 {
		t.Errorf("sure first window: %+v %v after %d calls, want en after 1", r, err, sure.calls)
	}
	for _, c := range []struct {
		name  string
		first detectAnswer
	}{
		{"unsure", detectAnswer{"en", 0.85, nil}},
		{"no speech", detectAnswer{"en", 0, nil}},
	} {
		f := &fakeDetect{answers: []detectAnswer{c.first, {"en", 0.92, nil}, {"fr", 0.99, nil}}}
		d, _ := newTestDetector(t, f)
		r, err := d.check(context.Background(), detectJob{full: "x", track: engTrack()})
		if err != nil || r.Lang != "en" || r.Confidence != 0.92 || f.calls != 2 {
			t.Errorf("%s first window: %+v %v after %d calls, want en at 0.92 after 2", c.name, r, err, f.calls)
		}
	}
}

// A video shorter than a check window is checked from its start.
func TestDetectShortVideo(t *testing.T) {
	av := newFilmAV(20_000)
	d := newLangDetector(t.TempDir(), &fakeDetect{answers: []detectAnswer{{"en", 0.95, nil}}}, newASRQueue(),
		func(string) (video, io.Closer, error) { return av, io.NopCloser(nil), nil }, func(string, ...any) {})
	r, err := d.check(context.Background(), detectJob{full: "x", track: engTrack()})
	if err != nil || r.Lang != "en" || len(av.reads) != 1 || av.reads[0].from != 0 {
		t.Errorf("%+v %v, reads %+v; want en from 0", r, err, av.reads)
	}
}
