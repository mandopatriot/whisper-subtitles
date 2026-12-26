package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

// sceneGap widens the gap before cue m by ms, as at a change of scene: every
// line from m on starts and ends that much later in the subtitle.
func sceneGap(cues []Cue, m int, ms int64) {
	for i := m; i < len(cues); i++ {
		cues[i].StartMs += ms
		cues[i].EndMs += ms
	}
}

// cutAV is a video of another cut than the subtitle: line i is said at
// place(its start), or not at all. Every window, probes included, is heard
// from place.
func cutAV(cues []Cue, place func(int64) (float64, bool), words bool, seed uint64) *fakeAV {
	f := &fakeAV{dur: filmMs, tracks: []media.Track{engTrack()}, heard: map[int64]Transcript{}}
	f.hearAt = func(start int64) Transcript {
		r := lcg(seed + uint64(start))
		return hearWindow(cues, start, place, "en", &r, words).Tr
	}
	return f
}

// windowsOf hears the plugin's usual windows of av.
func windowsOf(av *fakeAV) []WindowText {
	var wins []WindowText
	for _, st := range media.WindowStarts(filmMs) {
		wins = append(wins, WindowText{BaseMs: st, Tr: av.hearAt(st)})
	}
	return wins
}

// anchorsAt makes n anchors per window at the given shifts; NaN leaves a
// window with too few to count.
func anchorsAt(shifts ...float64) []anchor {
	var out []anchor
	for w, b := range shifts {
		if math.IsNaN(b) {
			continue
		}
		for j := range 5 {
			out = append(out, anchor{window: w, d: b + float64(j*20-40)})
		}
	}
	return out
}

func offsetsOf(segs []fitSegment) []int64 {
	var out []int64
	for _, g := range segs {
		out = append(out, g.OffsetMs)
	}
	return out
}

func TestSegmentize(t *testing.T) {
	if breakMinWindows != 3 || maxBreaks != 50 || maxShiftMs != 3_600_000 || gapAfterMs != 84 {
		t.Fatal("3 windows to a part; HolyArrs's 50 breaks, an hour and 84 ms")
	}
	nan := math.NaN()
	for _, c := range []struct {
		name     string
		shifts   []float64
		minShift int64
		want     []int64
	}{
		{"one shift", []float64{2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000}, 1000, []int64{2000}},
		{"six and six", []float64{2000, 2000, 2000, 2000, 2000, 2000, 6500, 6500, 6500, 6500, 6500, 6500}, 1000, []int64{2000, 6500}},
		{"one noisy window in the first part", []float64{2000, 2000, 9000, 2000, 2000, 2000, 6500, 6500, 6500, 6500, 6500, 6500}, 1000, []int64{2000, 6500}},
		{"one noisy window is never a part", []float64{2000, 2000, 2000, 2000, 2000, -7000, 2000, 2000, 2000, 2000, 2000, 2000}, 1000, []int64{2000}},
		{"two windows are a short part", []float64{2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 6500, 6500}, 1000, []int64{2000, 6500}},
		{"with quiet windows between", []float64{0, nan, 0, nan, 6000, 6000, nan, 6000, -3000, -3000, -3000, nan}, 300, []int64{0, 6000, -3000}},
		{"two in the middle", []float64{2000, 2000, 2000, 2000, 9000, 9000, 2000, 2000, 2000, 2000, 2000, 2000}, 1000, []int64{2000, 9000, 2000}},
		{"windows without lines are skipped", []float64{2000, nan, 2000, 2000, nan, 6500, 6500, nan, 6500, 6500, 6500, 6500}, 1000, []int64{2000, 6500}},
		{"three parts", []float64{0, 0, 0, 0, 4500, 4500, 4500, 4500, -500, -500, -500, -500}, 300, []int64{0, 4500, -500}},
		{"a jump under the phrase minimum is no break", []float64{2000, 2000, 2000, 2000, 2000, 2000, 2700, 2700, 2700, 2700, 2700, 2700}, 1000, []int64{2350}},
		{"but over the word minimum is", []float64{2000, 2000, 2000, 2000, 2000, 2000, 2700, 2700, 2700, 2700, 2700, 2700}, 300, []int64{2000, 2700}},
		{"shifts under the minimum are 0", []float64{200, 200, 200, 200, 200, 200, 5200, 5200, 5200, 5200, 5200, 5200}, 300, []int64{0, 5200}},
		{"both under the minimum: one part at 0", []float64{250, 250, 250, 250, 250, 250, -250, -250, -250, -250, -250, -250}, 300, []int64{0}},
	} {
		segs := segmentize(anchorsAt(c.shifts...), len(c.shifts), c.minShift)
		if got := offsetsOf(segs); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: parts %v, want %v", c.name, got, c.want)
		}
		for _, g := range segs {
			if g.short != (len(g.wins) == 2) || len(g.wins) < 2 {
				t.Errorf("%s: part %+v", c.name, g)
			}
		}
	}
}

// grown is a subtitle for a shorter cut: from cue m on the video has
// growMs more, such as a scene the extended cut adds.
func grown(seed uint64, m int, base, growMs float64) ([]Cue, func(int64) (float64, bool)) {
	cues := film(seed, filmMs)
	sceneGap(cues, m, 3000)
	cut := cues[m].StartMs
	return cues, func(ms int64) (float64, bool) {
		if ms < cut {
			return float64(ms) + base, true
		}
		return float64(ms) + base + growMs, true
	}
}

func TestFitBreaksExtendedCut(t *testing.T) {
	cues, place := grown(41, 700, 2000, 4500)
	r := fitSubtitle(cues, "en", windowsOf(cutAV(cues, place, true, 41)))
	if !r.Sync || len(r.Segments) != 2 || abs64(r.Segments[0].OffsetMs-2000) > 40 || abs64(r.Segments[1].OffsetMs-6500) > 40 {
		t.Fatalf("%s", r)
	}
	if r.OffsetMs != r.Segments[0].OffsetMs || !strings.Contains(r.String(), "shifts +") {
		t.Errorf("%s", r)
	}
}

// Phrase timings place breaks too roughly: the parts are found and logged,
// and the subtitle is left alone rather than given one shift for all.
func TestFitBreaksNeedWords(t *testing.T) {
	cues, place := grown(41, 700, 2000, 4500)
	r := fitSubtitle(cues, "en", windowsOf(cutAV(cues, place, false, 41)))
	if r.Sync || r.Timing != "phrases" || len(r.Segments) != 2 || !strings.Contains(r.Reason, "breaks are fixed only with word timings") || !strings.Contains(r.String(), "shifts +") {
		t.Fatalf("%s", r)
	}
	cues, place = scaledCut(71, 600, 25.0/24, 2000, 4500)
	if r := fitSubtitle(cues, "en", windowsOf(cutAV(cues, place, false, 71))); r.Sync || !strings.Contains(r.Reason, "breaks are fixed only with word timings") {
		t.Fatalf("with a frame-rate change: %s", r)
	}
	// One part heard a few windows off is still noise: one offset.
	cues = film(43, filmMs)
	wins := hear(cues, filmMs, 1, 2000, "en", 43)
	wins[4] = hear(cues, filmMs, 1, 9000, "en", 43)[4]
	if r := fitSubtitle(cues, "en", wins); !r.Sync || len(r.Segments) > 1 {
		t.Fatalf("one noisy window: %s", r)
	}
}

// The too-few rules come before the phrase refusal, so a phrase-timed
// check that lost windows is still marked TooFew and tried again.
func TestFitBreaksNeedWordsTooFew(t *testing.T) {
	cues, place := grown(41, 700, 2000, 4500)
	wins := windowsOf(cutAV(cues, place, false, 41))
	for i, b := range map[int]float64{3: 9000, 4: -5000, 9: 15000, 10: -9000} {
		wins[i] = hear(cues, filmMs, 1, b, "en", 41)[i]
	}
	r := fitSubtitle(cues, "en", wins)
	if r.Sync || !r.TooFew || len(r.Segments) < 2 || strings.Contains(r.Reason, "word timings") {
		t.Fatalf("%s (too few %v)", r, r.TooFew)
	}
}

// A probe that comes back without word timings, in a check timed by
// words, places no break; the check is tried again later, since a server
// that dropped the words after a crash does so only for a while.
func TestCheckBreakProbeWithoutWords(t *testing.T) {
	cues, place := grown(47, 700, 2000, 4500)
	r := breakRig(t, cues, place, true, 47)
	usual := map[int64]bool{}
	starts := media.WindowStarts(filmMs)
	for _, st := range starts {
		usual[st] = true
	}
	hear := r.av.hearAt
	r.av.hearAt = func(st int64) Transcript {
		tr := hear(st)
		// The windows at the end, after the usual ones, keep their words.
		if !usual[st] && st < starts[len(starts)-1] {
			tr.Words = false
			for i := range tr.Segments {
				tr.Segments[i].Words = nil
			}
		}
		return tr
	}
	if err := r.run(); !errors.Is(err, errCutOff) || errors.Is(err, errRule) || !strings.Contains(err.Error(), "break 1: the probe at") || !strings.Contains(err.Error(), "came back without word timings") {
		t.Fatalf("%v\n%s", err, r.log)
	}
	r.noSync(t)
	r.noWindowFiles(t)
}

// noWords is tr as a server's fallback sends it: the lines without their
// words' times.
func noWords(tr Transcript) Transcript {
	tr.Words = false
	tr.Segments = slices.Clone(tr.Segments)
	for i := range tr.Segments {
		tr.Segments[i].Words = nil
	}
	return tr
}

// One window heard at another shift is noise: one offset, no break.
func TestFitNoisyWindowIsNoBreak(t *testing.T) {
	cues := film(43, filmMs)
	wins := hear(cues, filmMs, 1, 2000, "en", 43)
	wins[4] = hear(cues, filmMs, 1, 9000, "en", 43)[4]
	r := fitSubtitle(cues, "en", wins)
	if !r.Sync || len(r.Segments) > 1 || abs64(r.OffsetMs-2000) > 150 {
		t.Fatalf("%s", r)
	}
}

// Two windows that agree with neither part around them, or with each
// other, are a stretch given a shift they don't hear: left alone.
func TestFitContradictedStretch(t *testing.T) {
	cues := film(43, filmMs)
	wins := hearWords(cues, filmMs, 1, 2000, "en", 43)
	later := hearWords(cues, filmMs, 1, 6500, "en", 43)
	copy(wins[7:], later[7:])
	wins[1] = hearWords(cues, filmMs, 1, 9000, "en", 43)[1]
	wins[4] = hearWords(cues, filmMs, 1, -5000, "en", 43)[4]
	r := fitSubtitle(cues, "en", wins)
	if r.Sync || !strings.Contains(r.Reason, "2 windows in the stretch of the part at +2000 ms heard lines at none of the shifts") {
		t.Fatalf("%s", r)
	}
	// One such window is noise, as before.
	wins[4] = wins[3]
	if r := fitSubtitle(cues, "en", wins); !r.Sync || len(r.Segments) != 2 {
		t.Fatalf("one: %s", r)
	}
	// When it is the first window that made out anything, nothing hears the
	// opening at the first part's shift: confirmOpening is told.
	wins[0] = deaf(wins[0])
	r = fitSubtitle(cues, "en", wins)
	if !r.Sync || len(r.Segments) != 2 {
		t.Fatalf("one, first: %s", r)
	}
	if at, ok := oddOpening(r.Segments[0], r.anchors); !ok || math.Abs(at-9000) > 150 {
		t.Errorf("one, first: %t at %+.0f ms, want true at +9000", ok, at)
	}

	// A part's own windows count too: a run that drifted can hold windows
	// far from the part's shift.
	own := []fitSegment{{FirstWin: 0, LastWin: 5, raw: 2000, wins: []int{0, 1, 2, 3, 4, 5}}}
	if _, n := contradicted(own, anchorsAt(2000, 2700, 2000, 2000, 1300, 2000)); n != 2 {
		t.Errorf("own windows: %d contradict, want 2", n)
	}

	nan := math.NaN()
	for _, c := range []struct {
		name   string
		shifts []float64
		n      int
	}{
		{"before the first part", []float64{9000, nan, -4000, 2000, 2000, 2000, 6500, 6500, 6500, 6500, 6500, 6500}, 2},
		{"between two parts, at neither", []float64{2000, 2000, 2000, 2000, 20000, -9000, 6500, 6500, 6500, 6500, 6500, 6500}, 2},
		{"one at the next part's shift, among a part's windows", []float64{2000, 2000, 2000, 2000, 6500, 2000, 6500, 6500, 6500, 6500, 6500, 6500}, 1},
		{"after the last part", []float64{2000, 2000, 2000, 6500, 6500, 6500, 6500, 6500, 6500, 6500, -900, 30000}, 2},
	} {
		as := anchorsAt(c.shifts...)
		segs := segmentize(as, len(c.shifts), 1000)
		if _, n := contradicted(segs, as); n != c.n {
			t.Errorf("%s: %d contradict (parts %v), want %d", c.name, n, offsetsOf(segs), c.n)
		}
	}
}

// deaf is a window in the subtitle's language that made out no lines, as
// over a film's music.
func deaf(w WindowText) WindowText {
	w.Tr.Segments = nil
	return w
}

// twoParts hears the test film at +2000 ms up to window from and at +6500
// ms after; the windows in quiet made out nothing.
func twoParts(cues []Cue, from int, quiet ...int) []WindowText {
	wins := hearWords(cues, filmMs, 1, 2000, "en", 43)
	copy(wins[from:], hearWords(cues, filmMs, 1, 6500, "en", 43)[from:])
	for _, i := range quiet {
		wins[i] = deaf(wins[i])
	}
	return wins
}

