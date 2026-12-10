package lexicon

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Intent is one phrase found in a message.
type Intent struct {
	Kind    string
	Phrase  string // the lexicon row's phrase
	Span    [2]int // token indexes [start, end)
	Negated bool   // a negator ("mat", "nahi", "don't") binds to it
	Learned bool   // the phrase is a learned shape, not a lexicon.tsv row
	tag     bool
}

// Slots are the values a message carries. Money is paise.
type Slots struct {
	Prices     []int64    // every price-like number, in order
	Ranges     [][2]int64 // "28-29", "280 to 350", "210/230"
	Strike     int64      // a 4–6 digit number next to CE/PE/CALL/PUT
	Opt        string     // "CE" or "PE"
	Underlying string     // NIFTY, BANKNIFTY, SENSEX
	Ordinal    int        // target number: "T2", "dusra target"
	Points     []int64    // "40 points" (paise)
	Percent    []int64    // "50%"
}

// Reading is what a message says.
type Reading struct {
	Intents []Intent // every phrase, in text order
	Slots   Slots
	// Strict: the whole message is one intent kind, not negated, not a
	// question, naming no contract, with only its phrase, fillers ("bhai",
	// "abhi", "kar do"), decoration and, for kinds that take one, prices.
	Strict  bool
	Unknown []string // words no lexicon row or spelling covers
	// Confidence of the rule read: ConfHigh (strict, lexicon rows only),
	// ConfLearned (strict, a learned shape in it), ConfMedium (intents,
	// not strict), ConfLow (a negation, a conflict, a question or unknown
	// words around an intent), ConfNone (no intent).
	Confidence string
	Why        []string // what made it low: "negated EXIT", "conflict EXIT/HOLD", "question", "unknown: jhatka"
}

// Confidence levels.
const (
	ConfHigh    = "high"
	ConfLearned = "learned"
	ConfMedium  = "medium"
	ConfLow     = "low"
	ConfNone    = "none"
)

// Read reads text with the built-in lexicon and the learned shapes.
func Read(text string) Reading { return current.Load().Read(text) }

// StrictKind is the intent of a strict reading, "" when not strict.
func (r Reading) StrictKind() string {
	if !r.Strict {
		return ""
	}
	return r.Intents[0].Kind
}

// Has reports whether the message says kind (not negated).
func (r Reading) Has(kind string) bool {
	for _, in := range r.Intents {
		if in.Kind == kind && !in.Negated {
			return true
		}
	}
	return false
}

// Any reports whether the message has any intent, negated or not.
func (r Reading) Any() bool { return len(r.Intents) > 0 }

// Hint is the reading for the LLM prompt and logs, "" when the message has
// no intent and no contract: "EXIT (exit), prices 28–29".
func (r Reading) Hint() string {
	var parts []string
	for _, in := range r.Intents {
		s := in.Kind + " (" + in.Phrase + ")"
		if in.Negated {
			s = "not " + s
		}
		parts = append(parts, s)
	}
	if len(parts) == 0 && r.Slots.Strike == 0 {
		return ""
	}
	h := strings.Join(parts, "; ")
	if s := r.Slots; s.Strike > 0 {
		h += ", contract " + strings.TrimSpace(s.Underlying+" "+strconv.FormatInt(s.Strike, 10)+" "+s.Opt)
	}
	if p := r.Slots.priceText(); p != "" {
		h += ", prices " + p
	}
	return strings.TrimPrefix(h, ", ")
}

// priceText is the prices, a range as "28–29".
func (s Slots) priceText() string {
	inRange := map[int64]bool{}
	var out []string
	for _, rg := range s.Ranges {
		out = append(out, rupees(rg[0])+"–"+rupees(rg[1]))
		inRange[rg[0]], inRange[rg[1]] = true, true
	}
	for _, p := range s.Prices {
		if !inRange[p] {
			out = append(out, rupees(p))
		}
	}
	return strings.Join(out, ", ")
}

func rupees(p int64) string {
	s := strconv.FormatInt(p/100, 10)
	if f := p % 100; f != 0 {
		s += strings.TrimRight("."+strconv.FormatInt(100+f, 10)[1:], "0")
	}
	return s
}

// token is one word, number or meaningful symbol of a message.
type token struct {
	raw    string // lowercased
	key    string // canonical word, or raw for numbers and symbols
	num    bool
	paise  int64 // a number's value
	digit  int   // 1–9 for a one-digit whole number, else 0
	sym    string
	sepped bool // a number joined to the number before it by - – / or "to"
}

