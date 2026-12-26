package plugin

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"whisper-subtitles/internal/media"
)

// Fit constants (plan section 4). Each is tested at its edge in fit_test.go.
const (
	fitLangProbMin       = 0.80   // a window counts when Whisper is this sure of the language
	fitMinLangWindows    = 4      // windows in the subtitle's language
	fitMinTokens         = 3      // shared tokens for an anchor
	fitMinJaccard        = 0.50   // token overlap for an anchor
	fitMinMargin         = 0.15   // over the best match at another start
	fitSearchMs          = 600000 // HolyArrs's ±10 minute limit
	fitMinAnchors        = 3      // anchors for a window to be usable
	fitInlierTolMs       = 600    // a window's offset this close to the median agrees
	fitMinUsable         = 4      // usable windows
	fitMinInliers        = 5      // agreeing windows
	fitMinInlierShare    = 0.75   // of the usable windows
	fitMinInliersFPS     = 6      // agreeing windows for a frame-rate change
	fitFPSAdvantage      = 2      // inliers a frame-rate change must beat no change by
	fitMinShiftWordsMs   = 300    // with word timings, smaller offsets (and no frame-rate change) are left alone; real files read up to 190 ms as is
	fitPreRollMs         = 650    // with word timings, one shift moving lines later by less is left alone too: people's subtitles often start before the speech
	fitMinShiftPhrasesMs = 1000   // with phrase timings only: INTEL-WHISPER's were off by up to 0.5 s per file
	fitMinShiftSubgenMs  = 500    // one shift with subgen's phrases: within 0.22 s of word timings on 7 subtitles (parts keep 1000)
	fitLeadTokens        = 3      // a cue's first tokens, found in the words to time its start
	fitTolMs             = 1000   // an anchor within this of the model fits it
	fitMinFitShare       = 0.60   // of all anchors, after the fix
	fitMinImprove        = 0.25   // fit share after minus before, for a frame-rate change
	fitMaxOffsetMs       = 600000 // HolyArrs's Sync limit
	fitMaxNegativeCues   = 2      // cues the fix may push before 0
	fitSameStartMs       = 100    // cues starting this close are one place to match, as a line shown twice is
)

// fpsRates are the frame rates tried, with exact values for the NTSC ones.
var fpsRates = []struct {
	label float64 // what is sent to HolyArrs
	exact float64
}{{23.976, 24000.0 / 1001}, {24, 24}, {25, 25}, {29.97, 30000.0 / 1001}, {30, 30}}

// WindowText is one window's transcript, placed in the video.
type WindowText struct {
	BaseMs int64 // video time of the upload's first block
	Tr     Transcript
	Err    error // the window failed; it does not count
	end    bool  // an end window (hearEnds)
	cutMs  int64 // how much of it fitted the upload, when that wasn't all
}

// endMs is up to where the window was heard, when durMs were asked for.
func (w WindowText) endMs(durMs int64) int64 {
	if w.cutMs > 0 {
		durMs = min(durMs, w.cutMs)
	}
	return w.BaseMs + durMs
}

// FitResult is the outcome. Sync is true only when every rule holds; Reason
// then or otherwise says why, with the numbers, for the log.
type FitResult struct {
	Sync     bool
	Timing   string // "words" or "phrases": what the anchors were timed by
	OffsetMs int64
	FromFPS  float64 // 0 when no frame-rate change
	ToFPS    float64
	Reason   string
	// TooFew is a refusal for too few usable or agreeing windows: one that
	// lost windows could have caused.
	TooFew bool
	// inSync is a refusal because most of the subtitle is right as it is;
	// partOff says a part of it isn't (wrongPart).
	inSync, partOff bool
	// stay are the parts when there are several and all stay as they are.
	stay []fitSegment
	// Numbers behind the decision, for the log and the evaluation.
	LangWindows, Usable, Inliers, Anchors int
	SpreadMs                              int64
	FitAfter, FitBefore                   float64
	// Segments, when there is more than one, are stretches of the video
	// heard at different shifts (breaks.go); OffsetMs is the first one's.
	// Where each break falls is found afterwards (placeBreaks), so the
	// lines are kept for it.
	Segments []fitSegment
	cands    []cueCand
	anchors  []anchor
	before   []anchor // timed without a frame-rate change
	words    bool
	// k is the exact frame-rate ratio the anchors were timed with (1 for
	// none); FromFPS/ToFPS are what is sent for it.
	k float64
}