// The lines beyond an end part take its shift with nothing to confirm it.
// Where more than breakEndHeardShare of the lines lie there, one window there
// at another shift is enough to leave the subtitle alone; nearer the end it
// is noise, as within the video (TestFitContradictedStretch). Where the lines
// are better left as they are, that window is a part of its own instead
// (keepEnds). In the test
// film the lines after window 10 are 19% of them, after window 9 27%, and
// those before window 3 26%.
func TestFitEndWindowContradicts(t *testing.T) {
	if breakEndHeardShare != 0.20 {
		t.Fatal("one window decides past 20% of the lines")
	}
	cues := film(43, filmMs)
	if r := fitSubtitle(cues, "en", twoParts(cues, 3)); !r.Sync || len(r.Segments) != 2 {
		t.Fatalf("two parts: %s", r)
	}
	wins := twoParts(cues, 3, 10)
	wins[11] = hearWords(cues, filmMs, 1, 9000, "en", 43)[11]
	r := fitSubtitle(cues, "en", wins)
	if r.Sync || !strings.Contains(r.Reason, "window 12, after the last part, heard lines at +9000 ms, not at that part's +6500 ms, and ") {
		t.Fatalf("after the last part: %s", r)
	}
	wins[11] = hearWords(cues, filmMs, 1, -3000, "en", 43)[11]
	if r := fitSubtitle(cues, "en", wins); !r.Sync || len(r.Segments) != 3 || r.Segments[2].OffsetMs != 0 || r.Segments[2].FirstWin != 11 {
		t.Fatalf("after the last part, better as it is: %s", r)
	}
	wins = twoParts(cues, 6, 1, 2)
	wins[0] = hearWords(cues, filmMs, 1, 9000, "en", 43)[0]
	r = fitSubtitle(cues, "en", wins)
	if r.Sync || !strings.Contains(r.Reason, "window 1, before the first part, heard lines at +9000 ms, not at that part's +2000 ms, and ") {
		t.Fatalf("before the first part: %s", r)
	}
	// With only the last window beyond the last part it is noise.
	wins = twoParts(cues, 3)
	wins[11] = hearWords(cues, filmMs, 1, 9000, "en", 43)[11]
	if r := fitSubtitle(cues, "en", wins); !r.Sync || len(r.Segments) != 2 {
		t.Fatalf("one window at the end: %s", r)
	}
	// Near the part's shift it agrees, and is part of it.
	wins = twoParts(cues, 3, 10)
	wins[11] = hearWords(cues, filmMs, 1, 6900, "en", 43)[11]
	if r := fitSubtitle(cues, "en", wins); !r.Sync {
		t.Fatalf("close to the part: %s", r)
	}
}

// A part no window made out at the start or the end, such as a third part
// over a film's last stretch of music, would take the shift of the part
// next to it: with more than breakMaxUnheardShare of the lines there, the
// subtitle is left alone even when no window there heard anything. In the
// test film the lines after window 8 are 42% of them, before window 4 34%,
// and after window 10 27%.
func TestFitUnheardEnds(t *testing.T) {
	if breakMaxUnheardShare != 0.30 {
		t.Fatal("30% of the lines at either end may go unheard")
	}
	cues := film(43, filmMs)
	r := fitSubtitle(cues, "en", twoParts(cues, 4, 8, 9, 10, 11))
	if r.Sync || !strings.Contains(r.Reason, "come after the last line heard at the last part's shift, +6500 ms, and no window heard them") {
		t.Fatalf("unheard end: %s", r)
	}
	r = fitSubtitle(cues, "en", twoParts(cues, 7, 0, 1, 2, 3))
	if r.Sync || !strings.Contains(r.Reason, "come before the first line heard at the first part's shift, +2000 ms, and no window heard them") {
		t.Fatalf("unheard start: %s", r)
	}
	// Two quiet windows at the end leave few enough lines.
	if r := fitSubtitle(cues, "en", twoParts(cues, 4, 10, 11)); !r.Sync || len(r.Segments) != 2 {
		t.Fatalf("two quiet windows at the end: %s", r)
	}
	// Without breaks the rule doesn't apply: one shift is heard throughout.
	wins := hearWords(cues, filmMs, 1, 2000, "en", 43)
	for i := 7; i < 12; i++ {
		wins[i] = deaf(wins[i])
	}
	if r := fitSubtitle(cues, "en", wins); !r.Sync || len(r.Segments) > 1 {
		t.Fatalf("one shift: %s", r)
	}
}

// unheardEnds counts lines by the cues the end parts' own anchors heard.
func TestUnheardEnds(t *testing.T) {
	segs := []fitSegment{{FirstWin: 1, LastWin: 2, raw: 2000, wins: []int{1, 2}}, {FirstWin: 4, LastWin: 5, raw: 6500, wins: []int{4, 5}}}
	as := []anchor{
		{window: 0, d: 2000, first: 0, last: 0},   // not in a part's windows
		{window: 1, d: 9000, first: 5, last: 5},   // in the part, at another shift
		{window: 1, d: 2100, first: 12, last: 13}, // the first heard
		{window: 5, d: 6400, first: 80, last: 81}, // the last heard
		{window: 5, d: 2000, first: 95, last: 95}, // at the other part's shift
	}
	if head, tail := unheardEnds(segs, as, 100); head != 12 || tail != 18 {
		t.Errorf("head %d, tail %d; want 12 and 18", head, tail)
	}
	if head, tail := unheardEnds(segs, nil, 100); head != 0 || tail != 0 {
		t.Errorf("no anchors: head %d, tail %d", head, tail)
	}
}

func breakRig(t *testing.T, cues []Cue, place func(int64) (float64, bool), words bool, seed uint64) *checkRig {
	t.Helper()
	return newRig(t, cutAV(cues, place, words, seed), cues)
}

// Pieces of a lossless track that end early at the upload's size: what they
// didn't reach is not taken for silence, so the break is still found.
func TestCheckBreakCutPieces(t *testing.T) {
	const held = 45_000
	wrong := 0
	for _, m := range []int{694, 710, 722} { // no gap there tells where it is
		const seed = 47
		cues := film(seed, filmMs)
		cut := cues[m].StartMs
		place := func(ms int64) (float64, bool) {
			if ms < cut {
				return float64(ms) + 2000, true
			}
			return float64(ms) + 6500, true
		}
		r := breakRig(t, cues, place, true, seed)
		r.av.capMs = held
		whole := r.av.hearAt
		short := func(tr Transcript) Transcript {
			tr.Segments = slices.DeleteFunc(slices.Clone(tr.Segments), func(s Segment) bool { return s.Start >= held/1000 })
			return tr
		}
		r.av.hearAt = func(start int64) Transcript { return short(whole(start)) }
		for at, tr := range r.av.heard {
			r.av.heard[at] = short(tr)
		}
		if err := r.run(); err != nil {
			continue // left alone does no harm
		}
		f := r.syncBody(t)
		for i, c := range cues {
			want := int64(2000)
			if i >= m {
				want = 6500
			}
			if abs64(fixedAt(f, c.StartMs)-c.StartMs-want) > 300 {
				wrong++
			}
		}
	}
	if wrong > 0 {
		t.Errorf("%d lines got the other part's shift", wrong)
	}
}

// An extended cut: the break goes at the scene change, found with probe
// windows, and the shifts on each side are the ones heard.
func TestCheckBreakExtendedCut(t *testing.T) {
	for _, words := range []bool{false, true} {
		if !words {
			// Phrases: left alone, with no probe windows.
			cues, place := grown(47, 700, 2000, 4500)
			r := breakRig(t, cues, place, false, 47)
			if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "breaks are fixed only with word timings") {
				t.Fatalf("phrases: %v\n%s", err, r.log)
			}
			r.noSync(t)
			if strings.Contains(r.log.String(), "probe 1 at") {
				t.Errorf("phrases: log %s", r.log)
			}
			r.noWindowFiles(t)
			continue
		}
		cues, place := grown(47, 700, 2000, 4500)
		r := breakRig(t, cues, place, words, 47)
		if err := r.run(); err != nil {
			t.Fatalf("words %v: %v\n%s", words, err, r.log)
		}
		f := r.syncBody(t)
		if len(f.Breaks) != 1 || f.Breaks[0].FromMS != cues[700].StartMs {
			t.Fatalf("words %v: sent %s, want one break at %d\n%s", words, f, cues[700].StartMs, r.log)
		}
		if abs64(f.OffsetMS-2000) > 150 || abs64(f.Breaks[0].OffsetMS-6500) > 150 {
			t.Errorf("words %v: sent %s", words, f)
		}
		if !strings.Contains(r.log.String(), "probe 1 at") || !strings.Contains(r.log.String(), "break 1 from ") {
			t.Errorf("words %v: log %s", words, r.log)
		}
		// The usual windows, the end windows (the last 12% of the lines
		// come after them), and the probes.
		if r.av.calls > len(media.WindowStarts(filmMs))+endMaxWindows+breakMaxProbes {
			t.Errorf("words %v: %d uploads", words, r.av.calls)
		}
		r.noWindowFiles(t)
	}
}

// A machine translation is never synced, so no window beyond the usual ones is
// sent to find or place its breaks.
func TestMachineMadeBreakNoExtraWindows(t *testing.T) {
	grownCues, grownPlace := grown(47, 700, 2000, 4500)
	adCues, adPlace, _ := adCut(79, []int64{25, 38, 51}, []int64{150_000, 120_000, 180_000})
	for i, r := range []*checkRig{breakRig(t, grownCues, grownPlace, true, 47), breakRig(t, adCues, adPlace, true, 79)} {
		r.c.Machine = true
		err := r.run()
		if n := len(media.WindowStarts(filmMs)); !errors.Is(err, errRule) || r.av.calls != n {
			t.Errorf("%d uploads, want %d; %v", r.av.calls, n, err)
		}
		if i == 0 && !strings.Contains(err.Error(), " in its parts, but a machine translation isn't synced") {
			t.Errorf("note: %v", err)
		}
		r.noSync(t)
	}
}

// A subtitle with a scene the video cut: the shift shrinks, and the break
// goes after that scene, so HolyArrs leaves out its lines and no others.
func TestCheckBreakCutScene(t *testing.T) {
	for _, words := range []bool{true} {
		cues := film(53, filmMs)
		const m, extra = 700, 12
		sceneGap(cues, m, 3000)
		sceneGap(cues, m+extra, 3000)
		removed := cues[m+extra].StartMs - cues[m].StartMs
		place := func(ms int64) (float64, bool) {
			switch {
			case ms < cues[m].StartMs:
				return float64(ms) + 3000, true
			case ms < cues[m+extra].StartMs:
				return 0, false // the scene the video cut
			}
			return float64(ms) + 3000 - float64(removed), true
		}
		r := breakRig(t, cues, place, words, 53)
		if err := r.run(); err != nil {
			t.Fatalf("words %v: %v\n%s", words, err, r.log)
		}
		f := r.syncBody(t)
		if len(f.Breaks) != 1 || f.Breaks[0].FromMS != cues[m+extra].StartMs {
			t.Fatalf("words %v: sent %s, want the break at %d, after the cut scene\n%s", words, f, cues[m+extra].StartMs, r.log)
		}
		gone, _ := dropsFor(cues, append([]SyncBreak{{0, f.OffsetMS}}, f.Breaks...), nil)
		for i, g := range gone {
			if g != (i >= m && i < m+extra) {
				t.Errorf("words %v: line %d left out %v", words, i, g)
			}
		}
		if !strings.Contains(r.log.String(), fmt.Sprintf("will leave out %d lines", extra)) {
			t.Errorf("words %v: log %s", words, r.log)
		}
	}
}

// Two breaks: an added scene, then a cut one.
func TestCheckTwoBreaks(t *testing.T) {
	cues := film(59, filmMs)
	const a, b = 500, 1000
	sceneGap(cues, a, 3000)
	sceneGap(cues, b, 3000)
	place := func(ms int64) (float64, bool) {
		switch {
		case ms < cues[a].StartMs:
			return float64(ms), true
		case ms < cues[b].StartMs:
			return float64(ms) + 4500, true
		}
		return float64(ms) - 500, true
	}
	r := breakRig(t, cues, place, true, 59)
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	f := r.syncBody(t)
	if f.OffsetMS != 0 || len(f.Breaks) != 2 || f.Breaks[0].FromMS != cues[a].StartMs || f.Breaks[1].FromMS != cues[b].StartMs ||
		abs64(f.Breaks[0].OffsetMS-4500) > 40 || abs64(f.Breaks[1].OffsetMS+500) > 40 {
		t.Fatalf("sent %s\n%s", f, r.log)
	}
}

// windowSpan says whether ms falls in one of the usual windows i.
func windowSpan(ms int64, is ...int) bool {
	st := media.WindowStarts(filmMs)
	for _, i := range is {
		if ms >= st[i] && ms < st[i]+media.WindowMs {
			return true
		}
	}
	return false
}

