package plugin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"

	"whisper-subtitles/internal/media"
)

// windowShifts is the median shift of each usable window.
func windowShifts(anchors []anchor) map[int]float64 {
	per, out := map[int][]float64{}, map[int]float64{}
	for _, a := range anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	for w, ds := range per {
		if len(ds) >= fitMinAnchors {
			out[w] = median(ds)
		}
	}
	return out
}

// shiftAt is the shift heard in the part around window w, and the one the
// fix gives its lines: 0 for a part close enough to be left as it is.
func (r FitResult) shiftAt(w int) (heard, sent float64) {
	for i, g := range r.Segments {
		if w <= g.LastWin || i == len(r.Segments)-1 {
			return g.raw, float64(g.OffsetMs)
		}
	}
	return float64(r.OffsetMs), float64(r.OffsetMs)
}

// lostPart says whether windows went unheard where no other tells the shift:
// before the first or after the last that agrees with the fix, or two or
// more between such windows. The subtitle may be right there.
func (r FitResult) lostPart(wins []WindowText) bool {
	heard := windowShifts(r.anchors)
	lost, agreed := 0, false
	for i := range wins {
		part, _ := r.shiftAt(i)
		if m, ok := heard[i]; ok && math.Abs(m-part) <= fitInlierTolMs {
			if lost > 1 || lost == 1 && !agreed {
				return true
			}
			lost, agreed = 0, true
		} else if n, _ := unheardWindows(wins[i : i+1]); n > 0 {
			lost++
		}
	}
	return lost > 0
}

// askedEnds are the usable windows ws from each end inwards, up to the
// first that agrees with its part, one keepEnds gave a part of its own aside.
func (r FitResult) askedEnds(ws []int, heard map[int]float64) (out []int) {
	back := slices.Clone(ws)
	slices.Reverse(back)
	for _, end := range [][]int{ws, back} {
		for _, w := range end {
			out = append(out, w)
			kept := slices.ContainsFunc(r.Segments, func(g fitSegment) bool { return g.kept && slices.Contains(g.wins, w) })
			if part, _ := r.shiftAt(w); !kept && math.Abs(heard[w]-part) <= fitInlierTolMs {
				break
			}
		}
	}
	return out
}

// oddEnd says why the first or last usable window speaks against the fix:
// its lines would end up fitTolMs or more further off than they are now, or
// as betterAsIs says with a fix that leaves fewer lines right than now. A
// subtitle that is right again after a late cut is heard by that window
// alone, and segmentize takes a lone one for noise. Two windows that hear a
// shift each are noise to it as well, so the ones further in are asked too
// (askedEnds). keepEnds gives the outermost a part of its own where a break
// can keep it in place, so for that one this is for a frame-rate change and
// for phrase timings. An end that is off already may get up to that much
// worse, for the lines the fix puts right.
func (r FitResult) oddEnd() (why string, ok bool) {
	heard, asIs := windowShifts(r.anchors), windowShifts(r.before)
	ws := slices.Sorted(maps.Keys(heard))
	if len(ws) == 0 {
		return "", false
	}
	helps := r.FitAfter >= r.FitBefore
	for _, w := range r.askedEnds(ws, heard) {
		// Too few lines matched as they are count as right now (0).
		_, sent := r.shiftAt(w)
		now, after := math.Abs(asIs[w]), math.Abs(heard[w]-sent)
		if after-now >= fitTolMs || !helps && worseOff(now, after) {
			return fmt.Sprintf("window %d, at an end of the subtitle, heard its lines %.0f ms off, and the fix would leave them %.0f ms off; no fix is sent that moves an end away from its speech", w+1, now, after), true
		}
	}
	return "", false
}

// clearWindow is a usable window most of whose matched lines agree on its
// shift. Lines matched by mistake are scattered.
type clearWindow struct {
	d           float64 // the median
	n           int     // the lines within fitInlierTolMs of it
	first, last int     // of those lines, in the subtitle
}

