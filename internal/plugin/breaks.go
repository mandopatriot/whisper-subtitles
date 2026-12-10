package plugin

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"whisper-subtitles/internal/media"
)

// Sync with breaks (HolyArrs 1.3.23): a subtitle made for another cut of the
// video, such as an extended one or a recording with the ads cut, is right by
// one shift in one part and by another after a scene the two cuts don't
// share. The windows already tell each part's shift; a break is where it
// changes.
//
// A part counts only when breakMinWindows windows in a row agree on its
// shift, so one noisy window never makes a break, and two parts are one
// unless their shifts differ by the minimum shift (300 ms with word
// timings, 1000 ms with phrases), the same rule as for one offset. Two
// windows in a row that agree, where the windows around them heard too few
// lines, are a part only once an extra window in that stretch agrees too:
// it is the third. Any stretch that two or more of its own windows contradict
// is left alone rather than given a shift they don't hear.
//
// Where the shift changes is then found with probe windows between the two
// parts, halving the stretch each time (or, when the middle was heard and
// told nothing new, hearing the widest stretch no window has), until the
// windows have heard all the audio between the last line heard at one shift
// and the first heard at the next. The lines in between were then not said, or not made out, and the
// break goes in the widest gap between them. HolyArrs moves each line with the break its start falls in, and
// where the shift shrinks it leaves out the lines that would land on the
// part after: no line heard in the audio may be among them.
const (
	breakMinWindows = 3 // windows in a row agreeing on a part's shift
	breakMaxProbes  = 5 // probe windows to find one break, for a short bracket
	// A bracket longer than that many windows, such as a quiet stretch
	// between two parts, gets enough probes to be heard whole, plus one: at
	// most breakMaxProbesLong.
	breakMaxProbesLong = 12
	confirmMaxTries    = 3 // extra windows to find a short part's third
	// A line no anchor settled is said at a shift when saidMinShare of its
	// words are in a segment heard there, starting at most saidSlackMs after.
	saidMinShare   = 0.5
	saidMinJaccard = 0.35
	saidSlackMs    = 1500
	maxBreaks      = 50        // HolyArrs's subtext.MaxBreaks
	maxShiftMs     = 3_600_000 // HolyArrs's subtext.MaxShiftMS: an hour
	gapAfterMs     = 84        // HolyArrs's subtext.MinGapMS
)

// fitSegment is a part of the video heard at one shift: windows FirstWin to
// LastWin, at OffsetMs (rounded to 10 ms; 0 when under the minimum shift).
// raw is the shift as measured, which lines are told apart by. A short part
// has only two windows and needs a third, heard by confirmParts.
type fitSegment struct {
	FirstWin, LastWin int
	OffsetMs          int64
	raw               float64
	wins              []int
	short             bool
}

// segmentize splits the usable windows (those with fitMinAnchors or more
// anchors) into parts heard at one shift each, in order. A run of one window
// is noise and left out; the runs around one are joined again when they
// agree. A run of two, after that, is a short part. Neighbouring parts whose shifts differ by
// less than minShift, or that both round to 0, are one part. It returns one
// part or none when the video has no breaks.
func segmentize(anchors []anchor, nWins int, minShift int64) []fitSegment {
	per := make([][]float64, nWins)
	for _, a := range anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	type win struct {
		w int
		b float64
	}
	type run []win
	runMed := func(r run) float64 {
		bs := make([]float64, len(r))
		for i, x := range r {
			bs[i] = x.b
		}
		return median(bs)
	}
	var runs []run
	for w, ds := range per {
		if len(ds) < fitMinAnchors {
			continue
		}
		x := win{w, median(ds)}
		if n := len(runs); n > 0 && math.Abs(x.b-runMed(runs[n-1])) <= fitInlierTolMs {
			runs[n-1] = append(runs[n-1], x)
			continue
		}
		runs = append(runs, run{x})
	}
	join := func() {
		for i := 1; i < len(runs); {
			if math.Abs(runMed(runs[i-1])-runMed(runs[i])) <= fitInlierTolMs {
				runs[i-1] = append(runs[i-1], runs[i]...)
				runs = append(runs[:i], runs[i+1:]...)
				continue
			}
			i++
		}
	}
	// Leave out each run of one window, join what agrees around it, and
	// again until none is left.
	for {
		one := -1
		for i, r := range runs {
			if len(r) < breakMinWindows-1 {
				one = i
				break
			}
		}
		if one < 0 {
			break
		}
		runs = append(runs[:one], runs[one+1:]...)
		join()
	}
	segs := make([]fitSegment, 0, len(runs))
	for _, r := range runs {
		g := fitSegment{FirstWin: r[0].w, LastWin: r[len(r)-1].w}
		for _, x := range r {
			g.wins = append(g.wins, x.w)
		}
		segs = append(segs, g)
	}
	measure := func(g *fitSegment) {
		in := map[int]bool{}
		for _, w := range g.wins {
			in[w] = true
		}
		var ds []float64
		for _, a := range anchors {
			if in[a.window] {
				ds = append(ds, a.d)
			}
		}
		g.raw = median(ds)
		g.short = len(g.wins) < breakMinWindows
		g.OffsetMs = int64(math.Round(g.raw/10) * 10)
		if abs64(g.OffsetMs) < minShift {
			g.OffsetMs = 0
		}
	}
	for i := range segs {
		measure(&segs[i])
	}
	// Parts that differ by less than the minimum shift are one part.
	for i := 1; i < len(segs); {
		a, b := segs[i-1], segs[i]
		if abs64(int64(math.Round(b.raw-a.raw))) < minShift || a.OffsetMs == b.OffsetMs {
			a.LastWin, a.wins = b.LastWin, append(a.wins, b.wins...)
			measure(&a)
			segs[i-1] = a
			segs = append(segs[:i], segs[i+1:]...)
			continue
		}
		i++
	}
	return segs
}

