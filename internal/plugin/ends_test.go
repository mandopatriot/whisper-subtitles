package plugin

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"whisper-subtitles/internal/media"
)

// The first or last usable window becomes a part that stays as it is only
// where the part beside it would leave its lines clearly worse off, and at
// least three lines of their own say so.
func TestKeepEnds(t *testing.T) {
	nan := math.NaN()
	for _, c := range []struct {
		name   string
		shifts []float64
		same   bool // every anchor of a window is on the same line
		first  bool
		last   bool
	}{
		{"the first right as it is", []float64{0, 2500, 2500, 2500, 2500, 2500}, false, true, false},
		{"the last right as it is", []float64{2500, 2500, 2500, 2500, 2500, 0}, false, false, true},
		{"both", []float64{0, 2500, 2500, 2500, 2500, 400}, false, true, true},
		{"0.7 s off now, 1.8 s after", []float64{700, 2500, 2500, 2500, 2500, 2500}, false, true, false},
		{"0.9 s off now, 1.6 s after", []float64{900, 2500, 2500, 2500, 2500, 2500}, false, true, false},
		{"0.6 s off now, 1.5 s after", []float64{600, -900, -900, -900, -900, -900}, false, true, false},
		{"0.4 s off now, 0.95 s after", []float64{400, -550, -550, -550, -550, -550}, false, false, false},
		{"0.95 s off now, 1.4 s after", []float64{950, -450, -450, -450, -450, -450}, false, false, false},
		{"1.1 s off now, 1.7 s after", []float64{1100, 2800, 2800, 2800, 2800, 2800}, false, false, false},
		{"off the other way", []float64{-2000, 2500, 2500, 2500, 2500, 2500}, false, true, false},
		{"further off than the fix", []float64{4500, 2500, 2500, 2500, 2500, 2500}, false, false, false},
		{"one line heard again and again", []float64{0, 2500, 2500, 2500, 2500, 0}, true, false, false},
		{"a quiet window before it", []float64{nan, 0, 2500, 2500, 2500, 2500}, false, true, false},
		{"not the outermost", []float64{4500, 0, 2500, 2500, 2500, 2500}, false, false, false},
		{"in the middle", []float64{2500, 2500, 0, 2500, 2500, 2500}, false, false, false},
	} {
		as := anchorsAt(c.shifts...)
		if !c.same {
			for i := range as {
				as[i].first, as[i].last = i, i
			}
		}
		segs := segmentize(as, len(c.shifts), 300)
		if len(segs) != 1 {
			t.Fatalf("%s: parts %v", c.name, offsetsOf(segs))
		}
		got := FitResult{Segments: keepEnds(segs, as), k: 1}
		n := len(got.Segments)
		if first := n > 1 && got.staysPut(0); first != c.first {
			t.Errorf("%s: %v, the first kept %t", c.name, offsetsOf(got.Segments), first)
		}
		if last := n > 1 && got.staysPut(n-1); last != c.last {
			t.Errorf("%s: %v, the last kept %t", c.name, offsetsOf(got.Segments), last)
		}
		want := 1
		for _, kept := range []bool{c.first, c.last} {
			if kept {
				want++
			}
		}
		if n != want || len(segs) != 1 {
			t.Errorf("%s: %v, want %d parts", c.name, offsetsOf(got.Segments), want)
		}
	}
	if got := keepEnds(nil, anchorsAt(0, 0)); len(got) != 0 {
		t.Errorf("no parts: %v", got)
	}
}

