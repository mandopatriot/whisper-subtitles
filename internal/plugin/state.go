package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// maxPending is how many jobs may wait; the oldest is dropped past it.
const maxPending = 500

// Job is one piece of work: a subtitle from an event, or every subtitle of a
// title for a check_titles run (Manual with FileID 0). A retry is one
// subtitle again (FileID and Path set), Manual when it came from
// check_titles.
type Job struct {
	EventID int64  `json:"event_id,omitempty"`
	TitleID int64  `json:"title_id"`
	Kind    string `json:"kind,omitempty"` // movie or episode; "" for a check_titles run
	FileID  int64  `json:"file_id,omitempty"`
	Path    string `json:"path,omitempty"` // subtitle path inside the Library folder
	Manual  bool   `json:"manual,omitempty"`
	// Tries is how many times this subtitle was tried before and stopped
	// by the time limit or a Whisper timeout; NotBefore (Unix ms) is when
	// it may run again.
	Tries     int   `json:"tries,omitempty"`
	NotBefore int64 `json:"not_before_ms,omitempty"`
	// Again is a re-check of a subtitle this plugin synced (recheck_synced).
	Again bool `json:"again,omitempty"`
}

// wholeTitle says whether j checks every subtitle of a title.
func (j Job) wholeTitle() bool { return j.Manual && j.FileID == 0 }

func (j Job) String() string {
	var s string
	switch {
	case j.wholeTitle():
		s = fmt.Sprintf("title %d (check_titles)", j.TitleID)
	case j.Again:
		s = fmt.Sprintf("title %d, file %d, %s (re-check)", j.TitleID, j.FileID, j.Path)
	case j.Manual:
		s = fmt.Sprintf("title %d, file %d, %s (check_titles)", j.TitleID, j.FileID, j.Path)
	default:
		s = fmt.Sprintf("event %d, title %d, file %d, %s", j.EventID, j.TitleID, j.FileID, j.Path)
	}
	if j.Tries > 0 {
		s += fmt.Sprintf(", retry %d of %d", j.Tries, maxRetries)
	}
	return s
}

// State is what the plugin keeps in its data folder between starts.
type State struct {
	// Highest is the highest event id handled. Lines at or below it are skipped.
	Highest int64 `json:"highest"`
	// CheckTitlesDone is the check_titles text that was already queued.
	CheckTitlesDone string `json:"check_titles_done,omitempty"`
	// Pending are queued jobs not finished yet, oldest first.
	Pending []Job `json:"pending,omitempty"`
	// Synced are the subtitle rows this plugin's syncs created, oldest
	// first, at most maxSynced: HolyArrs records a plugin's sync like a
	// person's, so only this list tells them apart.
	Synced []SyncedRow `json:"synced,omitempty"`
	// RecheckQueued is set when recheck_synced was switched on and its
	// re-checks started, and cleared when it is off again. They are queued
	// in batches (recheckBatch): Synced[RecheckNext:RecheckEnd] are still to
	// queue. RecheckEnd is where the list ended when it was switched on, so
	// rows the re-checks themselves create are not checked again.
	RecheckQueued bool `json:"recheck_queued,omitempty"`
	RecheckNext   int  `json:"recheck_next,omitempty"`
	RecheckEnd    int  `json:"recheck_end,omitempty"`
}

// recheckBatch is how full the queue may get with re-checks: half of it, so
// events still have room.
const recheckBatch = maxPending / 2

// maxSynced is how many synced subtitles are remembered.
const maxSynced = 5000

// SyncedRow is a subtitle row a sync by this plugin created.
type SyncedRow struct {
	SubtitleID int64  `json:"subtitle_id"`
	TitleID    int64  `json:"title_id"`
	FileID     int64  `json:"file_id"`
	Path       string `json:"path"`
}

// recordSync remembers r, dropping the oldest past maxSynced.
func (s *State) recordSync(r SyncedRow) {
	s.Synced = append(s.Synced, r)
	if n := len(s.Synced) - maxSynced; n > 0 {
		s.Synced = append([]SyncedRow(nil), s.Synced[n:]...)
		s.RecheckNext, s.RecheckEnd = max(s.RecheckNext-n, 0), max(s.RecheckEnd-n, 0)
	}
}

// ours is the set of subtitle ids this plugin synced.
func (s State) ours() map[int64]bool {
	m := make(map[int64]bool, len(s.Synced))
	for _, r := range s.Synced {
		m[r.SubtitleID] = true
	}
	return m
}

const stateFile = "state.json"

// loadState reads dir/state.json. A missing file is a fresh State.
func loadState(dir string) (State, error) {
	var s State
	b, err := os.ReadFile(filepath.Join(dir, stateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return State{}, fmt.Errorf("%s: %w", stateFile, err)
	}
	return s, nil
}

// save writes dir/state.json through a temporary file and a rename, so a
// stop halfway leaves the old file whole.
func (s State) save(dir string) error {
	b, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return err
	}
	return writeFileAtomic(dir, stateFile, b)
}

// push queues j. It returns the job dropped to make room, if any.
func (s *State) push(j Job) (dropped *Job) {
	for _, p := range s.Pending {
		if p == j {
			return nil // already waiting
		}
	}
	s.Pending = append(s.Pending, j)
	if len(s.Pending) > maxPending {
		d := s.Pending[0]
		s.Pending = s.Pending[1:]
		return &d
	}
	return nil
}

// done removes j from the queue.
func (s *State) done(j Job) {
	for i, p := range s.Pending {
		if p == j {
			s.Pending = append(s.Pending[:i:i], s.Pending[i+1:]...)
			return
		}
	}
}
