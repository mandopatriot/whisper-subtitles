package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Finished subtitles are kept up to madeMaxBytes together, newest first.
// The .srt files are made large by truncating them (sparse: no disk used).
func TestCachePruneBytes(t *testing.T) {
	if madeMaxBytes != 100<<20 {
		t.Fatalf("madeMaxBytes = %d, want 100 MiB", madeMaxBytes)
	}
	dir := t.TempDir()
	c := newMadeCache(dir)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	ids := make([]string, 5)
	for i := range ids {
		at := now.Add(-time.Duration(i) * time.Hour) // 0 is the newest
		c.now = func() time.Time { return at }
		ids[i] = madeID(int64(i), "k")
		if err := c.put(ids[i], int64(i), "k", []byte("1\n00:00:01,000 --> 00:00:02,000\nx\n")); err != nil {
			t.Fatal(err)
		}
	}
	c.now = func() time.Time { return now }
	size := func(i int, n int64) {
		if err := os.Truncate(filepath.Join(c.madeDir(), ids[i]+".srt"), n); err != nil {
			t.Fatal(err)
		}
	}
	// 30 + 30 + 50 MiB passes the cap at the third: it and the older ones
	// go, even the small 4th and 5th, so what is kept is always the newest.
	size(0, 30<<20)
	size(1, 30<<20)
	size(2, 50<<20)
	if err := c.prune(); err != nil {
		t.Fatal(err)
	}
	for i, id := range ids {
		_, errS := os.Stat(filepath.Join(c.madeDir(), id+".srt"))
		_, errJ := os.Stat(filepath.Join(c.madeDir(), id+".json"))
		kept := i < 2
		if (errS == nil) != kept || (errJ == nil) != kept {
			t.Errorf("subtitle %d: srt %v, json %v; want kept %t", i, errS, errJ, kept)
		}
	}
	// Exactly at the cap is kept.
	size(1, 70<<20)
	if err := c.prune(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(c.madeDir(), ids[1]+".srt")); err != nil {
		t.Error("100 MiB together dropped")
	}
}

// Language checks older than detectMaxAge are dropped when the file is
// loaded, and the file is written again without them.
func TestDetectMaxAge(t *testing.T) {
	if detectMaxAge != 180*24*time.Hour {
		t.Fatalf("detectMaxAge = %v, want 180 days", detectMaxAge)
	}
	dir := t.TempDir()
	now := time.Now()
	old := detectKey{Folder: "movies", Path: "a.mkv", Size: 1, MTime: 1, Track: 2}
	young := detectKey{Folder: "movies", Path: "b.mkv", Size: 1, MTime: 1, Track: 2}
	b, _ := json.Marshal(map[string]detection{
		old.String():   {Lang: "en", Confidence: 0.95, At: now.Add(-detectMaxAge - time.Hour).Unix()},
		young.String(): {Lang: "fr", Confidence: 0.95, At: now.Add(-detectMaxAge + time.Hour).Unix()},
	})
	if err := os.WriteFile(filepath.Join(dir, detectFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	d := newLangDetector(dir, nil, newASRQueue(), nil, func(string, ...any) {})
	if _, ok := d.result(old); ok {
		t.Error("a check over 180 days old is still known")
	}
	if r, ok := d.result(young); !ok || r.Lang != "fr" {
		t.Errorf("a check under 180 days old: %+v %v", r, ok)
	}
	var onDisk map[string]detection
	b, _ = os.ReadFile(filepath.Join(dir, detectFile))
	if err := json.Unmarshal(b, &onDisk); err != nil || len(onDisk) != 1 {
		t.Errorf("file after load: %s (%v)", b, err)
	}
	// Saving drops what aged since.
	d.now = func() time.Time { return now.Add(2 * time.Hour) }
	d.mu.Lock()
	d.saveLocked()
	d.mu.Unlock()
	b, _ = os.ReadFile(filepath.Join(dir, detectFile))
	if string(b) != "{}" {
		t.Errorf("file after save: %s", b)
	}
}

// Temporary files a stop left are removed at start wherever the plugin
// writes; other files stay.
func TestCleanTempFiles(t *testing.T) {
	// A data folder path with pattern characters is read as it is: as a
	// pattern, data[1] would only match data1. No "*", which Windows refuses.
	dir := filepath.Join(t.TempDir(), "data[1]")
	work := filepath.Join(dir, workDirName, "abc")
	made := filepath.Join(dir, madeDirName)
	for _, d := range []string{work, made} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	tmps := []string{filepath.Join(dir, ".tmp-1"), filepath.Join(made, ".tmp-2"), filepath.Join(work, ".tmp-3")}
	keeps := []string{filepath.Join(dir, stateFile), filepath.Join(dir, detectFile), filepath.Join(work, "chunk-000.json"), filepath.Join(work, "meta.json")}
	for _, p := range append(tmps, keeps...) {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A folder named like a temp file is not removed.
	if err := os.Mkdir(filepath.Join(dir, ".tmp-dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	cleanTempFiles(dir)
	for _, p := range tmps {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s kept", p)
		}
	}
	for _, p := range append(keeps, filepath.Join(dir, ".tmp-dir")) {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s removed", p)
		}
	}
	cleanTempFiles(filepath.Join(dir, "missing")) // no data folder yet: nothing happens
}