// Read reads text.
func (l *Lexicon) Read(text string) Reading {
	toks := tokenize(text)
	for i := range toks {
		if !toks[i].num && toks[i].sym == "" {
			toks[i].key = l.canonOf(toks[i].raw)
		}
	}
	var r Reading
	used := make([]bool, len(toks))
	digitUsed := make([]bool, len(toks))
	for i := 0; i < len(toks); {
		end, rw, digits := l.match(toks, i)
		if rw == nil {
			i++
			continue
		}
		r.Intents = append(r.Intents, Intent{Kind: rw.kind, Phrase: rw.phrase, Span: [2]int{i, end}, Learned: rw.learned, tag: rw.tag})
		for j := i; j < end; j++ {
			used[j] = true
		}
		for _, j := range digits {
			digitUsed[j] = true
		}
		i = end
	}
	r.Slots = slots(toks, digitUsed)
	l.negate(&r, toks, used)
	r.Strict = l.strict(r, toks, used)
	for i, t := range toks {
		if !used[i] && !t.num && t.sym == "" && !l.vocab[t.key] && !fillers[t.key] {
			r.Unknown = append(r.Unknown, t.raw)
		}
	}
	r.Confidence, r.Why = confidence(r, toks)
	return r
}

// confidence grades a reading.
func confidence(r Reading, toks []token) (string, []string) {
	if len(r.Intents) == 0 {
		return ConfNone, nil
	}
	if r.Strict {
		for _, in := range r.Intents {
			if in.Learned {
				return ConfLearned, nil
			}
		}
		return ConfHigh, nil
	}
	var why []string
	kinds := []string{}
	for _, in := range r.Intents {
		if in.Negated {
			why = append(why, "negated "+in.Kind)
		}
		if !in.tag && !slices.Contains(kinds, in.Kind) {
			kinds = append(kinds, in.Kind)
		}
	}
	if len(kinds) > 1 {
		why = append(why, "conflict "+strings.Join(kinds, "/"))
	}
	for _, t := range toks {
		if t.sym == "?" {
			why = append(why, "question")
			break
		}
	}
	if len(r.Unknown) > 0 {
		why = append(why, "unknown: "+strings.Join(r.Unknown, " "))
	}
	if len(why) > 0 {
		return ConfLow, why
	}
	return ConfMedium, nil
}

// match is the longest phrase starting at token i: its end, row and the
// tokens a "$" took.
func (l *Lexicon) match(toks []token, i int) (int, *row, []int) {
	var bestEnd int
	var best *row
	var bestDigits []int
	var walk func(nd *node, j int, digits []int)
	walk = func(nd *node, j int, digits []int) {
		if nd.row != nil && j > bestEnd {
			bestEnd, best, bestDigits = j, nd.row, append([]int(nil), digits...)
		}
		if j >= len(toks) || nd.next == nil {
			return
		}
		t := toks[j]
		if n := nd.next[t.key]; n != nil {
			walk(n, j+1, digits)
		}
		if t.num {
			if n := nd.next[keyNum]; n != nil {
				walk(n, j+1, digits)
			}
			if n := nd.next[keyDigit]; n != nil && t.digit > 0 {
				walk(n, j+1, append(digits, j))
			}
		}
	}
	walk(l.root, i, nil)
	return bestEnd, best, bestDigits
}

// negate binds each negator outside a phrase to the nearest intent within
// two tokens; on a tie the intent before it ("exit mat karo").
func (l *Lexicon) negate(r *Reading, toks []token, used []bool) {
	for j, t := range toks {
		if used[j] || t.key != negator {
			continue
		}
		best, bestD := -1, 3
		for k, in := range r.Intents {
			if in.Kind == KindResult || in.Kind == KindPromo {
				continue // "aaya na maza": no instruction to negate
			}
			d := in.Span[0] - j
			if j >= in.Span[1] {
				d = j - in.Span[1] + 1
			}
			if d < bestD || (d == bestD && in.Span[1] <= j) {
				best, bestD = k, d
			}
		}
		if best >= 0 {
			r.Intents[best].Negated = true
		}
	}
}

// strict reports whether r is the message's one instruction.
func (l *Lexicon) strict(r Reading, toks []token, used []bool) bool {
	if len(r.Intents) == 0 || r.Slots.Strike > 0 || r.Slots.Underlying != "" {
		return false
	}
	kind := r.Intents[0].Kind
	for _, in := range r.Intents {
		if in.Kind != kind || in.Negated || in.tag {
			return false
		}
	}
	for i, t := range toks {
		switch {
		case used[i]:
		case t.num:
			if !withNumbers[kind] {
				return false
			}
		case t.sym != "":
			return false // "?" or a "%" outside a phrase
		case !fillers[t.key]:
			return false
		}
	}
	return true
}