// A first part only two windows heard, with quiet windows around them, as
// in a real episode: an extra window between them is the third, and both
// breaks are sent. An extra window at another shift, or none hearing
// enough, leaves the subtitle alone, unless that part is right as it is.
func TestCheckShortPart(t *testing.T) {
	st := media.WindowStarts(filmMs)
	cues := film(67, filmMs)
	a, b := 0, 0
	for i, c := range cues {
		if a == 0 && c.StartMs > st[3]+media.WindowMs+30_000 {
			a = i
		}
		if b == 0 && c.StartMs > st[7]+media.WindowMs+30_000 {
			b = i
		}
	}
	sceneGap(cues, a, 3000)
	sceneGap(cues, b, 3000)
	two := func(early func(int64) (float64, bool)) func(int64) (float64, bool) {
		return func(ms int64) (float64, bool) {
			switch {
			case ms < cues[a].StartMs:
				return early(ms)
			case ms < cues[b].StartMs:
				return float64(ms) + 6000, true
			}
			return float64(ms) - 3000, true
		}
	}
	// Windows 1 and 3 hear a line or two, too few to count.
	quiet := func(ms int64) (float64, bool) {
		return float64(ms) + 1500, !windowSpan(ms, 1, 3) || ms/1000%40 < 3
	}
	r := breakRig(t, cues, two(quiet), true, 67)
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	f := r.syncBody(t)
	if abs64(f.OffsetMS-1500) > 150 || len(f.Breaks) != 2 || f.Breaks[0].FromMS != cues[a].StartMs || f.Breaks[1].FromMS != cues[b].StartMs {
		t.Fatalf("sent %s, want breaks at %d and %d\n%s", f, cues[a].StartMs, cues[b].StartMs, r.log)
	}
	// The third window comes from refining between the parts here (the
	// stretch before the break is heard); confirmParts is for when it isn't.
	if !strings.Contains(r.log.String(), "extra window 1 at") {
		t.Errorf("log %s", r.log)
	}
	// After window 2, up to the break, nothing is heard: only an extra
	// window inside the first part can back it.
	silentAfter2 := func(ms int64) bool { return ms >= st[2]+media.WindowMs && ms < cues[a].StartMs-60_000 }

	// Where the extra window listens, the video is heard 20 s off.
	extra := (st[0] + st[1]) / 2
	off := func(ms int64) (float64, bool) {
		if ms >= extra-20_000 && ms < extra+media.WindowMs {
			return float64(ms) + 20000, true
		}
		v, ok := quiet(ms)
		return v, ok && !silentAfter2(ms)
	}
	r = breakRig(t, cues, two(off), true, 67)
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "but an extra window in that stretch heard them at +200") {
		t.Errorf("off: %v\n%s", err, r.log)
	}
	r.noSync(t)

	// The extra window there comes back without word timings: what it heard
	// can't be placed, so the check is tried again later.
	r = breakRig(t, cues, two(func(ms int64) (float64, bool) {
		v, ok := quiet(ms)
		return v, ok && !silentAfter2(ms)
	}), true, 67)
	hear := r.av.hearAt
	r.av.hearAt = func(at int64) Transcript {
		if at == extra {
			return noWords(hear(at))
		}
		return hear(at)
	}
	if err := r.run(); !errors.Is(err, errCutOff) || !strings.Contains(err.Error(), "in part 1, came back without word timings") {
		t.Errorf("without words: %v\n%s", err, r.log)
	}
	r.noSync(t)

	// Only windows 0 and 2 hear anything before the first break.
	only := func(by float64) func(int64) (float64, bool) {
		return func(ms int64) (float64, bool) { return float64(ms) + by, windowSpan(ms, 0, 2) }
	}
	r = breakRig(t, cues, two(only(1500)), true, 67)
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "extra windows there heard too few") {
		t.Errorf("quiet: %v\n%s", err, r.log)
	}
	r.noSync(t)

	// The same, right as it is: its lines stay where they are, so nothing
	// has to back them. But nobody is heard where the last of them should be
	// said, so nothing tells where the break goes.
	r = breakRig(t, cues, two(only(0)), true, 67)
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "nobody was heard saying") {
		t.Errorf("silent, right as it is: %v\n%s", err, r.log)
	}
	r.noSync(t)

	// With noise there instead of silence, the rest is fixed.
	r = breakRig(t, cues, two(only(0)), true, 67)
	said := r.av.hearAt
	r.av.hearAt = func(at int64) Transcript {
		if tr := said(at); len(tr.Segments) > 0 {
			return tr
		}
		return din(at)
	}
	for at, tr := range r.av.heard {
		if len(tr.Segments) == 0 {
			r.av.heard[at] = din(at)
		}
	}
	if err := r.run(); err != nil {
		t.Fatalf("quiet, right as it is: %v\n%s", err, r.log)
	}
	f = r.syncBody(t)
	if f.OffsetMS != 0 || len(f.Breaks) != 2 || f.Breaks[0].FromMS != cues[a].StartMs || f.Breaks[1].FromMS != cues[b].StartMs {
		t.Errorf("quiet, right as it is: sent %s, want breaks at %d and %d\n%s", f, cues[a].StartMs, cues[b].StartMs, r.log)
	}

	// The server refuses the extra windows: they back nothing.
	r = breakRig(t, cues, two(only(1500)), true, 67)
	r.av.onCall = func(k int) error {
		if k > len(st) {
			return statusError{413, "whisper: answered 413"}
		}
		return nil
	}
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(r.log.String(), "not heard: whisper: answered 413") {
		t.Errorf("refused: %v\n%s", err, r.log)
	}
	r.noSync(t)
}

// A probe heard at a third shift leaves the subtitle alone; a probe lost to
// the connection is a cut-off check, tried again later.
func TestCheckBreakProbeRefusals(t *testing.T) {
	cues, two := grown(61, 700, 2000, 4500)
	// A stretch around the cut, too short to be a part, is heard 20 s off.
	mid0, mid1 := cues[690].StartMs, cues[712].StartMs
	third := func(ms int64) (float64, bool) {
		if ms >= mid0 && ms < mid1 {
			return float64(ms) + 20000, true
		}
		return two(ms)
	}
	r := breakRig(t, cues, third, true, 61)
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "third shift") {
		t.Errorf("third shift: %v\n%s", err, r.log)
	}
	r.noSync(t)

	// Probes in another language add nothing: after the middle and the
	// widest stretch the windows left unheard, the stretch left is the same
	// one, so the check stops there rather than send the same audio again.
	// The end windows and the ones after them, in French too, count for nothing.
	r = breakRig(t, cues, two, true, 61)
	starts := map[int64]bool{}
	for _, st := range media.WindowStarts(filmMs) {
		starts[st] = true
	}
	hear := r.av.hearAt
	r.av.hearAt = func(st int64) Transcript {
		tr := hear(st)
		if !starts[st] {
			tr.Language = "fr"
		}
		return tr
	}
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "no new place to listen") {
		t.Errorf("probes in French: %v\n%s", err, r.log)
	}
	if n := len(starts); r.av.calls != n+endMaxWindows+endMoreWindows+2 {
		t.Errorf("probes in French: %d uploads, want %d", r.av.calls, n+endMaxWindows+endMoreWindows+2)
	}
	r.noSync(t)

	// A lost end window or probe is a cut-off check, tried again later.
	n := len(media.WindowStarts(filmMs))
	for _, lose := range []int{n + 1, n + endMaxWindows + endMoreWindows + 1} {
		r = breakRig(t, cues, two, true, 61)
		r.av.onCall = func(k int) error {
			if k == lose {
				return fmt.Errorf("%w: reset", errASRLost)
			}
			return nil
		}
		if err := r.run(); !errors.Is(err, errCutOff) || errors.Is(err, errRule) {
			t.Errorf("lost upload %d: %v", lose, err)
		}
		r.noSync(t)
	}
	// Probes the server refuses heard nothing, which is no silence: the place
	// stays unheard, and the check ends after a few, left alone.
	r = breakRig(t, cues, two, true, 61)
	r.av.onCall = func(k int) error {
		if k > n {
			return statusError{413, "whisper: answered 413"}
		}
		return nil
	}
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "no new place to listen") {
		t.Errorf("refused probes: %v\n%s", err, r.log)
	}
	if log := r.log.String(); !strings.Contains(log, "not heard: whisper: answered 413") || strings.Contains(log, "heard 0 lines") || r.av.calls != n+endMaxWindows+endMoreWindows+2 {
		t.Errorf("refused probes: %d uploads, log %s", r.av.calls, log)
	}
	r.noSync(t)

	// The same goes for a gap in the audio track where the change is: no
	// audio there is no silence between two lines, so no break is placed.
	r = breakRig(t, cues, two, true, 61)
	r.k.open = func(string) (video, io.Closer, error) { return onlyWindows{r.av, starts}, io.NopCloser(nil), nil }
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "no new place to listen") {
		t.Errorf("no audio at the probes: %v\n%s", err, r.log)
	}
	if log := r.log.String(); !strings.Contains(log, "not heard: no audio at") || r.av.calls != n {
		t.Errorf("no audio at the probes: %d uploads, log %s", r.av.calls, log)
	}
	r.noSync(t)
}

// An episode of 22 minutes, heard without holes, so with no probes, with two
// ad gaps of 30 s: the part between them lies in one usual window, which
// hears its twenty lines at a third shift.
func TestCheckMiddlePartInOneWindow(t *testing.T) {
	const dur, a, b = 22 * 60_000, 545_000, 625_000
	cues := film(5, dur-60_000)
	av := cutAV(cues, func(ms int64) (float64, bool) {
		switch {
		case ms < a:
			return float64(ms), true
		case ms < b:
			return float64(ms) + 30_000, true
		}
		return float64(ms) + 60_000, true
	}, true, 5)
	av.dur = dur
	r := newRig(t, av, cues)
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "lines at a third shift") {
		t.Errorf("%v\n%s", err, r.log)
	}
	r.noSync(t)
}

// Lines at neither shift are a third part only when they agree on a shift
// of their own, clearly apart from both.
func TestThirdShift(t *testing.T) {
	for _, c := range []struct {
		ds   []float64
		want int
	}{
		{[]float64{22000, 22100, 21900}, 3},            // a part 20 s off
		{[]float64{22000, 22100}, 0},                   // two are noise
		{[]float64{2800, 3100, 900, 6900, 7400}, 0},    // rough timings around 2000 and 6500
		{[]float64{22000, 26000, 30000, -9000}, 0},     // scattered
		{[]float64{3100, 3150, 3200}, 0},               // within 1.2 s of a: rough, not a part
		{[]float64{3300, 3350, 3400}, 3},               // 1.35 s from a, together: a part
		{[]float64{-40000, -40100, -39900, -40050}, 4}, // far on the other side
	} {
		var xs []anchor
		for i, d := range c.ds {
			xs = append(xs, anchor{d: d, first: i})
		}
		if n, _ := thirdShift(xs, 2000, 6500); n != c.want {
			t.Errorf("%v: %d, want %d", c.ds, n, c.want)
		}
	}
	// One line matched by three segments is one line.
	same := []anchor{{d: 22000, first: 9}, {d: 22050, first: 9}, {d: 21950, first: 9}, {d: 22010, first: 10}}
	if n, _ := thirdShift(same, 2000, 6500); n != 0 {
		t.Errorf("two lines, one matched three times: %d", n)
	}
}

// The request: one offset is sent as before, with no breaks key.
func TestSyncFixBody(t *testing.T) {
	b, _ := json.Marshal(SyncFix{OffsetMS: 2000})
	if string(b) != `{"offset_ms":2000}` {
		t.Errorf("one offset: %s", b)
	}
	b, _ = json.Marshal(SyncFix{OffsetMS: 2000, Breaks: []SyncBreak{{FromMS: 2_100_000, OffsetMS: 6500}}})
	if string(b) != `{"offset_ms":2000,"breaks":[{"from_ms":2100000,"offset_ms":6500}]}` {
		t.Errorf("breaks: %s", b)
	}
}

// dropsFor gives what HolyArrs's TestBreaksShrinkingShiftDropsAndTrims says:
// a 5 s recap the video cut, +1 s before and -4 s from 0:25.
func TestDropsForMatchesHolyArrs(t *testing.T) {
	sec := func(a, b float64) Cue { return Cue{StartMs: int64(a * 1000), EndMs: int64(b * 1000)} }
	cues := []Cue{sec(10, 12), sec(18, 21), sec(21.5, 23), sec(23.5, 24.9), sec(25, 27), sec(30, 31)}
	gone, cut := dropsFor(cues, []SyncBreak{{0, 1000}, {25000, -4000}}, nil)
	if fmt.Sprint(gone) != "[false false true true false false]" || fmt.Sprint(cut) != "[false true false false false false]" {
		t.Errorf("gone %v, cut %v", gone, cut)
	}
	// A growing shift leaves everything.
	gone, cut = dropsFor(cues, []SyncBreak{{0, 0}, {20000, 30000}}, nil)
	if fmt.Sprint(gone, cut) != fmt.Sprint(make([]bool, 6), make([]bool, 6)) {
		t.Errorf("growing: gone %v, cut %v", gone, cut)
	}
}

// The widest gap wins, unless a break there would leave out a heard line.
func TestCutBetween(t *testing.T) {
	sec := func(a, b float64) Cue { return Cue{StartMs: int64(a * 1000), EndMs: int64(b * 1000)} }
	cues := []Cue{sec(0, 2), sec(3, 5), sec(12, 14), sec(15, 17), sec(18, 19), sec(26, 28)}
	if from, ok := cutBetween(cues, 1, 5, 0, 4000, nil, nil); !ok || from != 12000 {
		t.Errorf("growing: %d %v", from, ok)
	}
	// Shrinking by 9 s: at 0:12 the heard line at 0:03 would land after
	// 0:12-9 s and be left out, so the break goes at 0:26.
	if from, ok := cutBetween(cues, 1, 5, 0, -9000, map[int]bool{1: true}, nil); !ok || from != 26000 {
		t.Errorf("shrinking: %d %v", from, ok)
	}
	if _, ok := cutBetween(cues, 1, 2, 0, -9000, map[int]bool{1: true}, nil); ok {
		t.Error("no place that keeps the heard line")
	}

	// A gap that takes the whole shrink (an ad break) is where the break
	// goes, and no line is left out, though later places keep every heard
	// line too.
	ad := []Cue{sec(0, 2), sec(3, 5), sec(200, 202), sec(203, 205), sec(206, 208)}
	if from, ok := cutBetween(ad, 1, 4, 0, -150000, nil, nil); !ok || from != 200000 {
		t.Errorf("silent gap: %d %v", from, ok)
	}
	// A gap that only takes the shrink by cutting the line before it short
	// is not a silent gap: the latest place keeping the heard line wins.
	trim := []Cue{sec(0, 2), sec(3, 100), sec(200, 202), sec(203, 205), sec(206, 208)}
	if from, ok := cutBetween(trim, 0, 4, 0, -150000, nil, nil); !ok || from == 200000 {
		t.Errorf("gap that trims: %d %v", from, ok)
	}

	// Sound notes just before the break go with the part after.
	cues = []Cue{sec(0, 2), sec(3, 5), sec(12, 14), sec(15, 17), sec(18, 19), sec(26, 28)}
	cues[2].Text, cues[3].Text, cues[4].Text = "(CHUCKLES)", "<i>[sighs]</i>", "So, who put the lamp out?"
	if from, ok := cutBetween(cues, 0, 4, 0, -9000, nil, nil); !ok || from != 12000 {
		t.Errorf("shrinking over sound notes: %d %v", from, ok)
	}
	// ...but not when the heard line at 0:03 would then be left out: at
	// 0:12 it would, at 0:15 it wouldn't.
	if from, ok := cutBetween(cues, 1, 4, 0, -9000, map[int]bool{1: true}, nil); !ok || from != 15000 {
		t.Errorf("shrinking, keeping a heard line: %d %v", from, ok)
	}
	// Growing: the widest gap is before 0:12; the note at 0:03 goes after it too.
	cues[1].Text = "(DOOR SLAMS)"
	if from, ok := cutBetween(cues, 0, 4, 0, 4000, nil, nil); !ok || from != 3000 {
		t.Errorf("growing over a sound note: %d %v", from, ok)
	}
	// Never past the last line heard at the earlier shift.
	if from, ok := cutBetween(cues, 1, 4, 0, 4000, nil, nil); !ok || from != 12000 {
		t.Errorf("growing, after a heard line: %d %v", from, ok)
	}
}