func clearWindows(anchors []anchor) map[int]clearWindow {
	out, all := map[int]clearWindow{}, map[int]int{}
	shifts := windowShifts(anchors)
	for _, a := range anchors {
		m, ok := shifts[a.window]
		all[a.window]++
		if !ok || math.Abs(a.d-m) > fitInlierTolMs {
			continue
		}
		c, seen := out[a.window]
		if !seen {
			c = clearWindow{d: m, first: a.first, last: a.last}
		}
		c.n++
		c.first, c.last = min(c.first, a.first), max(c.last, a.last)
		out[a.window] = c
	}
	maps.DeleteFunc(out, func(w int, c clearWindow) bool { return c.n < fitMinAnchors || 2*c.n <= all[w] })
	return out
}

// When an end of a subtitle that is in sync counts as wrong: its window is
// this far off, from now and from the rest, by at least this many lines. In
// right subtitles a last window read 1.02 s off by phrases, and one in the
// middle 1.75 s off by words, in a film with few lines.
const (
	wrongEndMs    = 2000
	wrongEndLines = 5
)

// wrongPart says which part isn't right in a subtitle that is in sync by
// most windows: an end whose window hears it well off, or two or more
// windows whose lines are further away than a sync can move them, as after a
// long scene the video lacks. No fix is safe for either. One window in the
// middle that disagrees is noise, as everywhere.
func (r FitResult) wrongPart(cues []Cue, subLang string, wins []WindowText) (why string, ok bool) {
	if !r.inSync {
		return "", false
	}
	heard, sure := windowShifts(r.anchors), clearWindows(r.anchors)
	agrees := func(w int) bool {
		return math.Abs(heard[w]-float64(r.OffsetMs)) <= fitInlierTolMs ||
			slices.ContainsFunc(r.stay, func(g fitSegment) bool { return math.Abs(heard[w]-g.raw) <= fitInlierTolMs })
	}
	// A window that hears a song or a scene again, which the subtitle has
	// only once, matches the lines of the first time. A part that is off
	// still comes after every line heard before it, and before the later ones.
	inOrder := func(w int, c clearWindow) bool {
		for o, x := range sure {
			if agrees(o) && (w > o && c.first <= x.last || w < o && c.last >= x.first) {
				return false
			}
		}
		return true
	}
	ws := slices.Sorted(maps.Keys(heard))
	back := slices.Clone(ws)
	slices.Reverse(back)
	for _, end := range [][]int{ws, back} {
		for _, w := range end {
			if agrees(w) {
				break
			}
			c, ok := sure[w]
			if ok && c.n >= wrongEndLines && min(math.Abs(c.d), math.Abs(c.d-float64(r.OffsetMs))) >= wrongEndMs && inOrder(w, c) {
				return fmt.Sprintf("only part of it is in sync: window %d, at an end of the subtitle, heard its lines %+.0f ms off", w+1, c.d), true
			}
		}
	}
	// The windows that matched too little within fitSearchMs, looked for in
	// the whole subtitle.
	rest := make([]bool, len(wins))
	for i, w := range wins {
		_, has := heard[i]
		rest[i] = !has && w.Err == nil && heardIn(w, subLang)
	}
	far := clearWindows(anchorsWithin(candidates(cues), wins, rest, 1, r.Timing == "words", math.Inf(1)))
	maps.DeleteFunc(far, func(w int, c clearWindow) bool { return math.Abs(c.d) <= fitSearchMs || !inOrder(w, c) })
	if len(far) < 2 {
		return "", false
	}
	first := slices.Min(slices.Collect(maps.Keys(far)))
	return fmt.Sprintf("only part of it is in sync: %d windows, the first window %d, heard its lines %+.0f ms off, more than the %d ms a sync can move them", len(far), first+1, far[first].d, fitMaxOffsetMs), true
}

// worseStepMs is how much further off lines under fitTolMs off may get
// before that counts, when it takes them to fitTolMs or more. People hardly
// notice half a second, but do notice a second.
const worseStepMs = 500

// worseOff says whether lines that were now ms off are clearly worse at
// after: fitTolMs or more further off, or over that line for the first time
// by worseStepMs or more.
func worseOff(now, after float64) bool {
	return after-now >= fitTolMs || now < fitTolMs && after >= fitTolMs && after-now >= worseStepMs
}