// fitWithBreaks decides a fit with more than one part. The rules for one
// offset still hold, counted over the parts: enough usable windows, enough
// of them in a part, and enough of the lines heard fitting their part's
// shift. HolyArrs's limits hold too: a shift at 0 and each jump within ten
// minutes, any shift within an hour, and at most maxBreaks breaks.
//
// anchors are timed with r.k; before are those with no frame-rate change,
// for the fit before. With a frame-rate change, the rules for one hold too:
// fitMinInliersFPS agreeing windows and an improvement of fitMinImprove.
//
// at is each window's start in the video, for the drift rule (steadyDrift).
func fitWithBreaks(r FitResult, segs []fitSegment, anchors, before []anchor, cands []cueCand, words bool, minShift int64, cues []Cue, at []int64) FitResult {
	per := map[int]int{}
	for _, a := range anchors {
		per[a.window]++
	}
	segOf := map[int]int{}
	for i, g := range segs {
		for _, w := range g.wins {
			segOf[w] = i
		}
	}
	for _, n := range per {
		if n >= fitMinAnchors {
			r.Usable++
		}
	}
	r.Inliers = len(segOf)
	r.Anchors = len(anchors)
	r.OffsetMs = segs[0].OffsetMs
	r.Segments = segs
	r.cands, r.anchors, r.words = cands, anchors, words
	fits := 0
	for _, a := range anchors {
		if i, ok := segOf[a.window]; ok && math.Abs(a.d-segs[i].raw) <= fitTolMs {
			fits++
		}
	}
	if len(anchors) > 0 {
		r.FitAfter = float64(fits) / float64(len(anchors))
	}
	r.FitBefore = share(before, 0)
	fail := func(f string, a ...any) FitResult {
		r.Reason = fmt.Sprintf(f, a...)
		return r
	}
	tooFew := func(f string, a ...any) FitResult {
		r.TooFew = true
		return fail(f, a...)
	}
	switch {
	case r.Usable < fitMinUsable:
		return tooFew("only %d windows have %d or more matched lines (need %d)", r.Usable, fitMinAnchors, fitMinUsable)
	case r.Inliers < fitMinInliers || float64(r.Inliers) < fitMinInlierShare*float64(r.Usable):
		return tooFew("only %d of %d usable windows are in a part with one shift (need %d and %.0f%%)", r.Inliers, r.Usable, fitMinInliers, fitMinInlierShare*100)
	case r.k != 1 && r.Inliers < fitMinInliersFPS:
		return tooFew("a frame-rate change needs %d agreeing windows, has %d", fitMinInliersFPS, r.Inliers)
	case r.FitAfter < fitMinFitShare:
		return fail("only %.0f%% of matched lines fit their part's shift (need %.0f%%)", r.FitAfter*100, fitMinFitShare*100)
	case r.k != 1 && r.FitAfter-r.FitBefore < fitMinImprove:
		return fail("the frame-rate change improves the fit by only %.2f (need %.2f)", r.FitAfter-r.FitBefore, fitMinImprove)
	case len(segs)-1 > maxBreaks:
		return fail("%d breaks, over HolyArrs's %d", len(segs)-1, maxBreaks)
	case abs64(segs[0].OffsetMs) > fitMaxOffsetMs:
		return fail("the shift at the start, %d ms, is over HolyArrs's %d ms limit", segs[0].OffsetMs, fitMaxOffsetMs)
	}
	if perMin, ok := steadyDrift(segs, anchors, at); ok {
		return fail("the shift drifts steadily, %+d ms a minute, as from a frame rate not tried, rather than changing at breaks", perMin)
	}
	if w, n := contradicted(segs, anchors); n >= 2 {
		return fail("%d windows in %s heard lines at none of the shifts there; it is not given a shift they don't hear", n, w)
	}
	for i := 1; i < len(segs); i++ {
		if d := segs[i].OffsetMs - segs[i-1].OffsetMs; abs64(d) > fitMaxOffsetMs {
			return fail("the jump of %d ms at window %d is over HolyArrs's %d ms limit", d, segs[i].FirstWin+1, fitMaxOffsetMs)
		}
		if abs64(segs[i].OffsetMs) > maxShiftMs {
			return fail("a shift of %d ms is over HolyArrs's %d ms limit", segs[i].OffsetMs, maxShiftMs)
		}
	}
	r.Sync = true
	r.Reason = fmt.Sprintf("every rule holds, with %d breaks to place", len(segs)-1)
	return r
}

