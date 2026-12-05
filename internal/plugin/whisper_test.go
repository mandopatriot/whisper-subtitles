package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseFixtures(t *testing.T) {
	for _, name := range []string{"whisper_asr_json.json", "whisper_v1_verbose.json"} {
		tr, err := parseTranscript(fixture(t, name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if tr.Language != "en" || tr.Probability != 1 || tr.Duration != 33.5146875 || len(tr.Segments) != 14 {
			t.Errorf("%s: %+v", name, tr)
		}
		if s := tr.Segments[0]; s.Start != 0 || s.End != 4 || s.Text == "" {
			t.Errorf("%s: first segment %+v", name, s)
		}
		for _, s := range tr.Segments {
			if strings.Contains(s.Text, "Whisper Pro ASR") {
				t.Errorf("%s: the injected watermark cue reached the segments", name)
			}
		}
	}
}

func TestParseRefusesBadAnswers(t *testing.T) {
	ok := `"language":"en","language_probability":0.9,"video_duration_sec":90`
	for name, body := range map[string]string{
		"not JSON":                       `<html>Bad Gateway</html>`,
		"SRT text only (no output=json)": `{"text":"1\n00:00:00,000 --> 00:00:03,000\nMade with Whisper Pro ASR"}`,
		"no segments":                    `{` + ok + `}`,
		"no language":                    `{"segments":[],"language_probability":1,"video_duration_sec":90}`,
		"probability over 1":             `{"segments":[],"language":"en","language_probability":1.5,"video_duration_sec":90}`,
		"negative duration":              `{"segments":[],"language":"en","language_probability":1,"video_duration_sec":-1}`,
		"duration over a day":            `{"segments":[],"language":"en","language_probability":1,"video_duration_sec":90000}`,
		"negative start":                 `{"segments":[{"start":-1,"end":2,"text":"a"}],` + ok + `}`,
		"end before start":               `{"segments":[{"start":5,"end":2,"text":"a"}],` + ok + `}`,
		"language too long":              `{"segments":[],"language":"` + strings.Repeat("x", 17) + `","language_probability":1,"video_duration_sec":90}`,
		"too many segments":              `{"segments":[` + strings.Repeat(`{"start":1,"end":1,"text":""},`, maxSegments) + `{"start":1,"end":1,"text":""}],` + ok + `}`,
	} {
		if _, err := parseTranscript([]byte(body)); !errors.Is(err, ErrASR) {
			t.Errorf("%s: %v, want refused", name, err)
		}
	}
	long := strings.Repeat("x", maxSegmentText+100)
	tr, err := parseTranscript([]byte(`{"segments":[{"start":1,"end":2,"text":"` + long + `"}],` + ok + `}`))
	if err != nil || len(tr.Segments[0].Text) != maxSegmentText {
		t.Errorf("long text: %v, %+v", err, tr.Segments)
	}
}

// A tagged track's language is sent, which skips Whisper's language
// detection; an untagged track sends none. Word timings are always asked for.
func TestTranscribeSendsLanguage(t *testing.T) {
	if !strings.Contains(asrQuery, "word_timestamps=true") || strings.Contains(asrQuery, "language=") {
		t.Fatalf("asrQuery %q", asrQuery)
	}
	fw := &fakeWhisper{t: t, query: asrQuery + "&language=en"}
	w := testWhisper(t, fw)
	if _, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "en"); err != nil {
		t.Fatal(err)
	}
	fw.query = asrQuery
	if _, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), ""); err != nil {
		t.Fatal(err)
	}
	n := fw.calls.Load()
	for _, bad := range []string{"EN", "e", "engl", "en&x=1", "en-US", "é"} {
		if _, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), bad); !errors.Is(err, ErrASR) {
			t.Errorf("language %q: %v, want refused", bad, err)
		}
	}
	if fw.calls.Load() != n {
		t.Errorf("a bad language reached the server")
	}
}