// betterAsIs says whether lines heard at shift d (with no frame-rate change)
// are better left alone than moved by sent, which would leave them worseOff.
func betterAsIs(d, sent float64) bool {
	return worseOff(math.Abs(d), math.Abs(d-sent))
}

// Windows at an end that heard too few lines each to count say together that
// it stays as it is: with quietEndLines lines, or with quietEndRight in two
// windows or more when all are within the minimum shift of where they are.
const (
	quietEndLines = 4
	quietEndRight = 2
)

// keepEnds gives an end of the subtitle a part of its own where the lines
// heard there would be worse off with the part beside it (betterAsIs), such
// as an opening that was right all along: those of the first or last usable
// window, or a few in the windows past the last line heard at that part's
// shift (quietEndLines). That is too few to move lines by, so the end's stay
// as they are: they are never worse off for it, also when the windows misheard.
// segs are the parts with no frame-rate change, which would move every line.
func keepEnds(segs []fitSegment, anchors []anchor) []fitSegment {
	if len(segs) == 0 {
		return segs
	}
	heard := windowShifts(anchors)
	ws := slices.Sorted(maps.Keys(heard))
	// The part that the windows in are, when enough of their lines agree.
	own := func(in func(w int) bool, quiet bool, beside fitSegment) []fitSegment {
		var ds []float64
		for _, a := range anchors {
			if in(a.window) {
				ds = append(ds, a.d)
			}
		}
		if len(ds) == 0 {
			return nil
		}
		m := median(ds)
		lines, wins, agree := map[int]bool{}, map[int]bool{}, 0
		for _, a := range anchors {
			if in(a.window) && math.Abs(a.d-m) <= fitInlierTolMs {
				lines[a.first], wins[a.window] = true, true
				agree++
			}
		}
		need := fitMinAnchors
		if quiet {
			if need = quietEndLines; agree == len(ds) && len(wins) > 1 && math.Abs(m) < fitMinShiftWordsMs {
				need = quietEndRight
			}
		}
		if len(lines) < need || quiet && 2*agree <= len(ds) || !betterAsIs(m, float64(beside.OffsetMs)) {
			return nil
		}
		g := fitSegment{raw: m, wins: slices.Sorted(maps.Keys(wins)), kept: true}
		g.FirstWin, g.LastWin = g.wins[0], g.wins[len(g.wins)-1]
		return []fitSegment{g}
	}
	end := func(usable int, past func(w int) bool, beside fitSegment) []fitSegment {
		if past(usable) {
			if g := own(func(w int) bool { return w == usable }, false, beside); g != nil {
				return g
			}
		}
		// Windows with a line at the part's own shift, and those before
		// them, are still that part's.
		still := func(w int) bool {
			return slices.ContainsFunc(anchors, func(a anchor) bool {
				return past(a.window) && math.Abs(a.d-beside.raw) <= fitInlierTolMs && (a.window == w || past(w) && !beyond(w, a.window, beside))
			})
		}
		return own(func(w int) bool { return past(w) && !still(w) }, true, beside)
	}
	g := segs[0]
	segs = append(end(ws[0], func(w int) bool { return w < g.FirstWin }, g), segs...)
	h := segs[len(segs)-1]
	return append(segs, end(ws[len(ws)-1], func(w int) bool { return w > h.LastWin }, h)...)
}

// leaveEarly leaves the first and the last part as they are when they would
// only move their lines later by less than fitPreRollMs, the limit for one
// shift: right subtitles often show a line that much before it is said, and
// moved they may be late. It gives nil when no part is left to move. A part in
// the middle moves: none like it has been seen. In 768 checks with wrong times
// made up, seven fixes moved such an end, and one of them was right to.
func leaveEarly(segs []fitSegment) []fitSegment {
	if len(segs) < 2 {
		return segs
	}
	segs = slices.Clone(segs)
	for _, g := range []*fitSegment{&segs[0], &segs[len(segs)-1]} {
		if g.OffsetMs > 0 && g.OffsetMs < fitPreRollMs {
			g.OffsetMs = 0
		}
	}
	if !slices.ContainsFunc(segs, func(g fitSegment) bool { return g.OffsetMs != 0 }) {
		return nil
	}
	return segs
}