// scale is a subtitle time after the frame-rate change, as HolyArrs's
// subtext.Fix.scale works it out from the rates sent.
func (r FitResult) scale(ms int64) int64 {
	if r.FromFPS == 0 || r.ToFPS == 0 {
		return ms
	}
	return int64(float64(ms)*r.FromFPS/r.ToFPS + 0.5)
}

func (r FitResult) String() string {
	fix := fmt.Sprintf("offset %+d ms", r.OffsetMs)
	if len(r.Segments) > 1 {
		parts := make([]string, len(r.Segments))
		for i, g := range r.Segments {
			parts[i] = fmt.Sprintf("%+d ms in windows %d-%d", g.OffsetMs, g.FirstWin+1, g.LastWin+1)
		}
		fix = "shifts " + strings.Join(parts, ", ")
	}
	if r.FromFPS != 0 {
		fix += fmt.Sprintf(", %g to %g fps", r.FromFPS, r.ToFPS)
	}
	verdict := "no sync"
	if r.Sync {
		verdict = "sync"
	}
	return fmt.Sprintf("%s (%s): %s; timing %s, windows in language %d, usable %d, agreeing %d, anchors %d, spread %d ms, fit %.2f (before %.2f)",
		verdict, fix, r.Reason, r.Timing, r.LangWindows, r.Usable, r.Inliers, r.Anchors, r.SpreadMs, r.FitAfter, r.FitBefore)
}

// tokens normalises text for matching: lower case, letters and digits,
// without hearing-impaired notes ([music], (sighs)), speaker labels, or tags
// (<i>, {\an8}).
var (
	hiNotes      = regexp.MustCompile(`\[[^\]]*\]|\([^)]*\)|<[^>]*>|\{\\[^}]*\}|♪`)
	speakerLabel = regexp.MustCompile(`(^|[-–—]\s*|\s)[\p{Lu}][\p{Lu}\s.'-]*:`)
)

func tokens(s string) map[string]bool {
	out := map[string]bool{}
	for _, f := range tokenList(s) {
		out[f] = true
	}
	return out
}

// apostrophes writes every apostrophe as Whisper does: many subtitles have
// the typographic one, and "don’t" fell apart into two words.
var apostrophes = strings.NewReplacer("’", "'", "‘", "'", "ʼ", "'")

// tokenList is tokens in order, repeats kept. Combining marks belong to
// their word: Hindi's vowel signs are marks, and without them a word falls
// apart into single letters that match any line.
func tokenList(s string) []string {
	s = apostrophes.Replace(s)
	s = hiNotes.ReplaceAllString(s, " ")
	s = speakerLabel.ReplaceAllString(s, " ")
	var out []string
	for _, f := range strings.FieldsFunc(joinAccents(strings.ToLower(s)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsDigit(r) && r != '\''
	}) {
		// Marks alone, as after an emoji, are no word.
		if f = strings.Trim(f, "'"); strings.IndexFunc(f, func(r rune) bool { return !unicode.IsMark(r) }) >= 0 {
			out = append(out, f)
		}
	}
	return out
}

