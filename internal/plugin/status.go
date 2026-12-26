package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// What the status page remembers: the newest statusKeep syncs and
// transcriptions, in statusFile in the data folder. Nothing in it is a full
// path, an address or a token: file names only, and notes go through a
// scrubber first.
const (
	statusKeep    = 50
	statusFile    = "status.json"
	statusNoteMax = 300
)

// syncEntry is one subtitle checked against the audio.
type syncEntry struct {
	At       int64  `json:"at"` // Unix seconds
	TitleID  int64  `json:"title_id"`
	Language string `json:"language"`
	File     string `json:"file"` // the subtitle's file name only
	// FileID is the video's (0 in entries from before 2.1); Label names
	// it in a few words (titlelabel.go), set when the page asks.
	FileID int64  `json:"file_id,omitempty"`
	Label  string `json:"label,omitempty"`
	// SubtitleID names the report kept of the check (report-<id>.js).
	SubtitleID int64 `json:"subtitle_id,omitempty"`
	// Outcome is "synced", "would sync" (check only), "left alone",
	// "doesn't fit" (the integrity check), "turned down", "would turn down"
	// (check only) or "failed".
	Outcome     string  `json:"outcome"`
	OffsetMs    int64   `json:"offset_ms,omitempty"`
	FromFPS     float64 `json:"from_fps,omitempty"`
	ToFPS       float64 `json:"to_fps,omitempty"`
	Breaks      int     `json:"breaks,omitempty"`
	Unconfirmed int     `json:"unconfirmed,omitempty"` // the most at any one break
	Note        string  `json:"note,omitempty"`
}

// makeEntry is one subtitle written from the audio, or tried.
type makeEntry struct {
	At   int64  `json:"at"`
	File string `json:"file"` // the video's file name only
	// FileID names the written report (report-write-<id>-<language>.js).
	FileID   int64  `json:"file_id,omitempty"`
	Language string `json:"language"`
	// Label names the video in a few words (titlelabel.go), set when the
	// page asks.
	Label   string `json:"label,omitempty"`
	Outcome string `json:"outcome"` // "written" or "failed"
	Cues    int    `json:"cues,omitempty"`
	Seconds int64  `json:"seconds"`
	Note    string `json:"note,omitempty"`
}

// statusLog keeps the recent syncs and transcriptions.
type statusLog struct {
	dataDir string
	scrub   func(string) string
	logf    func(string, ...any)

	mu    sync.Mutex
	Syncs []syncEntry `json:"syncs"`
	Makes []makeEntry `json:"makes"`
}

func newStatusLog(dataDir string, scrub func(string) string, logf func(string, ...any)) *statusLog {
	l := &statusLog{dataDir: dataDir, scrub: scrub, logf: logf}
	b, err := os.ReadFile(filepath.Join(dataDir, statusFile))
	if err == nil {
		var in struct {
			Syncs []syncEntry `json:"syncs"`
			Makes []makeEntry `json:"makes"`
		}
		if json.Unmarshal(b, &in) == nil {
			l.Syncs, l.Makes = newest(in.Syncs), newest(in.Makes)
		}
	}
	return l
}

// newest keeps the last statusKeep of xs, which are oldest first.
func newest[T any](xs []T) []T {
	if len(xs) > statusKeep {
		xs = xs[len(xs)-statusKeep:]
	}
	return xs
}

func (l *statusLog) addSync(e syncEntry) {
	e.File, e.Note = path.Base(e.File), clip(l.scrub(e.Note), statusNoteMax)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Syncs = newest(append(l.Syncs, e))
	l.saveLocked()
}

func (l *statusLog) addMake(e makeEntry) {
	e.File, e.Note = path.Base(e.File), clip(l.scrub(e.Note), statusNoteMax)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Makes = newest(append(l.Makes, e))
	l.saveLocked()
}

func (l *statusLog) saveLocked() {
	b, err := json.Marshal(struct {
		Syncs []syncEntry `json:"syncs"`
		Makes []makeEntry `json:"makes"`
	}{l.Syncs, l.Makes})
	if err == nil {
		err = writeFileAtomic(l.dataDir, statusFile, b)
	}
	if err != nil && l.logf != nil {
		l.logf("saving %s: %v", statusFile, err)
	}
}

