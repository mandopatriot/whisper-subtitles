package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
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
// changes. Breaks are fixed only with word timings (fitWithBreaks): with
// phrases the parts are still found, so the subtitle is left alone.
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
// The ends are stricter, since the lines before the first line heard at the
// first part's shift, and after the last heard at the last part's
// (unheardEnds), take that part's shift with nothing to confirm it. One
// window there, or a few lines in quieter ones, is enough for a part that
// stays as it is (keepEnds), and the opening is heard again (confirmOpening).
// Otherwise, where more than breakEndHeardShare of the lines lie there, one
// usable window there that hears another shift leaves the subtitle alone
// (outsideEnd);
// where more than breakMaxUnheardShare do, the subtitle is left alone even
// with no window there at all: a third part no window made out, as where a
// film's last stretch is music, would otherwise be given the shift of the
// part before it. For the end that is only the first limit: it is listened to
// again (confirmEnding), and more than endUnheardShare still unheard stops the
// fix.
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
	// With breaks, at most this share of the lines may lie before the first
	// line heard at the first part's shift, and as much after the last heard
	// at the last part's, where endUnheardShare is stricter in the end. In
	// testing, good fixes had up to 26% there (a film's opening battle no
	// window made out) and a missed third part 38%.
	breakMaxUnheardShare = 0.30
	// Past this share of the lines beyond an end part, one usable window
	// there at another shift leaves the subtitle alone. Closer to the end a
	// lone window is noise as elsewhere: in testing one heard 770 ms off over
	// the last 13% of a subtitle the fix got right, and missed parts lay
	// beyond 26% and 32%.
	//
	// Both shares were tuned on only three harmful fixes, with thin margins
	// on either side. When new testing doesn't settle them, lower them, not
	// raise them: a subtitle left alone is a missed fix, one given the wrong
	// shift is made worse.
	//
	// The opening is looked at again from endMinShare of the lines on
	// (confirmOpening).
	breakEndHeardShare = 0.20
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
// has only two windows and needs a third, heard by confirmParts. A kept one
// is an end that stays as it is on what little was heard there (keepEnds).
type fitSegment struct {
	FirstWin, LastWin int
	OffsetMs          int64
	raw               float64
	wins              []int
	short, kept       bool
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
	for _, g := range segs {
		if !g.kept { // that backs no shift
			r.Inliers += len(g.wins)
		}
	}
	r.Anchors = len(anchors)
	r.OffsetMs = segs[0].OffsetMs
	r.Segments = segs
	r.cands, r.anchors, r.before, r.words = cands, anchors, before, words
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
	// Phrase timings place breaks too roughly: in testing they fixed 2 of
	// 11 subtitles with two breaks and left one with 42% of its lines over
	// a second out. A subtitle heard at different shifts is left alone, and
	// never given one shift for all its parts. The too-few rules above go
	// first, so a check that lost windows is still tried again.
	if !words {
		return fail("parts of the video are heard at different shifts, as in a subtitle made for another cut; breaks are fixed only with word timings")
	}
	if perMin, ok := steadyDrift(segs, anchors, at); ok {
		return fail("the shift drifts steadily, %+d ms a minute, as from a frame rate not tried, rather than changing at breaks", perMin)
	}
	if w, n := contradicted(segs, anchors); n >= 2 {
		return fail("%d windows in %s heard lines at none of the shifts there; it is not given a shift they don't hear", n, w)
	}
	head, tail := unheardEnds(segs, anchors, len(cues))
	n := float64(len(cues))
	for _, e := range []struct {
		last  bool
		lines int
		where string
	}{{false, head, "before the first part"}, {true, tail, "after the last part"}} {
		if float64(e.lines) <= breakEndHeardShare*n {
			continue
		}
		if w, m, g, ok := outsideEnd(segs, anchors, e.last); ok {
			return fail("window %d, %s, heard lines at %+d ms, not at that part's %+d ms, and %d lines (%.0f%%) lie there; the end of the subtitle is not given a shift it doesn't hear", w+1, e.where, m, g, e.lines, 100*float64(e.lines)/n)
		}
	}
	if float64(tail) > breakMaxUnheardShare*n {
		return fail("the last %d lines (%.0f%%) come after the last line heard at the last part's shift, %+d ms, and no window heard them; they are not given a shift nobody heard", tail, 100*float64(tail)/n, segs[len(segs)-1].OffsetMs)
	}
	if float64(head) > breakMaxUnheardShare*n {
		return fail("the first %d lines (%.0f%%) come before the first line heard at the first part's shift, %+d ms, and no window heard them; they are not given a shift nobody heard", head, 100*float64(head)/n, segs[0].OffsetMs)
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

// oddOpening says whether the first usable window of the subtitle lies
// before its first part g and hears fitTolMs or more from g's shift, and at
// which. An odd window after one that agrees with g is noise.
func oddOpening(g fitSegment, anchors []anchor) (heard float64, ok bool) {
	per := windowShifts(anchors)
	for w := range g.FirstWin {
		if m, usable := per[w]; usable {
			return m, math.Abs(m-g.raw) >= fitTolMs
		}
	}
	return 0, false
}

// outsideEnd finds a usable window before the first part (last false) or
// after the last one (last true) whose median is over fitInlierTolMs from
// that part's shift: the lines there would get a shift that window doesn't
// hear. It gives the window, its shift and the part's (rounded to 10 ms),
// the one nearest that end's part first.
func outsideEnd(segs []fitSegment, anchors []anchor, last bool) (w int, heard, part int64, ok bool) {
	per := map[int][]float64{}
	for _, a := range anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	g := segs[0]
	if last {
		g = segs[len(segs)-1]
	}
	ws := make([]int, 0, len(per))
	for w, ds := range per {
		if len(ds) >= fitMinAnchors && (last && w > g.LastWin || !last && w < g.FirstWin) {
			ws = append(ws, w)
		}
	}
	slices.Sort(ws)
	if !last {
		slices.Reverse(ws)
	}
	for _, w := range ws {
		if m := median(per[w]); math.Abs(m-g.raw) > fitInlierTolMs {
			return w, int64(math.Round(m/10) * 10), g.OffsetMs, true
		}
	}
	return 0, 0, 0, false
}

// unheardEnds counts the lines before the first line heard at the first
// part's shift (within fitInlierTolMs, in one of its windows) and after the
// last heard at the last part's. Those lines get that part's shift though no
// window heard them at it.
func unheardEnds(segs []fitSegment, anchors []anchor, nCues int) (head, tail int) {
	firstHeard, lastHeard := -1, -1
	heardAt := func(g fitSegment, a anchor) bool {
		return slices.Contains(g.wins, a.window) && math.Abs(a.d-g.raw) <= fitInlierTolMs
	}
	first, last := segs[0], segs[len(segs)-1]
	for _, a := range anchors {
		if heardAt(first, a) && (firstHeard < 0 || a.first < firstHeard) {
			firstHeard = a.first
		}
		if heardAt(last, a) && a.last > lastHeard {
			lastHeard = a.last
		}
	}
	if firstHeard >= 0 {
		head = firstHeard
	}
	if lastHeard >= 0 {
		tail = nCues - 1 - lastHeard
	}
	return head, tail
}

// confirmOpening hears the opening again when more than endMinShare of the
// lines come before the first one heard at the first part's shift: they
// would take that shift with nothing to confirm it. It hears halfway between
// the windows there, and the very start, most opening lines first. Opening
// lines heard fitTolMs or more from the first part's shift are given back
// (oddPiece), at once when they are right as they are; else other windows
// there may back that shift. Heard at the first part's, only the lines before
// them are left to confirm. Where nothing is made out, they take the shift as
// before.
func (k *checker) confirmOpening(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, cues []Cue, wins []WindowText, r FitResult) (*oddPiece, error) {
	g := r.Segments[0]
	head, _ := unheardEnds(r.Segments, r.anchors, len(cues))
	if r.staysPut(0) || float64(head) <= endMinShare*float64(len(cues)) {
		return nil, nil
	}
	if heard, ok := oddOpening(g, r.anchors); ok {
		return &oddPiece{at: heard}, nil
	}
	var odd *oddPiece
	starts := []int64{0}
	for w := range g.FirstWin {
		starts = append(starts, (wins[w].BaseMs+wins[w+1].BaseMs)/2)
	}
	// lines counts the opening lines that start in the window at st.
	lines := func(st int64) (n int) {
		for _, c := range cues[:head] {
			if ms := r.scale(c.StartMs); ms >= st && ms < st+durMs {
				n++
			}
		}
		return n
	}
	for try := 1; try <= confirmMaxTries && float64(head) > endMinShare*float64(len(cues)) && len(starts) > 0; try++ {
		// head shrinks as lines are confirmed, so the order can change.
		sort.SliceStable(starts, func(a, b int) bool { return lines(starts[a]) > lines(starts[b]) })
		st := starts[0]
		starts = starts[1:]
		if lines(st) < fitMinAnchors {
			break
		}
		name := fmt.Sprintf("%s, opening, extra window %d at %s", who, try, srtStamp(st))
		w := k.window(ctx, name, v, t, st, durMs, lang)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if errors.Is(w.Err, errASRTimeout) {
			return nil, w.Err
		}
		if n, first := lostWindows([]WindowText{w}); n > 0 {
			return nil, fmt.Errorf("%w: an extra window was lost (%v)", errCutOff, first)
		}
		if w.Err != nil {
			k.logf("%s: not heard: %v", name, w.Err)
			continue
		}
		if withoutWords(w, subLang, r.words) {
			return nil, fmt.Errorf("%w: the extra window at %s, in the opening, came back without word timings; breaks are fixed only with word timings", errCutOff, srtStamp(st))
		}
		var ds []float64
		at := head
		if w.Err == nil && heardIn(w, subLang) {
			for _, a := range anchorsFor(r.cands, []WindowText{w}, []bool{true}, r.k, r.words) {
				if a.last >= head {
					continue
				}
				ds = append(ds, a.d)
				if math.Abs(a.d-g.raw) <= fitInlierTolMs {
					at = min(at, a.first)
				}
			}
		}
		if len(ds) < fitMinAnchors {
			k.logf("%s: heard %d opening lines, too few", name, len(ds))
			continue
		}
		m := median(ds)
		k.logf("%s: heard %d opening lines at %+d ms (the first part: %+d ms)", name, len(ds), int64(math.Round(m/10)*10), g.OffsetMs)
		if math.Abs(m-g.raw) >= fitTolMs {
			if odd == nil {
				odd = &oddPiece{at: m}
			}
			odd.wins = append(odd.wins, w)
			if r.k == 1 && betterAsIs(m, float64(g.OffsetMs)) {
				odd.at = m
				return odd, nil
			}
			continue
		}
		head = at
		if odd != nil && r.scale(cues[head].StartMs) < odd.wins[0].BaseMs {
			odd = nil // after lines heard at the first part's shift: noise
		}
	}
	if share := float64(head) / float64(len(cues)); odd == nil && share > endMinShare {
		k.logf("%s: the first %d lines (%.0f%%) take the first part's shift, %+d ms, and no window heard them at it", who, head, 100*share, g.OffsetMs)
	}
	return odd, nil
}

// confirmParts hears, for each short part of r, extra windows in its
// stretch (between the parts around it) until one hears fitMinAnchors lines:
// at the part's shift it is the part's third window; at another shift, or
// with no extra window hearing enough, the subtitle is left alone. Where no
// place is left for a window that hears only lines of its own, or those heard
// too few, one may overlap them, and just the lines said where none of them
// listened count. A part at an end that stays as it is (staysPut) needs none.
// It gives the windows it heard, the overlapping ones in ends as well.
func (k *checker) confirmParts(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, cues []Cue, wins []WindowText, ends endWindows, r FitResult) (more []WindowText, err error) {
	if r.k == 0 {
		r.k = 1
	}
	segs := r.Segments
	for i, g := range segs {
		if !g.short || r.staysPut(i) {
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
		var maybe []int64
		for w := lo; w < hi; w++ {
			maybe = append(maybe, (wins[w].BaseMs+wins[w+1].BaseMs)/2)
		}
		// The first part's stretch runs from the start of the video and the
		// last part's to its end, past the usual windows.
		if i == 0 {
			for st := wins[0].BaseMs - durMs; st >= 0; st -= durMs {
				maybe = append(maybe, st)
			}
		}
		if i == len(segs)-1 {
			for st := wins[len(wins)-1].endMs(durMs); st+durMs <= v.Duration(); st += durMs {
				maybe = append(maybe, st)
			}
		}
		var starts []int64
		for _, st := range maybe {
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
		known := linesOf(r.anchors) // those a window heard
		spans := slices.Clone(wins)
		said := func(ms int64) int64 { return r.scale(ms) + int64(math.Round(g.raw)) }
		// ask hears the window at st. Of one that overlaps another only the
		// lines said where no window has listened count (fresh): one that was
		// missed there and is made out now is the same speech. One in ends was
		// heard already.
		ask := func(st int64, fresh bool) error {
			tries++
			name := fmt.Sprintf("%s, part %d, extra window %d at %s", who, i+1, tries, srtStamp(st))
			w, had := ends[st]
			if !had {
				w = k.window(ctx, name, v, t, st, durMs, lang)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if errors.Is(w.Err, errASRTimeout) {
				return w.Err
			}
			if n, first := lostWindows([]WindowText{w}); n > 0 {
				return fmt.Errorf("%w: an extra window was lost (%v)", errCutOff, first)
			}
			if fresh {
				ends[st] = w
			}
			before := spans
			spans, more = append(spans, w), append(more, w) // not asked again, heard or not
			if w.Err != nil {
				k.logf("%s: not heard: %v", name, w.Err)
				return nil
			}
			if withoutWords(w, subLang, r.words) {
				return fmt.Errorf("%w: the extra window at %s, in part %d, came back without word timings; breaks are fixed only with word timings", errCutOff, srtStamp(st), i+1)
			}
			var as []anchor
			if heardIn(w, subLang) {
				as = anchorsFor(r.cands, []WindowText{w}, []bool{true}, r.k, r.words)
			}
			what := "lines"
			if fresh {
				what = "new lines"
				as = slices.DeleteFunc(as, func(a anchor) bool {
					return known[a.first] || known[a.last] || listened(cues[a.first], before, durMs, said) || listened(cues[a.last], before, durMs, said)
				})
			}
			maps.Copy(known, linesOf(as))
			if len(as) < fitMinAnchors {
				k.logf("%s: heard %d %s, too few", name, len(as), what)
				return nil
			}
			ds := make([]float64, len(as))
			for i, a := range as {
				ds[i] = a.d
			}
			m := median(ds)
			k.logf("%s: heard %d %s, %+d ms between them (%s: %+d ms)", name, len(ds), what, int64(math.Round(m/10)*10), pair, g.OffsetMs)
			if math.Abs(m-g.raw) > fitInlierTolMs {
				return partError{fmt.Errorf("%w: %s heard lines at %+d ms, but an extra window in that stretch heard them at %+d ms", errRule, pair, g.OffsetMs, int64(math.Round(m/10)*10)), i}
			}
			if fresh { // as many lines as a window of its own needs, at that shift
				at := slices.DeleteFunc(as, func(a anchor) bool { return math.Abs(a.d-g.raw) > fitInlierTolMs })
				if n := len(at); n < fitMinAnchors {
					k.logf("%s: only %d of them at the part's shift", name, n)
					return nil
				}
			}
			backed = true
			return nil
		}
		for _, st := range starts[:min(len(starts), confirmMaxTries)] {
			if err := ask(st, false); err != nil {
				return more, err
			}
			if backed {
				break
			}
		}
		// No room for one that hears only its own, or they heard too few: lines
		// between the part's windows, or beside them at the end it reaches to,
		// are new as well.
		from, to := wins[g.FirstWin].BaseMs, wins[g.LastWin].endMs(durMs)
		if i == 0 {
			from = 0
		}
		if i == len(segs)-1 {
			to = v.Duration()
		}
		for _, st := range slices.Sorted(maps.Keys(ends)) {
			if ms := st + durMs/2; !backed && ms >= from && ms < to {
				if err := ask(st, true); err != nil {
					return more, err
				}
			}
		}
		for !backed && len(ends) < endAsksMax {
			st, ok := freshStart(cues, known, spans, ends, from, to, durMs, v.Duration(), said)
			if !ok {
				break
			}
			if err := ask(st, true); err != nil {
				return more, err
			}
		}
		if !backed {
			return more, partError{fmt.Errorf("%w: only %s heard lines at %+d ms, and %d extra windows there heard too few to back them", errRule, pair, g.OffsetMs, tries), i}
		}
	}
	return more, nil
}

// endAsksMax is how many windows a check may ask beyond the others to settle
// what an end or a short part of the subtitle is heard at (freshStart).
const endAsksMax = 3

// endWindows are those of one check, by where they start. Kept for when the
// breaks are placed a second time (fixWithBreaks).
type endWindows map[int64]WindowText

// linesOf gives the lines the anchors matched, by cue.
func linesOf(as []anchor) map[int]bool {
	out := map[int]bool{}
	for _, a := range as {
		out[a.first], out[a.last] = true, true
	}
	return out
}

// listened says whether one of wins reaches over the whole of line c, whether
// it was made out there or not. said is when a line is spoken.
func listened(c Cue, wins []WindowText, durMs int64, said func(ms int64) int64) bool {
	a, b := said(c.StartMs), said(c.EndMs)
	return slices.ContainsFunc(wins, func(w WindowText) bool { return a >= w.BaseMs && b <= w.endMs(durMs) })
}

// freshStart gives where a window holds the most lines that are said between
// from and to and that nobody has listened to: none of them is known (heard),
// and no window of wins reaches over it. It may overlap those. said is when a
// line is spoken. A place in ends isn't given again. ok is false when fitMinAnchors of them fit in no window.
func freshStart(cues []Cue, known map[int]bool, wins []WindowText, ends endWindows, from, to, durMs, videoMs int64, said func(ms int64) int64) (start int64, ok bool) {
	var ts [][2]int64
	for i, c := range cues {
		a, b := said(c.StartMs), said(c.EndMs)
		if known[i] || a < from || b > min(to, videoMs) || len(tokens(c.Text)) < fitMinTokens ||
			listened(c, wins, durMs, said) {
			continue
		}
		ts = append(ts, [2]int64{a, b})
	}
	most := fitMinAnchors - 1
	for _, x := range ts {
		for _, st := range []int64{x[0] - saidSlackMs, x[1] + saidSlackMs - durMs} {
			st = max(0, min(st, videoMs-durMs))
			if _, had := ends[st]; had {
				continue
			}
			n := 0
			for _, y := range ts {
				if y[0] >= st && y[1] <= st+durMs {
					n++
				}
			}
			if n > most {
				start, ok, most = st, true, n
			}
		}
	}
	return start, ok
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
	part := 0 // the part before the break being placed, for the refusals
	rule := func(f string, a ...any) error {
		return partError{fmt.Errorf("%w: %s", errRule, fmt.Sprintf(f, a...)), part}
	}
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
		part = s - 1
		a, b := segs[s-1], segs[s]
		if a.OffsetMs == b.OffsetMs {
			continue // both stay as they are, so nothing changes between them
		}
		lo, hi := float64(wins[a.LastWin].BaseMs), float64(wins[b.FirstWin].endMs(durMs))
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
		// A usual window between the parts is judged as a probe is: a part
		// of its own that only one window heard is no noise when that
		// window's lines agree.
		_, _, odd := add(r.anchors)
		for w := a.LastWin + 1; w < b.FirstWin; w++ {
			var own []anchor
			for _, x := range odd {
				if x.window == w {
					own = append(own, x)
				}
			}
			if n, at := thirdShift(own, a.raw, b.raw); n > 0 {
				return nil, rule("break %d: the window at %s heard %d lines at a third shift, %+d ms", s, srtStamp(wins[w].BaseMs), n, at)
			}
		}
		// heardSpans are the stretches of video some window has heard, and
		// heardWins those windows, for the lines no anchor settles.
		var heardSpans [][2]float64
		var heardWins []WindowText
		var quiet []WindowText // those nobody spoke in
		var blank []WindowText // those with words, and none of a line's
		for w := a.LastWin; w <= b.FirstWin; w++ {
			if silent(wins[w]) {
				quiet = append(quiet, wins[w])
			}
			switch {
			case wins[w].Err == nil && heardIn(wins[w], subLang):
				heardSpans = append(heardSpans, [2]float64{float64(wins[w].BaseMs), float64(wins[w].endMs(durMs))})
				heardWins = append(heardWins, wins[w])
				if !slices.ContainsFunc(r.anchors, func(x anchor) bool { return x.window == w }) {
					blank = append(blank, wins[w])
				}
			case r.unsureWithoutWords(wins[w]): // a probe may hear it with them
			case r.heardUnsure(wins[w], a.raw, b.raw):
				// The fit left this one out, so its lines aren't in r.anchors.
				add(anchorsFor(r.cands, wins[w:w+1], []bool{true}, r.k, r.words))
				heardSpans = append(heardSpans, [2]float64{float64(wins[w].BaseMs), float64(wins[w].endMs(durMs))})
				heardWins = append(heardWins, wins[w])
			case noSureSpeech(wins[w]):
				heardSpans = append(heardSpans, [2]float64{float64(wins[w].BaseMs), float64(wins[w].endMs(durMs))})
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
		// stray holds the lines taken as misheard (strayLines): their
		// cue order puts them among the other shift's lines.
		var stray map[int]bool
		// Nearer shifts don't tell each line apart surely. But where both
		// move their lines further than the two lie apart, a line on the
		// wrong side still ends nearer its speech than it is now.
		apart := math.Abs(a.raw - b.raw)
		if r.k == 1 && min(math.Abs(a.raw), math.Abs(b.raw)) > apart {
			apart = max(apart, fitTolMs)
		}
		bracket := func() error {
			lastA, firstB = nil, nil
			sides := make([]int, len(pool))
			order := make([]int, len(pool))
			for i, m := range pool {
				sides[i], order[i] = m.side, int(cues[m.first].StartMs)
			}
			stray = strayLines(sides, order, apart)
			for i := range pool {
				m := &pool[i]
				if stray[i] {
					continue
				}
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
		// alone gives the stretch past a line at the change that is the only
		// one at its shift there: the next line at that shift comes after a
		// stretch no window has heard. Misheard, it would put the break
		// there, minutes from the real one, so the stretch is heard first,
		// from beside the line.
		alone := func() (from, to float64, start int64, side int) {
			nextB, prevA := math.Inf(1), math.Inf(-1)
			for i, m := range pool {
				switch {
				case stray[i]:
				case m.side == 1 && m.first != firstB.first && m.at > firstB.at:
					nextB = min(nextB, m.at)
				case m.side == 0 && m.first != lastA.first && m.at < lastA.at:
					prevA = max(prevA, m.at)
				}
			}
			if !math.IsInf(nextB, 1) {
				if _, _, open := unheard(firstB.at, nextB); open {
					return firstB.at, nextB, int64(firstB.at), 1
				}
			}
			if !math.IsInf(prevA, -1) {
				if _, _, open := unheard(prevA, lastA.at); open {
					return prevA, lastA.at, max(int64(lastA.at)-durMs, int64(prevA)), 0
				}
			}
			return 0, 0, 0, -1
		}
		// The probes past a lone line, by its side, have an allowance of
		// their own: they never use up the search for the change.
		var lone [2]int
		for probe := 1; ; probe++ {
			from, to := lastA.at, firstB.at
			start := max(int64((from+to)/2)-durMs/2, int64(from))
			n := probe - lone[0] - lone[1]
			most := min(max(breakMaxProbes, int(math.Ceil((to-from)/float64(durMs)))+1), breakMaxProbesLong)
			if bracketHeard() {
				var side int
				if from, to, start, side = alone(); side < 0 {
					break
				}
				lone[side]++
				n, most = lone[side], breakMaxProbesLong
			}
			if n > most {
				return nil, rule("break %d: after %d probe windows, the shift still changes somewhere in %s to %s", s, probe-1, srtStamp(int64(from)), srtStamp(int64(to)))
			}
			if probed[start] {
				// This place was heard and told nothing new: hear the
				// widest stretch not heard yet from its start, so it is
				// heard whole when shorter than a window and filled
				// without holes when longer.
				glo, _, open := unheard(from, to)
				if !open {
					break
				}
				start = max(int64(glo), int64(from))
				if probed[start] {
					return nil, rule("break %d: no new place to listen in %s to %s", s, srtStamp(int64(from)), srtStamp(int64(to)))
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
				return nil, fmt.Errorf("%w: a probe window was lost (%v)", errCutOff, first)
			}
			if w.Err != nil {
				// Not silence: the place stays unheard, and the next probe
				// goes elsewhere.
				k.logf("%s: not heard: %v", name, w.Err)
				continue
			}
			var na, nb int
			var other []anchor
			switch {
			case withoutWords(w, subLang, r.words), r.unsureWithoutWords(w):
				return nil, fmt.Errorf("%w: break %d: the probe at %s came back without word timings; breaks are fixed only with word timings", errCutOff, s, srtStamp(start))
			case w.Err == nil && heardIn(w, subLang), r.heardUnsure(w, a.raw, b.raw):
				na, nb, other = add(anchorsFor(r.cands, []WindowText{w}, []bool{true}, r.k, r.words))
				heardSpans = append(heardSpans, [2]float64{float64(w.BaseMs), float64(w.endMs(durMs))})
				heardWins = append(heardWins, w)
			case noSureSpeech(w):
				heardSpans = append(heardSpans, [2]float64{float64(w.BaseMs), float64(w.endMs(durMs))})
			}
			switch {
			case silent(w):
				quiet = append(quiet, w)
				k.logf("%s: heard no speech", name)
			case noSureSpeech(w) && na+nb+len(other) == 0:
				k.logf("%s: heard no speech in a language Whisper is sure of (%s %.2f)", name, w.Tr.Language, w.Tr.Probability)
			default:
				if na+nb+len(other) == 0 && heardIn(w, subLang) {
					blank = append(blank, w)
				}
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
		for i, m := range pool {
			if m.side == 0 && !stray[i] {
				heardA[m.first] = true
			}
		}
		misheard := map[int]bool{} // by line: two windows can hear the same one
		var at []string
		for i, m := range pool {
			if stray[i] && !misheard[m.first] {
				misheard[m.first] = true
				at = append(at, fmt.Sprintf("%s at %+d ms", srtStamp(cues[m.first].StartMs), int64(math.Round(m.d/10)*10)))
			}
		}
		if len(at) > 0 {
			sort.Strings(at)
			k.logf("%s: break %d: %d lines heard at the other shift among the lines at their own, taken as misheard: %s", who, s, len(at), strings.Join(at, ", "))
		}
		// A match of two merged lines proves only its first line's shift.
		// Lines between the last one heard at a's shift and the first at
		// b's that no anchor settles are looked for, loosely, at both.
		// Loose matches are protected like anchors: one at a's shift is never
		// left out, and each must move with the shift it was said at.
		// But one of them alone among lines at the other shift is a slip
		// (looseSlip), and moves with those.
		lastSaidA, firstSaidB := lastA.first, firstB.first
		saidA, saidB := map[int]bool{}, map[int]bool{}
		loose := make([]int, firstB.first) // by line: 0 for a, 1 for b, -1 for neither
		for c := range loose {
			loose[c] = -1
			if c > lastA.first {
				loose[c] = saidAt(cues[c], heardWins, r.k, a.raw, b.raw)
			}
		}
		if len(misheard) == 0 { // a second line that disagrees, and the place isn't clear
			sides, order := make([]int, len(pool)), make([]int, len(pool))
			for i, m := range pool {
				sides[i], order[i] = m.side, m.first
			}
			if c := looseSlip(sides, order, loose, apart); c >= 0 {
				k.logf("%s: break %d: the line at %s, heard loosely at the other shift among the lines at their own, taken as misheard", who, s, srtStamp(cues[c].StartMs))
				loose[c] = -1 // heard at neither, so it counts as unconfirmed
			}
		}
		for c := lastA.first + 1; c < firstB.first; c++ {
			switch loose[c] {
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
		between := cues[lastSaidA+1 : firstSaidB]
		unsaid := func(ws ...WindowText) int { return r.unsaid(between, ws, a.OffsetMs, b.OffsetMs, durMs) }
		// Told a language, the server writes down a scene in another one as
		// words of the one it was told, and no line matches them. Where the
		// windows like that hold enough of these lines together (one alone
		// can't when the shift changes by more than a window), the one with
		// the most at either shift is asked again without a language. When it
		// is another one, they all are; when it isn't, that window is out and
		// the rest are looked at. Noise it can't place in a language is no
		// such scene, and where a server that says 1 for everything named one,
		// a second window has to name the same.
		named := map[string]bool{}
		unasked := slices.Clone(blank)
		for n := 0; n < breakAskMax && lang != "" && len(unasked) > 0 && unsaid(quiet...) < breakUnconfirmedWarn &&
			unsaid(slices.Concat(quiet, blank)...) >= breakUnconfirmedWarn; n++ {
			holds := func(w WindowText) (n int) {
				for _, c := range between {
					for _, off := range []int64{a.OffsetMs, b.OffsetMs} {
						if r.scale(c.StartMs)+off >= w.BaseMs && r.scale(c.EndMs)+off <= w.endMs(durMs) {
							n++
						}
					}
				}
				return n
			}
			most := slices.MaxFunc(unasked, func(x, y WindowText) int { return cmp.Compare(holds(x), holds(y)) })
			w, err := k.askOpen(ctx, fmt.Sprintf("%s, break %d", who, s), v, t, most, durMs)
			if err != nil {
				return nil, err
			}
			if w.Err != nil {
				break // it says nothing, and the next one would hardly do better
			}
			same := func(x WindowText) bool { return x.BaseMs == most.BaseMs }
			unasked = slices.DeleteFunc(unasked, same)
			tongue := media.BaseLanguage(w.Tr.Language)
			switch {
			case silent(w):
				quiet = append(quiet, most)
				blank = slices.DeleteFunc(blank, same)
			case heardIn(w, subLang) || noSureSpeech(w):
				blank = slices.DeleteFunc(blank, same)
			case w.Tr.Probability < 1 || tongue != "" && named[tongue]:
				quiet, blank, unasked = append(quiet, blank...), nil, nil
			default:
				named[tongue] = true
			}
		}
		if n := unsaid(quiet...); n >= breakUnconfirmedWarn {
			part = -1 // no fix without this break goes out instead
			return nil, rule("break %d: nobody was heard saying %d of the lines between %s and %s where they should be said, so nothing tells where the shift changes", s, n,
				srtStamp(cues[lastSaidA].StartMs), srtStamp(cues[firstSaidB].StartMs))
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
		// Lines taken as misheard move with a shift no window heard them
		// at: they count as unconfirmed in the report too.
		if o := outcomeOf(ctx); unconfirmed+len(misheard) > o.Unconfirmed {
			o.Unconfirmed = unconfirmed + len(misheard)
		}
		k.logf("%s: break %d from %s: %+d ms to %+d ms (last line heard at %s, first at %s; %d lines between them unconfirmed)", who, s, srtStamp(from),
			a.OffsetMs, b.OffsetMs, srtStamp(cues[lastA.first].StartMs), srtStamp(cues[firstB.first].StartMs), unconfirmed)
		if unconfirmed >= breakUnconfirmedWarn {
			k.logf("%s: break %d: %d lines from %s to %s were heard at neither shift, so where the shift changes among them is a guess; worth checking by eye", who, s,
				unconfirmed, srtStamp(cues[lastA.first+1].StartMs), srtStamp(cues[firstB.first-1].StartMs))
		}
		for i, m := range pool {
			if !stray[i] {
				heard[s-1+m.side][m.first] = true
			}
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
		part = i
		for c := range heard[i] {
			if to := plan[segmentAt(plan, cues[c].StartMs)].OffsetMS; to != segs[i].OffsetMs {
				return nil, rule("the line at %s was heard at %+d ms but would move by %+d ms", srtStamp(cues[c].StartMs), segs[i].OffsetMs, to)
			}
			if gone[c] {
				return nil, rule("the line at %s was heard in the audio but would be left out at a break", srtStamp(cues[c].StartMs))
			}
		}
	}
	part = -1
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

// Lines heard near a break at its two shifts change shift at one place in
// the subtitle's order: every line at the first shift comes before every
// line at the second. Real word timings misplace a line now and then (a
// cue that starts with a sound tag, its words said a second or more after
// it begins), so a line among the other shift's lines need not mean the
// two are mixed. strayLines takes such lines as misheard when the place
// the shift changes is still clear:
//   - the two shifts are at least fitTolMs apart, so each line is told
//     apart surely, or a line on the wrong side does no harm (placeBreaks);
//   - one place in the order leaves the fewest lines on the wrong side,
//     and no other ties it, so the misheard lines are known;
//   - those are at most breakMaxStrays, and at most breakStrayShare of
//     the lines;
//   - no two of them are next to each other in the order: two or more in
//     a row are a piece heard at the other shift, not a slip.
//
// Otherwise the lines are left as they are, and lines mixed together leave
// the subtitle alone, as before.
const (
	breakMaxStrays  = 2
	breakStrayShare = 0.10
)

// strayLines gives, for lines with side 0 or 1 at order[i] (when the cue
// starts), the ones taken as misheard (by index), or none. A line two
// windows heard at the same shift counts once. sep is how far apart the
// two shifts are.
func strayLines(side, order []int, sep float64) map[int]bool {
	if sep < fitTolMs {
		return nil
	}
	same := map[[2]int][]int{}
	var idx []int
	for i := range side {
		l := [2]int{order[i], side[i]}
		if same[l] == nil {
			idx = append(idx, i)
		}
		same[l] = append(same[l], i)
	}
	n := len(idx)
	sort.SliceStable(idx, func(a, b int) bool { return order[idx[a]] < order[idx[b]] })
	// For each place p the shift could change (before idx[p]), the lines
	// on the wrong side: at the second shift before it (ones), at the
	// first from it on (zerosAfter).
	ones, zerosAfter := 0, 0
	for _, i := range idx {
		if side[i] == 0 {
			zerosAfter++
		}
	}
	best, bestAt, ties := n+1, -1, 0
	for p := 0; p <= n; p++ {
		if p > 0 {
			if side[idx[p-1]] == 1 {
				ones++
			} else {
				zerosAfter--
			}
			if p < n && order[idx[p]] == order[idx[p-1]] {
				continue // lines of one cue stay on one side
			}
		}
		switch w := ones + zerosAfter; {
		case w < best:
			best, bestAt, ties = w, p, 0
		case w == best:
			ties++
		}
	}
	if best == 0 || ties > 0 || best > breakMaxStrays || float64(best) > breakStrayShare*float64(n) {
		return nil
	}
	out := map[int]bool{}
	prev := false
	for p, i := range idx {
		wrong := p < bestAt && side[i] == 1 || p >= bestAt && side[i] == 0
		if wrong && prev {
			return nil
		}
		if wrong {
			for _, j := range same[[2]int{order[i], side[i]}] {
				out[j] = true
			}
		}
		prev = wrong
	}
	return out
}

// looseSlip gives the one line heard only loosely (loose, by line: saidAt)
// that is taken as misheard, or -1. The surely heard lines at a break (side
// 0 or 1 at line order[i]) and the loose ones between them are looked at
// together, by strayLines' own test: so at least two others between the
// place the shift changes and the line say it is wrong, and it is at most
// breakStrayShare of all. Two such lines are no slip: they can be a piece.
func looseSlip(side, order, loose []int, sep float64) int {
	side, order = slices.Clone(side), slices.Clone(order)
	sure := len(side)
	for c, i := range loose {
		if i >= 0 {
			side, order = append(side, i), append(order, c)
		}
	}
	out := strayLines(side, order, sep)
	if len(out) != 1 {
		return -1
	}
	for i := range out {
		if i >= sure {
			return order[i]
		}
	}
	return -1
}

// breakUnconfirmedWarn is how many unconfirmed lines at a break get a log
// line of their own, to check by eye. With as many where nobody spoke
// (unsaid), no break is placed.
const breakUnconfirmedWarn = 5

// breakAskMax is how many windows at one break are asked again without a
// language: each is another piece of sound for the server.
const breakAskMax = 4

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

// unsaid counts the lines with words that lie, at shift a and at shift b, in
// a window nobody spoke in (quiet). The server missed them, or nobody says
// them: either way the break could go anywhere among them. Sung lines don't
// count, since a song can come back as silence from a server that works.
func (r FitResult) unsaid(lines []Cue, quiet []WindowText, a, b, durMs int64) (n int) {
	in := func(c Cue, off int64) bool {
		return slices.ContainsFunc(quiet, func(w WindowText) bool {
			return r.scale(c.StartMs)+off >= w.BaseMs && r.scale(c.EndMs)+off <= w.endMs(durMs)
		})
	}
	for _, c := range lines {
		if len(tokenList(c.Text)) > 0 && !strings.ContainsAny(c.Text, refNotes) && in(c, a) && in(c, b) {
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
//
// The segment's start and end mislead where it holds several lines (it can
// cover both places, or stop short of its last line), and where one line was
// heard as two (the second half is at the other shift's place). So where
// segments' words say when the line begins (beginsAt) and it is near one
// shift's place only, that is the shift. Not where the shifts are too close
// to tell by it (under twice fitInlierTolMs).
func saidAt(c Cue, heard []WindowText, k, a, b float64) int {
	line := candidates([]Cue{c})[0]
	want := line.toks
	if len(want) == 0 {
		return -1
	}
	// Where words say the line begins, and the best share of its words heard
	// where each shift puts it.
	var told [2]bool
	var share [2]float64
	for _, w := range heard {
		for _, sg := range w.Tr.Segments {
			n, j := overlap(want, tokens(sg.Text))
			if j < saidMinJaccard {
				continue
			}
			if at, ok := beginsAt(sg.Words, line); ok && math.Abs(a-b) >= 2*fitInlierTolMs {
				if i := side(float64(w.BaseMs)+at*1000-k*float64(c.StartMs), a, b); i >= 0 {
					told[i] = true
				}
			}
			s0, s1 := float64(w.BaseMs)+sg.Start*1000, float64(w.BaseMs)+sg.End*1000
			for i, off := range []float64{a, b} {
				if t := k*float64(c.StartMs) + off; t >= s0-saidSlackMs && t <= s1 {
					share[i] = max(share[i], float64(n)/float64(len(want)))
				}
			}
		}
	}
	if told[0] != told[1] {
		return slices.Index(told[:], true)
	}
	switch {
	case share[0] >= saidMinShare && share[0] > share[1]:
		return 0
	case share[1] >= saidMinShare && share[1] > share[0]:
		return 1
	}
	return -1
}

// beginsAt is when a segment's words say a line begins (leadWord), if they
// tell. Another line can begin the same way: the beginning must come only
// once, and half the words from there on, as many as the line has, must be
// the line's. One word alone never tells.
func beginsAt(words []Word, line cueCand) (float64, bool) {
	first, ok := leadWord(words, line.lead)
	if !ok || len(line.lead) < 2 {
		return 0, false
	}
	rest := words[slices.Index(words, first):]
	if _, again := leadWord(rest[1:], line.lead); again {
		return 0, false
	}
	var from strings.Builder
	for _, w := range rest[:min(len(rest), len(line.toks))] {
		from.WriteString(w.Word + " ")
	}
	said := tokens(from.String())
	n, _ := overlap(said, line.toks)
	return first.Start, 2*n >= len(said)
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
// is heard as well: no line of the subtitle is said there, unless it is
// heardUnsure. Speech Whisper is sure is another language is not (heardIn
// and this are both false), so a stretch in another language is never taken
// for one where nothing is said.
func noSureSpeech(w WindowText) bool {
	return silent(w) || w.Err == nil && w.Tr.Probability < fitLangProbMin
}

// heardUnsure says whether a window with noSureSpeech heard the subtitle's
// lines after all: fitMinAnchors of them, at shift a or at b. Whisper can
// make out every line of a loud scene and still not be sure of its language.
func (r FitResult) heardUnsure(w WindowText, a, b float64) bool {
	if !noSureSpeech(w) {
		return false
	}
	at := map[int]int{}
	for _, x := range anchorsFor(r.cands, []WindowText{w}, []bool{true}, r.k, r.words) {
		at[side(x.d, a, b)]++
	}
	return max(at[0], at[1]) >= fitMinAnchors
}

// unsureWithoutWords says whether a window with noSureSpeech made out the
// subtitle's lines, fitMinAnchors of them, but came back without word timings:
// withoutWords for a loud scene. Its lines can't be placed, and it isn't
// heard as one where nothing is said.
func (r FitResult) unsureWithoutWords(w WindowText) bool {
	return r.words && noSureSpeech(w) && !w.Tr.Words &&
		len(anchorsFor(r.cands, []WindowText{w}, []bool{true}, r.k, false)) >= fitMinAnchors
}

// heardIn says whether a probe window heard the subtitle's language, as
// sure as fitSubtitle asks of a window.
func heardIn(w WindowText, subLang string) bool {
	want := media.BaseLanguage(subLang)
	return want != "" && media.BaseLanguage(w.Tr.Language) == want && w.Tr.Probability >= fitLangProbMin
}

// withoutWords says whether a window heard lines but came back without word
// timings, in a check timed by them (words). Its lines give no anchor, which
// is not the same as nothing said there. Breaks are placed only by word
// timings (fitWithBreaks), and a server that answers again without words
// after a crash (Whisper Pro ASR's fallback) is transient, so the check is
// tried again later, as for a lost window.
func withoutWords(w WindowText, subLang string, words bool) bool {
	return words && w.Err == nil && heardIn(w, subLang) && !w.Tr.Words && !shortWindow(w)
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