// unspacedRune says whether r is of a script written without spaces between
// words.
func unspacedRune(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// unspacedLangs are written without spaces between words.
var unspacedLangs = map[string]bool{"ja": true, "zh": true, "yue": true, "th": true, "lo": true, "km": true, "my": true}

// unspacedLetters counts the letters of s, its tags left out, and how many are
// of a script written without spaces between words. The marks for a long vowel
// and for a voiced sound go with Japanese, but belong to no script.
func unspacedLetters(s string) (in, letters int) {
	for _, r := range scTag.ReplaceAllString(s, "") {
		if unicode.IsLetter(r) {
			letters++
			if unspacedRune(r) || strings.ContainsRune("ー\uff70\uff9e\uff9f", r) {
				in++
			}
		}
	}
	return in, letters
}

// unspacedLine says whether most letters of a line are of such a script.
func unspacedLine(line string) bool {
	in, letters := unspacedLetters(line)
	return 2*in > letters
}

// unspaced says whether a subtitle in lang is written without spaces between
// words, so tokenList gives whole phrases, which never match what was heard.
// Both the language and most of its letters or cues must say so: a subtitle in
// the wrong script for its language is still judged. Letters alone miss one
// with a translation, and cues alone one with a song's syllables or drawings
// as events of their own; cues count only with a tenth of the letters, which a
// song's signs in an English one don't reach. A cue that starts with one in the
// script counts with it: an .ass file may hold a line and its translation as
// two.
func unspaced(cues []Cue, lang string) bool {
	if !unspacedLangs[media.BaseLanguage(lang)] {
		return false
	}
	in, letters := 0, 0
	is, other := map[int64]bool{}, map[int64]bool{} // by start
	for _, c := range cues {
		n, all := unspacedLetters(c.Text)
		in, letters = in+n, letters+all
		if c.Unspaced {
			is[c.StartMs] = true
		} else if all > 0 {
			other[c.StartMs] = true
		}
	}
	starts := slices.Sorted(maps.Keys(is))
	maps.DeleteFunc(other, func(ms int64, _ bool) bool {
		i, _ := slices.BinarySearch(starts, ms-fitSameStartMs)
		return i < len(starts) && starts[i] <= ms+fitSameStartMs
	})
	return 2*in > letters || 10*in > letters && len(is) > len(other)
}

func overlap(a, b map[string]bool) (shared int, jaccard float64) {
	for t := range a {
		if b[t] {
			shared++
		}
	}
	union := len(a) + len(b) - shared
	if union == 0 {
		return 0, 0
	}
	return shared, float64(shared) / float64(union)
}

// cueCand is one cue, or two neighbouring cues merged (Whisper often
// hears two lines as one segment).
type cueCand struct {
	first   int // index of the first cue, which gives the start
	last    int // index of the last cue: first, or first+1 when merged
	startMs int64
	toks    map[string]bool
	lead    []string // the first cue's first tokens, to find its start among words
}

func candidates(cues []Cue) []cueCand {
	toks := make([]map[string]bool, len(cues))
	leads := make([][]string, len(cues))
	for i, c := range cues {
		toks[i] = tokens(c.Text)
		l := tokenList(c.Text)
		leads[i] = l[:min(len(l), fitLeadTokens)]
	}
	var out []cueCand
	for i, c := range cues {
		out = append(out, cueCand{i, i, c.StartMs, toks[i], leads[i]})
		if i+1 < len(cues) {
			m := map[string]bool{}
			for t := range toks[i] {
				m[t] = true
			}
			for t := range toks[i+1] {
				m[t] = true
			}
			out = append(out, cueCand{i, i + 1, c.StartMs, m, leads[i]})
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].startMs < out[b].startMs })
	return out
}

// startApart says whether two cues are different places for a segment to
// match. An .ass file often holds each line twice, its outline under the
// text, at one time or a few ms apart: were the second a rival to the first,
// no line of it would match.
func startApart(a, b cueCand) bool { return abs64(a.startMs-b.startMs) > fitSameStartMs }

// anchor is a segment matched to a cue: d is segment start - k*cue start.
// first and last are the cues it matched (last is first+1 for two merged
// cues), and at is when it was heard, in video ms.
type anchor struct {
	window      int
	d           float64
	first, last int
	at          float64
}