func TestSoundOnly(t *testing.T) {
	for text, want := range map[string]bool{
		"(CHUCKLES)": true, "[door slams]": true, "♪": true, "♪ ♪": true, "- (GASPS)\n- [SIGHS]": true,
		"<i>(sighs)</i>": true, "TOM: (sighs)": true, "♫": true, "♫ ♪": true,
		"♪ la la la ♪": false, "Hello. (sighs)": false, "Lamps for who?": false, "": false, "<i></i>": false,
	} {
		if got := soundOnly(text); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

// scaledCut is grown's cut at a frame-rate change: line ms is said at
// k*ms + base, and growMs later from line m on.
func scaledCut(seed uint64, m int, k, base, growMs float64) ([]Cue, func(int64) (float64, bool)) {
	cues := film(seed, filmMs)
	sceneGap(cues, m, 3000)
	cut := cues[m].StartMs
	return cues, func(ms int64) (float64, bool) {
		v := k*float64(ms) + base
		if ms >= cut {
			v += growMs
		}
		return v, true
	}
}

// A subtitle made for a 25 fps copy of another cut: breaks and the
// frame-rate change are found together and sent together.
func TestFitBreaksWithFPS(t *testing.T) {
	for _, words := range []bool{true} {
		cues, place := scaledCut(71, 600, 25.0/24, 2000, 4500)
		r := fitSubtitle(cues, "en", windowsOf(cutAV(cues, place, words, 71)))
		if !r.Sync || len(r.Segments) != 2 || r.FromFPS != 25 || r.ToFPS != 24 {
			t.Fatalf("words %v: %s", words, r)
		}
		tol := int64(150)
		if words {
			tol = 40
		}
		if abs64(r.Segments[0].OffsetMs-2000) > tol || abs64(r.Segments[1].OffsetMs-6500) > tol {
			t.Errorf("words %v: %s", words, r)
		}
	}
}

// Breaks with a frame rate change: 25 to 23.976 and 25 to 24 are 0.1% apart
// and both put every window of an episode in a part, so the one heard
// closest must win, not the one tried first.
func TestFitBreaksWithNearFPS(t *testing.T) {
	const dur = 22 * 60_000
	for _, c := range []struct{ from, to float64 }{{25, 24}, {24, 25}} {
		k := c.from / c.to
		cues := film(5, int64((dur-62_000)/k))
		cut := cues[len(cues)/2].StartMs
		place := func(ms int64) (float64, bool) {
			if ms >= cut {
				return k*float64(ms) + 61_500, true
			}
			return k*float64(ms) + 1500, true
		}
		av := cutAV(cues, place, true, 5)
		var wins []WindowText
		for _, st := range media.WindowStarts(dur) {
			wins = append(wins, WindowText{BaseMs: st, Tr: av.hearAt(st)})
		}
		r := fitSubtitle(cues, "en", wins)
		if len(r.Segments) != 2 || r.FromFPS != c.from || r.ToFPS != c.to {
			t.Errorf("%g to %g: %s", c.from, c.to, r)
		}
	}
}

func TestCheckBreakWithFPS(t *testing.T) {
	cues, place := scaledCut(73, 600, 25.0/24, 2000, 4500)
	r := breakRig(t, cues, place, true, 73)
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	f := r.syncBody(t)
	if f.FromFPS != 25 || f.ToFPS != 24 || len(f.Breaks) != 1 || f.Breaks[0].FromMS != cues[600].StartMs ||
		abs64(f.OffsetMS-2000) > 40 || abs64(f.Breaks[0].OffsetMS-6500) > 40 {
		t.Fatalf("sent %s, want 25 to 24 fps and a break at %d\n%s", f, cues[600].StartMs, r.log)
	}
	// HolyArrs's own arithmetic: every line lands within 40 ms of where
	// it is said.
	plan := append([]SyncBreak{{0, f.OffsetMS}}, f.Breaks...)
	sc := FitResult{FromFPS: f.FromFPS, ToFPS: f.ToFPS}.scale
	for i, c := range cues {
		want, _ := place(c.StartMs)
		if got := sc(c.StartMs) + plan[segmentAt(plan, c.StartMs)].OffsetMS; math.Abs(float64(got)-want) > 40 {
			t.Fatalf("line %d lands at %d, said at %.0f", i, got, want)
		}
	}
}

// Small even steps across three or more parts are one steady drift.
func TestSteadyDrift(t *testing.T) {
	at := make([]int64, 12)
	for i := range at {
		at[i] = int64(i) * 240_000
	}
	stairs := anchorsAt(0, 400, 800, 1200, 1600, 2000, 2400, 2800, 3200, 3600, 4000, 4400)
	segs := []fitSegment{{wins: []int{0, 1, 2, 3}}, {wins: []int{4, 5, 6, 7}}, {wins: []int{8, 9, 10, 11}}}
	if perMin, ok := steadyDrift(segs, stairs, at); !ok || perMin != 100 {
		t.Errorf("400 ms a window: %d %v", perMin, ok)
	}
	// Real breaks jump far more than a line can take up.
	steps := anchorsAt(0, 0, 0, 0, 4500, 4500, 4500, 4500, -500, -500, -500, -500)
	if _, ok := steadyDrift(segs, steps, at); ok {
		t.Error("three real parts read as a drift")
	}
	// Two parts are never a drift: a single step is a break.
	if _, ok := steadyDrift(segs[:2], stairs, at); ok {
		t.Error("two parts read as a drift")
	}
}

// adCut is a subtitle timed for a broadcast with ad breaks: from the first
// line at or after each of minutes, every line is later by that ad's length.
// The video has no ads. It gives the subtitle, where each line is said, and
// the first line after each ad.
func adCut(seed uint64, minutes []int64, adMs []int64) ([]Cue, func(int64) (float64, bool), []int) {
	cues := film(seed, filmMs)
	var at []int
	for i, m := range minutes {
		for c := range cues {
			if cues[c].StartMs >= m*60_000 {
				sceneGap(cues, c, adMs[i])
				at = append(at, c)
				break
			}
		}
	}
	return cues, func(ms int64) (float64, bool) {
		v := float64(ms)
		for i, c := range at {
			if ms >= cues[c].StartMs {
				v -= float64(adMs[i])
			}
		}
		return v, true
	}, at
}

// Three ad gaps, two of the parts between them about 13 minutes long: the
// usual 12 windows give those one or two windows each, and the extra
// windows where they disagree make them parts.
func TestCheckAdGaps(t *testing.T) {
	ads := []int64{150_000, 120_000, 180_000}
	cues, place, at := adCut(79, []int64{25, 38, 51}, ads)
	segs := segmentize(anchorsFor(candidates(cues), windowsOf(cutAV(cues, place, true, 79)), trues(12), 1, true), 12, fitMinShiftWordsMs)
	if len(segs) >= 4 {
		t.Fatalf("the usual windows already find all 4 parts (%v); the test needs parts too short for them", offsetsOf(segs))
	}
	r := breakRig(t, cues, place, true, 79)
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	f := r.syncBody(t)
	want := []int64{-150_000, -270_000, -450_000}
	if f.OffsetMS != 0 || len(f.Breaks) != 3 {
		t.Fatalf("sent %s, want 3 breaks\n%s", f, r.log)
	}
	for i, b := range f.Breaks {
		if b.FromMS != cues[at[i]].StartMs || abs64(b.OffsetMS-want[i]) > 40 {
			t.Errorf("break %d: %+v, want from %d at %d", i+1, b, cues[at[i]].StartMs, want[i])
		}
	}
	if gone, _ := dropsFor(cues, append([]SyncBreak{{0, f.OffsetMS}}, f.Breaks...), nil); slices.Contains(gone, true) {
		t.Error("a line is left out, though the gaps hold none")
	}
	if n := r.av.calls; n <= 12 || n > 12+refineMaxWindows+3*breakMaxProbes {
		t.Errorf("%d uploads", n)
	}
}

// Extra windows that come back without word timings are lost: what they
// heard can't be placed among the rest, so the check is tried again later.
func TestCheckAdGapsPhraseExtras(t *testing.T) {
	cues, place, _ := adCut(79, []int64{25, 38, 51}, []int64{150_000, 120_000, 180_000})
	r := breakRig(t, cues, place, true, 79)
	usual := map[int64]bool{}
	for _, st := range media.WindowStarts(filmMs) {
		usual[st] = true
	}
	hear := r.av.hearAt
	r.av.hearAt = func(st int64) Transcript {
		tr := hear(st)
		if !usual[st] {
			tr.Words = false
			for i := range tr.Segments {
				tr.Segments[i].Words = nil
			}
		}
		return tr
	}
	if err := r.run(); !errors.Is(err, errCutOff) || !strings.Contains(err.Error(), "came back without word timings") {
		t.Fatalf("%v\n%s", err, r.log)
	}
	r.noSync(t)
}

func trues(n int) []bool {
	b := make([]bool, n)
	for i := range b {
		b[i] = true
	}
	return b
}

// Windows that all agree get no extra windows; two neighbouring runs that
// disagree, one short, get one in the widest free stretch between them.
func TestRefineStarts(t *testing.T) {
	wins := make([]WindowText, 12)
	for i, st := range media.WindowStarts(filmMs) {
		wins[i].BaseMs = st
	}
	dur := int64(media.WindowMs)
	if s, _ := refineStarts(wins, anchorsAt(2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000, 2000), dur); len(s) != 0 {
		t.Errorf("agreeing: %v", s)
	}
	// Six and six: both parts long enough, the probes find the break.
	if s, _ := refineStarts(wins, anchorsAt(0, 0, 0, 0, 0, 0, 5000, 5000, 5000, 5000, 5000, 5000), dur); len(s) != 0 {
		t.Errorf("two long parts: %v", s)
	}
	// A short run of two between: one window on each side of it.
	s, why := refineStarts(wins, anchorsAt(0, 0, 0, 0, 0, -3000, -3000, 5000, 5000, 5000, 5000, 5000), dur)
	if len(s) != 2 || s[0] != (wins[4].BaseMs+dur+wins[5].BaseMs)/2-dur/2 || !strings.Contains(why[0], "windows 5 and 6 heard +0 ms and -3000 ms") {
		t.Errorf("short run: %v %v", s, why)
	}
	// No room: windows 90 s apart.
	tight := []WindowText{{BaseMs: 0}, {BaseMs: dur}, {BaseMs: 2 * dur}, {BaseMs: 3 * dur}}
	if s, _ := refineStarts(tight, anchorsAt(0, 0, 4000, 4000), dur); len(s) != 0 {
		t.Errorf("no room: %v", s)
	}
}

// A break in a stretch with no speech at all, such as a song: Whisper
// answers the probes there with nothing and no sure language. The silence
// counts as heard, so the break is placed rather than left alone for having
// no new place to listen.
// Noise Whisper writes down but can't place in a language (music, a battle)
// is heard the same way.
func TestCheckBreakSilentStretch(t *testing.T) {
	for _, noise := range []bool{false, true} {
		cues, two := grown(83, 700, 2000, 4500)
		q0, q1 := cues[680].StartMs, cues[720].StartMs
		if !noise {
			sung(cues[680:720])
		}
		place := func(ms int64) (float64, bool) {
			if ms >= q0 && ms < q1 {
				return 0, false
			}
			return two(ms)
		}
		r := breakRig(t, cues, place, true, 83)
		hear := r.av.hearAt
		r.av.hearAt = func(st int64) Transcript {
			tr := hear(st)
			if len(tr.Segments) == 0 {
				tr.Language, tr.Probability = "nn", 0.2
				if noise {
					tr = din(st)
				}
			}
			return tr
		}
		if err := r.run(); err != nil {
			t.Fatalf("noise %v: %v\n%s", noise, err, r.log)
		}
		f := r.syncBody(t)
		if len(f.Breaks) != 1 || abs64(f.OffsetMS-2000) > 40 || abs64(f.Breaks[0].OffsetMS-6500) > 40 {
			t.Fatalf("noise %v: sent %s\n%s", noise, f, r.log)
		}
		want := "heard no speech"
		if noise {
			want = "heard no speech in a language Whisper is sure of (nn 0.20)"
		}
		if !strings.Contains(r.log.String(), want) {
			t.Errorf("noise %v: log %s", noise, r.log)
		}
		// The break falls among the unsaid lines, at the widest gap there
		// (the 3 s scene gap before line 700).
		if f.Breaks[0].FromMS != cues[700].StartMs {
			t.Errorf("noise %v: break at %d, want %d", noise, f.Breaks[0].FromMS, cues[700].StartMs)
		}
	}
}

// A loud scene around the break: Whisper makes out its lines, but is only 75%
// sure of the language, as the track has no language tag. The lines count all
// the same, so the break goes where it goes when Whisper is sure.
func TestCheckBreakUnsureOfTheLanguage(t *testing.T) {
	for _, c := range []struct {
		name     string
		cut      int64 // where the shift changes
		from, to int64 // the windows starting between are unsure
	}{
		{"every probe between two usual windows", 2_900_000, 2_500_000, 2_941_000},
		{"two usual windows and every probe near them", 3_450_000, 2_900_000, 3_500_000},
	} {
		for seed := uint64(54); seed < 56; seed++ {
			run := func(prob float64) SyncFix {
				cues := film(seed, filmMs)
				av := cutAV(cues, func(ms int64) (float64, bool) {
					if ms >= c.cut {
						ms += 8000
					}
					return float64(ms), ms < filmMs
				}, true, seed)
				av.tracks[0].Language = ""
				hear := av.hearAt
				av.hearAt = func(st int64) Transcript {
					tr := hear(st)
					if st > c.from && st < c.to {
						tr.Probability = prob
					}
					return tr
				}
				r := newRig(t, av, cues)
				if err := r.run(); err != nil {
					t.Fatalf("%s, seed %d, %.0f%% sure: %v\n%s", c.name, seed, 100*prob, err, r.log)
				}
				return r.syncBody(t)
			}
			sure, unsure := run(0.98), run(0.75)
			if len(sure.Breaks) != 1 || len(unsure.Breaks) != 1 || unsure.Breaks[0].FromMS != sure.Breaks[0].FromMS ||
				abs64(unsure.OffsetMS-sure.OffsetMS) > 40 || abs64(unsure.Breaks[0].OffsetMS-sure.Breaks[0].OffsetMS) > 40 {
				t.Errorf("%s, seed %d: sent %s, and %s when sure", c.name, seed, unsure, sure)
			}
		}
	}
}

// The same scene, answered without word timings: its lines can't be placed,
// which is not the same as nothing said there. Where only a usual window
// lacks them, probes hear the place again; where the probes do too, no break
// goes in and the check is tried again later.
func TestCheckBreakUnsureWithoutWords(t *testing.T) {
	in := media.WindowStarts(filmMs)[6]
	for _, c := range []struct {
		name     string
		cut      int64
		from, to int64 // the windows starting between lack them
		again    bool  // tried again later
	}{
		{"the probes", 2_900_000, 2_500_000, 2_941_000, true},
		{"the usual window it is in", in + 45_000, in - 1, in + 1, false},
	} {
		for seed := uint64(54); seed < 57; seed++ {
			run := func(bad bool) (*checkRig, error) {
				cues := film(seed, filmMs)
				av := cutAV(cues, func(ms int64) (float64, bool) {
					if ms >= c.cut {
						ms += 8000
					}
					return float64(ms), ms < filmMs
				}, true, seed)
				av.tracks[0].Language = ""
				hear := av.hearAt
				av.hearAt = func(st int64) Transcript {
					tr := hear(st)
					if bad && st > c.from && st < c.to {
						tr = noWords(tr)
						tr.Probability = 0.75
					}
					return tr
				}
				r := newRig(t, av, cues)
				return r, r.run()
			}
			r, err := run(true)
			if c.again {
				if !errors.Is(err, errCutOff) || errors.Is(err, errRule) || !strings.Contains(err.Error(), "came back without word timings") {
					t.Errorf("%s, seed %d: %v, sent %d\n%s", c.name, seed, err, len(r.ft.syncs), r.log)
				}
				continue
			}
			whole, werr := run(false)
			if err != nil || werr != nil {
				t.Fatalf("%s, seed %d: %v, %v\n%s", c.name, seed, err, werr, r.log)
			}
			if got, want := r.syncBody(t), whole.syncBody(t); len(got.Breaks) != 1 || len(want.Breaks) != 1 || got.Breaks[0].FromMS != want.Breaks[0].FromMS {
				t.Errorf("%s, seed %d: sent %s, and %s with words\n%s", c.name, seed, got, want, r.log)
			}
		}
	}
}

// din is a piece of noise that Whisper writes down but can't place in a
// language.
func din(int64) Transcript {
	return Transcript{Language: "nn", Probability: 0.2, Segments: []Segment{{Start: 3, End: 9, Text: "clang roar clang clang"}}}
}

// sung makes the lines a song.
func sung(cues []Cue) {
	for i := range cues {
		cues[i].Text = "♪ " + cues[i].Text + " ♪"
	}
}

// Eight minutes of the subtitle's lines, and the server says nobody spoke
// there: it missed them, so nothing tells where among them the shift changes,
// and nothing is sent. Notes, a song, a few lines or noise there are normal,
// and one shift for the whole film needs no such place.
func TestCheckBreakLinesInSilence(t *testing.T) {
	notes := func(cues []Cue) {
		for i := range cues {
			cues[i].Text = "(DOOR SLAMS)"
		}
	}
	for _, c := range []struct {
		name    string
		lines   func([]Cue) // what is done to the lines there
		every   int         // only one in so many of them is there
		noise   int64       // from here on noise is heard, not silence
		grow    float64     // how far the shift changes among them
		refused bool
	}{
		{"speech", nil, 1, filmMs, 4500, true},
		{"speech, noise in most pieces", nil, 1, 2_700_000, 4500, true},
		{"speech, noise in every piece", nil, 1, 0, 4500, false},
		{"notes", notes, 1, filmMs, 4500, false},
		{"a song", sung, 1, filmMs, 4500, false},
		{"four lines", nil, 30, filmMs, 4500, false},
		{"speech, one shift", nil, 1, filmMs, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			all, two := grown(89, 700, 2000, c.grow)
			q0, q1 := all[640].StartMs, all[760].StartMs
			if c.lines != nil {
				c.lines(all[640:760])
			}
			var cues []Cue
			for i, cu := range all {
				if i < 640 || i >= 760 || (i-640)%c.every == 0 {
					cues = append(cues, cu)
				}
			}
			r := breakRig(t, cues, func(ms int64) (float64, bool) {
				if ms >= q0 && ms < q1 {
					return 0, false
				}
				return two(ms)
			}, true, 89)
			hear := r.av.hearAt
			r.av.hearAt = func(at int64) Transcript {
				if tr := hear(at); len(tr.Segments) > 0 || at < c.noise {
					return tr
				}
				return din(at)
			}
			err := r.run()
			if c.refused {
				if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "break 1: nobody was heard saying ") {
					t.Errorf("%v\n%s", err, r.log)
				}
				r.noSync(t)
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, r.log)
			}
			f := r.syncBody(t)
			if (len(f.Breaks) == 1) != (c.grow > 0) {
				t.Errorf("sent %s", f)
			}
			for _, cu := range cues {
				want := int64(2000)
				if cu.StartMs >= q1 {
					want += int64(c.grow)
				}
				if in := cu.StartMs >= q0 && cu.StartMs < q1; !in && abs64(fixedAt(f, cu.StartMs)-cu.StartMs-want) > 150 {
					t.Fatalf("sent %s: the line at %s isn't moved by %d ms\n%s", f, srtStamp(cu.StartMs), want, r.log)
				}
			}
		})
	}
}

