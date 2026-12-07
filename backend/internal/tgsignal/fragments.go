package tgsignal

import (
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Some callers split one call over several posts: the contract in a chart
// image or a short line, "Buy Above ₹200++" next, "SL 188 / TGT 211-220"
// as a reply. Read one by one, every part is refused. The fragment buffer
// keeps each chat's recent parts for a short window and joins them: when
// the joined text parses as a complete call, the post that says BUY is
// routed again as that call (its later replies, "Active" included, link to
// it). An image's parts only ever complete a call: a call needs a text
// part that says BUY.

// fragment is one post's part of a call.
type fragment struct {
	m        inMsg
	text     string // text read for the join (an image: its read)
	at       time.Time
	contract bool // names a contract ("26000 CE")
	buy      bool // says BUY with a price
	image    bool
}

// fragments holds each chat's recent fragments, and its photos waiting
// for a call text (not downloaded until one comes).
type fragments struct {
	window time.Duration
	mu     sync.Mutex
	chats  map[int64][]fragment
	photos map[int64][]parkedPhoto
}

// parkedPhoto is a photo posted with no call text yet.
type parkedPhoto struct {
	m  inMsg
	at time.Time
}

func newFragments(window time.Duration) *fragments {
	return &fragments{window: window, chats: make(map[int64][]fragment), photos: make(map[int64][]parkedPhoto)}
}

// callText reports whether f is the text half of a screenshot call: it
// says BUY with a price and names no contract.
func (f fragment) callText() bool { return !f.image && f.buy && !f.contract }

// buyWaiting reports whether chat has a call text in the window that a
// screenshot can complete.
func (fs *fragments) buyWaiting(chat int64, now time.Time) bool {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, f := range fs.live(chat, now) {
		if f.callText() {
			return true
		}
	}
	return false
}

// park keeps a photo for the window, in case a call text follows.
func (fs *fragments) park(m inMsg, now time.Time) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	keep := fs.photos[m.ChatID][:0]
	for _, p := range fs.photos[m.ChatID] {
		if now.Sub(p.at) <= fs.window {
			keep = append(keep, p)
		}
	}
	fs.photos[m.ChatID] = append(keep, parkedPhoto{m: m, at: now})
}

// takePhoto removes and returns chat's newest photo still in the window.
func (fs *fragments) takePhoto(chat int64, now time.Time) (inMsg, bool) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	list := fs.photos[chat]
	delete(fs.photos, chat)
	for i := len(list) - 1; i >= 0; i-- {
		if now.Sub(list[i].at) <= fs.window {
			return list[i].m, true
		}
	}
	return inMsg{}, false
}

var (
	reHasPrice = regexp.MustCompile(`\d+(?:\.\d+)?`)
	// A contract line that reports a past trade is no part of a new call.
	reFragDone = regexp.MustCompile(`(?i)\b(done|hit|achieved|booked|paid|exit(ed)?|closed|profit|completed?)\b`)
)

// fragmentOf reports whether text is a part of a call and what it holds.
// A complete call is not a fragment.
func fragmentOf(m inMsg, text string, image bool, now time.Time) (fragment, bool) {
	up := normalizeUnderlying(text)
	f := fragment{m: m, text: text, at: now, image: image}
	f.contract = reContract.MatchString(up) && !reFragDone.MatchString(text)
	f.buy = reBuy.MatchString(up) && reHasPrice.MatchString(up)
	levels := (reSL.MatchString(up) || reTarget.MatchString(up)) && reHasPrice.MatchString(up) && !reFragDone.MatchString(text)
	return f, f.contract || f.buy || levels
}

// assembled is a complete call joined from fragments.
type assembled struct {
	base  inMsg  // the post that says BUY: the call's message
	text  string // the joined text
	ids   []int  // every fragment's message id (base included)
	parts int
}

// add keeps f and tries the join with the chat's other fragments. ok is a
// joined text that parses as a complete call.
func (fs *fragments) add(f fragment) (assembled, bool) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	list := fs.live(f.m.ChatID, f.at)
	list = append(list, f)
	fs.chats[f.m.ChatID] = list
	a, ok := join(list)
	if ok {
		delete(fs.chats, f.m.ChatID)
		delete(fs.photos, f.m.ChatID)
	}
	return a, ok
}

// clear drops a chat's fragments: a complete call starts a new context.
func (fs *fragments) clear(chat int64) {
	fs.mu.Lock()
	delete(fs.chats, chat)
	delete(fs.photos, chat)
	fs.mu.Unlock()
}

// live is a chat's fragments still in the window. The caller holds mu.
func (fs *fragments) live(chat int64, now time.Time) []fragment {
	list := fs.chats[chat]
	keep := list[:0]
	for _, f := range list {
		if now.Sub(f.at) <= fs.window {
			keep = append(keep, f)
		}
	}
	return keep
}

// join puts the contract part first (prices are read after the contract)
// and the rest in message order, and parses the result. It needs exactly
// one contract part and one text part that says BUY; two contracts are
// ambiguous and never joined.
func join(list []fragment) (assembled, bool) {
	var contract *fragment
	var base *fragment
	for i := range list {
		f := &list[i]
		if f.contract {
			if contract != nil && contract.text != f.text {
				return assembled{}, false
			}
			if contract == nil {
				contract = f
			}
		}
		if f.buy && !f.image && (base == nil || f.m.MsgID > base.m.MsgID) {
			base = f
		}
	}
	if contract == nil || base == nil || len(list) < 2 {
		return assembled{}, false
	}
	rest := make([]fragment, 0, len(list))
	for _, f := range list {
		if f.m.MsgID != contract.m.MsgID || f.image != contract.image {
			rest = append(rest, f)
		}
	}
	sort.SliceStable(rest, func(i, j int) bool { return rest[i].m.MsgID < rest[j].m.MsgID })
	parts := []string{contract.text}
	ids := []int{contract.m.MsgID}
	for _, f := range rest {
		parts = append(parts, f.text)
		ids = append(ids, f.m.MsgID)
	}
	text := strings.Join(parts, "\n")
	if _, err := Parse(text); err != nil && err != ErrNoSL {
		return assembled{}, false
	}
	return assembled{base: base.m, text: text, ids: ids, parts: len(parts)}, true
}