// anchorsFor matches every segment of the counting windows to the cues,
// for frame-rate ratio k. With words, the anchor is timed by the word where
// the matched cue begins (leadWord); otherwise by the segment's start.
func anchorsFor(cands []cueCand, wins []WindowText, counts []bool, k float64, words bool) []anchor {
	return anchorsWithin(cands, wins, counts, k, words, fitSearchMs)
}

// anchorsWithin is anchorsFor with cues searched within searchMs of each
// segment. Windows that overlap, as in a video under 22 minutes, both hear the
// lines they share. Such a line counts for the first of them only, so each
// usable window has lines of its own.
func anchorsWithin(cands []cueCand, wins []WindowText, counts []bool, k float64, words bool, searchMs float64) []anchor {
	var out []anchor
	heard := map[int]anchor{} // by line
	for wi, w := range wins {
		if !counts[wi] {
			continue
		}
		for _, s := range w.Tr.Segments {
			st := tokens(s.Text)
			if len(st) < fitMinTokens {
				continue
			}
			segMs := float64(w.BaseMs) + s.Start*1000
			// Cues whose scaled start is within the search range.
			lo := sort.Search(len(cands), func(i int) bool { return k*float64(cands[i].startMs) >= segMs-searchMs })
			best, second := -1.0, -1.0
			var bestC cueCand
			var bestShared int
			for i := lo; i < len(cands) && k*float64(cands[i].startMs) <= segMs+searchMs; i++ {
				sh, j := overlap(st, cands[i].toks)
				switch {
				case j > best:
					if best >= 0 && startApart(cands[i], bestC) {
						second = max(second, best)
					}
					best, bestC, bestShared = j, cands[i], sh
				case startApart(cands[i], bestC) && j > second:
					second = j
				}
			}
			if best < fitMinJaccard || bestShared < fitMinTokens || best-max(second, 0) < fitMinMargin {
				continue
			}
			at := segMs
			if words {
				wd, ok := leadWord(s.Words, bestC.lead)
				if !ok {
					continue
				}
				at = float64(w.BaseMs) + wd.Start*1000
			}
			a := anchor{window: wi, d: at - k*float64(bestC.startMs), first: bestC.first, last: bestC.last, at: at}
			if b, ok := heard[a.first]; ok && b.window != wi && math.Abs(b.at-at) <= saidSlackMs {
				continue
			}
			heard[a.first] = a
			out = append(out, a)
		}
	}
	return out
}

// leadWord finds where a cue begins among a segment's words: the word that
// is the cue's first token and is followed by the most of its next tokens
// (the earliest such word on a tie). At least two of the lead tokens must
// follow in order, or all of them when the cue has fewer than two, so a
// common first word ("you") elsewhere in the segment is not taken.
func leadWord(words []Word, lead []string) (Word, bool) {
	if len(lead) == 0 {
		return Word{}, false
	}
	var wt []string
	var of []int // the word each piece is of
	for i, w := range words {
		for _, p := range wordPieces(tokenList(w.Word)) {
			wt, of = append(wt, p), append(of, i)
		}
	}
	need := len(wordPieces(lead[:min(2, len(lead))]))
	lead = wordPieces(lead)
	bestAt, bestN := -1, 0
	for p := range wt {
		n := 0
		for n < len(lead) && p+n < len(wt) && wt[p+n] == lead[n] {
			n++
		}
		if n >= need && n > bestN {
			bestAt, bestN = p, n
		}
	}
	if bestAt < 0 {
		return Word{}, false
	}
	return words[of[bestAt]], true
}

// wordPieces cuts words at their apostrophes too: Faster-Whisper gives the
// French "C'est" as two words, " C" and "'est", so a line that begins with
// one was never found.
func wordPieces(toks []string) []string {
	var out []string
	for _, t := range toks {
		out = append(out, strings.FieldsFunc(t, func(r rune) bool { return r == '\'' })...)
	}
	return out
}