// PARAKEET's answer (probed 2026-11-25, dialogue replaced) carries words.
func TestParseWords(t *testing.T) {
	tr, err := parseTranscript(fixture(t, "whisper_parakeet_words.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !tr.Words || len(tr.Segments) != 4 || len(tr.Segments[0].Words) != 8 {
		t.Fatalf("%+v", tr)
	}
	if w := tr.Segments[0].Words[0]; w.Start != 17.388 || w.End != 17.708 || w.Word != " alpha" {
		t.Errorf("first word %+v", w)
	}
	// The segment-only fixture has no words.
	if tr, _ := parseTranscript(fixture(t, "whisper_asr_json.json")); tr.Words {
		t.Errorf("segments without words read as word timings")
	}
	// Bad words are dropped; their segment and the good words stay.
	ok := `"language":"en","language_probability":1,"video_duration_sec":90`
	tr, err = parseTranscript([]byte(`{"segments":[{"start":10,"end":12,"text":"a b c d e","words":[
		{"start":10,"end":10.5,"word":"a"},{"start":11,"end":10,"word":"b"},{"start":-1,"end":0,"word":"c"},
		{"start":4.9,"end":5,"word":"d"},{"start":11.5,"end":17.5,"word":"e"},{"start":11,"end":11.5,"word":"` + strings.Repeat("x", maxWordText+10) + `"}]}],` + ok + `}`))
	if err != nil || len(tr.Segments) != 1 || !tr.Words {
		t.Fatalf("%+v, %v", tr, err)
	}
	if ws := tr.Segments[0].Words; len(ws) != 2 || ws[0].Word != "a" || len(ws[1].Word) != maxWordText {
		t.Errorf("kept %+v; want a and the long word cut to %d", ws, maxWordText)
	}
	// Too many words refuse the answer.
	many := strings.Repeat(`{"start":1,"end":1,"word":"x"},`, maxWords) + `{"start":1,"end":1,"word":"x"}`
	if _, err := parseTranscript([]byte(`{"segments":[{"start":1,"end":2,"text":"x","words":[` + many + `]}],` + ok + `}`)); !errors.Is(err, ErrASR) {
		t.Errorf("%d words: %v, want refused", maxWords+1, err)
	}
}

// A segment ending past the audio (Whisper's last segment, start + ~30 s) is
// dropped and the rest kept; one ending within the slack is kept.
func TestParseDropsOverruns(t *testing.T) {
	ok := `"language":"en","language_probability":0.9,"video_duration_sec":90`
	tr, err := parseTranscript([]byte(`{"segments":[{"start":1,"end":2,"text":"a"},{"start":80,"end":95,"text":"b"},{"start":88,"end":117.98,"text":"c"},{"start":90,"end":95.01,"text":"d"}],` + ok + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Segments) != 2 || tr.Segments[0].Text != "a" || tr.Segments[1].Text != "b" || tr.Overruns != 2 {
		t.Errorf("got %+v, %d overruns; want a and b kept, 2 dropped", tr.Segments, tr.Overruns)
	}
}

// fakeWhisper answers /asr like the real server and records each upload.
type fakeWhisper struct {
	t      *testing.T
	calls  atomic.Int32
	status []int // answers in turn; then 200
	got    []byte
	absURI string // the request line's target, as a proxy sees it
	query  string // the query string wanted; asrQuery (with or without vad_filter) when empty
	// refuseVAD answers 422 to every request asking for vad_filter, as a
	// server that doesn't know the option might.
	refuseVAD bool
	mu        sync.Mutex
	queries   []string
}

// seen is a copy of the queries the server got, taken under its lock.
func (f *fakeWhisper) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.queries...)
}