// Which lines count: with words, not sung, and whole in a silent window at
// both shifts, 0 and +3 s here.
func TestUnsaid(t *testing.T) {
	quiet := []WindowText{{BaseMs: 100_000}, {BaseMs: 190_000, cutMs: 45_000}}
	for _, c := range []struct {
		name     string
		from, to int64
		text     string
		want     int
	}{
		{"in it", 100_000, 102_000, "home again", 1},
		{"starts before it", 99_900, 102_000, "home again", 0},
		{"ends after it at one shift", 185_000, 187_500, "home again", 0},
		{"in one at the first shift and in the next at the other", 187_000, 189_000, "home again", 1},
		{"up to where it was heard", 229_000, 232_000, "home again", 1},
		{"past where it was heard", 229_000, 232_100, "home again", 0},
		{"a note", 100_000, 102_000, "(SIGHS)", 0},
		{"sung", 100_000, 102_000, "♪ home again ♪", 0},
	} {
		if n := (FitResult{}).unsaid([]Cue{{StartMs: c.from, EndMs: c.to, Text: c.text}}, quiet, 0, 3000, media.WindowMs); n != c.want {
			t.Errorf("%s: %d, want %d", c.name, n, c.want)
		}
	}
	// With a frame-rate change, where a line is counts after it.
	line := []Cue{{StartMs: 97_000, EndMs: 98_000, Text: "home again"}}
	if n := (FitResult{FromFPS: 25, ToFPS: 24}).unsaid(line, quiet, 0, 3000, media.WindowMs); n != 1 {
		t.Errorf("25 to 24 fps: %d, want 1", n)
	}
	if n := (FitResult{}).unsaid(line, quiet, 0, 3000, media.WindowMs); n != 0 {
		t.Errorf("no change: %d, want 0", n)
	}
}

func TestSilent(t *testing.T) {
	if !silent(WindowText{}) || silent(WindowText{Err: errASRLost}) || silent(WindowText{Tr: Transcript{Segments: []Segment{{Text: "hi"}}}}) {
		t.Error("silent")
	}
	seg := []Segment{{Text: "clang roar"}}
	for _, c := range []struct {
		w    WindowText
		want bool
	}{
		{WindowText{}, true},
		{WindowText{Tr: Transcript{Language: "nn", Probability: 0.3, Segments: seg}}, true},
		{WindowText{Tr: Transcript{Language: "en", Probability: fitLangProbMin - 0.01, Segments: seg}}, true},
		{WindowText{Tr: Transcript{Language: "fr", Probability: 0.95, Segments: seg}}, false}, // sure: another language
		{WindowText{Tr: Transcript{Language: "en", Probability: 0.95, Segments: seg}}, false}, // sure: heardIn's
		{WindowText{Err: errASRLost}, false},
	} {
		if got := noSureSpeech(c.w); got != c.want {
			t.Errorf("%+v: %v", c.w.Tr, got)
		}
	}
}

// A bracket longer than one window, where nobody speaks: the probes
// cover it between them, and that is enough to place the break.
func TestCheckBreakLongQuietStretch(t *testing.T) {
	cues, two := grown(89, 700, 2000, 4500)
	q0, q1 := cues[640].StartMs, cues[760].StartMs
	sung(cues[640:760])
	if q1-q0 < 5*60_000 {
		t.Fatalf("quiet stretch %d ms, want over 5 minutes", q1-q0)
	}
	place := func(ms int64) (float64, bool) {
		if ms >= q0 && ms < q1 {
			return 0, false
		}
		return two(ms)
	}
	r := breakRig(t, cues, place, true, 89)
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	f := r.syncBody(t)
	if len(f.Breaks) != 1 || f.Breaks[0].FromMS != cues[700].StartMs {
		t.Fatalf("sent %s, want the break at %d\n%s", f, cues[700].StartMs, r.log)
	}
}

// Probes that meet within a sliver (window starts are their first block's,
// a few ms off the start asked for) hear the bracket whole.
func TestCheckBreakProbesMeet(t *testing.T) {
	cues, two := grown(89, 700, 2000, 4500)
	q0, q1 := cues[640].StartMs, cues[760].StartMs
	sung(cues[640:760])
	place := func(ms int64) (float64, bool) {
		if ms >= q0 && ms < q1 {
			return 0, false
		}
		return two(ms)
	}
	r := breakRig(t, cues, place, true, 89)
	r.av.baseOff = 77 // each window's first block starts 77 ms after the start asked for
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if f := r.syncBody(t); len(f.Breaks) != 1 || f.Breaks[0].FromMS != cues[700].StartMs {
		t.Fatalf("sent %s\n%s", f, r.log)
	}
}

func TestUnconfirmedBetween(t *testing.T) {
	if breakUnconfirmedWarn != 5 {
		t.Fatal("5 lines get a line of their own")
	}
	if n := unconfirmedBetween(605, 615, map[int]bool{606: true}, map[int]bool{614: true}); n != 7 {
		t.Errorf("%d, want 7 (607 to 613)", n)
	}
	if n := unconfirmedBetween(10, 11, nil, nil); n != 0 {
		t.Errorf("neighbours: %d", n)
	}
}

// The break's log line says how many lines around it were never heard, and
// a long run of them gets a line of its own.
func TestCheckBreakLogsUnconfirmed(t *testing.T) {
	cues, two := grown(91, 700, 2000, 4500)
	q0, q1 := cues[690].StartMs, cues[700].StartMs
	place := func(ms int64) (float64, bool) {
		if ms >= q0 && ms < q1 {
			return 0, false // ten lines nobody says
		}
		return two(ms)
	}
	r := breakRig(t, cues, place, true, 91)
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	log := r.log.String()
	if !strings.Contains(log, "lines between them unconfirmed)") || !strings.Contains(log, "worth checking by eye") {
		t.Errorf("log %s", log)
	}
	r = breakRig(t, cues, two, true, 91)
	if err := r.run(); err != nil {
		t.Fatal(err)
	}
	// Every line said: at most a line Whisper didn't make out, no warning.
	if !strings.Contains(r.log.String(), "lines between them unconfirmed)") || strings.Contains(r.log.String(), "by eye") {
		t.Errorf("all said: %s", r.log)
	}
}