// recent copies the lists, newest first.
func (l *statusLog) recent() ([]syncEntry, []makeEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := make([]syncEntry, len(l.Syncs))
	for i, e := range l.Syncs {
		s[len(s)-1-i] = e
	}
	m := make([]makeEntry, len(l.Makes))
	for i, e := range l.Makes {
		m[len(m)-1-i] = e
	}
	return s, m
}

// syncOutcome is filled in by a check, for the status page.
type syncOutcome struct {
	Fix         SyncFix
	Unconfirmed int
	Unsure      string // lines the fix may have moved wrong (openingUnsure)
	Synced      bool
	NowID       int64 // the subtitle's id after the sync
	CheckOnly   bool
	// Misfit is set when the integrity check flagged the subtitle;
	// TurnedDown when HolyArrs turned it down (WouldTurnDown: check only).
	Misfit, TurnedDown, WouldTurnDown bool
	// Report is what the check heard and decided, kept by runJob.
	Report *syncReport
	// endAsks counts the windows asked to settle an end or a short part
	// (endAsksMax).
	endAsks int
}

type outcomeKey struct{}

func withOutcome(ctx context.Context, o *syncOutcome) context.Context {
	return context.WithValue(ctx, outcomeKey{}, o)
}

// outcomeOf is the outcome ctx collects, or a throwaway one.
func outcomeOf(ctx context.Context) *syncOutcome {
	if o, ok := ctx.Value(outcomeKey{}).(*syncOutcome); ok {
		return o
	}
	return &syncOutcome{}
}

// syncEntryFor turns one check's result into a status entry.
func syncEntryFor(c Candidate, o *syncOutcome, err error, at time.Time) syncEntry {
	e := syncEntry{At: at.Unix(), TitleID: c.TitleID, FileID: c.FileID, SubtitleID: c.SubtitleID, Language: c.Language, File: c.SubRel}
	switch {
	case err == nil && o.Synced:
		e.Outcome = "synced"
	case err == nil && o.CheckOnly:
		e.Outcome = "would sync"
	case err == nil:
		e.Outcome, e.Note = "left alone", "nothing to change"
	case errors.Is(err, errRule):
		e.Outcome, e.Note = "left alone", strings.TrimPrefix(err.Error(), errRule.Error()+": ")
		switch {
		case o.TurnedDown:
			e.Outcome = "turned down"
		case o.WouldTurnDown:
			e.Outcome = "would turn down"
		case o.Misfit:
			e.Outcome = "doesn't fit"
		}
	default:
		e.Outcome, e.Note = "failed", err.Error()
	}
	if e.Outcome == "synced" || e.Outcome == "would sync" {
		e.OffsetMs, e.FromFPS, e.ToFPS = o.Fix.OffsetMS, o.Fix.FromFPS, o.Fix.ToFPS
		e.Breaks, e.Unconfirmed, e.Note = len(o.Fix.Breaks), o.Unconfirmed, o.Unsure
	}
	return e
}

// fileEnd ends a file name the plugin reads or writes.
const fileEnd = `\.(?:mkv|mk3d|webm|mp4|m4v|avi|mka|srt|ass|ssa|vtt|sub|json)\b`