func (f *fakeWhisper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := int(f.calls.Add(1))
	f.absURI = r.RequestURI
	if r.Method == http.MethodGet && r.URL.Path == "/asr" {
		io.WriteString(w, "ready")
		return
	}
	f.mu.Lock()
	f.queries = append(f.queries, r.URL.RawQuery)
	f.mu.Unlock()
	want := f.query
	if want == "" {
		want = asrQueryFor(r.URL.Query().Get("language"), strings.Contains(r.URL.RawQuery, "vad_filter"))
	}
	if r.Method != http.MethodPost || r.URL.Path != "/asr" || r.URL.RawQuery != want {
		f.t.Errorf("request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
	}
	if f.refuseVAD && strings.Contains(r.URL.RawQuery, "vad_filter") {
		http.Error(w, `{"detail":"unknown field vad_filter"}`, http.StatusUnprocessableEntity)
		return
	}
	if r.ContentLength <= 0 || r.Header.Get("Content-Length") == "" || len(r.TransferEncoding) != 0 {
		f.t.Errorf("upload without a Content-Length (length %d, encoding %v)", r.ContentLength, r.TransferEncoding)
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		f.t.Errorf("multipart: %v", err)
	} else if fh := r.MultipartForm.File["audio_file"]; len(fh) != 1 || !strings.HasPrefix(fh[0].Filename, "window-") || fh[0].Header.Get("Content-Type") != "audio/x-matroska" {
		f.t.Errorf("parts %v", r.MultipartForm.File)
	} else {
		p, _ := fh[0].Open()
		f.got, _ = io.ReadAll(p)
		p.Close()
	}
	if n <= len(f.status) {
		http.Error(w, "busy", f.status[n-1])
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(fixture(f.t, "whisper_asr_json.json"))
}

func windowFile(t *testing.T, content []byte) string {
	t.Helper()
	f, err := newWindowFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.Write(content)
	f.Close()
	return f.Name()
}

func testWhisper(t *testing.T, fw *fakeWhisper) *Whisper {
	srv := httptest.NewServer(fw)
	t.Cleanup(srv.Close)
	w := newWhisper(srv.URL)
	w.RetryWait = 10 * time.Millisecond
	return w
}

func TestTranscribe(t *testing.T) {
	fw := &fakeWhisper{t: t}
	w := testWhisper(t, fw)
	audio := bytes.Repeat([]byte("mka!"), 5000)
	tr, err := w.Transcribe(context.Background(), windowFile(t, audio), "")
	if err != nil || len(tr.Segments) != 14 || tr.Language != "en" {
		t.Fatalf("%+v, %v", tr, err)
	}
	if !bytes.Equal(fw.got, audio) {
		t.Errorf("uploaded %d bytes, want the %d of the file", len(fw.got), len(audio))
	}
	if err := w.Ready(context.Background()); err != nil {
		t.Errorf("ready: %v", err)
	}
}

func TestTranscribeRetries(t *testing.T) {
	cases := []struct {
		status []int
		calls  int32
		ok     bool
	}{
		// A proxy's 502, 503 or 504 is a server that can't be reached:
		// returned at once, for the queue to wait on.
		{[]int{503}, 1, false},
		{[]int{502}, 1, false},
		{[]int{504}, 1, false},
		// 400 and 422 can be an option the server doesn't know: sent once
		// more without vad_filter (TestTranscribeVADRefused).
		{[]int{400}, 2, true},
		{[]int{422}, 2, true},
		{[]int{400, 400}, 2, false},
		{[]int{500}, 1, false},
	}
	for _, c := range cases {
		fw := &fakeWhisper{t: t, status: c.status}
		w := testWhisper(t, fw)
		_, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "")
		if (err == nil) != c.ok || fw.calls.Load() != c.calls {
			t.Errorf("answers %v: err %v after %d calls; want ok %t after %d", c.status, err, fw.calls.Load(), c.ok, c.calls)
		}
		if err != nil && !errors.Is(err, ErrASR) {
			t.Errorf("answers %v: %v is not ErrASR", c.status, err)
		}
		if down := c.status[0] >= 502 && c.status[0] <= 504; errors.Is(err, errASRDown) != down || errors.Is(err, errASRGateway) != down || errors.Is(err, errASRTimeout) {
			t.Errorf("answers %v: %v; down should be %v", c.status, err, down)
		}
	}
}

// A refused connection or a name that does not resolve is errASRDown, at
// once and without the retry wait.
func TestTranscribeUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	refused := srv.URL
	srv.Close() // nothing listens now
	for _, base := range []string{refused, "http://whisper.invalid:9000"} {
		w := newWhisper(base)
		w.RetryWait = time.Hour
		start := time.Now()
		_, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "")
		if !errors.Is(err, errASRDown) || errors.Is(err, errASRGateway) || errors.Is(err, errASRTimeout) || time.Since(start) > 10*time.Second {
			t.Errorf("%s: %v after %s; want errASRDown at once", base, err, time.Since(start))
		}
	}
}

// dropper takes the upload and closes the connection without an answer.
func dropper(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		c, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			c.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// A connection lost after the server took the upload is not "can't be
// reached": it is tried once more, then fails.
func TestTranscribeLostConnectionRetried(t *testing.T) {
	srv, calls := dropper(t)
	w := newWhisper(srv.URL)
	w.RetryWait = 10 * time.Millisecond
	_, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "")
	if !errors.Is(err, ErrASR) || errors.Is(err, errASRDown) || errors.Is(err, errASRTimeout) || calls.Load() != 2 {
		t.Errorf("%v after %d calls; want ErrASR after 2", err, calls.Load())
	}
}

func TestTranscribeStopsOnCancel(t *testing.T) {
	srv, _ := dropper(t)
	w := newWhisper(srv.URL)
	w.RetryWait = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err := w.Transcribe(ctx, windowFile(t, []byte("mka")), "")
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Errorf("cancel during the retry wait: %v after %s", err, time.Since(start))
	}
}

