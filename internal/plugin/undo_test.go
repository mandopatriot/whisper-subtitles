package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

const (
	heatSub  = "Heat (1995)/Heat (1995).en.srt"
	heatHeld = ".holyarrs-replaced/Heat (1995)/Heat (1995).en.20261204T205821.srt"
)

// undoJSON is a GET /api/v1/titles/3/subtitles answer for one subtitle as
// HolyArrs 1.3.27 leaves it, newest first: 500 saved from a site, 501 its
// Sync fix (a copy with a sync record and the held original), then a third
// row at the path, whose differing fields are last.
func undoJSON(last string) string {
	const p = `"place":"beside","relative_path":"` + heatSub + `","file_id":7,"language":"en","forced":false,"hearing_impaired":false,"score_parts":[],"tries":0`
	return `{"wishes":[],"files":[{"file_id":7,"relative_path":"Heat (1995)/Heat (1995).mkv","subtitles":[
	  {"ID":502,` + p + `,` + last + `},
	  {"ID":501,` + p + `,"site_key":"12657599","score":80,"origin":"fetched","state":"replaced","saved_at":"2026-12-04T20:58:21Z","sync":{"from_subtitle_id":500,"offset_ms":-1960,"original":"` + heatHeld + `"}},
	  {"ID":500,` + p + `,"site_key":"12657599","score":80,"origin":"fetched","state":"replaced","saved_at":"2026-12-04T19:37:36Z","sync":{}}
	]}]}`
}

func undoFiles(t *testing.T, last string) []FileView {
	t.Helper()
	var out struct{ Files []FileView }
	if err := json.Unmarshal([]byte(undoJSON(last)), &out); err != nil {
		t.Fatal(err)
	}
	return out.Files
}

// undone is the row HolyArrs 1.3.27's UndoSync saves: row 500 again, with a
// new id and saved_at and 500's own (empty) sync. Saving the same subtitle
// again over 501 gives the same row.
const undone = `"site_key":"12657599","score":80,"origin":"fetched","state":"present","saved_at":"2026-12-06T10:00:00Z","sync":{}`

func undoJob() Job {
	return Job{EventID: 9, TitleID: 3, Kind: "movie", FileID: 7, Path: heatSub}
}

// The pickers flag the row with the held original to look for, on every
// path: an event, a retry, a re-check, a manual job and Check these titles.
func TestUndoFlagged(t *testing.T) {
	files := undoFiles(t, undone)
	set := defaults()
	set.RecheckSynced = true
	ours := map[int64]bool{501: true} // the plugin made the fix that was undone
	retry, again, manual := undoJob(), undoJob(), undoJob()
	retry.Tries, again.Again, manual.Manual = 1, true, true
	for name, j := range map[string]Job{"event": undoJob(), "retry": retry, "re-check": again, "manual": manual} {
		c, err := pickForEvent(files, j, set, ours)
		if err != nil || c.SubtitleID != 502 || c.Held != heatHeld {
			t.Errorf("%s: %+v, %v", name, c, err)
		}
	}
	picked, _ := pickForTitle(files, set, ours)
	if len(picked) != 1 || picked[0].Held != heatHeld {
		t.Errorf("Check these titles: %+v", picked)
	}
	// Null scores on both rows are the same subtitle too.
	f := undoFiles(t, strings.ReplaceAll(undone, `"score":80`, `"score":null`))
	f[0].Subtitles[1].Score, f[0].Subtitles[2].Score = nil, nil
	if h := undoneSync(f[0], f[0].Subtitles[0]); h != heatHeld {
		t.Errorf("null scores: held %q", h)
	}
}

