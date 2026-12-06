package plugin

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// undoRows is one subtitle's rows as GET /api/v1/titles/{id}/subtitles lists
// them, newest first as HolyArrs orders them: 500 saved from a site, 501 its
// Sync fix (a copy with a sync record), then last a third row at the path.
// last is the JSON of that third row's differing fields.
func undoFiles(t *testing.T, last string) []FileView {
	t.Helper()
	const p = `"place":"beside","relative_path":"Heat (1995)/Heat (1995).en.srt","file_id":7,"language":"en","forced":false,"hearing_impaired":false,"score_parts":[],"tries":0`
	j := `{"files":[{"file_id":7,"relative_path":"Heat (1995)/Heat (1995).mkv","subtitles":[
	  {"ID":502,` + p + `,` + last + `},
	  {"ID":501,` + p + `,"site_key":"12657599","score":80,"origin":"fetched","state":"replaced","saved_at":"2026-12-04T20:58:21Z","sync":{"from_subtitle_id":500,"offset_ms":-1960,"original":".holyarrs-held/x.en.srt"}},
	  {"ID":500,` + p + `,"site_key":"12657599","score":80,"origin":"fetched","state":"replaced","saved_at":"2026-12-04T19:37:36Z","sync":{}}
	]}]}`
	var out struct{ Files []FileView }
	if err := json.Unmarshal([]byte(j), &out); err != nil {
		t.Fatal(err)
	}
	return out.Files
}

// undone is the row HolyArrs 1.3.27's UndoSync saves: row 500 again, with a
// new id and saved_at and 500's own (empty) sync.
const undone = `"site_key":"12657599","score":80,"origin":"fetched","state":"present","saved_at":"2026-12-06T10:00:00Z","sync":{}`

func undoJob(again bool) Job {
	return Job{EventID: 9, TitleID: 3, Kind: "movie", FileID: 7, Path: "Heat (1995)/Heat (1995).en.srt", Again: again}
}

func TestUndoneNeverSynced(t *testing.T) {
	files := undoFiles(t, undone)
	set := defaults()
	set.RecheckSynced = true
	ours := map[int64]bool{501: true} // the plugin made the fix that was undone
	for name, j := range map[string]Job{
		"event":    undoJob(false),
		"retry":    func() Job { j := undoJob(false); j.Tries = 1; return j }(),
		"re-check": undoJob(true),
		"manual":   func() Job { j := undoJob(false); j.Manual = true; return j }(),
	} {
		if _, err := pickForEvent(files, j, set, ours); !errors.Is(err, errUndone) || !errors.Is(err, errRule) {
			t.Errorf("%s: err = %v, want the undo rule", name, err)
		}
	}
	picked, skipped := pickForTitle(files, set, ours)
	if len(picked) != 0 || len(skipped) != 1 || !strings.Contains(skipped[0], "subtitle 502") || !strings.Contains(skipped[0], "undid its Sync fix") {
		t.Errorf("Check these titles: picked %v, skipped %q", picked, skipped)
	}
	// A score of null on both rows is the same subtitle too.
	nulls := strings.ReplaceAll(undone, `"score":80`, `"score":null`)
	f := undoFiles(t, nulls)
	f[0].Subtitles[1].Score, f[0].Subtitles[2].Score = nil, nil
	if _, err := pickForEvent(f, undoJob(false), set, ours); !errors.Is(err, errUndone) {
		t.Errorf("null scores: err = %v", err)
	}
}

// Another subtitle at the path after a sync, or after an undo, is synced
// as usual.
func TestUndoNotCaught(t *testing.T) {
	set := defaults()
	for name, last := range map[string]string{
		"new download over the synced row": `"site_key":"99","score":82,"origin":"fetched","state":"present","sync":{}`,
		"other score":                      strings.Replace(undone, `"score":80`, `"score":81`, 1),
		"chosen by hand":                   strings.Replace(undone, `"origin":"fetched"`, `"origin":"by_hand"`, 1),
		"no site key":                      strings.Replace(undone, `"site_key":"12657599",`, ``, 1),
		"made by a machine":                undone + `,"made":"transcribed"`,
	} {
		c, err := pickForEvent(undoFiles(t, last), undoJob(false), set, nil)
		if name == "made by a machine" {
			// Left alone, but by the written-from-the-audio rule.
			if errors.Is(err, errUndone) {
				t.Errorf("%s: caught as an undo", name)
			}
			continue
		}
		if err != nil || c.SubtitleID != 502 {
			t.Errorf("%s: %+v, %v; want 502 picked", name, c, err)
		}
	}

	// An upgrade after an undo: 503 replaces the put-back 502.
	files := undoFiles(t, strings.Replace(undone, `"state":"present"`, `"state":"replaced"`, 1))
	var up SubRow
	if err := json.Unmarshal([]byte(`{"ID":503,"place":"beside","relative_path":"Heat (1995)/Heat (1995).en.srt","file_id":7,"language":"en","site_key":"777","score":84,"origin":"fetched","state":"present","sync":{}}`), &up); err != nil {
		t.Fatal(err)
	}
	files[0].Subtitles = append([]SubRow{up}, files[0].Subtitles...)
	if c, err := pickForEvent(files, undoJob(false), set, nil); err != nil || c.SubtitleID != 503 {
		t.Errorf("upgrade after undo: %+v, %v", c, err)
	}
	// The same subtitle saved again over the put-back row is synced: the
	// row it replaced (502) has no sync record.
	again := files[0].Subtitles[1:]
	again[0].State = "replaced"
	same := again[0]
	same.ID, same.State = 503, "present"
	files[0].Subtitles = append([]SubRow{same}, again...)
	if c, err := pickForEvent(files, undoJob(false), set, nil); err != nil || c.SubtitleID != 503 {
		t.Errorf("same subtitle again after undo: %+v, %v", c, err)
	}

	// The synced row itself, while present, is left to the sync rules.
	synced := undoFiles(t, undone)
	synced[0].Subtitles = synced[0].Subtitles[1:]
	synced[0].Subtitles[0].State = "present"
	if _, err := pickForEvent(synced, undoJob(false), set, nil); errors.Is(err, errUndone) || !errors.Is(err, errRule) {
		t.Errorf("synced row: err = %v, want the already-changed rule", err)
	}
	// A row with no earlier row at its path, and the plain rows of
	// titleJSON, are not undos.
	for _, f := range titleFiles(t) {
		for _, r := range f.Subtitles {
			if undoneSync(f, r) {
				t.Errorf("row %d caught as an undo", r.ID)
			}
		}
	}
}

// An earlier row at another path, or one that is not beside the video, is
// never the row a put-back replaced.
func TestUndoOtherPath(t *testing.T) {
	files := undoFiles(t, undone)
	other := "Heat (1995)/Heat (1995).en.hi.srt"
	files[0].Subtitles[1].RelativePath = &other
	if undoneSync(files[0], files[0].Subtitles[0]) {
		t.Error("the synced row at another path counted")
	}
	files = undoFiles(t, undone)
	files[0].Subtitles[1].Place = "wish"
	if undoneSync(files[0], files[0].Subtitles[0]) {
		t.Error("a row that is not beside the video counted")
	}
}