// TestTranscribeThroughProxy: the plugin's HTTP_PROXY gets the request in
// absolute form, naming the Whisper host and port, which is what the
// HolyArrs proxy reads to let an owner host through.
func TestTranscribeThroughProxy(t *testing.T) {
	fw := &fakeWhisper{t: t}
	proxy := httptest.NewServer(fw)
	defer proxy.Close()
	w := newWhisper("http://whisper.example.lan:9000")
	pu, _ := url.Parse(proxy.URL)
	w.HTTP.Transport.(*http.Transport).Proxy = http.ProxyURL(pu)
	if _, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), ""); err != nil {
		t.Fatal(err)
	}
	if fw.absURI != "http://whisper.example.lan:9000/asr?"+asrQuery {
		t.Errorf("proxy saw %q", fw.absURI)
	}
}

func TestReadyRefusals(t *testing.T) {
	for _, h := range []http.HandlerFunc{
		func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "loading model") },
		func(w http.ResponseWriter, r *http.Request) { http.Error(w, "ready", 500) },
	} {
		srv := httptest.NewServer(h)
		if err := newWhisper(srv.URL).Ready(context.Background()); !errors.Is(err, ErrASR) {
			t.Errorf("ready: %v", err)
		}
		srv.Close()
	}
}

// TestUploadStreams: a 64 MiB window is sent from disk, not held in memory.
func TestUploadStreams(t *testing.T) {
	var got atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		got.Store(n)
		w.Write(fixture(t, "whisper_asr_json.json"))
	}))
	defer srv.Close()
	f, _ := newWindowFile(t.TempDir())
	f.Truncate(64 << 20) // sparse: no disk used
	f.Close()
	w := newWhisper(srv.URL)
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	if _, err := w.Transcribe(context.Background(), f.Name(), ""); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&b)
	if got.Load() < 64<<20 {
		t.Errorf("server got %d bytes", got.Load())
	}
	if n := b.TotalAlloc - a.TotalAlloc; n > 8<<20 {
		t.Errorf("a 64 MiB upload allocated %s bytes", strconv.FormatUint(n, 10))
	}
}

func TestWindowFiles(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "state.json")
	os.WriteFile(keep, []byte("{}"), 0o600)
	for range 3 {
		f, err := newWindowFile(dir)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	cleanWindowFiles(dir)
	left, _ := os.ReadDir(dir)
	if len(left) != 1 || left[0].Name() != "state.json" {
		t.Errorf("left %v, want only state.json", left)
	}
	if _, _, err := multipartFrame("b", `bad"name.mka`); err == nil {
		t.Error("a quote in the upload name must be refused")
	}
}

// A dropped connection logs the upload sent again, and a second line when
// that fails too; a retry that works logs only the first.
func TestTranscribeDroppedRetryLogged(t *testing.T) {
	ctx := withUploadName(context.Background(), "subtitle 7 (en, Film.en.srt), window 3 of 12")
	srv, _ := dropper(t)
	w := newWhisper(srv.URL)
	w.RetryWait = 10 * time.Millisecond
	log := &syncBuf{}
	w.Logf = func(f string, a ...any) { fmt.Fprintf(log, f+"\n", a...) }
	if _, err := w.Transcribe(ctx, windowFile(t, []byte("mka")), ""); err == nil {
		t.Fatal("no error from a server that always drops")
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != 2 ||
		!strings.HasPrefix(lines[0], "subtitle 7 (en, Film.en.srt), window 3 of 12: the connection to Whisper dropped (") ||
		!strings.HasSuffix(lines[0], "); sending it again in 10ms") ||
		!strings.HasPrefix(lines[1], "subtitle 7 (en, Film.en.srt), window 3 of 12: sent again, it failed too: whisper: ") {
		t.Errorf("log:\n%s", log)
	}

	// Dropped once, then answered.
	fw := &fakeWhisper{t: t}
	var n atomic.Int32
	ok := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			io.Copy(io.Discard, r.Body)
			if c, _, err := rw.(http.Hijacker).Hijack(); err == nil {
				c.Close()
			}
			return
		}
		fw.ServeHTTP(rw, r)
	}))
	t.Cleanup(ok.Close)
	w = newWhisper(ok.URL)
	w.RetryWait = 10 * time.Millisecond
	log2 := &syncBuf{}
	w.Logf = func(f string, a ...any) { fmt.Fprintf(log2, f+"\n", a...) }
	if _, err := w.Transcribe(withUploadName(context.Background(), "Film.mkv, en, chunk 4 at 00:04:30,000"), windowFile(t, []byte("mka")), ""); err != nil {
		t.Fatal(err)
	}
	if l := log2.String(); strings.Count(l, "\n") != 1 || !strings.HasPrefix(l, "Film.mkv, en, chunk 4 at 00:04:30,000: the connection to Whisper dropped") {
		t.Errorf("log:\n%s", l)
	}
	// Without a name, the line still reads.
	if uploadName(context.Background()) != "an upload" {
		t.Error("unnamed upload")
	}
}