// Windows past a part that each heard too few lines to count say together
// that the lines there are right as they are.
func TestKeepQuietEnds(t *testing.T) {
	heard := func(w int, ds ...float64) (out []anchor) {
		for i, d := range ds {
			out = append(out, anchor{window: w, d: d, first: 10*w + i, last: 10*w + i})
		}
		return out
	}
	for _, c := range []struct {
		name string
		more [][]anchor
		at   int64 // the part's own, -1 for none
	}{
		{"four lines in three windows", [][]anchor{heard(7, 0), heard(8, 20, -30), heard(10, 10)}, 0},
		{"two lines, right as they are", [][]anchor{heard(7, 0), heard(10, 20)}, 0},
		{"two lines, not all right as they are", [][]anchor{heard(7, 0), heard(10, 900)}, -1},
		{"two lines half a second off", [][]anchor{heard(7, 500), heard(10, 520)}, -1},
		{"one line", [][]anchor{heard(7, 0)}, -1},
		{"after two at the part's shift", [][]anchor{heard(6, 3000), heard(7, 3010), heard(9, 0), heard(10, 20)}, 0},
		{"one of six elsewhere", [][]anchor{heard(7, 0, 9000), heard(8, 20, -30), heard(9, 40, 0)}, 0},
		{"half of them elsewhere", [][]anchor{heard(7, 0, 9000), heard(8, 20, -8000), heard(9, 40, 5000), heard(10, 0, -4000)}, -1},
		{"before one at the part's shift", [][]anchor{heard(7, 0), heard(8, 20), heard(9, 0, 40), heard(10, 3000)}, -1},
		{"at the part's shift", [][]anchor{heard(7, 3000), heard(8, 3020, 2980), heard(10, 3000)}, -1},
		{"nearer to the part's shift", [][]anchor{heard(7, 2000), heard(8, 2020, 1980), heard(10, 2000)}, -1},
		{"off the other way", [][]anchor{heard(7, -2000), heard(8, -2020, -1980), heard(10, -2000)}, 0},
		{"one line heard four times", [][]anchor{heard(7, 0), heard(7, 0), heard(8, 0), heard(8, 0)}, -1},
		{"beside one that agrees", [][]anchor{heard(7, 0), heard(8, 3000, 3000), heard(10, 0, 20)}, -1},
	} {
		var as []anchor
		for w := range 6 {
			as = append(as, heard(w, 3000, 3010, 2990, 3000)...)
		}
		for _, m := range c.more {
			as = append(as, m...)
		}
		if strings.HasPrefix(c.name, "one line") {
			for i := range as[24:] {
				as[24+i].first, as[24+i].last = 70, 70
			}
		}
		for _, back := range []bool{false, true} { // the same at the start
			as := slices.Clone(as)
			if back {
				for i := range as {
					as[i].window, as[i].first, as[i].last = 11-as[i].window, 200-as[i].first, 200-as[i].last
				}
			}
			segs := segmentize(as, 12, 300)
			if len(segs) != 1 {
				t.Fatalf("%s: parts %v", c.name, offsetsOf(segs))
			}
			got := keepEnds(segs, as)
			want := []int64{3000}
			if c.at >= 0 {
				if want = append(want, 0); back {
					slices.Reverse(want)
				}
			}
			if !slices.Equal(offsetsOf(got), want) {
				t.Errorf("%s (at the start %t): %v, want %v", c.name, back, offsetsOf(got), want)
			}
		}
	}
}

// A long quiet part at an end is right as it is, but none of the windows
// there hears enough lines to count: a break keeps it in place.
func TestCheckQuietEnd(t *testing.T) {
	for _, start := range []bool{false, true} {
		all := film(43, filmMs)
		from, to := len(all)*55/100, len(all)
		if start {
			from, to = 0, len(all)*45/100
		}
		var cues []Cue
		quiet := 0
		for i, c := range all {
			if in := i >= from && i < to; !in || (i-from)%12 == 0 {
				cues = append(cues, c)
				if in {
					quiet++
				}
			}
		}
		first, last := all[from].StartMs, all[to-1].StartMs
		right := func(ms int64) bool { return ms >= first && ms <= last }
		r := breakRig(t, cues, func(ms int64) (float64, bool) {
			if right(ms) {
				return float64(ms), true
			}
			return float64(ms) + 3000, true
		}, true, 43)
		if err := r.run(); err != nil {
			t.Fatalf("at the start %t: %v\n%s", start, err, r.log)
		}
		f := r.syncBody(t)
		off := 0
		for _, c := range cues {
			want := int64(3000)
			if right(c.StartMs) {
				want = 0
			}
			if abs64(fixedAt(f, c.StartMs)-c.StartMs-want) > 300 {
				off++
			}
		}
		if len(f.Breaks) != 1 || off > 2 {
			t.Errorf("at the start %t: sent %s, %d of %d lines off, %d in the quiet part\n%s", start, f, off, len(cues), quiet, r.log)
		}
	}
}