// steadyDrift says whether three or more parts are really one steady
// drift: a straight line through every usable window's shift (against its
// start in the video) is within fitInlierTolMs of each. Steps that small and
// that even come from a frame rate not tried, not from scenes added or cut.
// It gives the drift in ms a minute.
func steadyDrift(segs []fitSegment, anchors []anchor, at []int64) (int64, bool) {
	if len(segs) < 3 {
		return 0, false
	}
	per := map[int][]float64{}
	for _, a := range anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	var xs, ys []float64
	for w, ds := range per {
		if len(ds) >= fitMinAnchors && w < len(at) {
			xs, ys = append(xs, float64(at[w])), append(ys, median(ds))
		}
	}
	n := float64(len(xs))
	var mx, my float64
	for i := range xs {
		mx, my = mx+xs[i]/n, my+ys[i]/n
	}
	var sxy, sxx float64
	for i := range xs {
		sxy += (xs[i] - mx) * (ys[i] - my)
		sxx += (xs[i] - mx) * (xs[i] - mx)
	}
	if sxx == 0 {
		return 0, false
	}
	slope := sxy / sxx
	for i := range xs {
		if math.Abs(my+slope*(xs[i]-mx)-ys[i]) > fitInlierTolMs {
			return 0, false
		}
	}
	return int64(math.Round(slope * 60_000)), true
}

// contradicted finds the stretch of the video that the most usable windows
// contradict, and how many do. A window of a part, before the first part,
// after the last or among a part's own windows contradicts it when its
// median is over fitInlierTolMs from the part's shift (a part's run can
// drift so that its own windows do); one between two parts when it is at
// neither. It names the stretch for the log.
func contradicted(segs []fitSegment, anchors []anchor) (string, int) {
	per := map[int][]float64{}
	for _, a := range anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	type stretch struct{ part, gap int } // gap 1: between part and part+1
	count := map[stretch]int{}
	for w, ds := range per {
		if len(ds) < fitMinAnchors {
			continue
		}
		m := median(ds)
		st := stretch{part: len(segs) - 1}
		for i, g := range segs {
			if w <= g.LastWin {
				st = stretch{part: i}
				if i > 0 && w < g.FirstWin {
					st = stretch{part: i - 1, gap: 1}
				}
				break
			}
		}
		g := segs[st.part]
		if st.gap == 1 {
			if side(m, g.raw, segs[st.part+1].raw) >= 0 {
				continue
			}
		} else if math.Abs(m-g.raw) <= fitInlierTolMs {
			continue
		}
		count[st]++
	}
	var worst stretch
	n := 0
	for st, c := range count {
		if c > n || c == n && (st.part < worst.part || st.part == worst.part && st.gap < worst.gap) {
			worst, n = st, c
		}
	}
	if n == 0 {
		return "", 0
	}
	if worst.gap == 1 {
		return fmt.Sprintf("the stretch between the parts at %+d ms and %+d ms", segs[worst.part].OffsetMs, segs[worst.part+1].OffsetMs), n
	}
	return fmt.Sprintf("the stretch of the part at %+d ms", segs[worst.part].OffsetMs), n
}

