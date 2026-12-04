package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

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
	for _, words := range []bool{false, true} {
		cues, place := grown(41, 700, 2000, 4500)
		r := fitSubtitle(cues, "en", windowsOf(cutAV(cues, place, words, 41)))
		tol := int64(150)
		if words {
			tol = 40
		}
		if !r.Sync || len(r.Segments) != 2 || abs64(r.Segments[0].OffsetMs-2000) > tol || abs64(r.Segments[1].OffsetMs-6500) > tol {
			t.Fatalf("words %v: %s", words, r)
		}
		if r.OffsetMs != r.Segments[0].OffsetMs || !strings.Contains(r.String(), "shifts +") {
			t.Errorf("words %v: %s", words, r)
		}
	}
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
	wins := hear(cues, filmMs, 1, 2000, "en", 43)
	later := hear(cues, filmMs, 1, 6500, "en", 43)
	copy(wins[7:], later[7:])
	wins[1] = hear(cues, filmMs, 1, 9000, "en", 43)[1]
	wins[4] = hear(cues, filmMs, 1, -5000, "en", 43)[4]
	r := fitSubtitle(cues, "en", wins)
	if r.Sync || !strings.Contains(r.Reason, "2 windows in the stretch of the part at +2000 ms heard lines at none of the shifts") {
		t.Fatalf("%s", r)
	}
	// One such window is noise, as before.
	wins[4] = wins[3]
	if r := fitSubtitle(cues, "en", wins); !r.Sync || len(r.Segments) != 2 {
		t.Fatalf("one: %s", r)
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

func breakRig(t *testing.T, cues []Cue, place func(int64) (float64, bool), words bool, seed uint64) *checkRig {
	t.Helper()
	return newRig(t, cutAV(cues, place, words, seed), cues)
}

// An extended cut: the break goes at the scene change, found with probe
// windows, and the shifts on each side are the ones heard.
func TestCheckBreakExtendedCut(t *testing.T) {
	for _, words := range []bool{false, true} {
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
		if r.av.calls > len(media.WindowStarts(filmMs))+breakMaxProbes {
			t.Errorf("words %v: %d uploads", words, r.av.calls)
		}
		r.noWindowFiles(t)
	}
}

// A subtitle with a scene the video cut: the shift shrinks, and the break
// goes after that scene, so HolyArrs leaves out its lines and no others.
func TestCheckBreakCutScene(t *testing.T) {
	for _, words := range []bool{false, true} {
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
// enough, leaves the subtitle alone.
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
	quiet := func(ms int64) (float64, bool) { return float64(ms), !windowSpan(ms, 1, 3) || ms/1000%40 < 3 }
	r := breakRig(t, cues, two(quiet), true, 67)
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	f := r.syncBody(t)
	if f.OffsetMS != 0 || len(f.Breaks) != 2 || f.Breaks[0].FromMS != cues[a].StartMs || f.Breaks[1].FromMS != cues[b].StartMs {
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

	// Only windows 0 and 2 hear anything before the first break.
	only := func(ms int64) (float64, bool) { return float64(ms), windowSpan(ms, 0, 2) }
	r = breakRig(t, cues, two(only), true, 67)
	if err := r.run(); !errors.Is(err, errRule) || !strings.Contains(err.Error(), "extra windows there heard too few") {
		t.Errorf("quiet: %v\n%s", err, r.log)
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
	if n := len(starts); r.av.calls != n+2 {
		t.Errorf("probes in French: %d uploads, want %d", r.av.calls, n+2)
	}
	r.noSync(t)

	r = breakRig(t, cues, two, true, 61)
	n := len(media.WindowStarts(filmMs))
	r.av.onCall = func(k int) error {
		if k == n+1 {
			return fmt.Errorf("%w: reset", errASRLost)
		}
		return nil
	}
	if err := r.run(); !errors.Is(err, errCutOff) || errors.Is(err, errRule) {
		t.Errorf("lost probe: %v", err)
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
	cues[2].Text, cues[3].Text, cues[4].Text = "(CHUCKLES)", "<i>[sighs]</i>", "So, how long have you known?"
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
		"<i>(sighs)</i>": true, "NICK: (sighs)": true, "♫": true, "♫ ♪": true,
		"♪ la la la ♪": false, "Hello. (sighs)": false, "Spies for who?": false, "": false, "<i></i>": false,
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
	for _, words := range []bool{false, true} {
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

// Extra windows that come back without word timings still count: they are
// judged as the fit will time them, by phrases.
func TestCheckAdGapsPhraseExtras(t *testing.T) {
	cues, place, at := adCut(79, []int64{25, 38, 51}, []int64{150_000, 120_000, 180_000})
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
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	f := r.syncBody(t)
	if len(f.Breaks) != 3 || abs64(f.OffsetMS) > 150 {
		t.Fatalf("sent %s\n%s", f, r.log)
	}
	// With phrase timings in the mix the fit times by phrases: 150 ms.
	want := []int64{-150_000, -270_000, -450_000}
	for i, b := range f.Breaks {
		if b.FromMS != cues[at[i]].StartMs || abs64(b.OffsetMS-want[i]) > 150 {
			t.Errorf("break %d: %+v, want from %d at %d", i+1, b, cues[at[i]].StartMs, want[i])
		}
	}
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

// A break in a stretch with no speech at all, such as a battle with no
// lines: Whisper answers the probes there with nothing and no sure
// language. The silence counts as heard, so the break is placed rather
// than left alone for having no new place to listen.
// Noise Whisper writes down but can't place in a language (music, a battle)
// is heard the same way.
func TestCheckBreakSilentStretch(t *testing.T) {
	for _, noise := range []bool{false, true} {
		cues, two := grown(83, 700, 2000, 4500)
		q0, q1 := cues[680].StartMs, cues[720].StartMs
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
					tr.Segments = []Segment{{Start: 3, End: 9, Text: "clang roar clang clang"}}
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

// A bracket longer than one window, where nothing is said: the probes
// cover it between them, and that is enough to place the break.
func TestCheckBreakLongQuietStretch(t *testing.T) {
	cues, two := grown(89, 700, 2000, 4500)
	q0, q1 := cues[640].StartMs, cues[760].StartMs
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