// The last lines of a subtitle whose last part is off, where the windows at the
// end hear nothing: they are listened for once more. Heard at the part's shift
// they go with it, heard elsewhere or by nobody nothing is sent, and a few of
// them take it as before. A last part that stays as it is needs none of it.
func TestCheckUnheardEnding(t *testing.T) {
	for _, c := range []struct {
		name   string
		from   float64 // where the unheard lines begin, of all
		shifts [2]int64
		again  func(ms int64) (float64, bool) // what the windows after those at the end hear of them
		err    string
	}{
		{"nobody hears them", 0.82, [2]int64{0, -2160}, nil, "no window heard them at it"},
		{"heard the second time", 0.82, [2]int64{0, -2160}, func(ms int64) (float64, bool) { return float64(ms - 2160), true }, ""},
		{"a song, heard 0.6 s off", 0.82, [2]int64{0, -2160}, func(ms int64) (float64, bool) { return float64(ms - 1560), true }, ""},
		{"heard where they are", 0.82, [2]int64{0, -2160}, func(ms int64) (float64, bool) { return float64(ms), true }, "heard the last lines at"},
		{"a few", 0.95, [2]int64{0, -2160}, nil, ""},
		{"between the limits, unheard", 0.87, [2]int64{0, -2160}, nil, ""},
		{"between the limits, heard where they are", 0.87, [2]int64{0, -2160}, func(ms int64) (float64, bool) { return float64(ms), true }, "heard the last lines at"},
		{"the last part stays", 0.82, [2]int64{2160, 0}, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			cues := film(43, filmMs)
			m, q := len(cues)*55/100, int(c.from*float64(len(cues)))
			sceneGap(cues, m, 4000)
			shift := func(ms int64) int64 {
				if ms < cues[m].StartMs {
					return c.shifts[0]
				}
				return c.shifts[1]
			}
			st, late := media.WindowStarts(filmMs), map[int64]bool{}
			place := func(ms int64) (float64, bool) {
				if ms >= cues[q].StartMs {
					return 0, false
				}
				return float64(ms + shift(ms)), true
			}
			r := breakRig(t, cues, place, true, 43)
			hear := r.av.hearAt
			r.av.hearAt = func(at int64) Transcript {
				if at < st[len(st)-1] {
					return hear(at)
				}
				if !strings.Contains(r.log.String(), "listening once more") {
					return hear(at)
				}
				late[at] = true
				rnd := lcg(uint64(at))
				return hearWindow(cues, at, func(ms int64) (float64, bool) {
					if ms >= cues[q].StartMs && c.again != nil {
						return c.again(ms)
					}
					return place(ms)
				}, "en", &rnd, true).Tr
			}
			err := r.run()
			if len(late) > endAsksMax {
				t.Errorf("%d more windows, at most %d", len(late), endAsksMax)
			}
			if c.err != "" {
				if !errors.Is(err, errRule) || !strings.Contains(err.Error(), c.err) {
					t.Errorf("%v, want %q\n%s", err, c.err, r.log)
				}
				r.noSync(t)
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, r.log)
			}
			f, off := r.syncBody(t), 0
			for _, x := range cues {
				if abs64(fixedAt(f, x.StartMs)-x.StartMs-shift(x.StartMs)) > 300 {
					off++
				}
			}
			if off > 2 || len(f.Breaks) != 1 {
				t.Errorf("sent %s, %d lines off\n%s", f, off, r.log)
			}
			if between := c.from == 0.87; between != strings.Contains(r.log.String(), "and no window heard them") || between && len(late) == 0 {
				t.Errorf("%d more windows\n%s", len(late), r.log)
			}
			if c.shifts[1] == 0 && len(late) > 0 {
				t.Errorf("%d more windows for a part that stays\n%s", len(late), r.log)
			}
		})
	}
}