// confirmParts hears, for each short part of r, extra windows in its
// stretch (between the parts around it) until one hears fitMinAnchors lines:
// at the part's shift it is the part's third window; at another shift, or
// with no extra window hearing enough, the subtitle is left alone.
func (k *checker) confirmParts(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, wins []WindowText, r FitResult) error {
	if r.k == 0 {
		r.k = 1
	}
	segs := r.Segments
	for i, g := range segs {
		if !g.short {
			continue
		}
		lo, hi := 0, len(wins)-1
		if i > 0 {
			lo = segs[i-1].LastWin + 1
		}
		if i < len(segs)-1 {
			hi = segs[i+1].FirstWin - 1
		}
		// Halfway between each two windows in the stretch, nearest the
		// part's own windows first.
		// A window overlapping one already heard would hear the same
		// lines again: it is no separate evidence.
		var starts []int64
		for w := lo; w < hi; w++ {
			st := (wins[w].BaseMs + wins[w+1].BaseMs) / 2
			clear := true
			for _, x := range wins {
				clear = clear && abs64(x.BaseMs-st) >= durMs
			}
			if clear {
				starts = append(starts, st)
			}
		}
		center := (wins[g.FirstWin].BaseMs + wins[g.LastWin].BaseMs) / 2
		sort.SliceStable(starts, func(a, b int) bool { return abs64(starts[a]-center) < abs64(starts[b]-center) })
		pair := fmt.Sprintf("windows %d and %d", g.wins[0]+1, g.wins[1]+1)
		tries, backed := 0, false
		for _, st := range starts {
			if tries == confirmMaxTries {
				break
			}
			tries++
			name := fmt.Sprintf("%s, part %d, extra window %d at %s", who, i+1, tries, srtStamp(st))
			w := k.window(ctx, name, v, t, st, durMs, lang)
			if err := ctx.Err(); err != nil {
				return err
			}
			if errors.Is(w.Err, errASRTimeout) {
				return w.Err
			}
			if n, first := lostWindows([]WindowText{w}); n > 0 {
				return fmt.Errorf("%w: an extra window was lost to the connection (%v)", errCutOff, first)
			}
			var ds []float64
			if w.Err == nil && heardIn(w, subLang) {
				for _, a := range anchorsFor(r.cands, []WindowText{w}, []bool{true}, r.k, r.words) {
					ds = append(ds, a.d)
				}
			}
			if len(ds) < fitMinAnchors {
				k.logf("%s: heard %d lines, too few", name, len(ds))
				continue
			}
			m := median(ds)
			k.logf("%s: heard %d lines, %+d ms between them (%s: %+d ms)", name, len(ds), int64(math.Round(m/10)*10), pair, g.OffsetMs)
			if math.Abs(m-g.raw) > fitInlierTolMs {
				return fmt.Errorf("%w: %s heard lines at %+d ms, but an extra window in that stretch heard them at %+d ms", errRule, pair, g.OffsetMs, int64(math.Round(m/10)*10))
			}
			backed = true
			break
		}
		if !backed {
			return fmt.Errorf("%w: only %s heard lines at %+d ms, and %d extra windows there heard too few to back them", errRule, pair, g.OffsetMs, tries)
		}
	}
	return nil
}

// side tells which of two shifts a line was heard at: 0 for a, 1 for b, -1
// for neither (within fitInlierTolMs, the nearer one).
func side(d, a, b float64) int {
	da, db := math.Abs(d-a), math.Abs(d-b)
	switch {
	case da <= fitInlierTolMs && da <= db:
		return 0
	case db <= fitInlierTolMs:
		return 1
	}
	return -1
}

