package main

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
// the right line. Opt-in (about 4 minutes): run it with
// WHISPER_SUBTITLES_SWEEP=1 go test -v -run TestBreakSweep, since go test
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
}