func TestStrayLines(t *testing.T) {
	for _, c := range []struct {
		name   string
		side   []int
		sep    float64
		strays []int
	}{
		{"clean", []int{0, 0, 0, 0, 1, 1, 1, 1}, 4500, nil},
		{"one slip", []int{0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 4500, []int{4}},
		{"one slip the other way", []int{0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 0, 1, 1, 1, 1, 1, 1, 1, 1}, 2000, []int{11}},
		{"shifts too near", []int{0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 680, nil},
		{"two in a row", []int{0, 0, 0, 0, 1, 1, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 4500, nil},
		{"at the change", []int{0, 0, 0, 0, 0, 0, 0, 1, 0, 1, 1, 1, 1, 1, 1, 1}, 4500, nil},
		{"three", []int{0, 0, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 4500, nil},
		{"too many for so few", []int{0, 0, 1, 0, 0, 1, 1, 1}, 4500, nil},
	} {
		order := make([]int, len(c.side))
		for i := range order {
			order[i] = 100 + i
		}
		// Shuffle the input (no length is a multiple of 7); strayLines
		// sorts by cue.
		perm := make([]int, len(c.side))
		for i := range perm {
			perm[i] = (i*7 + 3) % len(c.side)
		}
		side, ord := make([]int, len(perm)), make([]int, len(perm))
		for i, p := range perm {
			side[i], ord[i] = c.side[p], order[p]
		}
		got := strayLines(side, ord, c.sep)
		var at []int
		for i := range got {
			at = append(at, perm[i])
		}
		slices.Sort(at)
		if !slices.Equal(at, c.strays) {
			t.Errorf("%s: strays %v, want %v", c.name, at, c.strays)
		}
	}
	// A line two windows misheard is one slip, not two in a row.
	if got := strayLines([]int{0, 0, 0, 0, 1, 1, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1}, []int{1, 2, 3, 4, 5, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}, 4500); len(got) != 2 || !got[4] || !got[5] {
		t.Errorf("one slip heard twice: %v", got)
	}
	// Lines of one cue (two windows hearing it) are never split.
	if got := strayLines([]int{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}, []int{1, 2, 3, 4, 5, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19}, 4500); len(got) != 1 || !got[5] {
		t.Errorf("one cue heard twice: %v", got)
	}
}

// A line in the first part whose words come well after it starts (a cue
// that opens with a sound tag) is heard at the second part's shift, among
// the first part's lines: it is taken as misheard, logged, and the break
// still goes at the scene change. Two such lines in a row are a piece, and
// the subtitle is left alone.
func TestCheckBreakStrayLine(t *testing.T) {
	for _, n := range []int{1, 2} {
		cues, place := grown(47, 700, 2000, 4500)
		slip := map[int64]bool{}
		for i := range n {
			slip[cues[694+i].StartMs] = true
		}
		heard := func(ms int64) (float64, bool) {
			v, ok := place(ms)
			if slip[ms] {
				v += 4500
			}
			return v, ok
		}
		r := breakRig(t, cues, heard, true, 47)
		err := r.run()
		if n == 2 {
			if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "mixed together") {
				t.Errorf("two in a row: %v\n%s", err, r.log)
			}
			r.noSync(t)
			continue
		}
		if err != nil {
			t.Fatalf("%v\n%s", err, r.log)
		}
		f := r.syncBody(t)
		if len(f.Breaks) != 1 || f.Breaks[0].FromMS > cues[700].StartMs || f.Breaks[0].FromMS <= cues[699].StartMs {
			t.Fatalf("sent %s, want the break at %d\n%s", f, cues[700].StartMs, r.log)
		}
		if !strings.Contains(r.log.String(), "1 lines heard at the other shift among the lines at their own, taken as misheard: "+srtStamp(cues[694].StartMs)) {
			t.Errorf("log %s", r.log)
		}
	}
}

// The second part starts 0.75 s early and drifts back, so its shift is half
// a second from the first part's, and a line heard 0.4 s early near the break
// seems to be of the wrong part. In a subtitle 2.5 s off, either shift brings
// that line nearer its speech, so the fix is sent. In one off by less than the
// two shifts lie apart it may not, so that one is left alone.
func TestCheckBreakNearShifts(t *testing.T) {
	for _, base := range []float64{2500, -350} {
		cues := film(47, filmMs)
		sceneGap(cues, 700, 3000)
		cut, end := cues[700].StartMs, cues[len(cues)-1].StartMs
		said := func(ms int64) float64 {
			v := float64(ms) + base
			if ms >= cut {
				v += -750 + 600*float64(ms-cut)/float64(end-cut)
			}
			return v
		}
		heard := func(ms int64) (float64, bool) {
			if ms == cues[694].StartMs {
				return said(ms) - 400, true
			}
			return said(ms), true
		}
		r := breakRig(t, cues, heard, true, 47)
		err := r.run()
		if base == -350 {
			if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "mixed together") {
				t.Errorf("%.0f ms off: %v\n%s", base, err, r.log)
			}
			r.noSync(t)
			continue
		}
		if err != nil {
			t.Fatalf("%.0f ms off: %v\n%s", base, err, r.log)
		}
		f := r.syncBody(t)
		if len(f.Breaks) != 1 || f.Breaks[0].FromMS != cut {
			t.Fatalf("sent %s, want one break at %d\n%s", f, cut, r.log)
		}
		plan := append([]SyncBreak{{0, f.OffsetMS}}, f.Breaks...)
		for i, c := range cues {
			if off := float64(c.StartMs+plan[segmentAt(plan, c.StartMs)].OffsetMS) - said(c.StartMs); math.Abs(off) > 500 {
				t.Fatalf("line %d lands %.0f ms off; sent %s", i, off, f)
			}
		}
	}
}

// The usual windows stop at 88 minutes of this 100-minute video. A break
// after them is found by windows at the end: two of them hear the last
// part, a third backs it, and the break goes at the scene change. Where
// only one end window hears another shift, a second or more away, the
// subtitle is left alone; one 700 ms off is noise, as on a closing song;
// where they hear the last part's shift, nothing changes.
func TestCheckBreakNearEnd(t *testing.T) {
	st := media.WindowStarts(filmMs)
	for _, c := range []struct {
		name   string
		lateMs int64 // where the late break is, 0 for none
		late   float64
		breaks int
	}{{"late break", 93 * 60_000, 2000, 2}, {"one end window", 97*60_000 + 30_000, 2000, 0}, {"one end window, near", 97*60_000 + 30_000, 3800, 1}, {"none", 0, 0, 1}} {
		cues := film(71, filmMs)
		a, b := 0, len(cues)
		for i, cu := range cues {
			if a == 0 && cu.StartMs > 40*60_000 {
				a = i
			}
			if c.lateMs > 0 && b == len(cues) && cu.StartMs > c.lateMs {
				b = i
			}
		}
		sceneGap(cues, a, 3000)
		if b < len(cues) {
			sceneGap(cues, b, 3000)
		}
		place := func(ms int64) (float64, bool) {
			switch {
			case ms < cues[a].StartMs:
				return float64(ms), true
			case b == len(cues) || ms < cues[b].StartMs:
				return float64(ms) + 4500, true
			}
			return float64(ms) + c.late, true
		}
		if cues[b-1].StartMs < st[len(st)-1]+media.WindowMs && c.lateMs > 0 {
			t.Fatalf("%s: the break is inside the usual windows", c.name)
		}
		r := breakRig(t, cues, place, true, 71)
		err := r.run()
		log := r.log.String()
		if !strings.Contains(log, "windows at the end") {
			t.Errorf("%s: no end windows\n%s", c.name, log)
		}
		switch c.name {
		case "one end window":
			if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "end window at") {
				t.Errorf("%s: %v\n%s", c.name, err, log)
			}
			r.noSync(t)
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, log)
		}
		f := r.syncBody(t)
		// Each break goes in the gap before the first line of its part.
		at := []int{a, b}[:c.breaks]
		if f.OffsetMS != 0 || len(f.Breaks) != len(at) {
			t.Fatalf("%s: sent %s, want %d breaks\n%s", c.name, f, len(at), log)
		}
		for i, br := range f.Breaks {
			if br.FromMS > cues[at[i]].StartMs || br.FromMS <= cues[at[i]-1].StartMs {
				t.Errorf("%s: break %d at %d, want it before %d\n%s", c.name, i+1, br.FromMS, cues[at[i]].StartMs, log)
			}
		}
	}
}

// Whisper hears two lines as one segment that ends before the second line
// starts. Where the later shift, 3 s earlier, puts that line is still inside
// the segment, so it was taken for one said there: the subtitle was refused,
// or synced with that line moved 3 s too early. Its own words say where it
// was said.
func TestCheckBreakMergedLines(t *testing.T) {
	for name, seed := range map[string]uint64{"was refused": 9, "was moved": 2} {
		cues := film(seed, filmMs)
		sceneGap(cues, 700, 3000)
		place := func(ms int64) (float64, bool) {
			if ms >= cues[700].StartMs {
				return float64(ms) - 3000, true
			}
			return float64(ms), true
		}
		r := breakRig(t, cues, place, true, seed)
		if err := r.run(); err != nil {
			t.Errorf("%s: %v\n%s", name, err, r.log)
			continue
		}
		if f := r.syncBody(t); len(f.Breaks) != 1 || f.Breaks[0].FromMS != cues[700].StartMs {
			t.Errorf("%s: sent %s, want the break at %s\n%s", name, f, srtStamp(cues[700].StartMs), r.log)
		}
	}
}

// Lines really said out of order around a break are still refused: one is
// said at the later shift, the next at the first. Both are heard too badly
// for an anchor, so only the loose look (saidAt) finds them.
func TestCheckBreakLooseLinesOutOfOrder(t *testing.T) {
	cues := film(9, filmMs)
	sceneGap(cues, 700, 3000)
	place := func(ms int64) (float64, bool) {
		if ms >= cues[700].StartMs {
			return float64(ms) - 3000, true
		}
		return float64(ms), ms < cues[695].StartMs
	}
	r := breakRig(t, cues, place, true, 9)
	hear := r.av.hearAt
	r.av.hearAt = func(start int64) Transcript {
		tr := hear(start)
		for _, l := range []struct {
			cue int
			at  int64
		}{{696, cues[696].StartMs - 3000}, {697, cues[697].StartMs}} {
			if l.at < start || l.at >= start+media.WindowMs {
				continue
			}
			// Four of its words, and two others.
			said := append(strings.Fields(cues[l.cue].Text)[:4], "squirrel", "mumble")
			tr.Segments = append(tr.Segments, spoken(float64(l.at-start)/1000, 2, said))
		}
		return tr
	}
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "but would move by") {
		t.Errorf("%v\n%s", err, r.log)
	}
	r.noSync(t)
}

// Behind a break, the lines up to the next one surely heard are heard only
// loosely (saidAt). One of them alone at the first shift, after two at the
// later one, is taken as misheard: it is logged, and the break is sent.
// After only one, or with a second such line, nothing tells which are
// right, and the subtitle is left alone.
func TestCheckBreakLooseSlip(t *testing.T) {
	const cut, step = 700, -3000
	for _, c := range []struct {
		name string
		said map[int]int64 // by line: the shift its words are loosely heard at
		want bool
		// The lines between the last sure one and the first, without those
		// heard loosely at their own side's shift.
		unsure int
	}{
		{"one slip after two lines", map[int]int64{701: step, 702: step, 703: 0}, true, 11},
		{"one slip among four lines", map[int]int64{701: step, 702: step, 703: 0, 704: step, 705: step}, true, 9},
		{"a slip before the break", map[int]int64{695: step, 696: 0, 697: 0, 701: step}, true, 10},
		{"one slip after one line", map[int]int64{702: step, 703: 0}, false, 0},
		{"two slips", map[int]int64{701: step, 702: step, 703: 0, 704: step, 705: 0}, false, 0},
		{"two in a row", map[int]int64{701: step, 702: step, 703: 0, 704: 0}, false, 0},
	} {
		cues := film(9, filmMs)
		sceneGap(cues, cut, -step)
		place := func(ms int64) (float64, bool) {
			if ms >= cues[cut].StartMs {
				return float64(ms) + step, ms >= cues[cut+7].StartMs
			}
			return float64(ms), ms < cues[cut-6].StartMs
		}
		r := breakRig(t, cues, place, true, 9)
		hear := r.av.hearAt
		r.av.hearAt = func(start int64) Transcript {
			tr := hear(start)
			for i := cut - 6; i < cut+7; i++ {
				by, ok := c.said[i]
				at := cues[i].StartMs + by
				if !ok || at < start || at >= start+media.WindowMs {
					continue
				}
				// Half of its words, and one or two others: too few to match
				// surely.
				line := strings.Fields(cues[i].Text)
				said := append(line[:(len(line)+1)/2:(len(line)+1)/2], "squirrel", "mumble")
				if len(line) == 4 {
					said = said[:3]
				}
				tr.Segments = append(tr.Segments, spoken(float64(at-start)/1000, 2, said))
			}
			return tr
		}
		err := r.run()
		if !c.want {
			if !errors.Is(err, errRule) || strings.Contains(r.log.String(), "heard loosely") {
				t.Errorf("%s: %v\n%s", c.name, err, r.log)
			}
			r.noSync(t)
			continue
		}
		if err != nil {
			t.Errorf("%s: %v\n%s", c.name, err, r.log)
			continue
		}
		slip := 703
		if _, ok := c.said[695]; ok {
			slip = 695
		}
		f := r.syncBody(t)
		if len(f.Breaks) != 1 || f.Breaks[0].FromMS != cues[cut].StartMs || math.Abs(float64(f.Breaks[0].OffsetMS-step)) > 100 {
			t.Errorf("%s: sent %s, want the break at %s\n%s", c.name, f, srtStamp(cues[cut].StartMs), r.log)
		}
		if !strings.Contains(r.log.String(), "the line at "+srtStamp(cues[slip].StartMs)+", heard loosely") {
			t.Errorf("%s: the line isn't named\n%s", c.name, r.log)
		}
		// It counts as unconfirmed, with the lines nobody heard.
		if m := regexp.MustCompile(`first at (\S+); (\d+) lines between them unconfirmed`).FindStringSubmatch(r.log.String()); m == nil {
			t.Errorf("%s: no count\n%s", c.name, r.log)
		} else if n, _ := strconv.Atoi(m[2]); n != c.unsure {
			t.Errorf("%s: %d lines unconfirmed, want %d\n%s", c.name, n, c.unsure, r.log)
		}
	}
}

func TestLooseSlip(t *testing.T) {
	// Lines 0-9 are surely heard at the first shift, 20-29 at the second.
	var side, order []int
	for i := range 10 {
		side, order = append(side, 0, 1), append(order, i, 20+i)
	}
	for _, c := range []struct {
		name  string
		sure  int
		sep   float64
		loose map[int]int
		want  int
	}{
		{"nothing loose", 20, 3000, nil, -1},
		{"all in order", 20, 3000, map[int]int{11: 0, 12: 0, 15: 1}, -1},
		{"after two", 20, 3000, map[int]int{12: 1, 13: 1, 16: 0}, 16},
		{"before two", 20, 3000, map[int]int{12: 1, 13: 0, 16: 0}, 12},
		{"one against one", 20, 3000, map[int]int{13: 1, 16: 0}, -1},
		{"two", 20, 3000, map[int]int{12: 1, 13: 1, 14: 0, 15: 1, 16: 0}, -1},
		{"two in a row", 20, 3000, map[int]int{12: 1, 13: 1, 14: 1, 15: 0, 16: 0}, -1},
		{"few lines heard", 6, 3000, map[int]int{12: 1, 13: 1, 16: 0}, -1},
		{"shifts too near", 20, fitTolMs - 1, map[int]int{12: 1, 13: 1, 16: 0}, -1},
	} {
		loose := slices.Repeat([]int{-1}, 20)
		for l, i := range c.loose {
			loose[l] = i
		}
		if got := looseSlip(side[:c.sure], order[:c.sure], loose, c.sep); got != c.want {
			t.Errorf("%s: line %d, want %d", c.name, got, c.want)
		}
	}
}