// placeBreaks finds where each break of r falls, sending probe windows where
// the windows heard so far leave it open, and gives the breaks to send. An
// error wrapping errRule leaves the subtitle alone; errCutOff and timeouts
// are tried again later.
//
// lang is the language sent with each upload ("" for an untagged track), and
// subLang the subtitle's, which a probe must be heard in to count.
func (k *checker) placeBreaks(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, cues []Cue, wins []WindowText, r FitResult) ([]SyncBreak, error) {
	rule := func(f string, a ...any) error { return fmt.Errorf("%w: %s", errRule, fmt.Sprintf(f, a...)) }
	if r.k == 0 {
		r.k = 1
	}
	segs := r.Segments
	breaks := make([]SyncBreak, 0, len(segs)-1)
	// heard holds, for each part, the lines heard at its shift, by cue.
	heard := make([]map[int]bool, len(segs))
	for i := range heard {
		heard[i] = map[int]bool{}
	}
	for s := 1; s < len(segs); s++ {
		a, b := segs[s-1], segs[s]
		lo, hi := float64(wins[a.LastWin].BaseMs), float64(wins[b.FirstWin].BaseMs+durMs)
		type mark struct {
			anchor
			side int
		}
		var pool []mark
		add := func(as []anchor) (na, nb int, other []anchor) {
			for _, x := range as {
				if x.at < lo || x.at > hi {
					continue
				}
				switch sd := side(x.d, a.raw, b.raw); sd {
				case 0:
					na++
					pool = append(pool, mark{x, sd})
				case 1:
					nb++
					pool = append(pool, mark{x, sd})
				default:
					other = append(other, x)
				}
			}
			return
		}
		add(r.anchors)
		// heardSpans are the stretches of video some window has heard, and
		// heardWins those windows, for the lines no anchor settles.
		var heardSpans [][2]float64
		var heardWins []WindowText
		for w := a.LastWin; w <= b.FirstWin; w++ {
			switch {
			case wins[w].Err == nil && heardIn(wins[w], subLang):
				heardSpans = append(heardSpans, [2]float64{float64(wins[w].BaseMs), float64(wins[w].BaseMs + durMs)})
				heardWins = append(heardWins, wins[w])
			case noSureSpeech(wins[w]):
				heardSpans = append(heardSpans, [2]float64{float64(wins[w].BaseMs), float64(wins[w].BaseMs + durMs)})
			}
		}
		covered := func(from, to float64) bool {
			for _, h := range heardSpans {
				if h[0] <= from && to <= h[1] {
					return true
				}
			}
			return false
		}
		// unheard gives the widest stretch of from to to that no window
		// has heard, or ok false when they heard all of it between them.
		// Holes up to saidSlackMs don't count: a window's start is its
		// first block's, a little off the one asked for, so two windows
		// meant to meet can leave a sliver no line could hide in.
		unheard := func(from, to float64) (lo, hi float64, ok bool) {
			spans := append([][2]float64(nil), heardSpans...)
			sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
			at := from
			for _, h := range spans {
				if h[0] > at && min(h[0], to)-at > hi-lo {
					lo, hi = at, min(h[0], to)
				}
				at = max(at, h[1])
				if at >= to {
					break
				}
			}
			if at < to && to-at > hi-lo {
				lo, hi = at, to
			}
			return lo, hi, hi-lo > saidSlackMs
		}
		var lastA, firstB *mark
		bracket := func() error {
			lastA, firstB = nil, nil
			for i := range pool {
				m := &pool[i]
				if m.side == 0 && (lastA == nil || m.at > lastA.at) {
					lastA = m
				}
				if m.side == 1 && (firstB == nil || m.at < firstB.at) {
					firstB = m
				}
			}
			if lastA == nil || firstB == nil {
				return rule("break %d: no line near it was heard at both shifts", s)
			}
			if lastA.at > firstB.at || lastA.first >= firstB.first {
				return rule("break %d: lines heard at %+d ms and %+d ms are mixed together, so there is no one place the shift changes", s, a.OffsetMs, b.OffsetMs)
			}
			return nil
		}
		if err := bracket(); err != nil {
			return nil, err
		}
		probed := map[int64]bool{}
		// Heard once one window covers the bracket, or the windows heard so
		// far cover it between them.
		bracketHeard := func() bool {
			_, _, open := unheard(lastA.at, firstB.at)
			return covered(lastA.at, firstB.at) || !open
		}
		for probe := 1; !bracketHeard(); probe++ {
			if probe > min(max(breakMaxProbes, int(math.Ceil((firstB.at-lastA.at)/float64(durMs)))+1), breakMaxProbesLong) {
				return nil, rule("break %d: after %d probe windows, the shift still changes somewhere in %s to %s", s, probe-1, srtStamp(int64(lastA.at)), srtStamp(int64(firstB.at)))
			}
			start := max(int64((lastA.at+firstB.at)/2)-durMs/2, int64(lastA.at))
			if probed[start] {
				// The middle was heard and told nothing new: hear the
				// widest stretch not heard yet from its start, so it is
				// heard whole when shorter than a window and filled
				// without holes when longer.
				glo, _, open := unheard(lastA.at, firstB.at)
				if !open {
					break
				}
				start = max(int64(glo), int64(lastA.at))
				if probed[start] {
					return nil, rule("break %d: no new place to listen in %s to %s", s, srtStamp(int64(lastA.at)), srtStamp(int64(firstB.at)))
				}
			}
			probed[start] = true
			name := fmt.Sprintf("%s, break %d, probe %d at %s", who, s, probe, srtStamp(start))
			w := k.window(ctx, name, v, t, start, durMs, lang)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if errors.Is(w.Err, errASRTimeout) {
				return nil, w.Err
			}
			if n, first := lostWindows([]WindowText{w}); n > 0 {
				return nil, fmt.Errorf("%w: a probe window was lost to the connection (%v)", errCutOff, first)
			}
			var na, nb int
			var other []anchor
			switch {
			case w.Err == nil && heardIn(w, subLang):
				na, nb, other = add(anchorsFor(r.cands, []WindowText{w}, []bool{true}, r.k, r.words))
				heardSpans = append(heardSpans, [2]float64{float64(w.BaseMs), float64(w.BaseMs + durMs)})
				heardWins = append(heardWins, w)
			case noSureSpeech(w):
				heardSpans = append(heardSpans, [2]float64{float64(w.BaseMs), float64(w.BaseMs + durMs)})
			}
			switch {
			case silent(w):
				k.logf("%s: heard no speech", name)
			case noSureSpeech(w):
				k.logf("%s: heard no speech in a language Whisper is sure of (%s %.2f)", name, w.Tr.Language, w.Tr.Probability)
			default:
				k.logf("%s: heard %d lines at %+d ms, %d at %+d ms, %d at neither", name, na, a.OffsetMs, nb, b.OffsetMs, len(other))
			}
			switch n, at := thirdShift(other, a.raw, b.raw); {
			case n > 0:
				return nil, rule("break %d: the probe at %s heard %d lines at a third shift, %+d ms", s, srtStamp(start), n, at)
			case na+nb == 0:
				continue // what it heard is heard; the next goes elsewhere
			}
			if err := bracket(); err != nil {
				return nil, err
			}
		}
		heardA := map[int]bool{}
		for _, m := range pool {
			if m.side == 0 {
				heardA[m.first] = true
			}
		}
		// A match of two merged lines proves only its first line's shift.
		// Lines between the last one heard at a's shift and the first at
		// b's that no anchor settles are looked for, loosely, at both.
		// Loose matches are protected like anchors: one at a's shift is never
		// left out, and each must move with the shift it was said at.
		lastSaidA, firstSaidB := lastA.first, firstB.first
		saidA, saidB := map[int]bool{}, map[int]bool{}
		for c := lastA.first + 1; c < firstB.first; c++ {
			switch saidAt(cues[c], heardWins, r.k, a.raw, b.raw) {
			case 0:
				saidA[c] = true
				heardA[c] = true
				if c > lastSaidA && c < firstSaidB {
					lastSaidA = c
				}
			case 1:
				saidB[c] = true
				if c < firstSaidB && c > lastSaidA {
					firstSaidB = c
				}
			}
		}
		from, ok := cutBetween(cues, lastSaidA, firstSaidB, a.OffsetMs, b.OffsetMs, heardA, r.scale)
		if !ok && (lastSaidA != lastA.first || firstSaidB != firstB.first) {
			// The loose look misled; the lines matched are surer.
			from, ok = cutBetween(cues, lastA.first, firstB.first, a.OffsetMs, b.OffsetMs, heardA, r.scale)
		}
		if !ok {
			return nil, rule("break %d: every place between %s and %s would leave out a line heard in the audio", s,
				srtStamp(cues[lastA.first].StartMs), srtStamp(cues[firstB.first].StartMs))
		}
		if n := len(breaks); n > 0 && from <= breaks[n-1].FromMS {
			return nil, rule("break %d falls before break %d", s, s-1)
		}
		breaks = append(breaks, SyncBreak{FromMS: from, OffsetMS: b.OffsetMs})
		unconfirmed := unconfirmedBetween(lastA.first, firstB.first, saidA, saidB)
		if o := outcomeOf(ctx); unconfirmed > o.Unconfirmed {
			o.Unconfirmed = unconfirmed
		}
		k.logf("%s: break %d from %s: %+d ms to %+d ms (last line heard at %s, first at %s; %d lines between them unconfirmed)", who, s, srtStamp(from),
			a.OffsetMs, b.OffsetMs, srtStamp(cues[lastA.first].StartMs), srtStamp(cues[firstB.first].StartMs), unconfirmed)
		if unconfirmed >= breakUnconfirmedWarn {
			k.logf("%s: break %d: %d lines from %s to %s were heard at neither shift, so where the shift changes among them is a guess; worth checking by eye", who, s,
				unconfirmed, srtStamp(cues[lastA.first+1].StartMs), srtStamp(cues[firstB.first-1].StartMs))
		}
		for _, m := range pool {
			heard[s-1+m.side][m.first] = true
		}
		for c := range saidA {
			heard[s-1][c] = true
		}
		for c := range saidB {
			heard[s][c] = true
		}
	}
	// Every line heard in a part's windows was heard at that part's shift.
	for i, g := range segs {
		in := map[int]bool{}
		for _, w := range g.wins {
			in[w] = true
		}
		for _, x := range r.anchors {
			if in[x.window] && math.Abs(x.d-g.raw) <= fitInlierTolMs {
				heard[i][x.first] = true
			}
		}
	}
	plan := append([]SyncBreak{{0, segs[0].OffsetMs}}, breaks...)
	gone, cut := dropsFor(cues, plan, r.scale)
	for i := range segs {
		for c := range heard[i] {
			if seg := segmentAt(plan, cues[c].StartMs); seg != i {
				return nil, rule("the line at %s was heard at %+d ms but would move by %+d ms", srtStamp(cues[c].StartMs), segs[i].OffsetMs, plan[seg].OffsetMS)
			}
			if gone[c] {
				return nil, rule("the line at %s was heard in the audio but would be left out at a break", srtStamp(cues[c].StartMs))
			}
		}
	}
	neg := 0
	for _, c := range cues {
		if r.scale(c.StartMs)+plan[segmentAt(plan, c.StartMs)].OffsetMS < 0 {
			neg++
		}
	}
	if neg > fitMaxNegativeCues {
		return nil, rule("the breaks would move %d lines before the start (at most %d)", neg, fitMaxNegativeCues)
	}
	dropped, trimmed := 0, 0
	for i := range cues {
		if gone[i] {
			dropped++
		} else if cut[i] {
			trimmed++
		}
	}
	if dropped+trimmed > 0 {
		k.logf("%s: HolyArrs will leave out %d lines and cut %d short where the shift shrinks, none of them heard", who, dropped, trimmed)
	}
	return breaks, nil
}