// beyond says whether window w lies further from part g than window o does.
func beyond(w, o int, g fitSegment) bool {
	if w < g.FirstWin {
		return w < o
	}
	return w > o
}

// staysPut says whether part i, at an end, stays as it is: with nothing
// moved there, nothing has to back its shift.
func (r FitResult) staysPut(i int) bool {
	return r.k == 1 && r.Segments[i].OffsetMs == 0 && (i == 0 || i == len(r.Segments)-1)
}

// oddPiece is what heard the opening at another shift than the first part's:
// the shift, and the extra windows that did (none when it was a usual one).
type oddPiece struct {
	at   float64
	wins []WindowText
}

// partError is a refusal over one part of the video, or over the break after
// it; part is -1 when it is over neither.
type partError struct {
	error
	part int
}

func (e partError) Unwrap() error { return e.error }

// fixWithBreaks works out what to send for a fit with parts: it confirms the
// parts, hears the opening again (confirmOpening) and places the breaks. An
// opening heard at a shift of its own becomes a part, with a break after it.
// Where that can't be done safely, nothing is sent when the opening is right
// as it is: no count of lines told the fixes that help there from those that
// don't. An opening that is off too moves with the part after it, as long as
// that helps (openingUnsure). It gives the windows and the fit used, for the
// report, with any error.
func (k *checker) fixWithBreaks(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, cues []Cue, wins []WindowText, r FitResult) (SyncFix, []WindowText, FitResult, error) {
	ends := endWindows{}
	place := func(r FitResult, wins []WindowText) (fix SyncFix, err error) {
		more, err := k.confirmParts(ctx, who, v, t, lang, subLang, durMs, cues, wins, ends, r)
		if err == nil {
			err = k.confirmEnding(ctx, who, v, t, lang, subLang, durMs, cues, wins, more, ends, r)
		}
		if err == nil {
			fix = SyncFix{OffsetMS: r.OffsetMs, FromFPS: r.FromFPS, ToFPS: r.ToFPS}
			fix.Breaks, err = k.placeBreaks(ctx, who, v, t, lang, subLang, durMs, cues, wins, r)
		}
		return fix, err
	}
	odd, err := k.confirmOpening(ctx, who, v, t, lang, subLang, durMs, cues, wins, r)
	if err != nil {
		return SyncFix{}, wins, r, err
	}
	if odd == nil {
		fix, err := place(r, wins)
		return fix, wins, r, err
	}
	all := append(slices.Clone(wins), odd.wins...)
	sort.SliceStable(all, func(a, b int) bool { return all[a].BaseMs < all[b].BaseMs })
	if own := fitSubtitle(cues, subLang, all); own.Sync && len(own.Segments) > len(r.Segments) {
		fix, err := place(own, all)
		if pe := (partError{}); !errors.As(err, &pe) || pe.part != 0 {
			return fix, all, own, err
		}
		k.logf("%s: the opening can't be kept apart: %v", who, err)
		outcomeOf(ctx).Unconfirmed = 0 // at breaks that aren't sent
	}
	if g := r.Segments[0]; r.k == 1 && math.Abs(odd.at) < fitTolMs && betterAsIs(odd.at, float64(g.OffsetMs)) {
		head, _ := unheardEnds(r.Segments, r.anchors, len(cues))
		return SyncFix{}, all, r, fmt.Errorf("%w: the first %d lines, up to %s, were heard at %+d ms, so they are right as they are, and no break could be placed after them; the fix would move them by %+d ms, so it isn't sent",
			errRule, head, clockWord(cues[head-1].StartMs), int64(math.Round(odd.at/10)*10), g.OffsetMs)
	}
	fix, err := place(r, wins)
	if err == nil {
		err = k.openingUnsure(ctx, who, cues, r, fix, odd.at)
	}
	return fix, all, r, err
}