// urlRe finds addresses; absRe absolute paths without spaces; tokenRe the
// shapes of tokens and keys.
var (
	urlRe   = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>]+`)
	absRe   = regexp.MustCompile(`(^|[\s("'=])(/[^\s"'<>]+)`)
	tokenRe = regexp.MustCompile(`(?i)(bearer\s+\S+|\b(?:hpt|hms|hk)_[a-z0-9_-]+|\b[0-9a-f]{32,}\b)`)
	// certRe finds the names a refused certificate has.
	certRe = regexp.MustCompile(`(certificate is valid for ).+(, not )`)
)

// hostRe finds the host name of an address with or without its port, as
// lookup and certificate errors print it. A name of one word, such as
// whisper, is also a word of the plugin's own notes: without its port it is
// taken only where those errors put it.
func hostRe(address string) *regexp.Regexp {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	h, before := regexp.QuoteMeta(u.Hostname()), `\b`
	switch {
	case strings.Contains(u.Hostname(), ":"): // IPv6, in brackets with a port
		return regexp.MustCompile(`(?i)\[` + h + `\](?::\d+)?|` + h)
	case !strings.Contains(u.Hostname(), "."):
		before = `(lookup |, not |wanted to match )`
	}
	return regexp.MustCompile(`(?i)\b` + h + `:\d+|` + before + h + `\b`)
}

// newScrubber takes out of a note the secrets and paths it knows (the token,
// the Whisper and HolyArrs addresses and their host names, the folders'
// paths) and then any address, absolute path or token shape it sees.
// Library paths it knows of become their file names.
func newScrubber(secrets, addresses, folders []string) func(string) string {
	type root struct {
		prefix string
		file   *regexp.Regexp
	}
	var roots []root
	for _, x := range folders {
		if x == "" {
			continue
		}
		p := strings.TrimRight(x, "/") + "/"
		// A file inside: its name only. Paths hold spaces, so the end is
		// found by the file's kind; anything else inside loses the root.
		roots = append(roots, root{p, regexp.MustCompile(regexp.QuoteMeta(p) + `[^\n"]*?` + fileEnd)})
	}
	var hosts []*regexp.Regexp
	for _, x := range addresses {
		if re := hostRe(x); re != nil {
			hosts = append(hosts, re)
		}
	}
	return func(s string) string {
		for _, x := range secrets {
			if x != "" {
				s = strings.ReplaceAll(s, x, "[hidden]")
			}
		}
		for _, x := range addresses {
			if x != "" {
				s = strings.ReplaceAll(s, strings.TrimRight(x, "/"), "[server]")
			}
		}
		for _, r := range roots {
			s = r.file.ReplaceAllStringFunc(s, path.Base)
			s = strings.ReplaceAll(s, r.prefix, "")
		}
		s = urlRe.ReplaceAllString(s, "[server]")
		s = certRe.ReplaceAllString(s, "${1}other names${2}")
		for _, re := range hosts {
			s = re.ReplaceAllString(s, "${1}[server]")
		}
		s = tokenRe.ReplaceAllString(s, "[hidden]")
		s = absRe.ReplaceAllStringFunc(s, func(m string) string {
			sub := absRe.FindStringSubmatch(m)
			return sub[1] + path.Base(sub[2])
		})
		return s
	}
}

// scrubPaths makes each library-relative path in s its file name.
func scrubPaths(s string, rels ...string) string {
	for _, r := range rels {
		if strings.Contains(r, "/") {
			s = strings.ReplaceAll(s, r, path.Base(r))
		}
	}
	return s
}

// dataPart is one part of the data folder on the status page. Approx is
// true when it had more than dataMaxEntries entries and Bytes counts only
// those.
type dataPart struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	Approx bool   `json:"approx,omitempty"`
}

// dataMaxEntries bounds each walk, so a full folder can't slow the page.
// The plugin keeps far fewer: at most 400 files of finished subtitles and a
// few work folders.
const dataMaxEntries = 5000

// dataUsage sizes the data folder by part, and in all.
func dataUsage(dataDir string) (total dataPart, parts []dataPart) {
	size := func(name, p string) dataPart {
		part := dataPart{Name: name}
		n := 0
		_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if n++; n > dataMaxEntries {
				part.Approx = true
				return fs.SkipAll
			}
			if d.Type().IsRegular() {
				if fi, err := d.Info(); err == nil {
					part.Bytes += fi.Size()
				}
			}
			return nil
		})
		return part
	}
	named := []struct{ name, p string }{
		{"Finished subtitles", filepath.Join(dataDir, madeDirName)},
		{"Unfinished subtitles", filepath.Join(dataDir, workDirName)},
		{"Language checks", filepath.Join(dataDir, detectFile)},
		{"Waiting syncs and settings", filepath.Join(dataDir, stateFile)},
		{"This page's history", filepath.Join(dataDir, statusFile)},
		{"Sync reports", filepath.Join(dataDir, reportsDirName)},
	}
	for _, x := range named {
		parts = append(parts, size(x.name, x.p))
	}
	return size("In all", dataDir), parts
}