// breakUnconfirmedWarn is how many unconfirmed lines at a break get a log
// line of their own, to check by eye.
const breakUnconfirmedWarn = 5

// unconfirmedBetween counts the lines after last and before first (the last
// line heard at the earlier shift and the first at the later) that no
// window heard at either shift, not even loosely (saidA, saidB). The break
// goes among them by the gap rules alone, so they may carry the wrong shift.
func unconfirmedBetween(last, first int, saidA, saidB map[int]bool) int {
	n := 0
	for c := last + 1; c < first; c++ {
		if !saidA[c] && !saidB[c] {
			n++
		}
	}
	return n
}

// saidAt tells, loosely, which of two shifts a line no anchor settled was
// said at: 0 for a, 1 for b, -1 when the audio doesn't tell. A line is said
// at a shift when a segment heard where the shift puts it holds saidMinShare
// of its words and shares saidMinJaccard of all words with it (so a few
// common words in a long segment don't count), and not where the other
// shift puts it.
func saidAt(c Cue, heard []WindowText, k, a, b float64) int {
	want := tokens(c.Text)
	if len(want) == 0 {
		return -1
	}
	at := func(off float64) float64 {
		t := k*float64(c.StartMs) + off
		best := 0.0
		for _, w := range heard {
			for _, sg := range w.Tr.Segments {
				s0, s1 := float64(w.BaseMs)+sg.Start*1000, float64(w.BaseMs)+sg.End*1000
				if t < s0-saidSlackMs || t > s1 {
					continue
				}
				n, j := overlap(want, tokens(sg.Text))
				if j >= saidMinJaccard {
					best = max(best, float64(n)/float64(len(want)))
				}
			}
		}
		return best
	}
	sa, sb := at(a), at(b)
	switch {
	case sa >= saidMinShare && sa > sb:
		return 0
	case sb >= saidMinShare && sb > sa:
		return 1
	}
	return -1
}