// The lines after the last one heard at the last part's shift take it with
// nothing to say it holds for them. In a real film the last 18% did, none of
// them made out, and ended up two seconds early: they were right before. That
// one film is all the upper limit rests on, so it's no finely measured number.
// In a film of ordinary length 12% can come after the usual windows with
// nothing wrong: that many are listened for, but don't stop a fix.
const (
	endListenShare  = 0.10 // more of the lines than this are listened for once more
	endUnheardShare = 0.15 // still unheard after it, more than this stop the fix
	endMoreWindows  = 2    // the windows for it, at most
)

// confirmEnding listens once more for the lines after the last one heard at
// the last part's shift, where most of them are said and no window reached.
// When they are heard at another shift, or too many are still unheard after
// it, nothing is sent. wins are the windows of r, more the ones confirmParts
// heard. What it hears goes into ends, and what is there isn't asked again. A
// window that gets lost ends the check only when it could have stopped the fix
// by what it didn't hear.
func (k *checker) confirmEnding(ctx context.Context, who string, v video, t media.Track, lang, subLang string, durMs int64, cues []Cue, wins, more []WindowText, ends endWindows, r FitResult) error {
	n := len(r.Segments) - 1
	if n < 1 || r.staysPut(n) {
		return nil
	}
	if r.k == 0 {
		r.k = 1
	}
	g := r.Segments[n]
	_, tail := unheardEnds(r.Segments, r.anchors, len(cues))
	last := len(cues) - 1 - tail // the last line heard at the part's shift
	// A few lines in each of the windows there, too few in any to count alone,
	// tell it together: quietEndLines at the part's shift, and more than not.
	pool := map[int]anchor{} // by line, the nearer one when two windows heard it
	together := func(as []anchor) {
		off := func(a anchor) float64 { return math.Abs(a.d - g.raw) }
		for _, a := range as {
			if b, had := pool[a.first]; !had || off(a) < off(b) {
				pool[a.first] = a
			}
		}
		near, all, to := 0, 0, last
		for _, a := range pool {
			if a.last <= last {
				continue
			}
			if all++; off(a) <= fitInlierTolMs {
				near, to = near+1, max(to, a.last)
			}
		}
		if near >= quietEndLines && 2*near > all {
			last = to
		}
	}
	together(slices.DeleteFunc(slices.Clone(r.anchors), func(a anchor) bool { return a.window <= g.LastWin }))
	hear := func(w WindowText) error {
		if w.Err != nil || !heardIn(w, subLang) {
			return nil
		}
		as := slices.DeleteFunc(anchorsFor(r.cands, []WindowText{w}, []bool{true}, r.k, r.words), func(a anchor) bool { return a.last <= last })
		together(as)
		if len(as) < fitMinAnchors {
			return nil
		}
		ds, to := make([]float64, len(as)), last
		for i, a := range as {
			ds[i] = a.d
			if math.Abs(a.d-g.raw) < fitTolMs {
				to = max(to, a.last)
			}
		}
		m := median(ds)
		if math.Abs(m-g.raw) >= fitTolMs { // nearer, it can be a song (endNear)
			return partError{fmt.Errorf("%w: a window at %s heard the last lines at %+d ms, not at the last part's %+d ms; the end of the subtitle is not given a shift it isn't heard at",
				errRule, srtStamp(w.BaseMs), int64(math.Round(m/10)*10), g.OffsetMs), n}
		}
		last = max(last, to)
		return nil
	}
	for _, st := range slices.Sorted(maps.Keys(ends)) {
		if w := ends[st]; !slices.ContainsFunc(more, func(m WindowText) bool { return m.BaseMs == w.BaseMs }) {
			more = append(slices.Clone(more), w)
		}
	}
	for _, w := range more {
		if w.BaseMs < wins[g.FirstWin].BaseMs {
			continue // another part's
		}
		if err := hear(w); err != nil {
			return err
		}
	}
	wins = slices.Concat(wins, more)
	said := func(ms int64) int64 { return r.scale(ms) + int64(math.Round(g.raw)) }
	share := func() float64 { return float64(len(cues)-1-last) / float64(len(cues)) }
	for i := 1; i <= endMoreWindows && share() > endListenShare && len(ends) < endAsksMax; i++ {
		st, ok := freshStart(cues, nil, wins, ends, said(cues[last+1].StartMs), v.Duration(), durMs, v.Duration(), said)
		if !ok {
			break
		}
		k.logf("%s: the last %d lines (%.0f%%) come after the last heard at the last part's shift; listening once more, at %s", who, len(cues)-1-last, 100*share(), srtStamp(st))
		w := k.window(ctx, fmt.Sprintf("%s, ending, extra window %d", who, i), v, t, st, durMs, lang)
		if err := ctx.Err(); err != nil {
			return err
		}
		var lost error
		if n, first := lostWindows([]WindowText{w}); errors.Is(w.Err, errASRTimeout) {
			lost = w.Err
		} else if n > 0 {
			lost = fmt.Errorf("%w: an extra window was lost (%v)", errCutOff, first)
		} else if withoutWords(w, subLang, r.words) {
			lost = fmt.Errorf("%w: the extra window at %s, at the end, came back without word timings; breaks are fixed only with word timings", errCutOff, srtStamp(st))
		}
		if lost != nil && share() > endUnheardShare {
			return lost
		}
		if lost != nil { // so few don't stop the fix, so neither does this
			k.logf("%s: extra window at %s: %v; going on without it", who, srtStamp(st), lost)
			w.Err = fmt.Errorf("lost: %v", lost) // not asked again, and no reason to try again
			ends[st] = w
			break
		}
		if w.Err != nil {
			k.logf("%s: extra window at %s: %v", who, srtStamp(st), w.Err)
		}
		ends[st] = w
		wins = append(wins, w)
		if err := hear(w); err != nil {
			return err
		}
	}
	if share() > endUnheardShare {
		return partError{fmt.Errorf("%w: the last %d lines (%.0f%%) come after the last line heard at the last part's shift, %+d ms, and no window heard them at it; they are not given a shift nobody heard",
			errRule, len(cues)-1-last, 100*share(), g.OffsetMs), n}
	}
	if share() > endListenShare {
		k.logf("%s: the last %d lines (%.0f%%) take the last part's shift, %+d ms, and no window heard them at it", who, len(cues)-1-last, 100*share(), g.OffsetMs)
	}
	return nil
}

