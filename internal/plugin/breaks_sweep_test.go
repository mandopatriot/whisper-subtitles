package plugin

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
)

// TestBreakSweep places breaks in 30 films at 3 places each, for an added
// scene and a cut one, with phrase and word timings, with and without a
// wider gap at the change of scene, and prints how often the break lands on
// the right line. Then three ad gaps close together (found with extra
// windows), and an added scene with a 25 to 24 fps change. Opt-in (about
// 18 minutes): run it with
// WHISPER_SUBTITLES_SWEEP=1 go test -v -run TestBreakSweep ./internal/plugin,
// from the repository root, since go test
// shows what a passing test prints only with -v.
// Every run must keep every line heard in the audio.
func TestBreakSweep(t *testing.T) {
	if os.Getenv("WHISPER_SUBTITLES_SWEEP") == "" {
		t.Skip("set WHISPER_SUBTITLES_SWEEP=1")
	}
	for _, gapMs := range []int64{3000, 0} {
		for _, kind := range []string{"added scene", "cut scene"} {
			for _, words := range []bool{false, true} {
				right, alone, off := 0, 0, map[int]int{}
				for seed := uint64(100); seed < 130; seed++ {
					for _, m := range []int{420, 700, 950} {
						cues := film(seed, filmMs)
						var place func(int64) (float64, bool)
						var want int
						if kind == "added scene" {
							sceneGap(cues, m, gapMs)
							cut := cues[m].StartMs
							want = m
							place = func(ms int64) (float64, bool) {
								if ms < cut {
									return float64(ms) + 1500, true
								}
								return float64(ms) + 8500, true
							}
						} else {
							const extra = 10
							sceneGap(cues, m, gapMs)
							sceneGap(cues, m+extra, gapMs)
							s0, s1 := cues[m].StartMs, cues[m+extra].StartMs
							want = m + extra
							place = func(ms int64) (float64, bool) {
								switch {
								case ms < s0:
									return float64(ms) + 3000, true
								case ms < s1:
									return 0, false
								}
								return float64(ms) + 3000 - float64(s1-s0), true
							}
						}
						r := newRig(t, cutAV(cues, place, words, seed), cues)
						if err := r.run(); err != nil {
							alone++
							continue
						}
						f := r.syncBody(t)
						got := -1
						for i, c := range cues {
							if len(f.Breaks) == 1 && c.StartMs == f.Breaks[0].FromMS {
								got = i
							}
						}
						if got == want {
							right++
						} else {
							off[got-want]++
						}
					}
				}
				var offs []string
				keys := make([]int, 0, len(off))
				for k := range off {
					keys = append(keys, k)
				}
				sort.Ints(keys)
				for _, k := range keys {
					offs = append(offs, fmt.Sprintf("%+d lines: %d", k, off[k]))
				}
				fmt.Printf("%s, scene gap %d ms, words %v: right %d of 90, left alone %d, off %s\n", kind, gapMs, words, right, alone, strings.Join(offs, ", "))
			}
		}
	}

	// Three ad gaps (150, 120 and 180 s) a broadcast's subtitle has and the
	// video lacks, at three places in each film; the two middle parts are
	// 13 minutes long. Right means all three breaks on the right lines.
	for _, words := range []bool{false, true} {
		right, alone, wrong := 0, 0, 0
		for seed := uint64(100); seed < 130; seed++ {
			for _, o := range []int64{0, 10, 20} {
				cues, place, at := adCut(seed, []int64{20 + o, 33 + o, 46 + o}, []int64{150_000, 120_000, 180_000})
				r := newRig(t, cutAV(cues, place, words, seed), cues)
				if err := r.run(); err != nil {
					alone++
					continue
				}
				f := r.syncBody(t)
				ok := len(f.Breaks) == 3
				for i := 0; ok && i < 3; i++ {
					ok = f.Breaks[i].FromMS == cues[at[i]].StartMs
				}
				if ok {
					right++
				} else {
					wrong++
				}
				keepsHeard(t, r, cues, f)
			}
		}
		fmt.Printf("ad gaps, words %v: right %d of 90, left alone %d, wrong %d\n", words, right, alone, wrong)
	}

	// A 25 fps subtitle of another cut: the frame-rate change and the
	// break, found together.
	for _, words := range []bool{false, true} {
		right, alone, off := 0, 0, map[int]int{}
		for seed := uint64(100); seed < 130; seed++ {
			for _, m := range []int{420, 700, 950} {
				cues, place := scaledCut(seed, m, 25.0/24, 1500, 7000)
				r := newRig(t, cutAV(cues, place, words, seed), cues)
				if err := r.run(); err != nil {
					alone++
					continue
				}
				f := r.syncBody(t)
				got := -1
				for i, c := range cues {
					if len(f.Breaks) == 1 && f.FromFPS == 25 && f.ToFPS == 24 && c.StartMs == f.Breaks[0].FromMS {
						got = i
					}
				}
				if got == m {
					right++
				} else {
					off[got-m]++
				}
				keepsHeard(t, r, cues, f)
			}
		}
		fmt.Printf("25 to 24 fps and an added scene, words %v: right %d of 90, left alone %d, off %v\n", words, right, alone, off)
	}
}

// keepsHeard fails the sweep when a sync left out a line some window or
// probe heard: that must never happen, however the break lands. A line is
// heard when a segment of any upload matches it as the plugin matches (a
// segment that merged two lines, or with a word misheard, still counts when
// the plugin would match it), at the frame rate sent, at any shift.
func keepsHeard(t *testing.T, r *checkRig, cues []Cue, f SyncFix) {
	t.Helper()
	sc := FitResult{FromFPS: f.FromFPS, ToFPS: f.ToFPS}.scale
	gone, _ := dropsFor(cues, append([]SyncBreak{{0, f.OffsetMS}}, f.Breaks...), sc)
	k := 1.0
	if f.FromFPS != 0 {
		k = f.FromFPS / f.ToFPS
	}
	var wins []WindowText
	for _, e := range r.av.extract {
		wins = append(wins, WindowText{BaseMs: e.start, Tr: r.av.hearAt(e.start)})
	}
	all := make([]bool, len(wins))
	for i := range all {
		all[i] = true
	}
	heard := map[int]bool{}
	for _, words := range []bool{false, true} {
		for _, a := range anchorsFor(candidates(cues), wins, all, k, words) {
			heard[a.first] = true
		}
	}
	for i, g := range gone {
		if g && heard[i] {
			t.Errorf("line %d %q was heard but left out", i, cues[i].Text)
		}
	}
}