// thirdShift says whether lines heard at neither shift a nor b agree on a
// shift of their own, clearly apart from both: at least fitMinAnchors of
// them within fitInlierTolMs of their median, which is more than twice that
// from a and b. Each line counts once, however many segments matched it. It
// gives how many and the shift, or 0. Lines just outside the tolerance,
// scattered around a or b, are rough timings, not a part.
func thirdShift(xs []anchor, a, b float64) (int, int64) {
	seen := map[int]bool{}
	var ds []float64
	for _, x := range xs {
		if !seen[x.first] {
			seen[x.first] = true
			ds = append(ds, x.d)
		}
	}
	if len(ds) < fitMinAnchors {
		return 0, 0
	}
	m := median(ds)
	if math.Abs(m-a) <= 2*fitInlierTolMs || math.Abs(m-b) <= 2*fitInlierTolMs {
		return 0, 0
	}
	n := 0
	for _, d := range ds {
		if math.Abs(d-m) <= fitInlierTolMs {
			n++
		}
	}
	if n < fitMinAnchors {
		return 0, 0
	}
	return n, int64(math.Round(m/10) * 10)
}

// silent says whether a window got an answer and Whisper heard no speech in
// it. Silence is heard too: no line is said there at any shift. Whisper
// can't be sure of the language with nothing said, so heardIn would miss it.
func silent(w WindowText) bool {
	return w.Err == nil && len(w.Tr.Segments) == 0
}

// noSureSpeech says whether a window got an answer and heard no speech in a
// language Whisper is sure of: silence, or sound such as music or a battle
// that Whisper writes down as something but can't place in a language. It
// is heard as well: no line of the subtitle is said there. Speech Whisper
// is sure is another language is not (heardIn and this are both false), so
// a stretch in another language is never taken for one where nothing is said.
func noSureSpeech(w WindowText) bool {
	return silent(w) || w.Err == nil && w.Tr.Probability < fitLangProbMin
}

// heardIn says whether a probe window heard the subtitle's language, as
// sure as fitSubtitle asks of a window.
func heardIn(w WindowText, subLang string) bool {
	want := media.BaseLanguage(subLang)
	return want != "" && media.BaseLanguage(w.Tr.Language) == want && w.Tr.Probability >= fitLangProbMin
}