// spoken is a segment at start, long seconds long, with its words 300 ms
// apart.
func spoken(start, long float64, said []string) Segment {
	s := Segment{Start: start, End: start + long, Text: strings.Join(said, " ")}
	for j, w := range said {
		at := start + 0.3*float64(j)
		s.Words = append(s.Words, Word{Start: at, End: at + 0.25, Word: " " + w})
	}
	return s
}

// saidAt with a at 0 and b 3 s earlier, for a line that starts at 13 s:
// said at a its words come from 13 s, at b from 10 s.
func TestSaidAt(t *testing.T) {
	const line = "money story fact right study book"
	two := func(from, to float64, first string, at float64, second string) Segment {
		s := spoken(from, to-from, strings.Fields(first))
		n := spoken(at, 0, strings.Fields(second))
		s.Text += " " + n.Text
		s.Words = append(s.Words, n.Words...)
		return s
	}
	noWords := func(s Segment) Segment {
		s.Words = nil
		return s
	}
	const other = "leader child body office"
	for _, c := range []struct {
		name string
		b    float64
		segs []Segment
		want int
	}{
		{"heard at the first shift", -3000, []Segment{spoken(13, 2, strings.Fields(line))}, 0},
		{"heard at the later shift", -3000, []Segment{spoken(10, 2, strings.Fields(line))}, 1},
		{"second in a segment that ends before it", -3000, []Segment{two(10, 12, other, 13, line)}, 0},
		{"second in a segment that holds both places", -3000, []Segment{two(9.5, 15, other, 13, line)}, 0},
		// Said at the later shift, it stays so: a refusal that was right.
		{"second in a segment, said at the later shift", -3000, []Segment{two(7, 14, other, 10, line)}, 1},
		{"the same, in a segment that ends before it", -3000, []Segment{two(7, 9, other, 10, line)}, 1},
		// The words don't tell: the segment decides, as before.
		{"no word times", -3000, []Segment{noWords(two(10, 12, other, 13, line))}, 1},
		{"its beginning misheard", -3000, []Segment{two(10, 12, "leader child", 13, "squirrel mumble fact right study book")}, 1},
		{"heard 1.2 s after the first shift's place", -3000, []Segment{spoken(14.2, 2, strings.Fields(line))}, 0},
		{"two lines that begin the same way", -3000, []Segment{two(9.5, 15, "money story body office", 13, "money story mumble right study book")}, -1},
		{"the same, this one's beginning misheard", -3000, []Segment{two(9.5, 15, "money story body office", 13, "squirrel mumble fact right study book")}, -1},
		{"said twice in one segment", -3000, []Segment{two(10, 16, line, 13, line)}, -1},
		{"shifts too close to tell by the words", -1100, []Segment{two(10, 15, other, 13, line)}, -1},
		{"two segments disagree", -3000, []Segment{spoken(10, 2, strings.Fields(line)), spoken(13, 2, strings.Fields(line))}, -1},
	} {
		w := WindowText{Tr: Transcript{Segments: c.segs, Words: true}}
		if got := saidAt(Cue{StartMs: 13_000, EndMs: 15_000, Text: line}, []WindowText{w}, 1, 0, c.b); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	// Lines of their own text, each sentence heard apart. The second half
	// of the first one holds more of it, at the other shift's place.
	for _, c := range []struct {
		text string
		b    float64
		segs []Segment
		want int
	}{
		{"Cold water. Cold, black water.", -3000, []Segment{spoken(10, 1, []string{"Cold", "water."}), spoken(12.8, 1, []string{"Cold,", "black", "water."})}, 1},
		// Both halves begin the same way, so either can be the beginning.
		{"I missed my train. I missed seeing my neighbours.", 2000, []Segment{spoken(13, 1, strings.Fields("I missed my train.")), spoken(14.5, 1.8, strings.Fields("I missed seeing my neighbours."))}, -1},
		// One word alone doesn't tell by its time: two are heard, and either
		// can be the line.
		{"Drop!", -3000, []Segment{spoken(10, 1, []string{"Drop!"}), spoken(13.7, 1, []string{"Drop!"})}, -1},
	} {
		w := WindowText{Tr: Transcript{Segments: c.segs, Words: true}}
		if got := saidAt(Cue{StartMs: 13_000, EndMs: 15_000, Text: c.text}, []WindowText{w}, 1, 0, c.b); got != c.want {
			t.Errorf("%q: %d, want %d", c.text, got, c.want)
		}
	}
}

// A long quiet stretch with one line heard on each side of the break: each
// is alone at its shift, and hearing past both takes more probes than the
// search for the break may use. The lines were heard right, so the subtitle
// is still synced.
func TestCheckBreakLoneLinesHeardRight(t *testing.T) {
	st := media.WindowStarts(filmMs)
	cues := film(48, filmMs)
	from, to := st[4]+media.WindowMs, st[7]
	b := 0
	for i, c := range cues {
		if b == 0 && c.StartMs > (from+to)/2 {
			b = i
		}
	}
	sceneGap(cues, b, 3000)
	place := func(ms int64) (float64, bool) {
		quiet := ms > from && ms < to && ms != cues[b-1].StartMs && ms != cues[b].StartMs
		if ms >= cues[b].StartMs {
			return float64(ms) + 4500, !quiet
		}
		return float64(ms), !quiet
	}
	r := breakRig(t, cues, place, true, 48)
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if f := r.syncBody(t); len(f.Breaks) != 1 || f.Breaks[0].FromMS > cues[b].StartMs || f.Breaks[0].FromMS <= cues[b-1].StartMs {
		t.Errorf("sent %s, want the break at %s\n%s", f, srtStamp(cues[b].StartMs), r.log)
	}
}

// The last line a usual window matched before the break is misheard at the
// second part's shift. It is the only one at that shift before a stretch no
// window heard, so that stretch is heard too, and the break goes at the
// scene change, not minutes early at the misheard line. The same for the
// first line matched after the break, heard at the first part's shift.
func TestCheckBreakLoneLineAtChange(t *testing.T) {
	st := media.WindowStarts(filmMs)
	for before, seed := range map[bool]uint64{true: 47, false: 53} {
		// The break comes well after window 6 ends and before window 7.
		cues := film(seed, filmMs)
		b, slip, shift := 0, -1, 4500.0
		at := st[5] + media.WindowMs + 200_000
		if !before {
			// A line heard where it stands can be the first of its window
			// only where the lines around it moved earlier (less than the
			// gap between two lines, or the next one comes before it).
			at, shift = st[6]-60_000, -3000
		}
		for i, c := range cues {
			if b == 0 && c.StartMs > at {
				b = i
			}
		}
		sceneGap(cues, b, 8000)
		for i, c := range cues {
			switch {
			case before && c.EndMs < st[5]+media.WindowMs-6000:
				slip = i
			case !before && slip < 0 && c.StartMs > st[6]:
				slip = i
			}
		}
		place := func(ms int64) (float64, bool) {
			v := float64(ms)
			if ms >= cues[b].StartMs != (ms == cues[slip].StartMs) {
				v += shift
			}
			// Nothing after the misheard line is made out in its window.
			return v, !before || ms <= cues[slip].StartMs || ms > st[5]+media.WindowMs
		}
		r := breakRig(t, cues, place, true, seed)
		if err := r.run(); err != nil {
			t.Fatalf("before %v: %v\n%s", before, err, r.log)
		}
		f := r.syncBody(t)
		if len(f.Breaks) != 1 || f.Breaks[0].FromMS > cues[b].StartMs || f.Breaks[0].FromMS <= cues[b-1].StartMs {
			t.Errorf("before %v: sent %s, want the break at %s (misheard line at %s)\n%s", before, f, srtStamp(cues[b].StartMs), srtStamp(cues[slip].StartMs), r.log)
		}
	}
}

// What an end window can't settle changes nothing: windows on closing songs
// 300 to 1000 ms off the last part's shift, one the server fails on twice,
// and one it gives no answer to in time. The sync is the one without them.
func TestCheckBreakEndWindowsNoHelp(t *testing.T) {
	st := media.WindowStarts(filmMs)
	usualEnd := st[len(st)-1] + media.WindowMs
	for name, c := range map[string]struct {
		off  float64
		err  error
		want string
	}{
		"630 off":      {630, nil, "left out"},
		"550 off":      {550, nil, "left out"},
		"200 off":      {200, nil, ""},
		"server fails": {0, errASRFailed, "going on without it"},
		"no answer":    {0, errASRTimeout, "going on without the windows at the end"},
	} {
		cues, brk := grown(47, 700, 2000, 4500)
		place := func(ms int64) (float64, bool) {
			v, ok := brk(ms)
			if v > float64(usualEnd) {
				v += c.off
			}
			return v, ok
		}
		r := breakRig(t, cues, place, true, 47)
		r.k.queue.first, r.k.queue.max = time.Millisecond, time.Millisecond
		if c.err != nil {
			r.av.onCall = func(int) error {
				r.av.mu.Lock()
				defer r.av.mu.Unlock()
				if r.av.last >= usualEnd {
					return c.err
				}
				return nil
			}
		}
		if err := r.run(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, r.log)
		}
		f, log := r.syncBody(t), r.log.String()
		if len(f.Breaks) != 1 || abs64(f.Breaks[0].OffsetMS-6500) > 100 || f.Breaks[0].FromMS > cues[700].StartMs || f.Breaks[0].FromMS <= cues[699].StartMs {
			t.Errorf("%s: sent %s, want one break to +6500 ms\n%s", name, f, log)
		}
		if !strings.Contains(log, "windows at the end") || !strings.Contains(log, c.want) {
			t.Errorf("%s: log %s", name, log)
		}
	}
}

func TestEndStarts(t *testing.T) {
	cues := film(73, filmMs)
	segs := []fitSegment{{FirstWin: 0, LastWin: 4, raw: 0, wins: []int{0, 1, 2, 3, 4}}, {FirstWin: 5, LastWin: 11, raw: 3000, wins: []int{5, 6, 7, 8, 9, 10, 11}}}
	var wins []WindowText
	for _, s := range media.WindowStarts(filmMs) {
		wins = append(wins, WindowText{BaseMs: s})
	}
	last := wins[11].BaseMs + media.WindowMs
	lastHeard := 0
	for i, c := range cues {
		if c.StartMs+3000 < last {
			lastHeard = i
		}
	}
	r := FitResult{Segments: segs, words: true, anchors: []anchor{{window: 11, d: 3000, first: lastHeard, last: lastHeard}, {window: 0, d: 0, first: 0, last: 0}}}
	got := endStarts(r, cues, wins, media.WindowMs, filmMs)
	if len(got) != endMaxWindows || got[0] < last || got[len(got)-1]+media.WindowMs > filmMs {
		t.Fatalf("starts %v (last window ends %d)", got, last)
	}
	for i := 1; i < len(got); i++ {
		if got[i]-got[i-1] < media.WindowMs {
			t.Errorf("windows %d and %d overlap: %v", i, i+1, got)
		}
	}
	// Phrases, one part, or a short tail: none.
	r2 := r
	r2.words = false
	if s := endStarts(r2, cues, wins, media.WindowMs, filmMs); s != nil {
		t.Errorf("phrases: %v", s)
	}
	r2 = r
	r2.anchors = []anchor{{window: 11, d: 3000, first: len(cues) - 2, last: len(cues) - 2}}
	if s := endStarts(r2, cues, wins, media.WindowMs, filmMs); s != nil {
		t.Errorf("short tail: %v", s)
	}
	r2 = r
	r2.Segments = segs[1:]
	if s := endStarts(r2, cues, wins, media.WindowMs, filmMs); s != nil {
		t.Errorf("one part: %v", s)
	}
}

// The first end window hears a piece that was right all along, and the ones
// after it agree with the last part. No other window backs the piece, so the
// subtitle is left alone: its lines would get a shift they aren't heard at.
func TestCheckBreakEndPiece(t *testing.T) {
	st := media.WindowStarts(filmMs)
	from := st[len(st)-1] + media.WindowMs
	cues := film(71, filmMs)
	a := 0
	for i, cu := range cues {
		if cu.StartMs > 40*60_000 {
			a = i
			break
		}
	}
	sceneGap(cues, a, 3000)
	place := func(ms int64) (float64, bool) {
		if ms < cues[a].StartMs || ms > from && ms < from+100_000 {
			return float64(ms), true
		}
		return float64(ms) + 4500, true
	}
	r := breakRig(t, cues, place, true, 71)
	err := r.run()
	if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "end window at") {
		t.Errorf("%v\n%s", err, r.log)
	}
	r.noSync(t)
}

// offLines counts the lines fix leaves a second or more from where they are
// said (place), and worse those it takes a second or more further off.
func offLines(cues []Cue, place func(int64) (float64, bool), fix SyncFix) (off, worse int) {
	for _, c := range cues {
		said, _ := place(c.StartMs)
		now, then := math.Abs(said-float64(c.StartMs)), math.Abs(said-float64(fixedAt(fix, c.StartMs)))
		if then >= 1000 {
			off++
		}
		if then >= now+1000 {
			worse++
		}
	}
	return off, worse
}

