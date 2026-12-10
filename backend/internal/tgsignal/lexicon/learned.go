package lexicon

import (
	"fmt"
	"strings"
)

// Learned is a shape the LLM read as one action often enough to act on
// (tgsignal's learner): Shape is canonical words with "#" for a number,
// as Shape returns it.
type Learned struct {
	Shape string
	Kind  string
}

// maxShape is the longest shape learned, in tokens: short instructions
// only, never a paragraph.
const maxShape = 6

// Shape is text as a learnable shape: its canonical words, numbers as
// "#", without fillers at either end ("Bhai jhaaatka kha liya 🙏" →
// "jhatka kha liya"). ok is false for a post that cannot be learned: one
// the lexicon already reads strict, with a negator, a question, a
// contract or an underlying, fillers only, or longer than 6 tokens.
func Shape(text string) (shape string, ok bool) {
	l := current.Load()
	r := l.Read(text)
	if r.Strict || r.Slots.Strike > 0 || r.Slots.Underlying != "" {
		return "", false
	}
	words := l.words(text)
	for _, w := range words {
		if w == negator || w == "?" || w == "%" || w == "$" {
			return "", false // a negation or a question: not a plain instruction
		}
	}
	for len(words) > 0 && fillers[words[0]] {
		words = words[1:]
	}
	for len(words) > 0 && fillers[words[len(words)-1]] {
		words = words[:len(words)-1]
	}
	if len(words) == 0 || len(words) > maxShape {
		return "", false
	}
	return strings.Join(words, " "), true
}

// SetLearned makes Read use the built-in lexicon plus shapes, replacing
// the shapes set before (nil: none). A shape whose words are a lexicon
// phrase already, or of an unknown kind, is skipped and reported.
func SetLearned(shapes []Learned) (skipped []string) {
	l, skipped := defaultLexicon.withLearned(shapes)
	current.Store(l)
	return skipped
}

// withLearned is a copy of l with shapes added to its trie.
func (l *Lexicon) withLearned(shapes []Learned) (*Lexicon, []string) {
	if len(shapes) == 0 {
		return l, nil
	}
	c := &Lexicon{rows: append([]*row(nil), l.rows...), root: cloneNode(l.root), canon: l.canon, vocab: make(map[string]bool, len(l.vocab))}
	for k := range l.vocab {
		c.vocab[k] = true
	}
	var skipped []string
	for _, s := range shapes {
		if !c.knownKind(s.Kind) {
			skipped = append(skipped, fmt.Sprintf("%q: unknown kind %s", s.Shape, s.Kind))
			continue
		}
		r := &row{kind: s.Kind, phrase: s.Shape, learned: true}
		for _, w := range strings.Fields(s.Shape) {
			if w == "#" {
				r.keys = append(r.keys, keyNum)
				continue
			}
			r.keys = append(r.keys, w)
		}
		if len(r.keys) == 0 {
			continue
		}
		nd := c.root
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
			skipped = append(skipped, fmt.Sprintf("%q: already %s %q", s.Shape, nd.row.kind, nd.row.phrase))
			continue
		}
		nd.row = r
		c.rows = append(c.rows, r)
		for _, k := range r.keys {
			if k != keyNum {
				c.vocab[k] = true
			}
		}
	}
	return c, skipped
}

func cloneNode(n *node) *node {
	c := &node{row: n.row}
	if n.next != nil {
		c.next = make(map[string]*node, len(n.next))
		for k, v := range n.next {
			c.next[k] = cloneNode(v)
		}
	}
	return c
}

// Words is text's canonical words, numbers as "#", unknown words with
// repeated letters squeezed to one.
func Words(text string) []string { return current.Load().words(text) }

func (l *Lexicon) words(text string) []string {
	var words []string
	for _, t := range tokenize(text) {
		switch {
		case t.sym != "":
			words = append(words, t.sym)
		case t.num:
			words = append(words, "#")
		default:
			k := l.canonOf(t.raw)
			if k == t.raw && !l.vocab[k] && !fillers[k] {
				k = squeeze(k, 1) // unknown: one spelling for "jhaaatka"
			}
			words = append(words, k)
		}
	}
	return words
}
