package plugin

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// Candidate is a subtitle that passed every rule and may be checked against
// the audio.
type Candidate struct {
	TitleID    int64 // set by the job
	SubtitleID int64
	FileID     int64
	VideoRel   string // video path inside the Library folder
	SubRel     string // subtitle path inside the Library folder
	Language   string // HolyArrs code, such as en or pt-BR
	Format     string // srt, vtt, ass or ssa
	Score      *int
	// Again: this plugin synced it before, and it is checked once more.
	Again bool
	// Held is set when this row may have been put back by HolyArrs's undo
	// of a Sync fix: the held original of that fix, inside the Library
	// folder. An undo deletes it, so the row is left alone when it is gone
	// (see undoneSync).
	Held string
}

func (c Candidate) String() string {
	return fmt.Sprintf("subtitle %d (%s, %s)", c.SubtitleID, c.Language, c.SubRel)
}

// madeTranscribed is SubRow.Made for a subtitle written from the audio.
const madeTranscribed = "transcribed"

// retimeFormats are the formats HolyArrs's Sync can change (subtext.Retime).
var retimeFormats = map[string]bool{"srt": true, "vtt": true, "ass": true, "ssa": true}

// errRule marks a subtitle a rule leaves alone. The text names the rule.
var errRule = errors.New("left alone")

// checkRow applies the rules of plan (2)-5 to one row. kind is movie or
// episode; manual runs (check_titles) skip only the score rule. ours are the
// rows this plugin synced: with recheck_synced on, they may be checked again.
func checkRow(r SubRow, kind string, set Settings, manual bool, ours map[int64]bool) error {
	rule := func(f string, a ...any) error { return fmt.Errorf("%w: %s", errRule, fmt.Sprintf(f, a...)) }
	switch {
	case r.Place != "beside":
		return rule("it is not a file beside the video (%s)", r.Place)
	case r.State != "present":
		return rule("it is %s, not present", r.State)
	case r.RelativePath == nil || *r.RelativePath == "":
		return rule("it has no path")
	case r.Origin != "fetched" && r.Origin != "by_hand":
		// HolyArrs's Sync accepts any beside file, but a file HolyArrs did not
		// save is the owner's; it is never changed here.
		return rule("HolyArrs did not save it (origin %s)", r.Origin)
	case len(r.Sync) > 0 && !(set.RecheckSynced && ours[r.ID]):
		if ours[r.ID] {
			return rule("this plugin already synced it (turn on Check subtitles this plugin synced again to check it once more)")
		}
		return rule("its timing was already changed once")
	case r.Made != nil && *r.Made == madeTranscribed:
		// Written from this video's own audio: its timing already is the
		// audio's, and checking it would only keep the server busy.
		return rule("it was written from the audio")
	}
	if f := format(*r.RelativePath); !retimeFormats[f] {
		return rule("HolyArrs can't change the timing of .%s files", f)
	}
	if manual {
		return nil
	}
	limit := set.ThresholdMovies
	if kind == "episode" {
		limit = set.ThresholdEpisodes
	}
	if r.Score != nil && *r.Score >= limit {
		return rule("its score %d is at or above the %s threshold %d", *r.Score, kind, limit)
	}
	return nil
}

// errUndone is the rule for a subtitle a person put back with HolyArrs's
// undo of a Sync fix: it is never synced again on the plugin's own, not by
// an event, a retry, a re-check or Check these titles.
var errUndone = fmt.Errorf("%w: a person undid its Sync fix in HolyArrs (use HolyArrs's Sync fix to sync it by hand)", errRule)

// holdingDir is HolyArrs's holding folder inside a Library folder
// (importer.HoldingDir), where a Sync fix keeps the text it replaced.
const holdingDir = ".holyarrs-replaced"