// The lines up to minute 10 are right, those up to minute 40 are 2 s off and
// the rest is right, and the only usual window in the opening makes out
// nothing. The extra piece there hears it, and becomes a part of its own.
// Where no break can be placed around minute 10, nothing is sent. When the
// opening is off too, the rest is fixed as long as that leaves at most half as
// many lines off, and the opening is named. One misheard piece never moves a
// line wrong.
func TestCheckBreakOddOpening(t *testing.T) {
	st := media.WindowStarts(filmMs)
	for _, c := range []struct {
		name     string
		upTo     int64       // the minute the off lines end at
		x, y, z  float64     // the shift of the opening, of the lines after it and of the rest
		third    bool        // the audio around the first change is heard 20 s off
		alone    bool        // only the piece between the first two usual windows hears the opening
		misheard float64     // where the first extra piece mishears the opening, if not 0
		want     []SyncBreak // by line number (FromMS), the first one 0; nil when nothing is sent
		off      int         // lines a second or more off after it, at most
		unsure   bool
	}{
		{"right", 40, 0, -2000, 0, false, false, 0, []SyncBreak{{0, 0}, {151, -2000}, {598, 0}}, 0, false},
		{"right, only one piece hears it", 40, 0, -2000, 0, false, true, 0, []SyncBreak{{0, 0}, {151, -2000}, {598, 0}}, 0, false},
		{"right, a third shift around the change", 40, 0, -2000, 0, true, false, 0, nil, 0, false},
		{"right, the same with fewer lines off", 22, 0, -2000, 0, true, false, 0, nil, 0, false},
		{"right, the first piece misheard", 40, 0, -2000, 0, false, false, -4500, nil, 0, false},
		{"off by its own shift", 40, 2000, 4500, 3000, false, false, 0, []SyncBreak{{0, 2000}, {151, 4500}, {598, 3000}}, 1, false},
		{"off by its own shift, only one piece hears it", 40, 2000, 4500, 3000, false, true, 0, []SyncBreak{{0, 4500}, {598, 3000}}, 152, true},
		// Its lines are 2 s off now and stay so.
		{"off as the lines after it, one piece misheard", 40, -2000, -2000, 0, false, false, 2000, []SyncBreak{{0, 0}, {23, -2000}, {598, 0}}, 23, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cues := film(71, filmMs)
			line := func(minute int64) int {
				return slices.IndexFunc(cues, func(cu Cue) bool { return cu.StartMs > minute*60_000 })
			}
			a, b := line(10), line(c.upTo)
			sceneGap(cues, a, 3000)
			sceneGap(cues, b, 3000)
			place := func(ms int64) (float64, bool) {
				switch {
				case ms < cues[a].StartMs:
					ok := ms < st[0]-3000 || ms >= st[0]+media.WindowMs+3000
					if between := (st[0] + st[1]) / 2; c.alone {
						ok = ms >= between+3000 && ms < between+media.WindowMs-3000
					}
					return float64(ms) + c.x, ok
				case ms < cues[b].StartMs:
					return float64(ms) + c.y, true
				}
				return float64(ms) + c.z, true
			}
			heard := place
			if c.third {
				heard = func(ms int64) (float64, bool) {
					if ms >= cues[a].StartMs-40_000 && ms < cues[a].StartMs+40_000 {
						return float64(ms) + 20_000, true
					}
					return place(ms)
				}
			}
			r := breakRig(t, cues, heard, true, 71)
			if c.misheard != 0 {
				hear := r.av.hearAt
				wrong := cutAV(cues, func(ms int64) (float64, bool) {
					at, ok := place(ms)
					return at + c.misheard, ok
				}, true, 71)
				r.av.hearAt = func(at int64) Transcript {
					if at == 0 {
						return wrong.hearAt(at)
					}
					return hear(at)
				}
			}
			err := r.run()
			unsure := strings.Contains(r.log.String(), "no break of their own could be placed (")
			if unsure != c.unsure {
				t.Errorf("opening named %t, want %t", unsure, c.unsure)
			}
			if c.want == nil {
				if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "so it isn't sent") {
					t.Errorf("%v\n%s", err, r.log)
				}
				r.noSync(t)
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, r.log)
			}
			f := r.syncBody(t)
			if len(f.Breaks) != len(c.want)-1 || abs64(f.OffsetMS-c.want[0].OffsetMS) > 150 {
				t.Fatalf("sent %s, want %v\n%s", f, c.want, r.log)
			}
			for i, w := range c.want[1:] {
				if g := f.Breaks[i]; g.FromMS != cues[w.FromMS].StartMs || abs64(g.OffsetMS-w.OffsetMS) > 150 {
					t.Errorf("break %d: sent %s, want %v\n%s", i+1, f, c.want, r.log)
				}
			}
			if off, worse := offLines(cues, place, f); off > c.off || worse > 0 && !(c.unsure && c.x == 0) {
				t.Errorf("sent %s: %d lines a second or more off, %d made worse", f, off, worse)
			}
		})
	}
}

// The same at the end: only the last end window hears the closing lines, and
// they are right as they are, or closer to it than at the part before them.
func TestCheckBreakOddEnding(t *testing.T) {
	for _, late := range []float64{0, 700} {
		cues := film(71, filmMs)
		line := func(ms int64) int {
			return slices.IndexFunc(cues, func(cu Cue) bool { return cu.StartMs > ms })
		}
		a, b := line(40*60_000), line(97*60_000+30_000)
		sceneGap(cues, a, 3000)
		sceneGap(cues, b, 3000)
		place := func(ms int64) (float64, bool) {
			switch {
			case ms < cues[a].StartMs:
				return float64(ms), true
			case ms < cues[b].StartMs:
				return float64(ms) + 4500, true
			}
			return float64(ms) + late, true
		}
		r := breakRig(t, cues, place, true, 71)
		if err := r.run(); err != nil {
			t.Fatalf("%+.0f ms: %v\n%s", late, err, r.log)
		}
		f := r.syncBody(t)
		if f.OffsetMS != 0 || len(f.Breaks) != 2 || f.Breaks[0].FromMS != cues[a].StartMs || f.Breaks[1].OffsetMS != 0 {
			t.Fatalf("%+.0f ms: sent %s, want the closing lines kept\n%s", late, f, r.log)
		}
		// The line before the break may go either way.
		if off, _ := offLines(cues, place, f); off > 1 {
			t.Errorf("%+.0f ms: sent %s: %d lines a second or more off", late, f, off)
		}
	}
}

// With breaks, the opening lines no usual window made out take the first
// part's shift only when nothing hears them at another one. An opening that
// was right all along is found by one usual window, or by an extra one, and
// stays as it is, with a break after it. One that is off as the first part is stays fixed, heard or not. An extra one
// that comes back without word timings hasn't heard nothing: the check is
// tried again later. Where the pieces after a right opening come back silent,
// nothing tells where it ends, and nothing is sent.
func TestCheckBreakUnheardOpening(t *testing.T) {
	st := media.WindowStarts(filmMs)
	const silence = "nobody was heard saying"
	for _, c := range []struct {
		name  string
		off   float64          // the opening's own shift
		heard func(int64) bool // whether an opening line said then is made out
		words bool             // whether the extra windows have word timings
		err   string           // "" when synced
	}{
		{"right, one usual window hears it", 0, func(ms int64) bool { return ms < st[0]+media.WindowMs }, true, ""},
		{"right, heard between the usual windows", 0, func(ms int64) bool { return ms > st[0]+media.WindowMs && ms < st[1]-5000 }, true, ""},
		{"right, the rest of it silent", 0, func(ms int64) bool { return ms < st[0]+media.WindowMs }, true, silence},
		{"right, heard between the usual windows, the rest silent", 0, func(ms int64) bool { return ms > st[0]+media.WindowMs && ms < st[1]-5000 }, true, silence},
		{"right, the extra windows without word timings", 0, func(ms int64) bool { return ms > st[0]+media.WindowMs && ms < st[1]-5000 }, false, "in the opening, came back without word timings"},
		{"off, heard between the usual windows", 4500, func(ms int64) bool { return ms > st[0]+media.WindowMs && ms < st[1]-10_000 }, true, ""},
		{"off, never heard", 4500, func(int64) bool { return false }, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			cues := film(71, filmMs)
			a, b := 0, 0
			for i, cu := range cues {
				if a == 0 && cu.StartMs > 14*60_000 {
					a = i
				}
				if b == 0 && cu.StartMs > 55*60_000 {
					b = i
				}
			}
			sceneGap(cues, a, 3000)
			sceneGap(cues, b, 3000)
			place := func(ms int64) (float64, bool) {
				switch {
				case ms < cues[a].StartMs:
					return float64(ms) + c.off, c.heard(ms)
				case ms < cues[b].StartMs:
					return float64(ms) + 4500, true
				}
				return float64(ms) + 2000, true
			}
			r := breakRig(t, cues, place, true, 71)
			if c.err != silence { // where no line is made out there is noise
				hear := r.av.hearAt
				r.av.hearAt = func(at int64) Transcript {
					if tr := hear(at); len(tr.Segments) > 0 {
						return tr
					}
					return din(at)
				}
			}
			kind := errRule
			if !c.words {
				kind = errCutOff
				hear := r.av.hearAt
				r.av.hearAt = func(at int64) Transcript {
					if at < cues[a].StartMs && !slices.Contains(st, at) {
						return noWords(hear(at))
					}
					return hear(at)
				}
			}
			err := r.run()
			if c.err != "" {
				if !errors.Is(err, kind) || !strings.Contains(err.Error(), c.err) {
					t.Errorf("%v, want %q\n%s", err, c.err, r.log)
				}
				r.noSync(t)
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, r.log)
			}
			f := r.syncBody(t)
			if c.off == 0 {
				if f.OffsetMS != 0 || len(f.Breaks) != 2 || f.Breaks[0].FromMS != cues[a].StartMs || f.Breaks[1].FromMS != cues[b].StartMs {
					t.Errorf("sent %s, want the opening kept and breaks at %d and %d\n%s", f, cues[a].StartMs, cues[b].StartMs, r.log)
				}
				return
			}
			if len(f.Breaks) != 1 || abs64(f.OffsetMS-4500) > 150 {
				t.Errorf("sent %s, want the opening moved by +4500\n%s", f, r.log)
			}
			if !strings.Contains(r.log.String(), "opening, extra window 1") {
				t.Errorf("the opening wasn't heard again\n%s", r.log)
			}
		})
	}
}

// A 30-minute episode with a break just after the usual windows: the two
// end windows hear the last part, with no room for a third to back them. The
// closing lines never go out on the middle part's shift: right all along,
// they stay as they are after a break of their own; at another shift, a window
// that overlaps those two has to hear three lines there neither did.
func TestCheckBreakEndOnlyPart(t *testing.T) {
	const epMs = 30 * 60_000
	st := media.WindowStarts(epMs)
	lastEnd := st[len(st)-1] + media.WindowMs
	for _, c := range []struct {
		name  string
		late  float64
		again func(n int) (off float64, heard bool) // the nth line only an overlapping window hears
		err   string
		dim   bool // the first windows there don't make out every third line, and that one does
	}{
		{"closing lines right all along", 0, nil, "", false},
		{"closing lines off too", 2000, func(int) (float64, bool) { return 2000, true }, "", false},
		{"new lines at another shift", 2000, func(int) (float64, bool) { return 3500, true }, "an extra window in that stretch heard them at", false},
		{"two new lines", 2000, func(n int) (float64, bool) { return 2000, n < 2 }, "heard too few to back them", false},
		{"no new line", 2000, func(int) (float64, bool) { return 0, false }, "heard too few to back them", false},
		{"three new lines, one elsewhere", 2000, func(n int) (float64, bool) { return []float64{2000, 2000, 3500}[min(n, 2)], n < 3 }, "heard too few to back them", false},
		{"only lines missed before", 2000, func(int) (float64, bool) { return 0, false }, "heard too few to back them", true},
	} {
		late := c.late
		t.Run(c.name, func(t *testing.T) {
			cues := film(83, epMs)
			a, b := 0, 0
			for i, cu := range cues {
				if a == 0 && cu.StartMs > 12*60_000 {
					a = i
				}
				if b == 0 && cu.StartMs > lastEnd+20_000 {
					b = i
				}
			}
			sceneGap(cues, a, 3000)
			sceneGap(cues, b, 3000)
			missed := map[int64]bool{}
			for i := b; i < len(cues); i += 3 {
				missed[cues[i].StartMs] = true
			}
			place := func(ms int64) (float64, bool) {
				switch {
				case ms < cues[a].StartMs:
					return float64(ms), true
				case ms < cues[b].StartMs:
					return float64(ms) + 4500, true
				}
				return float64(ms) + late, true
			}
			av := cutAV(cues, place, true, 83)
			av.dur = epMs
			// The windows after the usual ones: the first two are those at the
			// end, and a later one also hears lines neither of them reached.
			var ends []int64
			hear := av.hearAt
			av.hearAt = func(at int64) Transcript {
				if at < lastEnd || len(ends) < 2 {
					if at >= lastEnd {
						ends = append(ends, at)
						if rnd := lcg(uint64(at)); c.dim {
							return hearWindow(cues, at, func(ms int64) (float64, bool) {
								v, _ := place(ms)
								return v, !missed[ms]
							}, "en", &rnd, true).Tr
						}
					}
					return hear(at)
				}
				rnd, fresh := lcg(uint64(at)), map[int64]int{}
				for _, cu := range cues[b:] {
					v := cu.StartMs + int64(late)
					if !slices.ContainsFunc(ends, func(e int64) bool { return v >= e && v < e+media.WindowMs }) {
						fresh[cu.StartMs] = len(fresh)
					}
				}
				return hearWindow(cues, at, func(ms int64) (float64, bool) {
					if n, ok := fresh[ms]; ok && c.again != nil {
						off, heard := c.again(n)
						return float64(ms) + off, heard
					}
					return place(ms)
				}, "en", &rnd, true).Tr
			}
			r := newRig(t, av, cues)
			err := r.run()
			if !strings.Contains(r.log.String(), "2 windows at the end") {
				t.Fatalf("want 2 end windows\n%s", r.log)
			}
			if c.again != nil && !strings.Contains(r.log.String(), "new lines") {
				t.Errorf("no overlapping window was asked\n%s", r.log)
			}
			if c.err == "" {
				if err != nil {
					t.Fatalf("%v\n%s", err, r.log)
				}
				f := r.syncBody(t)
				if f.OffsetMS != 0 || len(f.Breaks) != 2 || f.Breaks[0].FromMS != cues[a].StartMs || f.Breaks[1].FromMS != cues[b].StartMs || abs64(f.Breaks[1].OffsetMS-int64(late)) > 100 {
					t.Errorf("sent %s, want breaks at %d and %d, the last to %+.0f\n%s", f, cues[a].StartMs, cues[b].StartMs, late, r.log)
				}
				return
			}
			if !errors.Is(err, errRule) || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%v, want %q\n%s", err, c.err, r.log)
			}
			r.noSync(t)
		})
	}
}
