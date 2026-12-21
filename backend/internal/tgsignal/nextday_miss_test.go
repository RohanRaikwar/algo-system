package tgsignal

import "testing"

func TestNextDayMisses(t *testing.T) {
	const tomorrow = `{"kind":"new_call","timing":"tomorrow"}`
	rows := []LexRow{
		// Caught: the lexicon reads NEXT_DAY ("btst").
		{ChatID: 1, MsgID: 1, Text: "BTST NIFTY 25600 CE buy above 66 sl 56", LLM: tomorrow},
		// Missed: a novel marker the lexicon does not know yet.
		{ChatID: 1, MsgID: 2, Text: "positional NIFTY 25600 CE buy above 66 sl 56", LLM: tomorrow},
		{ChatID: 1, MsgID: 3, Text: "positional NIFTY 25650 CE buy above 70 sl 60", LLM: tomorrow},
		// Not a next-day call: ignored.
		{ChatID: 1, MsgID: 4, Text: "NIFTY 25600 CE buy above 66", LLM: `{"kind":"new_call","timing":"today"}`},
		// A follow-up with timing is not a new call: ignored.
		{ChatID: 1, MsgID: 5, Text: "hold for tomorrow", LLM: `{"kind":"follow_up","timing":"tomorrow"}`},
	}
	rep := NextDayMisses(rows)
	if rep.Caught != 1 {
		t.Fatalf("Caught = %d, want 1", rep.Caught)
	}
	// The two "positional" calls share one masked shape.
	if len(rep.Missed) != 1 || rep.Missed[0].Count != 2 {
		t.Fatalf("Missed = %+v, want 1 shape counted twice", rep.Missed)
	}
	// "positional" is the unknown word to add.
	var found bool
	for _, w := range rep.Words {
		if w.Word == "positional" && w.Count == 2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("Words = %+v, want positional×2", rep.Words)
	}
}