// openingUnsure decides on a fix that moves the opening with the first part
// though a window heard it at another shift, heard. It goes out only when it
// leaves at most half as many lines fitTolMs or more off as there are now,
// with every opening line counted as off, and the pages say which lines
// those are.
func (k *checker) openingUnsure(ctx context.Context, who string, cues []Cue, r FitResult, fix SyncFix, heard float64) error {
	head, _ := unheardEnds(r.Segments, r.anchors, len(cues))
	plan := append([]SyncBreak{{0, fix.OffsetMS}}, fix.Breaks...)
	now := 0
	for i, c := range cues {
		shift := heard
		if i >= head {
			shift = r.Segments[segmentAt(plan, c.StartMs)].raw
		}
		if math.Abs(float64(r.scale(c.StartMs)-c.StartMs)+shift) >= fitTolMs {
			now++
		}
	}
	first, last := cues[0].StartMs, cues[head-1].StartMs
	off := int64(math.Round(heard)) - fix.OffsetMS
	lines := fmt.Sprintf("the first %d lines, up to %s, were heard at %+d ms, not at the first part's %+d ms", head, clockWord(last), int64(math.Round(heard/10)*10), fix.OffsetMS)
	if 2*head > now {
		return fmt.Errorf("%w: %s, and no break of their own could be placed; the fix would leave %d lines a second or more off, now %d, so it isn't sent", errRule, lines, head, now)
	}
	out := outcomeOf(ctx)
	out.Unsure = fmt.Sprintf("the lines from %s to %s may be %s%s; %s, and no break of their own could be placed (%d lines were a second or more off before)",
		clockWord(fixedAt(fix, first)), clockWord(fixedAt(fix, last)), secsWord(off), earlyLate(off), lines, now)
	k.logf("%s: %s", who, out.Unsure)
	return nil
}