// cutBetween puts a break between line last (said at shift offA) and line
// first (said at offB), at the start of a line after last and up to first.
//
// Where the shift grows, the video has a scene the subtitle lacks, and the
// lines in between are unheard either way: the break goes after the widest
// gap, where a scene most likely changes. Where it shrinks, the subtitle has
// a scene the video lacks, never said, and HolyArrs leaves out the lines just
// before the break: it goes at the latest place, so those are the unsaid
// lines, unless that would leave out a line heard at offA (heardA); then the
// latest place that doesn't. But where a gap between two lines is long
// enough to take the whole shrink, as an ad break in a broadcast's subtitle
// is, the subtitle's extra time is that silence: the break goes after the
// widest such gap, and no line is left out. Either way, lines of sound notes
// alone just before it go with the part after, when that keeps every heard
// line (and, after a silent gap, every line).
//
// scale is the frame-rate change, applied before the shifts (nil: none).
func cutBetween(cues []Cue, last, first int, offA, offB int64, heardA map[int]bool, scale func(int64) int64) (int64, bool) {
	var ms []int
	for m := first; m > last; m-- {
		ms = append(ms, m)
	}
	gap := func(m int) int64 { return cues[m].StartMs - cues[m-1].EndMs }
	widest := func() {
		// Widest gap first; on a tie, the earlier one.
		sort.SliceStable(ms, func(i, j int) bool {
			if gi, gj := gap(ms[i]), gap(ms[j]); gi != gj {
				return gi > gj
			}
			return ms[i] < ms[j]
		})
	}
	drops := func(m int) []bool {
		gone, _ := dropsFor(cues, []SyncBreak{{0, offA}, {cues[m].StartMs, offB}}, scale)
		return gone
	}
	keeps := func(m int) bool {
		gone := drops(m)
		for c := range heardA {
			if gone[c] {
				return false
			}
		}
		return true
	}
	if offB > offA {
		widest()
	} else {
		// A silent gap that takes the whole shrink leaves out no line and
		// cuts none short.
		none := func(m int) bool {
			gone, cut := dropsFor(cues, []SyncBreak{{0, offA}, {cues[m].StartMs, offB}}, scale)
			return !slices.Contains(gone, true) && !slices.Contains(cut, true)
		}
		var silent []int
		for _, m := range ms {
			if none(m) {
				silent = append(silent, m)
			}
		}
		if len(silent) > 0 {
			ms = silent
			widest()
			m := ms[0]
			for m-1 > last && soundOnly(cues[m-1].Text) && none(m-1) {
				m--
			}
			return cues[m].StartMs, true
		}
	}
	for _, m := range ms {
		if ok := keeps(m); !ok {
			continue
		}
		// Lines of sound notes alone just before the break, which no one
		// says, move with the part they lead into when that keeps every
		// heard line.
		for m-1 > last && soundOnly(cues[m-1].Text) && keeps(m-1) {
			m--
		}
		return cues[m].StartMs, true
	}
	return 0, false
}

// soundOnly says whether a line holds only hearing-impaired notes, such as
// (CHUCKLES), [door slams], ♪ or ♫, and no words anyone says.
func soundOnly(text string) bool {
	return len(tokenList(text)) == 0 && strings.ContainsAny(text, "([♪♫")
}

// segmentAt is the index in plan (rising FromMS, the first at 0) of the break
// a line starting at ms moves with, as HolyArrs reads it.
func segmentAt(plan []SyncBreak, ms int64) int {
	return max(0, sort.Search(len(plan), func(i int) bool { return plan[i].FromMS > ms })-1)
}

// dropsFor works out, as HolyArrs's subtext.place does, which lines a
// timing change with plan leaves out and which it cuts short: where the
// shift shrinks, a line before the break that would start at or after
// gapAfterMs before the first line after it is left out, and one that would
// only run past that point is cut short.
// scale is the frame-rate change HolyArrs applies first (nil: none).
func dropsFor(cues []Cue, plan []SyncBreak, scale func(int64) int64) (gone, cut []bool) {
	if scale == nil {
		scale = func(ms int64) int64 { return ms }
	}
	gone, cut = make([]bool, len(cues)), make([]bool, len(cues))
	if len(plan) < 2 {
		return gone, cut
	}
	seg := make([]int, len(cues))
	ns, ne := make([]int64, len(cues)), make([]int64, len(cues))
	for i, c := range cues {
		seg[i] = segmentAt(plan, c.StartMs)
		off := plan[seg[i]].OffsetMS
		ns[i], ne[i] = max(scale(c.StartMs)+off, 0), max(scale(c.EndMs)+off, 0)
	}
	first := make([]int64, len(plan)+1)
	for k := range first {
		first[k] = math.MaxInt64
	}
	for i := range cues {
		first[seg[i]] = min(first[seg[i]], ns[i])
	}
	for k := len(plan) - 1; k >= 0; k-- {
		first[k] = min(first[k], first[k+1])
	}
	for k := 1; k < len(plan); k++ {
		if plan[k].OffsetMS >= plan[k-1].OffsetMS || first[k] == math.MaxInt64 {
			continue
		}
		lim := first[k] - gapAfterMs
		for i := range cues {
			if gone[i] || seg[i] >= k {
				continue
			}
			switch {
			case ns[i] >= lim:
				gone[i] = true
			case ne[i] > lim:
				ne[i] = lim
				cut[i] = true
			}
		}
	}
	return gone, cut
}