// Breaks can be placed twice in one check. What the end was heard at the first
// time counts the second time too, no place is asked again, one that can't be
// read included, and the limit holds for both times together.
func TestUnheardEndingHeardOnce(t *testing.T) {
	for _, c := range []struct {
		name         string
		heard, fails bool
		lost         bool
	}{{"heard", true, false, false}, {"unheard", false, false, false}, {"unreadable", false, true, false}, {"lost", true, false, true}} {
		cues := film(43, filmMs)
		m, q := len(cues)*55/100, len(cues)*82/100
		if c.lost { // so few that the fix goes out all the same
			q = len(cues) * 87 / 100
		}
		sceneGap(cues, m, 4000)
		place := func(all bool) func(ms int64) (float64, bool) {
			return func(ms int64) (float64, bool) {
				if ms < cues[m].StartMs {
					return float64(ms), true
				}
				return float64(ms - 2160), all || ms < cues[q].StartMs
			}
		}
		rnd := lcg(43)
		var wins []WindowText
		for _, st := range media.WindowStarts(filmMs) {
			wins = append(wins, hearWindow(cues, st, place(false), "en", &rnd, true))
		}
		fit := fitSubtitle(cues, "en", wins)
		if len(fit.Segments) != 2 {
			t.Fatalf("%s: %d parts, want 2", c.name, len(fit.Segments))
		}
		r := breakRig(t, cues, place(c.heard), true, 43)
		reads := 0
		seen := map[int64]bool{}
		r.av.onRead = func() error {
			if seen[r.av.last] {
				t.Errorf("%s: %s is read again", c.name, srtStamp(r.av.last))
			}
			seen[r.av.last] = true
			if reads++; c.fails {
				return errors.New("damaged")
			}
			return nil
		}
		if c.lost {
			r.av.onCall = func(int) error { return errASRLost }
		}
		ends := endWindows{}
		var first error
		for try := 1; try <= 2; try++ {
			err := r.k.confirmEnding(t.Context(), "x", r.av, engTrack(), "en", "en", media.WindowMs, cues, wins, nil, ends, fit)
			if !c.fails && (err == nil) != c.heard {
				t.Errorf("%s, time %d: %v\n%s", c.name, try, err, r.log)
			}
			if try == 1 {
				first = err
				if reads == 0 || len(ends) > endMoreWindows {
					t.Errorf("%s: %d windows read, %d kept", c.name, reads, len(ends))
				}
				reads = 0
				continue
			}
			if c.heard && !c.lost && reads > 0 || len(seen) > endAsksMax || (err == nil) != (first == nil) {
				t.Errorf("%s, the second time: %d windows read, %v, before %v", c.name, reads, err, first)
			}
		}
	}
}

// A subtitle no line of which is a second off, with a small step near an
// end: one shift for all would leave that end a second and a half off.
func TestCheckSmallStepAtAnEnd(t *testing.T) {
	for _, c := range []struct {
		name string
		cut  float64 // where it is, of the lines
		a, b int64
	}{
		{"the last seventh", 0.86, -900, 600},
		{"the first tenth", 0.10, 900, -600},
	} {
		cues := film(43, filmMs)
		m := int(c.cut * float64(len(cues)))
		sceneGap(cues, m, 4000)
		cut := cues[m].StartMs
		r := breakRig(t, cues, func(ms int64) (float64, bool) {
			if ms < cut {
				return float64(ms + c.a), true
			}
			return float64(ms + c.b), true
		}, true, 43)
		err := r.run()
		var f SyncFix
		if r.ft.mu.Lock(); len(r.ft.syncs) == 1 {
			r.ft.mu.Unlock()
			f = r.syncBody(t)
		} else {
			r.ft.mu.Unlock()
		}
		worse := 0
		for _, q := range cues {
			at := c.a
			if q.StartMs >= cut {
				at = c.b
			}
			if abs64(fixedAt(f, q.StartMs)-q.StartMs-at) >= fitTolMs {
				worse++
			}
		}
		if worse > 3 {
			t.Errorf("%s: %v, sent %s, %d of %d lines now a second or more off\n%s", c.name, err, f, worse, len(cues), r.log)
		}
	}
}

