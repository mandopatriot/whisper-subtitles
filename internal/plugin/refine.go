package plugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"

	"whisper-subtitles/internal/media"
)

// Extra windows where pieces disagree. The 12 usual windows are about four
// minutes apart, so a part between two breaks that are close together, such
// as the stretch between two ad gaps, may hold only one or two of them: too
// few to be a part (breakMinWindows). Where two neighbouring runs of agreeing
// windows disagree and either has fewer than breakMinWindows, refine hears
// an extra window in the widest stretch between them that no window has
// heard, and again, until every run is long enough, no stretch is left that
// holds a window without overlapping another (overlapping windows hear the
// same lines, so they would not be separate evidence), a round's windows all
// heard too few lines, or refineMaxWindows were added. A video whose windows agree is heard in the usual 12 only.
const (
	refineMaxWindows = 12 // extra windows for one subtitle
	refineMaxRounds  = 6
)

// run is a stretch of consecutive usable windows agreeing on one shift, as
// segmentize builds them.
type run struct {
	first, last int // window indices
	n           int
	b           float64 // the median of its windows' shifts
}

// runsOf builds the runs from the anchors of wins.
func runsOf(anchors []anchor, nWins int) []run {
	per := make([][]float64, nWins)
	for _, a := range anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	var runs []run
	var bs []float64
	for w, ds := range per {
		if len(ds) < fitMinAnchors {
			continue
		}
		m := median(ds)
		if n := len(runs); n > 0 && math.Abs(m-runs[n-1].b) <= fitInlierTolMs {
			bs = append(bs, m)
			runs[n-1].last, runs[n-1].n, runs[n-1].b = w, runs[n-1].n+1, median(bs)
			continue
		}
		bs = []float64{m}
		runs = append(runs, run{first: w, last: w, n: 1, b: m})
	}
	return runs
}

// refineStarts gives where to hear an extra window: for each two
// neighbouring runs that disagree, either of them short, the middle of the
// widest stretch between them no window has heard, when a whole window fits
// there. why names each, for the log.
func refineStarts(wins []WindowText, anchors []anchor, durMs int64) (starts []int64, why []string) {
	runs := runsOf(anchors, len(wins))
	for i := 1; i < len(runs); i++ {
		a, b := runs[i-1], runs[i]
		if a.n >= breakMinWindows && b.n >= breakMinWindows {
			continue
		}
		// The free stretches between the end of a's last window and the
		// start of b's first, around every window in between.
		at, end := wins[a.last].BaseMs+durMs, wins[b.first].BaseMs
		lo, hi := int64(0), int64(0)
		for w := a.last + 1; w <= b.first; w++ {
			s := min(wins[w].BaseMs, end)
			if s-at > hi-lo {
				lo, hi = at, s
			}
			at = max(at, wins[w].BaseMs+durMs)
		}
		if hi-lo < durMs {
			continue
		}
		starts = append(starts, (lo+hi)/2-durMs/2)
		why = append(why, fmt.Sprintf("windows %d and %d heard %+d ms and %+d ms", a.last+1, b.first+1,
			int64(math.Round(a.b/10)*10), int64(math.Round(b.b/10)*10)))
	}
	return starts, why
}

// refine hears extra windows where pieces disagree and returns wins with
// them, in order. lang is sent with each upload; subLang is the
// subtitle's. A window that got no answer in time ends the check.
func (k *checker) refine(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, cues []Cue, wins []WindowText) ([]WindowText, error) {
	cands := candidates(cues)
	added := 0
	for round := 0; round < refineMaxRounds && added < refineMaxWindows; round++ {
		r := fitSubtitle(cues, subLang, wins)
		if r.LangWindows < fitMinLangWindows {
			return wins, nil
		}
		ratio := r.k
		if ratio == 0 {
			ratio = 1
		}
		counts := make([]bool, len(wins))
		for i, w := range wins {
			counts[i] = w.Err == nil && heardIn(w, subLang)
		}
		words := wordTimings(wins, counts)
		starts, why := refineStarts(wins, anchorsFor(cands, wins, counts, ratio, words), durMs)
		if len(starts) == 0 {
			return wins, nil
		}
		usable := 0
		for i, st := range starts {
			if added == refineMaxWindows {
				break
			}
			added++
			k.logf("%s: %s; extra window %d at %s", who, why[i], added, srtStamp(st))
			w := k.window(ctx, fmt.Sprintf("%s, extra window %d", who, added), v, t, st, durMs, lang)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if errors.Is(w.Err, errASRTimeout) {
				return nil, w.Err
			}
			// Timed by words only when this window has them too, as the
			// fit will time it.
			if w.Err == nil && heardIn(w, subLang) && len(anchorsFor(cands, []WindowText{w}, []bool{true}, ratio, words && w.Tr.Words)) >= fitMinAnchors {
				usable++
			}
			wins = append(wins, w)
		}
		sort.SliceStable(wins, func(a, b int) bool { return wins[a].BaseMs < wins[b].BaseMs })
		if usable == 0 {
			// The stretches left are quiet: more windows there would hear
			// nothing either.
			return wins, nil
		}
	}
	return wins, nil
}