// holyArrsProxy is HolyArrs's plugin proxy in front of fw: while stopped
// is set it can't connect, so it answers 403 with an empty body and closes,
// as netproxy.go's "could not connect" path does.
func holyArrsProxy(t *testing.T, fw http.Handler, stopped *atomic.Bool) *httptest.Server {
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stopped.Load() {
			w.Header().Set("Connection", "close")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fw.ServeHTTP(w, r)
	}))
	t.Cleanup(p.Close)
	return p
}

func viaProxy(t *testing.T, p *httptest.Server) *Whisper {
	w := newWhisper("http://whisper.example.lan:9000")
	pu, _ := url.Parse(p.URL)
	w.HTTP.Transport.(*http.Transport).Proxy = http.ProxyURL(pu)
	w.RetryWait = 10 * time.Millisecond
	return w
}

// The proxy's empty 403 (or the connection it closes mid-upload) is a 403 or
// a lost connection, never "connection refused"; GET /asr fails the same way.
func TestTranscribeProxyEmpty403(t *testing.T) {
	var stopped atomic.Bool
	stopped.Store(true)
	w := viaProxy(t, holyArrsProxy(t, &fakeWhisper{t: t}, &stopped))
	_, err := w.Transcribe(context.Background(), windowFile(t, bytes.Repeat([]byte("mka!"), 50_000)), "")
	if !(errors.Is(err, errASRForbidden) || errors.Is(err, errASRLost)) || !errors.Is(err, ErrASR) || errors.Is(err, errASRDown) {
		t.Errorf("upload through a proxy that can't connect: %v", err)
	}
	if err := w.Ready(context.Background()); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("GET /asr through it: %v", err)
	}
}

// A server that refuses vad_filter gets the request again without it, and
// never again until restart; the log says so once. One that refuses the
// request either way is an error, and vad_filter stays.
func TestTranscribeVADRefused(t *testing.T) {
	fw := &fakeWhisper{t: t, refuseVAD: true}
	w := testWhisper(t, fw)
	var log []string
	w.Logf = func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
	for i := range 3 {
		if _, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "en"); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	want := []string{asrQueryFor("en", true), asrQueryFor("en", false), asrQueryFor("en", false), asrQueryFor("en", false)}
	if got := fw.seen(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("queries %v\nwant %v", got, want)
	}
	if len(log) != 1 || !strings.Contains(log[0], "refused vad_filter") {
		t.Errorf("log %q", log)
	}

	both := &fakeWhisper{t: t, status: []int{422, 422}}
	w = testWhisper(t, both)
	if _, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), ""); err == nil || w.noVAD.Load() {
		t.Errorf("refused both ways: %v, noVAD %v", err, w.noVAD.Load())
	}
	if _, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), ""); err != nil || !strings.Contains(both.seen()[2], "vad_filter=true") {
		t.Errorf("next call: %v, queries %q", err, both.seen())
	}
}

// A dropped connection's resend gets the same VAD handling: refused, it is
// sent once more without vad_filter, and that is remembered.
func TestTranscribeVADAfterDrop(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		n := len(queries)
		mu.Unlock()
		io.Copy(io.Discard, r.Body)
		switch {
		case n == 1: // the connection drops
			hj, _ := w.(http.Hijacker)
			c, _, _ := hj.Hijack()
			c.Close()
		case strings.Contains(r.URL.RawQuery, "vad_filter"):
			http.Error(w, `{"detail":"unknown field vad_filter"}`, http.StatusUnprocessableEntity)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Write(fixture(t, "whisper_asr_json.json"))
		}
	}))
	defer srv.Close()
	w := newWhisper(srv.URL)
	w.RetryWait = 10 * time.Millisecond
	if _, err := w.Transcribe(context.Background(), windowFile(t, []byte("mka")), "en"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := append([]string(nil), queries...)
	mu.Unlock()
	want := []string{asrQueryFor("en", true), asrQueryFor("en", true), asrQueryFor("en", false)}
	if fmt.Sprint(got) != fmt.Sprint(want) || !w.noVAD.Load() {
		t.Errorf("queries %v, noVAD %v; want %v and remembered", got, w.noVAD.Load(), want)
	}
}