// A first or last part a little early stays as it is, by the limit one shift
// for the whole subtitle has. One that is earlier, or late, still moves, and
// so does one in the middle.
func TestCheckEndPartALittleEarly(t *testing.T) {
	for _, c := range []struct {
		name  string
		parts []float64 // the shift of each part, the last third in two when there are three
		want  []int64   // the shift each is given, nil when nothing is sent
	}{
		{"0.4 s early", []float64{-2000, 400}, []int64{-2000, 0}},
		{"0.9 s early", []float64{-2000, 900}, []int64{-2000, 900}},
		{"0.4 s late", []float64{2000, -400}, []int64{2000, -400}},
		{"right before it", []float64{-100, 550}, nil},
		{"after a part that is right", []float64{-2000, -100, 550}, []int64{-2000, 0, 0}},
		{"the first 0.4 s early", []float64{400, -2000}, []int64{0, -2000}},
		{"the first 0.9 s early", []float64{900, -2000}, []int64{900, -2000}},
		{"the first 0.4 s late", []float64{-400, 2000}, []int64{-400, 2000}},
		{"right after it", []float64{550, -100}, nil},
		{"before a part that is right", []float64{550, -100, -2000}, []int64{0, 0, -2000}},
		{"both ends", []float64{400, -2000, 500}, []int64{0, -2000, 0}},
		{"in the middle", []float64{-2000, 400, 2500}, []int64{-2000, 400, 2500}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cues := film(43, filmMs)
			cuts := []int{len(cues) / 3, len(cues) * 2 / 3}[:len(c.parts)-1]
			for _, m := range cuts {
				sceneGap(cues, m, 4000)
			}
			part := func(ms int64) (p int) {
				for _, m := range cuts {
					if ms >= cues[m].StartMs {
						p++
					}
				}
				return p
			}
			r := breakRig(t, cues, func(ms int64) (float64, bool) { return float64(ms) + c.parts[part(ms)], true }, true, 43)
			err := r.run()
			if c.want == nil {
				if !errors.Is(err, errRule) || !strings.Contains(err.Error(), "already in sync (with word timings, lines up to 650 ms before") {
					t.Errorf("%v\n%s", err, r.log)
				}
				r.noSync(t)
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, r.log)
			}
			f, off := r.syncBody(t), 0
			for _, q := range cues {
				if abs64(fixedAt(f, q.StartMs)-q.StartMs-c.want[part(q.StartMs)]) > 100 {
					off++
				}
			}
			at := f.OffsetMS
			for _, b := range f.Breaks {
				if b.OffsetMS == at {
					t.Errorf("a break that changes nothing: %s", f)
				}
				at = b.OffsetMS
			}
			if off > 2 {
				t.Errorf("sent %s, %d lines not at %v\n%s", f, off, c.want, r.log)
			}
		})
	}
}

// A window kept as it is backs no shift: with four others agreeing there is
// one too few, told as for one shift, so that more are heard (hearQuiet).
func TestFitKeptEndBacksNothing(t *testing.T) {
	cues := film(43, filmMs)
	for _, agree := range []int{4, 5} {
		wins := hearWords(cues, filmMs, 1, 2500, "en", 43)
		for i := range wins {
			if i%2 == 0 || i > 2*agree-1 {
				wins[i] = deaf(wins[i])
			}
		}
		wins[11] = hearWords(cues, filmMs, 1, 0, "en", 43)[11]
		r := fitSubtitle(cues, "en", wins)
		if agree == 4 {
			if r.Sync || !r.TooFew || len(r.Segments) != 0 || !strings.Contains(r.Reason, "only 4 of 5 usable windows agree") {
				t.Errorf("4 agree: %s", r)
			}
			continue
		}
		if !r.Sync || len(r.Segments) != 2 || !r.staysPut(1) || r.Inliers != 5 {
			t.Errorf("5 agree: %s", r)
		}
	}
}

// Keeping the outermost window in place says nothing for the one next to it:
// where that one would get worse, nothing is sent, as before.
func TestOddEndPastKeptWindow(t *testing.T) {
	cues := film(43, filmMs)
	wins := hearWords(cues, filmMs, 1, 2500, "en", 43)
	wins[0] = hearWords(cues, filmMs, 1, 0, "en", 43)[0]
	r := fitSubtitle(cues, "en", wins)
	if why, odd := r.oddEnd(); !r.Sync || len(r.Segments) != 2 || odd {
		t.Errorf("the first right: %s; %s", r, why)
	}
	wins[1] = hearWords(cues, filmMs, 1, -1500, "en", 43)[1]
	r = fitSubtitle(cues, "en", wins)
	if why, odd := r.oddEnd(); !r.Sync || len(r.Segments) != 2 || !odd || !strings.HasPrefix(why, "window 2,") {
		t.Errorf("the second 1.5 s off the other way: %s; %t %s", r, odd, why)
	}
}

// Lines a fix may have moved wrong are named on the status page and in the
// report, with the sync itself; a fix that wasn't sent names none.
func TestUnsureLinesNamed(t *testing.T) {
	c := Candidate{TitleID: 4, Language: "en", SubRel: "Film/Film.en.srt"}
	out := &syncOutcome{Fix: SyncFix{OffsetMS: -2000}, Synced: true,
		Unsure: "the lines from 0:02 to 9:57 may be 2.0 s early; the first 151 lines were heard at +0 ms"}
	e := syncEntryFor(c, out, nil, time.Unix(1000, 0))
	if e.Outcome != "synced" || e.Note != out.Unsure {
		t.Errorf("synced: %+v", e)
	}
	rep := &syncReport{}
	rep.finish(c, e, out, e.Note)
	if !strings.HasPrefix(rep.Note, "the lines from 0:02 to 9:57 may be 2.0 s early") {
		t.Errorf("report: %q", rep.Note)
	}
	if e := syncEntryFor(c, out, errRule, time.Unix(1000, 0)); e.Note == out.Unsure {
		t.Errorf("not sent: %+v", e)
	}
}