// undoneSync tells whether r may have been put back by HolyArrs's undo of a
// Sync fix (1.3.27), and gives the held original to look for; "" when not.
// A Sync fix saves a copy of the row with a sync record, holding the text it
// replaced at sync.original, and an undo saves a copy of the row from before
// the fix again at the same path, replacing the synced one, and deletes that
// held original. So r may be put back when the row it replaced, the newest
// earlier beside row at its path, is a synced row with a held original and
// the same subtitle as r: same site key, score, origin, language, forced,
// hearing impaired and made. The same subtitle saved again over a synced
// row matches too, but leaves the held original in place, so runJob
// decides by whether it is still there. A row with its own sync record is
// left to checkRow.
func undoneSync(f FileView, r SubRow) string {
	if r.RelativePath == nil || len(r.Sync) > 0 {
		return ""
	}
	var prev *SubRow
	for i := range f.Subtitles {
		o := &f.Subtitles[i]
		if o.ID >= r.ID || o.Place != "beside" || o.RelativePath == nil || *o.RelativePath != *r.RelativePath {
			continue
		}
		if prev == nil || o.ID > prev.ID {
			prev = o
		}
	}
	if prev == nil || prev.State != "replaced" {
		return ""
	}
	if _, ok := prev.Sync["from_subtitle_id"]; !ok {
		return ""
	}
	// Without a held original (a fix before 1.3.27) HolyArrs can't undo it.
	held, _ := prev.Sync["original"].(string)
	if !safeRel(held) || !strings.HasPrefix(held, holdingDir+"/") {
		return ""
	}
	same := eqStr(prev.SiteKey, r.SiteKey) && eqInt(prev.Score, r.Score) && eqStr(prev.Made, r.Made) &&
		prev.Origin == r.Origin && prev.Language == r.Language && prev.Forced == r.Forced && prev.HearingImpaired == r.HearingImpaired
	if !same {
		return ""
	}
	return held
}

// heldThere says the held original rel is still a file in the Library
// folder named folder. Anything else (gone, or no way to tell) counts as
// gone, so a put-back subtitle is never synced by mistake.
func heldThere(folders []Folder, folder, rel string) bool {
	for _, f := range folders {
		if f.Name != folder {
			continue
		}
		_, ok := inside(f.Path, rel) // a regular file, really inside f
		return ok
	}
	return false
}

func eqStr(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
func eqInt(a, b *int) bool    { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func format(p string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(p), "."))
}

func candidate(f FileView, r SubRow) Candidate {
	return Candidate{SubtitleID: r.ID, FileID: f.FileID, VideoRel: f.RelativePath, SubRel: *r.RelativePath,
		Language: r.Language, Format: format(*r.RelativePath), Score: r.Score, Again: len(r.Sync) > 0,
		Held: undoneSync(f, r)}
}

// pickForEvent finds the subtitle an event (or a retry) names and checks it.
func pickForEvent(files []FileView, j Job, set Settings, ours map[int64]bool) (Candidate, error) {
	for _, f := range files {
		if f.FileID != j.FileID {
			continue
		}
		if f.RelativePath == "" {
			return Candidate{}, fmt.Errorf("%w: file %d has no video path", errRule, f.FileID)
		}
		for _, r := range f.Subtitles {
			if r.RelativePath == nil || *r.RelativePath != j.Path || r.State != "present" {
				continue
			}
			if err := checkRow(r, j.Kind, set, j.Manual, ours); err != nil {
				return Candidate{}, err
			}
			return candidate(f, r), nil
		}
		return Candidate{}, fmt.Errorf("%w: no present subtitle %s on file %d any more", errRule, j.Path, j.FileID)
	}
	return Candidate{}, fmt.Errorf("%w: title %d has no file %d any more", errRule, j.TitleID, j.FileID)
}

// pickForTitle lists every subtitle of a title that passes the rules, for a
// check_titles run. skipped has one line for each beside subtitle left alone;
// rows that are not files (wishes, tracks inside the video) are not listed.
func pickForTitle(files []FileView, set Settings, ours map[int64]bool) (picked []Candidate, skipped []string) {
	for _, f := range files {
		for _, r := range f.Subtitles {
			if r.Place != "beside" || r.State != "present" {
				continue
			}
			if f.RelativePath == "" {
				skipped = append(skipped, fmt.Sprintf("subtitle %d: file %d has no video path", r.ID, f.FileID))
				continue
			}
			if err := checkRow(r, "", set, true, ours); err != nil {
				skipped = append(skipped, fmt.Sprintf("subtitle %d: %v", r.ID, err))
				continue
			}
			picked = append(picked, candidate(f, r))
		}
	}
	return picked, skipped
}