func median(xs []float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// kFit is the consensus for one frame-rate ratio.
type kFit struct {
	k             float64
	from, to      float64
	anchors       []anchor
	usable        int
	inlierWins    map[int]bool
	b             float64
	spread        float64
	inlierAnchors int
}

func consensus(k, from, to float64, anchors []anchor, nWins int) kFit {
	f := kFit{k: k, from: from, to: to, anchors: anchors, inlierWins: map[int]bool{}}
	per := make([][]float64, nWins)
	for _, a := range anchors {
		per[a.window] = append(per[a.window], a.d)
	}
	bw := map[int]float64{}
	var bs []float64
	for w, ds := range per {
		if len(ds) >= fitMinAnchors {
			bw[w] = median(ds)
			bs = append(bs, bw[w])
		}
	}
	f.usable = len(bs)
	if f.usable == 0 {
		return f
	}
	bk := median(bs)
	lo, hi := math.Inf(1), math.Inf(-1)
	for w, b := range bw {
		if math.Abs(b-bk) <= fitInlierTolMs {
			f.inlierWins[w] = true
			lo, hi = min(lo, b), max(hi, b)
		}
	}
	var ds []float64
	for _, a := range anchors {
		if f.inlierWins[a.window] {
			ds = append(ds, a.d)
		}
	}
	f.inlierAnchors = len(ds)
	f.b = median(ds)
	if len(f.inlierWins) > 0 {
		f.spread = hi - lo
	}
	return f
}

// agreesAtEnds says whether the first and the last usable window agree.
func (f kFit) agreesAtEnds() bool {
	ws := slices.Sorted(maps.Keys(windowShifts(f.anchors)))
	return len(ws) > 0 && f.inlierWins[ws[0]] && f.inlierWins[ws[len(ws)-1]]
}

// partsOff is how far the usable windows are heard from their part's shift,
// on average: at most fitInlierTolMs each, and that for one in no part.
func partsOff(anchors []anchor, segs []fitSegment) float64 {
	shift := map[int]float64{}
	for _, g := range segs {
		for _, w := range g.wins {
			shift[w] = g.raw
		}
	}
	heard := windowShifts(anchors)
	sum := 0.0
	for _, w := range slices.Sorted(maps.Keys(heard)) { // in order, so ties come out the same each time
		off := float64(fitInlierTolMs)
		if s, ok := shift[w]; ok {
			off = min(off, math.Abs(heard[w]-s))
		}
		sum += off
	}
	return sum / float64(max(1, len(heard)))
}

// share is the part of anchors within fitTolMs of offset b.
func share(anchors []anchor, b float64) float64 {
	if len(anchors) == 0 {
		return 0
	}
	n := 0
	for _, a := range anchors {
		if math.Abs(a.d-b) <= fitTolMs {
			n++
		}
	}
	return float64(n) / float64(len(anchors))
}

// wordTimings says whether anchors are timed by words: when every counting
// window that heard speech has them; otherwise all are timed by phrases. A
// window without words whose lines are all too short to match a cue
// (shortWindow) doesn't decide it: it gives no anchor either way, and
// servers answer a window holding one short line ("I'm sorry.") with its
// segment and no words.
func wordTimings(wins []WindowText, counts []bool) bool {
	words, heardAny := true, false
	for i, w := range wins {
		if !counts[i] || len(w.Tr.Segments) == 0 || !w.Tr.Words && shortWindow(w) {
			continue
		}
		heardAny = true
		words = words && w.Tr.Words
	}
	return words && heardAny
}

// errNoWords is a window back without word timings where most have them.
var errNoWords = errors.New("whisper: it came back without word timings")

// loseWordless counts such windows as lost (lostWindows), and says how many:
// one answer without words, as a server gives after a crash, would have every
// window timed by phrases (wordTimings), and nothing under a second fixed.
// Where half the windows or more have none, that is how the server is.
func loseWordless(wins []WindowText, subLang string) int {
	with := 0
	var without []int
	for i, w := range wins {
		switch {
		case withoutWords(w, subLang, true):
			without = append(without, i)
		case w.Err == nil && heardIn(w, subLang) && w.Tr.Words:
			with++
		}
	}
	if with <= len(without) {
		return 0
	}
	for _, i := range without {
		wins[i].Err = errNoWords
	}
	return len(without)
}

// subgenOnly says whether every window that counts came from subgen
// (Transcript.Subgen), so its phrases set the minimum shift.
func subgenOnly(wins []WindowText, counts []bool) bool {
	heard := false
	for i, w := range wins {
		if !counts[i] {
			continue
		}
		if !w.Tr.Subgen {
			return false
		}
		heard = true
	}
	return heard
}

// shortWindow says whether every line a window heard has fewer than
// fitMinTokens distinct tokens (tokens), too few for anchorsFor to match.
func shortWindow(w WindowText) bool {
	for _, s := range w.Tr.Segments {
		if len(tokens(s.Text)) >= fitMinTokens {
			return false
		}
	}
	return true
}

// fitSubtitle decides whether and how to sync cues in subLang to the speech
// heard in wins. It never syncs unless every rule in plan section 4 holds.
func fitSubtitle(cues []Cue, subLang string, wins []WindowText) FitResult {
	var r FitResult
	want := media.BaseLanguage(subLang)
	counts := make([]bool, len(wins))
	var heard []string
	for i, w := range wins {
		if w.Err != nil {
			continue
		}
		heard = append(heard, fmt.Sprintf("%s %.2f", w.Tr.Language, w.Tr.Probability))
		if want != "" && media.BaseLanguage(w.Tr.Language) == want && w.Tr.Probability >= fitLangProbMin {
			counts[i] = true
			r.LangWindows++
		}
	}
	if r.LangWindows < fitMinLangWindows {
		r.Reason = fmt.Sprintf("only %d of %d windows are in the subtitle's language %s (heard %s); a subtitle in another language than the audio is not checked",
			r.LangWindows, len(wins), subLang, strings.Join(heard, ", "))
		return r
	}
	cands := candidates(cues)
	words := wordTimings(wins, counts)
	minShift := int64(fitMinShiftPhrasesMs)
	r.Timing = "phrases"
	if words {
		r.Timing, minShift = "words", fitMinShiftWordsMs
	}
	// subgen's phrases lower only the minimum for one shift. Parts of the
	// video keep the phrase minimum: a window or two that read a few
	// hundred ms apart (one film, at +800 ms) are not a part of their own.
	oneShiftMin := minShift
	if !words && subgenOnly(wins, counts) {
		oneShiftMin = fitMinShiftSubgenMs
	}

	r.k = 1
	none := consensus(1, 0, 0, anchorsFor(cands, wins, counts, 1, words), len(wins))
	best := none
	var fits []kFit // every frame-rate change tried
	for _, a := range fpsRates {
		for _, b := range fpsRates {
			if a.label == b.label {
				continue
			}
			k := a.exact / b.exact
			f := consensus(k, a.label, b.label, anchorsFor(cands, wins, counts, k, words), len(wins))
			fits = append(fits, f)
			better := len(f.inlierWins) > len(best.inlierWins) ||
				len(f.inlierWins) == len(best.inlierWins) && best.k != 1 && (f.inlierAnchors > best.inlierAnchors ||
					f.inlierAnchors == best.inlierAnchors && f.spread < best.spread)
			if better {
				best = f
			}
		}
	}
	if best.k != 1 && len(best.inlierWins) < len(none.inlierWins)+fitFPSAdvantage {
		best = none
	}

	// Parts of the video heard at clearly different shifts are a subtitle
	// made for another cut: sync with breaks. A step in the shift can also
	// half-fit a frame-rate change, so breaks win when they explain more
	// windows than the best frame-rate change does (breaksWin); a real
	// frame-rate change explains them all, and wins a tie. Breaks together with a frame-rate
	// change must beat everything without one by fitFPSAdvantage windows, as
	// a frame-rate change alone must.
	at := make([]int64, len(wins))
	for i, w := range wins {
		at[i] = w.BaseMs
	}
	inParts := func(segs []fitSegment) int {
		n := 0
		for _, g := range segs {
			n += len(g.wins)
		}
		return n
	}
	// Parts that are one steady drift (steadyDrift) are not breaks.
	partsAt := func(f kFit) []fitSegment {
		segs := segmentize(f.anchors, len(wins), minShift)
		if _, drift := steadyDrift(segs, f.anchors, at); drift {
			return nil
		}
		return segs
	}
	noFPS := len(none.inlierWins)
	noneSegs := partsAt(none)
	bothStay := false // parts, and leaveEarly leaves none of them to move
	if len(noneSegs) > 1 {
		noFPS = max(noFPS, inParts(noneSegs))
	}
	// 25 to 24 and 25 to 23.976 are 0.1% apart, so with breaks both can put
	// every window in a part. The one heard closer wins then, by 1 ms or more:
	// 24 to 23.976 and 30 to 29.97 are the same change.
	var fpsSegs []fitSegment
	var fpsFit kFit
	var fpsOff float64
	for _, f := range fits {
		segs := partsAt(f)
		if len(segs) < 2 {
			continue
		}
		in, most, off := inParts(segs), inParts(fpsSegs), partsOff(f.anchors, segs)
		if in > most || in == most && off <= fpsOff-1 {
			fpsSegs, fpsFit, fpsOff = segs, f, off
		}
	}
	// breaksWin says whether breaks explain more windows than the best
	// frame-rate change alone. One window more may only be an odd one that
	// joined its neighbours' part, so where windows on both sides of it agree
	// on the frame rate, whichever is heard closer wins: real breaks only
	// half-fit a frame rate, and a frame rate half-fits breaks. At an end the
	// odd window may be all that hears a real break.
	breaksWin := func(segs []fitSegment, anchors []anchor) bool {
		if best.k == 1 {
			return true
		}
		more := inParts(segs) - len(best.inlierWins)
		if more != 1 || !best.agreesAtEnds() {
			return more > 0
		}
		one := fitSegment{wins: slices.Collect(maps.Keys(best.inlierWins)), raw: best.b}
		return partsOff(anchors, segs) <= partsOff(best.anchors, []fitSegment{one})
	}
	if len(fpsSegs) > 1 && inParts(fpsSegs) >= noFPS+fitFPSAdvantage && breaksWin(fpsSegs, fpsFit.anchors) {
		r.FromFPS, r.ToFPS, r.k = fpsFit.from, fpsFit.to, fpsFit.k
		return fitWithBreaks(r, fpsSegs, fpsFit.anchors, none.anchors, cands, words, minShift, cues, at)
	}
	if best.k == 1 || len(noneSegs) > 1 && breaksWin(noneSegs, none.anchors) {
		segs := noneSegs
		// One shift that is left alone below moves nothing, so no end needs
		// keeping, and one that reads the other way backs no shift for the rest.
		alone := len(segs) == 1 && segs[0].OffsetMs > 0 && segs[0].OffsetMs < fitPreRollMs
		if words && !alone {
			segs = keepEnds(leaveEarly(segs), none.anchors)
		}
		if bothStay = len(noneSegs) > 1 && len(segs) == 0; bothStay {
			best = none
		}
		if len(segs) > 1 {
			f := fitWithBreaks(r, segs, none.anchors, none.anchors, cands, words, minShift, cues, at)
			// Too few windows for one shift are told as that, and looked
			// for (hearQuiet).
			if len(noneSegs) > 1 || !f.TooFew {
				return f
			}
		}
	}

	r.Usable, r.Inliers, r.Anchors = best.usable, len(best.inlierWins), len(best.anchors)
	if bothStay {
		r.Inliers = inParts(noneSegs) // each agrees with its own part
		r.stay = noneSegs
	}
	r.cands, r.anchors, r.before, r.words = cands, best.anchors, none.anchors, words
	r.SpreadMs = int64(math.Round(best.spread))
	r.OffsetMs = int64(math.Round(best.b/10) * 10)
	if best.k != 1 {
		r.FromFPS, r.ToFPS, r.k = best.from, best.to, best.k
	}
	r.FitAfter = share(best.anchors, best.b)
	r.FitBefore = share(none.anchors, 0)

	fail := func(f string, a ...any) FitResult {
		r.Reason = fmt.Sprintf(f, a...)
		return r
	}
	tooFew := func(f string, a ...any) FitResult {
		r.TooFew = true
		return fail(f, a...)
	}
	early := func() FitResult {
		r.inSync = true
		return fail("already in sync (with %s timings, lines up to %d ms before the speech are left alone, as people's subtitles often start early)", timingWords(r.Timing), fitPreRollMs)
	}
	switch {
	case r.Usable < fitMinUsable:
		return tooFew("only %d windows have %d or more matched lines (need %d)", r.Usable, fitMinAnchors, fitMinUsable)
	case r.Inliers < fitMinInliers || float64(r.Inliers) < fitMinInlierShare*float64(r.Usable):
		return tooFew("only %d of %d usable windows agree on the offset (need %d and %.0f%%)", r.Inliers, r.Usable, fitMinInliers, fitMinInlierShare*100)
	case bothStay:
		return early()
	case best.k != 1 && r.Inliers < fitMinInliersFPS:
		return tooFew("a frame-rate change needs %d agreeing windows, has %d", fitMinInliersFPS, r.Inliers)
	case best.k == 1 && abs64(r.OffsetMs) < oneShiftMin:
		r.inSync = true
		return fail("already in sync (with %s timings, shifts under %d ms are left alone)", timingWords(r.Timing), oneShiftMin)
	case r.FitAfter < fitMinFitShare:
		return fail("only %.0f%% of matched lines fit the fix (need %.0f%%)", r.FitAfter*100, fitMinFitShare*100)
	case best.k != 1 && r.FitAfter-r.FitBefore < fitMinImprove:
		// At a 1 s tolerance a small offset already "fits" before the fix,
		// so this rule only judges frame-rate changes. An offset is backed by
		// the agreeing windows and the minimum shift instead.
		return fail("the frame-rate change improves the fit by only %.2f (need %.2f)", r.FitAfter-r.FitBefore, fitMinImprove)
	// People's subtitles often show a line a little before it is spoken:
	// correct ones read up to +600 ms as is in the 42-title test (2.0), and
	// moving them would make every line late. Lines really that early go
	// unfixed instead; lines late by 300 ms or more are still fixed. It
	// comes after the fit rules, so a subtitle that doesn't fit says so.
	// Other phrases than subgen's stop at their 1000 ms minimum before this.
	case best.k == 1 && r.OffsetMs > 0 && r.OffsetMs < fitPreRollMs:
		return early()
	case abs64(r.OffsetMs) > fitMaxOffsetMs:
		return fail("offset %d ms is over HolyArrs's %d ms limit", r.OffsetMs, fitMaxOffsetMs)
	}
	neg := 0
	for _, c := range cues {
		if best.k*float64(c.StartMs)+float64(r.OffsetMs) < 0 {
			neg++
		}
	}
	if neg > fitMaxNegativeCues {
		return fail("the fix would move %d lines before the start (at most %d)", neg, fitMaxNegativeCues)
	}
	r.Sync = true
	r.Reason = "every rule holds"
	return r
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}