// A window for the end that gets lost ends the check, to be tried again, only
// when so many lines are unheard that they would stop the fix.
func TestUnheardEndingWindowLost(t *testing.T) {
	for _, c := range []struct {
		from  float64 // where the unheard lines begin, of all
		err   error
		sends bool
	}{{0.87, errASRTimeout, true}, {0.87, errASRLost, true}, {0.82, errASRTimeout, false}, {0.82, errASRLost, false}} {
		cues := film(43, filmMs)
		m, q := len(cues)*55/100, int(c.from*float64(len(cues)))
		sceneGap(cues, m, 4000)
		r := breakRig(t, cues, func(ms int64) (float64, bool) {
			if ms < cues[m].StartMs {
				return float64(ms), true
			}
			return float64(ms - 2160), ms < cues[q].StartMs
		}, true, 43)
		r.k.queue.first, r.k.queue.max = time.Millisecond, time.Millisecond
		lost := 0
		r.av.onCall = func(int) error {
			if strings.Contains(r.log.String(), "listening once more") && lost == 0 {
				lost++
				return c.err
			}
			return nil
		}
		err := r.run()
		if lost != 1 {
			t.Fatalf("%v from %.2f: nothing was lost: %v\n%s", c.err, c.from, err, r.log)
		}
		if c.sends {
			if err != nil || len(r.syncBody(t).Breaks) != 1 || !strings.Contains(r.log.String(), "going on without it") {
				t.Errorf("%v from %.2f: %v\n%s", c.err, c.from, err, r.log)
			}
			continue
		}
		if !errors.Is(err, c.err) && !errors.Is(err, errCutOff) || errors.Is(err, errRule) {
			t.Errorf("%v from %.2f: %v\n%s", c.err, c.from, err, r.log)
		}
		r.noSync(t)
	}
}

// Two lines a window at most, as in a loud ending: none counts alone. Together
// they were heard at the last part's shift, or two of three were not.
func TestCheckEndingHeardALineAtATime(t *testing.T) {
	for _, c := range []struct {
		name string
		at   int64 // two of three of them
		err  string
	}{{"at the part's shift", -2160, ""}, {"most of them elsewhere", -3660, "no window heard them at it"}} {
		cues := film(43, filmMs)
		m, q := len(cues)*55/100, len(cues)*82/100
		sceneGap(cues, m, 4000)
		var said []int64 // the lines after q that are made out
		for _, x := range cues[q:] {
			if n := len(said); len(tokens(x.Text)) >= fitMinTokens && (n < 2 || x.StartMs > said[n-2]+media.WindowMs+5000) {
				said = append(said, x.StartMs)
			}
		}
		r := breakRig(t, cues, func(ms int64) (float64, bool) {
			switch {
			case ms < cues[m].StartMs:
				return float64(ms), true
			case ms < cues[q].StartMs:
				return float64(ms - 2160), true
			}
			if i := slices.Index(said, ms); i%3 == 0 {
				return float64(ms - 2160), true
			} else {
				return float64(ms + c.at), i > 0
			}
		}, true, 43)
		err := r.run()
		if c.err != "" {
			if !errors.Is(err, errRule) || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: %v\n%s", c.name, err, r.log)
			}
			r.noSync(t)
			continue
		}
		if err != nil {
			t.Errorf("%s: %v\n%s", c.name, err, r.log)
			continue
		}
		if f := r.syncBody(t); len(f.Breaks) != 1 || abs64(f.Breaks[0].OffsetMS+2160) > 50 {
			t.Errorf("%s: sent %s\n%s", c.name, f, r.log)
		}
	}
}