// Other rows at the path are not flagged, and are synced as usual.
func TestUndoNotFlagged(t *testing.T) {
	set := defaults()
	for name, last := range map[string]string{
		"new download over the synced row": `"site_key":"99","score":82,"origin":"fetched","state":"present","sync":{}`,
		"other score":                      strings.Replace(undone, `"score":80`, `"score":81`, 1),
		"chosen by hand":                   strings.Replace(undone, `"origin":"fetched"`, `"origin":"by_hand"`, 1),
		"no site key":                      strings.Replace(undone, `"site_key":"12657599",`, ``, 1),
	} {
		c, err := pickForEvent(undoFiles(t, last), undoJob(), set, nil)
		if err != nil || c.SubtitleID != 502 || c.Held != "" {
			t.Errorf("%s: %+v, %v; want 502 picked, not flagged", name, c, err)
		}
	}
	files := undoFiles(t, undone+`,"made":"transcribed"`)
	if h := undoneSync(files[0], files[0].Subtitles[0]); h != "" {
		t.Errorf("made by a machine: flagged %q", h)
	}

	// A fix with no held original (before 1.3.27) can't be undone; one
	// outside the holding folder or leaving the Library folder is refused.
	for _, orig := range []any{nil, "", "Heat (1995)/x.srt", "../" + heatHeld, "/" + heatHeld, 5} {
		f := undoFiles(t, undone)
		if orig == nil {
			delete(f[0].Subtitles[1].Sync, "original")
		} else {
			f[0].Subtitles[1].Sync["original"] = orig
		}
		if h := undoneSync(f[0], f[0].Subtitles[0]); h != "" {
			t.Errorf("original %v: flagged %q", orig, h)
		}
	}

	// An upgrade after an undo: 503 replaces the put-back 502.
	files = undoFiles(t, strings.Replace(undone, `"state":"present"`, `"state":"replaced"`, 1))
	var up SubRow
	if err := json.Unmarshal([]byte(`{"ID":503,"place":"beside","relative_path":"`+heatSub+`","file_id":7,"language":"en","site_key":"777","score":84,"origin":"fetched","state":"present","sync":{}}`), &up); err != nil {
		t.Fatal(err)
	}
	files[0].Subtitles = append([]SubRow{up}, files[0].Subtitles...)
	if c, err := pickForEvent(files, undoJob(), set, nil); err != nil || c.SubtitleID != 503 || c.Held != "" {
		t.Errorf("upgrade after undo: %+v, %v", c, err)
	}
	// The same subtitle saved over the put-back row: the row it replaced
	// is 502 itself, with no sync record.
	files = undoFiles(t, strings.Replace(undone, `"state":"present"`, `"state":"replaced"`, 1))
	same := files[0].Subtitles[0]
	same.ID, same.State = 504, "present"
	files[0].Subtitles = append([]SubRow{same}, files[0].Subtitles...)
	if h := undoneSync(files[0], files[0].Subtitles[1]); h != heatHeld {
		t.Fatalf("fixture: 502 is not the put-back row (%q)", h)
	}
	if c, err := pickForEvent(files, undoJob(), set, nil); err != nil || c.SubtitleID != 504 || c.Held != "" {
		t.Errorf("same subtitle after undo: %+v, %v", c, err)
	}

	// The synced row itself, while present, is left to the sync rules.
	synced := undoFiles(t, undone)
	synced[0].Subtitles = synced[0].Subtitles[1:]
	synced[0].Subtitles[0].State = "present"
	if _, err := pickForEvent(synced, undoJob(), set, nil); errors.Is(err, errUndone) || !errors.Is(err, errRule) {
		t.Errorf("synced row: err = %v, want the already-changed rule", err)
	}
	// An earlier row at another path, or not beside the video, doesn't count.
	other := "Heat (1995)/Heat (1995).en.hi.srt"
	f := undoFiles(t, undone)
	f[0].Subtitles[1].RelativePath = &other
	if undoneSync(f[0], f[0].Subtitles[0]) != "" {
		t.Error("the synced row at another path counted")
	}
	f = undoFiles(t, undone)
	f[0].Subtitles[1].Place = "wish"
	if undoneSync(f[0], f[0].Subtitles[0]) != "" {
		t.Error("a row that is not beside the video counted")
	}
	for _, f := range titleFiles(t) {
		for _, r := range f.Subtitles {
			if h := undoneSync(f, r); h != "" {
				t.Errorf("row %d flagged", r.ID)
			}
		}
	}
}

// undoApp is an app whose HolyArrs answers title 3 with body, over a movies
// folder holding Heat and, when held, the fix's held original.
func undoApp(t *testing.T, body string, held bool) (*app, *syncBuf, *[]Candidate) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/titles/3/subtitles" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	ha, err := newHolyArrs(srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	lib := t.TempDir()
	touch(t, filepath.Join(lib, "Heat (1995)/Heat (1995).mkv"))
	touch(t, filepath.Join(lib, heatSub))
	if held {
		touch(t, filepath.Join(lib, filepath.FromSlash(heatHeld)))
	}
	log := &syncBuf{}
	a, err := newApp(t.TempDir(), readySettings(), ha, []Folder{{"movies", lib}}, log)
	if err != nil {
		t.Fatal(err)
	}
	checked := &[]Candidate{}
	a.check = func(ctx context.Context, c Candidate, loc Located) error {
		*checked = append(*checked, c)
		return nil
	}
	return a, log, checked
}

// An undo deletes the held original: the put-back row is never checked,
// from an event, a retry or Check these titles, and the log says why.
func TestRunUndoneLeftAlone(t *testing.T) {
	a, log, checked := undoApp(t, undoJSON(undone), false)
	retry := undoJob()
	retry.Tries = 1
	for _, j := range []Job{undoJob(), retry, {TitleID: 3, Manual: true}} {
		if again := a.runJob(context.Background(), j); len(again) != 0 {
			t.Errorf("%s: retries %v", j, again)
		}
	}
	if len(*checked) != 0 {
		t.Errorf("checked %+v", *checked)
	}
	if n := strings.Count(log.String(), "undid its Sync fix"); n != 3 {
		t.Errorf("%d undo lines, want 3; log:\n%s", n, log)
	}
}

// The same subtitle saved again over a synced row leaves the held original
// in place: it is checked as usual.
func TestRunSameSubtitleAgainChecked(t *testing.T) {
	a, log, checked := undoApp(t, undoJSON(undone), true)
	a.runJob(context.Background(), undoJob())
	a.runJob(context.Background(), Job{TitleID: 3, Manual: true})
	if len(*checked) != 2 || (*checked)[0].SubtitleID != 502 || (*checked)[1].SubtitleID != 502 {
		t.Errorf("checked %+v; log:\n%s", *checked, log)
	}
	if strings.Contains(log.String(), "undid") {
		t.Errorf("log:\n%s", log)
	}
}
