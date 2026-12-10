package plugin

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// repoRoot is where holyarrs-plugin.json and the icon live: the catalog
// reads them there, and builds the command in the root.
const repoRoot = "../.."

// TestManifest checks holyarrs-plugin.json field by field, so a change to
// what the plugin asks for is always a deliberate one.
func TestManifest(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot, "holyarrs-plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		SupportURL    string `json:"support_url"`
		Repo          string `json:"repo"`
		SupportEmail  string `json:"support_email"`
		WhatsNew      string `json:"whats_new"`
		IconFile      string `json:"icon_file"`
		Version       string `json:"version"`
		Licence       string `json:"licence"`
		MinAppVersion string `json:"min_app_version"`
		Access        struct {
			Hosts   []string `json:"hosts"`
			Folders []struct {
				Name, Mode, Why string
				Required        bool
			} `json:"folders"`
			Actions []string `json:"actions"`
			Events  []string `json:"events"`
		} `json:"access"`
		Settings []struct {
			Label, Help string
			Key, Type   string
			Default     json.RawMessage
		} `json:"settings"`
		LongDescription string   `json:"long_description"`
		HowItWorks      []string `json:"how_it_works"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m.ID != "whisper-subtitles" || m.Name != "Whisper Subtitles" || m.Licence != "AGPL-3.0" || m.MinAppVersion != "1.3.23" || m.Version != "1.4.0" {
		t.Errorf("id/name/licence/min_app_version/version = %q %q %q %q %q", m.ID, m.Name, m.Licence, m.MinAppVersion, m.Version)
	}
	if m.SupportURL != "https://github.com/mandopatriot/whisper-subtitles/issues" {
		t.Errorf("support_url = %q", m.SupportURL)
	}
	if m.Repo != "https://github.com/mandopatriot/whisper-subtitles" || m.WhatsNew == "" || utf8.RuneCountInString(m.WhatsNew) > 300 {
		t.Errorf("repo = %q, whats_new = %q", m.Repo, m.WhatsNew)
	}
	if m.SupportEmail != "github@mandomedia.org" {
		t.Errorf("support_email = %q", m.SupportEmail)
	}
	// The icon becomes a base64 data URL, which HolyArrs takes under 48 KB:
	// the file stays well under 36 KB. A flat SVG with nothing loaded or run.
	if m.IconFile != "icon.svg" {
		t.Errorf("icon_file = %q", m.IconFile)
	} else if icon, err := os.ReadFile(filepath.Join(repoRoot, m.IconFile)); err != nil {
		t.Error(err)
	} else {
		low := strings.ToLower(string(icon))
		if len(icon) > 36<<10 || !strings.HasPrefix(low, "<svg") || !strings.Contains(low, `viewbox="0 0 256 256"`) ||
			strings.Contains(low, "<script") || strings.Contains(low, "href") || strings.Contains(low, "<image") || strings.Contains(low, "<foreignobject") {
			t.Errorf("icon.svg: %d bytes; must be a square SVG under 36 KB with no scripts, links or images", len(icon))
		}
	}
	if len(m.Access.Hosts) != 0 {
		t.Errorf("hosts = %v, want none: the Whisper server is an owner host", m.Access.Hosts)
	}
	if want := []string{"library.read", "files.subtitles.change", "sources.subtitles", "pages.add"}; !reflect.DeepEqual(m.Access.Actions, want) {
		t.Errorf("actions = %v, want %v", m.Access.Actions, want)
	}
	if want := []string{"library.subtitle"}; !reflect.DeepEqual(m.Access.Events, want) {
		t.Errorf("events = %v, want %v", m.Access.Events, want)
	}
	if len(m.Access.Folders) != 4 {
		t.Fatalf("folders = %+v, want movies, shows, more_movies and more_shows", m.Access.Folders)
	}
	for i, name := range []string{"movies", "shows", "more_movies", "more_shows"} {
		f := m.Access.Folders[i]
		if f.Name != name || f.Mode != "read" || f.Required || f.Why == "" {
			t.Errorf("folder %d = %+v, want %s, read only, optional, with a reason", i, f, name)
		}
	}
	want := []struct{ key, typ, def string }{
		{"asr_url", "text", `""`},
		{"transcribe", "toggle", strconv.Quote(strconv.FormatBool(defTranscribe))},
		{"sync", "toggle", strconv.Quote(strconv.FormatBool(defSync))},
		{"threshold_episodes", "number", strconv.Itoa(defThresholdEpisodes)},
		{"threshold_movies", "number", strconv.Itoa(defThresholdMovies)},
		{"jobs", "number", strconv.Itoa(defJobs)},
		{"job_timeout_minutes", "number", strconv.Itoa(defJobTimeoutMinutes)},
		{"check_titles", "text", `""`},
		{"check_only", "toggle", `"false"`},
		{"recheck_synced", "toggle", strconv.Quote(strconv.FormatBool(defRecheckSynced))},
	}
	if len(m.Settings) != len(want) {
		t.Fatalf("%d settings, want %d", len(m.Settings), len(want))
	}
	for _, s := range m.Settings {
		// check.py's limits for a setting's label and help.
		if utf8.RuneCountInString(s.Label) > 48 || utf8.RuneCountInString(s.Help) > 160 {
			t.Errorf("setting %s: label %d or help %d characters, over 48 or 160", s.Key, utf8.RuneCountInString(s.Label), utf8.RuneCountInString(s.Help))
		}
	}
	for i, w := range want {
		s := m.Settings[i]
		if s.Key != w.key || s.Type != w.typ || string(s.Default) != w.def {
			t.Errorf("setting %d = %s %s %s, want %s %s %s", i, s.Key, s.Type, s.Default, w.key, w.typ, w.def)
		}
	}
	// The plugin catalog's limits (HolyArrs-Plugins check.py), tighter than
	// the app's: 1 to 8 plain steps of at most 160 characters, and 2000 for
	// the long description.
	if len(m.HowItWorks) < 1 || len(m.HowItWorks) > 8 || utf8.RuneCountInString(m.LongDescription) > 2000 || strings.ContainsAny(m.LongDescription, "<>") {
		t.Errorf("how_it_works has %d items, long_description %d characters", len(m.HowItWorks), utf8.RuneCountInString(m.LongDescription))
	}
	timing := false
	for _, s := range m.HowItWorks {
		if utf8.RuneCountInString(s) > 160 || strings.TrimSpace(s) == "" || strings.ContainsAny(s, "<>") {
			t.Errorf("how_it_works item too long or not plain: %q", s)
		}
		// The timing source is said plainly (CLAUDE.local.md): word timings
		// from Faster-Whisper based engines, phrases only from INTEL-WHISPER,
		// and the 1 second minimum that follows.
		timing = timing || strings.Contains(s, "word timings") && strings.Contains(s, "Faster-Whisper") &&
			strings.Contains(s, "INTEL-WHISPER") && strings.Contains(s, "1 second")
	}
	if !timing {
		t.Error("how_it_works doesn't explain word and phrase timings")
	}
	if fitMinShiftPhrasesMs != 1000 {
		t.Errorf("how_it_works says 1 second; fitMinShiftPhrasesMs is %d", fitMinShiftPhrasesMs)
	}
	// The numbers CLAUDE.local.md fixes.
	if defThresholdEpisodes != 96 || defThresholdMovies != 86 || defJobs != 1 || defJobTimeoutMinutes != 180 || !defTranscribe || !defSync {
		t.Error("defaults must be 96, 86, 1 job, 180 minutes, and both jobs on")
	}
	// The site is explained: the Plugin site address and its pieces.
	site := false
	for _, s := range m.HowItWorks {
		site = site || strings.Contains(s, "plugin://whisper-subtitles")
	}
	if !site || !strings.Contains(m.LongDescription, "90-second") || chunkMs != 90_000 {
		t.Error("how_it_works or long_description doesn't explain the subtitle site and its 90-second pieces")
	}
}

// The caps the manifest asks for stay within HolyArrs's defaults (512 MiB,
// 1 CPU, 256 processes, 1024 open files), so they never need the owner's
// approval, inside the catalog's bounds, and above the plugin's own memory
// target.
func TestManifestResources(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot, "holyarrs-plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Resources map[string]int `json:"resources"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"memory_mib": 384, "cpus": 1, "processes": 64, "open_files": 256}
	if !reflect.DeepEqual(m.Resources, want) {
		t.Errorf("resources = %v, want %v (and update the README's table)", m.Resources, want)
	}
	defaults := map[string]int{"memory_mib": 512, "cpus": 1, "processes": 256, "open_files": 1024}
	bounds := map[string][2]int{"memory_mib": {64, 65536}, "cpus": {1, 64}, "processes": {16, 4096}, "open_files": {64, 65536}}
	for k, v := range m.Resources {
		if v > defaults[k] || v < bounds[k][0] || v > bounds[k][1] {
			t.Errorf("resources.%s = %d: above the default %d or outside %v", k, v, defaults[k], bounds[k])
		}
	}
	if m.Resources["memory_mib"] <= memoryTargetMiB {
		t.Errorf("memory cap %d MiB is not above the runtime target %d MiB", m.Resources["memory_mib"], memoryTargetMiB)
	}
}
