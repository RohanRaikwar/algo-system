// Package lexicon reads what a Telegram trading message says, in English
// and in Hindi typed in English letters ("niklo", "sl hit ho gaya").
//
// One shared lexicon replaces per-rule word lists: words.tsv maps every
// spelling of a word to one canonical word, lexicon.tsv lists the intent
// phrases in canonical words. A message is normalized once (NFKC, so
// math-bold letters and fullwidth digits read as plain ones), split into
// tokens, and matched against a token trie in one left-to-right pass,
// longest phrase first. Read returns every intent with its negation, the
// values in the message (prices, ranges, contract, ordinal, points,
// percent), the words no row covers, and whether the whole message is one
// intent (Strict): only a strict reading may act without the LLM.
package lexicon

import (
	"bufio"
	_ "embed"
	"fmt"
	"strings"
	"sync/atomic"
)

// Intent kinds.
const (
	KindActive      = "ACTIVE"
	KindWait        = "WAIT"
	KindExit        = "EXIT"
	KindPartialBook = "PARTIAL_BOOK"
	KindSLHit       = "SL_HIT"
	KindTargetStep  = "TARGET_STEP"
	KindAllTargets  = "ALL_TARGETS"
	KindSLMove      = "SL_MOVE"
	KindCTC         = "CTC"
	KindTrail       = "TRAIL"
	KindSetTargets  = "SET_TARGETS"
	KindEntryModify = "ENTRY_MODIFY"
	KindCancel      = "CANCEL"
	KindHold        = "HOLD"
	KindAdd         = "ADD"
	KindBuy         = "BUY"
	KindNextDay     = "NEXT_DAY"
	KindResult      = "RESULT"
	KindPromo       = "PROMO"
)

// Kinds lists every intent kind.
var Kinds = []string{KindActive, KindWait, KindExit, KindPartialBook, KindSLHit, KindTargetStep, KindAllTargets,
	KindSLMove, KindCTC, KindTrail, KindSetTargets, KindEntryModify, KindCancel, KindHold, KindAdd, KindBuy,
	KindNextDay, KindResult, KindPromo}

// withNumbers are the kinds a strict message may carry prices with
// ("Exit 28-29", "Active 191", "TGT 210/230").
var withNumbers = map[string]bool{KindActive: true, KindExit: true, KindPartialBook: true, KindSLMove: true,
	KindSetTargets: true, KindEntryModify: true}

// fillers are canonical words a strict message may carry besides its
// phrase: address, urgency and verb helpers ("bhai abhi bahar aa jao").
var fillers = map[string]bool{"bhai": true, "please": true, "sab": true, "log": true, "all": true, "now": true,
	"fast": true, "kar": true, "do": true, "lo": true, "le": true, "aa": true, "ja": true, "pe": true, "at": true,
	"to": true, "sir": true, "ji": true, "guys": true}

// negator is the canonical negation word ("mat", "nahi", "don't").
const negator = "not"

// Placeholder trie keys: "#" any number, "$" a number 1–9.
const (
	keyNum   = "\x00#"
	keyDigit = "\x00$"
)

//go:embed lexicon.tsv
var lexiconTSV string

//go:embed words.tsv
var wordsTSV string

type row struct {
	kind    string
	phrase  string // as written in lexicon.tsv
	tag     bool   // tags only: a message it matches is never strict
	learned bool   // a learned shape (SetLearned), not a lexicon.tsv row
	line    int
	keys    []string
}

type node struct {
	next map[string]*node
	row  *row
}

// Lexicon is a compiled lexicon.
type Lexicon struct {
	rows  []*row
	root  *node
	canon map[string]string // spelling → canonical word
	vocab map[string]bool   // every canonical word in words.tsv or a phrase
}

var defaultLexicon = mustLoad(lexiconTSV, wordsTSV)

// current is the lexicon Read uses: the built-in one with the learned
// shapes on top, swapped whole by SetLearned (Read never locks).
var current atomic.Pointer[Lexicon]

func init() { current.Store(defaultLexicon) }

func mustLoad(lex, words string) *Lexicon {
	l, err := load(lex, words)
	if err != nil {
		panic("lexicon: " + err.Error())
	}
	return l
}