// slots reads the values of toks; digitUsed marks the numbers a "$" took
// (a target's number, not a price).
func slots(toks []token, digitUsed []bool) Slots {
	var s Slots
	opt := func(i int) string {
		if i < 0 || i >= len(toks) {
			return ""
		}
		switch toks[i].raw {
		case "ce", "call":
			return "CE"
		case "pe", "put":
			return "PE"
		}
		return ""
	}
	skip := make([]bool, len(toks))
	for i, t := range toks {
		switch {
		case t.num && t.paise%100 == 0 && t.paise >= 100000 && t.paise <= 99999900 && (opt(i-1) != "" || opt(i+1) != ""):
			s.Strike = t.paise / 100
			if s.Opt = opt(i + 1); s.Opt == "" {
				s.Opt = opt(i - 1)
			}
			skip[i] = true
		case t.key == "banknifty", t.key == "nifty" && i > 0 && toks[i-1].raw == "bank",
			t.key == "nifty" && i+1 < len(toks) && toks[i+1].raw == "bank":
			s.Underlying = "BANKNIFTY"
		case t.key == "nifty" && s.Underlying == "":
			s.Underlying = "NIFTY"
		case t.key == "sensex":
			s.Underlying = "SENSEX"
		case !t.num && ordinals[t.key] > 0:
			s.Ordinal = ordinals[t.key]
		case t.num && digitUsed[i]:
			s.Ordinal = t.digit
			skip[i] = true
		case t.num && i+1 < len(toks) && toks[i+1].key == "point":
			s.Points = append(s.Points, t.paise)
			skip[i] = true
		case t.num && i+1 < len(toks) && toks[i+1].sym == "%":
			s.Percent = append(s.Percent, t.paise/100)
			skip[i] = true
		}
	}
	prev := -1
	for i, t := range toks {
		if !t.num || skip[i] {
			continue
		}
		s.Prices = append(s.Prices, t.paise)
		if t.sepped && prev >= 0 && prev == i-1 || t.sepped && prev >= 0 && prev == i-2 && toks[i-1].key == "to" {
			s.Ranges = append(s.Ranges, [2]int64{toks[prev].paise, t.paise})
		}
		prev = i
	}
	return s
}

var ordinals = map[string]int{"first": 1, "second": 2, "third": 3, "fourth": 4, "fifth": 5}

// tokenize normalizes text (NFKC, lowercase, apostrophes dropped) and
// splits it into words, numbers and the symbols "?", "%", "#", "$".
// Letters and digits glued together split ("t1", "tg1", "28pe"), except an
// ordinal ("1st"). A number after "-", "–", "/" or the word "to" that
// follows a number is marked sepped (a range).
func tokenize(text string) []token {
	text = strings.ToLower(norm.NFKC.String(text))
	text = strings.NewReplacer("'", "", "’", "", "`", "").Replace(text)
	text = reLinks.ReplaceAllString(text, " ")
	var toks []token
	rs := []rune(text)
	sep := false // a range separator since the last number
	for i := 0; i < len(rs); {
		c := rs[i]
		switch {
		case unicode.IsLetter(c):
			j := i
			for j < len(rs) && (unicode.IsLetter(rs[j]) || unicode.IsMark(rs[j])) {
				j++
			}
			w := string(rs[i:j])
			// "1st": digits glued to an ordinal suffix stay one word.
			if n := len(toks); n > 0 && toks[n-1].num && isOrdSuffix(w) && i > 0 && unicode.IsDigit(rs[i-1]) {
				toks[n-1] = token{raw: toks[n-1].raw + w}
			} else {
				toks = append(toks, token{raw: w})
			}
			if w == "to" && len(toks) >= 2 && toks[len(toks)-2].num {
				sep = true
			} else {
				sep = false
			}
			i = j
		case unicode.IsDigit(c):
			j := i
			for j < len(rs) && unicode.IsDigit(rs[j]) {
				j++
			}
			if j+1 < len(rs) && rs[j] == '.' && unicode.IsDigit(rs[j+1]) {
				j++
				for j < len(rs) && unicode.IsDigit(rs[j]) {
					j++
				}
			}
			raw := string(rs[i:j])
			t := token{raw: raw, num: true, paise: paiseOf(raw), sepped: sep && len(toks) > 0}
			if v, err := strconv.Atoi(raw); err == nil && v >= 1 && v <= 9 {
				t.digit = v
			}
			toks = append(toks, t)
			sep = false
			i = j
		default:
			switch c {
			case '?', '%', '#', '$':
				toks = append(toks, token{raw: string(c), sym: string(c)})
				sep = false
			case '-', '–', '—', '/':
				sep = len(toks) > 0 && toks[len(toks)-1].num
			}
			i++
		}
	}
	for i := range toks {
		if toks[i].num || toks[i].sym != "" {
			toks[i].key = toks[i].raw
		}
	}
	return toks
}

// reLinks are links and @handles: never words of the message.
var reLinks = regexp.MustCompile(`(?:https?://|www\.|t\.me/)\S+|@\w+`)

func isOrdSuffix(w string) bool { return w == "st" || w == "nd" || w == "rd" || w == "th" }

// paiseOf is "28.5" in paise (2850); digits past the second decimal are
// dropped. No float on the way.
func paiseOf(s string) int64 {
	whole, frac, _ := strings.Cut(s, ".")
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return 0
	}
	frac = (frac + "00")[:2]
	f, _ := strconv.ParseInt(frac, 10, 64)
	return w*100 + f
}