// Seven windows right and five half a second early: nothing to move, so it is
// in sync, not a subtitle too few windows agree on. That one is tried again
// when a window was lost.
func TestCheckBothPartsStay(t *testing.T) {
	for _, lose := range []bool{false, true} {
		cues := film(43, filmMs)
		cut := cues[len(cues)/2].StartMs
		r := breakRig(t, cues, func(ms int64) (float64, bool) {
			if ms < cut {
				return float64(ms - 200), true
			}
			return float64(ms + 500), true
		}, true, 43)
		if lose {
			r.av.onCall = func(n int) error {
				if n == 3 {
					return errASRLost
				}
				return nil
			}
		}
		if err := r.run(); !errors.Is(err, errRule) || errors.Is(err, errCutOff) || !strings.Contains(err.Error(), "already in sync (with word timings, lines up to 650 ms before") {
			t.Errorf("a window lost %v: %v\n%s", lose, err, r.log)
		}
		r.noSync(t)
	}
}

// A lone window at an end, heard late, is kept as it is. That makes the part
// beside it no part in the middle: a little early, it stays too.
func TestFitEarlyPartBesideALoneWindow(t *testing.T) {
	cues := film(43, filmMs)
	for _, first := range []bool{false, true} {
		wins := hearWords(cues, filmMs, 1, 0, "en", 43)
		for i := range wins {
			far := i // from the end the lone window is at
			if !first {
				far = len(wins) - 1 - i
			}
			switch {
			case far == 0:
				wins[i] = hearWords(cues, filmMs, 1, -450, "en", 43)[i]
			case far <= 5:
				wins[i] = hearWords(cues, filmMs, 1, 600, "en", 43)[i]
			default:
				wins[i] = hearWords(cues, filmMs, 1, -3000, "en", 43)[i]
			}
		}
		r := fitSubtitle(cues, "en", wins)
		if !r.Sync || slices.ContainsFunc(r.Segments, func(g fitSegment) bool { return g.OffsetMs != 0 && g.OffsetMs > -2900 }) {
			t.Errorf("the lone window first %v: %s, parts %+v", first, r, r.Segments)
		}
	}
}

// Where two parts next to each other both stay as they are nothing changes, so
// lines mixed together there don't stop the break that is needed, and nothing
// is listened for to place it.
func TestCheckNoBreakBetweenPartsThatStay(t *testing.T) {
	cues := film(43, filmMs)
	a, b := len(cues)/3, len(cues)*2/3
	sceneGap(cues, b, 4000)
	n := map[int64]int{}
	for i, q := range cues {
		n[q.StartMs] = i
	}
	r := breakRig(t, cues, func(ms int64) (float64, bool) {
		switch i := n[ms]; {
		case i >= b:
			return float64(ms - 2000), true
		case i >= a+20 || i >= a-20 && i%2 == 0:
			return float64(ms - 100), true
		}
		return float64(ms + 550), true
	}, true, 43)
	if err := r.run(); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if f := r.syncBody(t); f.OffsetMS != 0 || len(f.Breaks) != 1 || abs64(f.Breaks[0].OffsetMS+2000) > 50 || strings.Contains(r.log.String(), "break 1") {
		t.Errorf("sent %s\n%s", f, r.log)
	}
}

// Where both parts stay, a window agrees that is heard at either's shift. So
// one in the middle that misheard is noise, and one at an end that is off is
// still told.
func TestWrongPartWithTwoParts(t *testing.T) {
	cues := film(43, filmMs)
	at := func(ms float64) []WindowText { return hearWords(cues, filmMs, 1, ms, "en", 43) }
	right, early, off := at(-200), at(500), at(-3000)
	for _, c := range []struct {
		name string
		off  int // the window heard 3 s off, from the end the smaller part is at
		want string
	}{{"in the middle", 2, ""}, {"at the end", 0, "at an end of the subtitle, heard its lines -30"}} {
		for _, first := range []bool{false, true} {
			wins := slices.Clone(right)
			for i := range wins {
				far := i
				if !first {
					far = len(wins) - 1 - i
				}
				if far < 5 {
					wins[i] = early[i]
				}
				if far == c.off {
					wins[i] = off[i]
				}
			}
			r := fitSubtitle(cues, "en", wins)
			if r.Sync || !r.inSync {
				t.Fatalf("%s, the smaller part first %v: %s", c.name, first, r)
			}
			if why, wrong := r.wrongPart(cues, "en", wins); wrong != (c.want != "") || !strings.Contains(why, c.want) {
				t.Errorf("%s, the smaller part first %v: %q, want %q", c.name, first, why, c.want)
			}
		}
	}
}