// load compiles the two tables.
func load(lex, words string) (*Lexicon, error) {
	l := &Lexicon{root: &node{}, canon: map[string]string{}, vocab: map[string]bool{}}
	err := eachRow(words, func(n int, f []string) error {
		if len(f) != 2 {
			return fmt.Errorf("words.tsv:%d: want canonical<TAB>variants", n)
		}
		c := f[0]
		l.vocab[c] = true
		for _, v := range append(strings.Fields(f[1]), c) {
			if old, ok := l.canon[v]; ok && old != c {
				return fmt.Errorf("words.tsv:%d: %q is a spelling of both %q and %q", n, v, old, c)
			}
			l.canon[v] = c
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = eachRow(lex, func(n int, f []string) error {
		if len(f) < 2 || len(f) > 3 || (len(f) == 3 && f[2] != "tag") {
			return fmt.Errorf("lexicon.tsv:%d: want KIND<TAB>phrase[<TAB>tag]", n)
		}
		r := &row{kind: f[0], phrase: f[1], tag: len(f) == 3, line: n}
		for _, t := range tokenize(f[1]) {
			switch {
			case t.sym == "#":
				r.keys = append(r.keys, keyNum)
			case t.sym == "$":
				r.keys = append(r.keys, keyDigit)
			case t.sym != "":
				r.keys = append(r.keys, t.sym)
			case t.num:
				r.keys = append(r.keys, t.raw)
			default:
				k := l.canonOf(t.raw)
				l.vocab[k] = true
				r.keys = append(r.keys, k)
			}
		}
		if len(r.keys) == 0 {
			return fmt.Errorf("lexicon.tsv:%d: empty phrase", n)
		}
		nd := l.root
		for _, k := range r.keys {
			if nd.next == nil {
				nd.next = map[string]*node{}
			}
			if nd.next[k] == nil {
				nd.next[k] = &node{}
			}
			nd = nd.next[k]
		}
		if nd.row != nil {
			return fmt.Errorf("lexicon.tsv:%d: %q is the same phrase as line %d", n, f[1], nd.row.line)
		}
		nd.row = r
		l.rows = append(l.rows, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, k := range Kinds {
		if !l.hasKind(k) {
			return nil, fmt.Errorf("lexicon.tsv: no row for %s", k)
		}
	}
	for _, r := range l.rows {
		if !l.knownKind(r.kind) {
			return nil, fmt.Errorf("lexicon.tsv:%d: unknown kind %s", r.line, r.kind)
		}
	}
	return l, nil
}

func (l *Lexicon) hasKind(k string) bool {
	for _, r := range l.rows {
		if r.kind == k {
			return true
		}
	}
	return false
}

func (l *Lexicon) knownKind(k string) bool {
	for _, x := range Kinds {
		if x == k {
			return true
		}
	}
	return false
}

// eachRow calls f with the tab-separated fields of every row that is not
// blank or a "#" comment.
func eachRow(s string, f func(line int, fields []string) error) error {
	sc := bufio.NewScanner(strings.NewReader(s))
	n := 0
	for sc.Scan() {
		n++
		t := strings.TrimRight(sc.Text(), " \r")
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if err := f(n, strings.Split(t, "\t")); err != nil {
			return err
		}
	}
	return sc.Err()
}

// canonOf is a word's canonical spelling: as listed, else with repeated
// letters squeezed to two, then to one ("exiiiit" → "exiit"); a word no
// table knows stays itself.
func (l *Lexicon) canonOf(w string) string {
	if c, ok := l.canon[w]; ok {
		return c
	}
	for _, n := range []int{2, 1} {
		s := squeeze(w, n)
		if c, ok := l.canon[s]; ok {
			return c
		}
		if l.vocab[s] {
			return s
		}
	}
	return w
}

// squeeze cuts every run of one letter to at most n.
func squeeze(w string, n int) string {
	var b strings.Builder
	var last rune
	run := 0
	for _, r := range w {
		if r == last {
			run++
		} else {
			last, run = r, 1
		}
		if run <= n {
			b.WriteRune(r)
		}
	}
	return b.String()
}
