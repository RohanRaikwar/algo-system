package lexicon

import (
	"reflect"
	"sync"
	"testing"
)

func TestConfidence(t *testing.T) {
	for _, c := range []struct {
		text, conf string
		why        []string
	}{
		{"exit", ConfHigh, nil},
		{"bhai abhi bahar aa jao", ConfHigh, nil},
		{"exit mat karo", ConfLow, []string{"negated EXIT"}},
		{"exit hold", ConfLow, []string{"conflict EXIT/HOLD"}},
		{"exit kar?", ConfLow, []string{"question"}},
		{"exit jhatka", ConfLow, []string{"unknown: jhatka"}},
		{"exit 22800 ce", ConfMedium, nil},
		{"good morning", ConfNone, nil},
	} {
		r := Read(c.text)
		if r.Confidence != c.conf || !reflect.DeepEqual(r.Why, c.why) {
			t.Errorf("%q: %s %v, want %s %v", c.text, r.Confidence, r.Why, c.conf, c.why)
		}
	}
}

func TestShape(t *testing.T) {
	for _, c := range []struct {
		text, shape string
		ok          bool
	}{
		{"Bhai jhaaatka kha liya 🙏", "jhatka kha liya", true},
		{"Jhatka 28 pe", "jhatka #", true},
		{"exit mat karo", "", false},   // negation
		{"jhatka?", "", false},         // question
		{"jhatka 22800 ce", "", false}, // contract
		{"a b c d e f g h", "", false}, // too long
		{"bhai", "", false},            // fillers only
		{"exit", "", false},            // already strict: nothing to learn
	} {
		s, ok := Shape(c.text)
		if s != c.shape || ok != c.ok {
			t.Errorf("%q: %q %v, want %q %v", c.text, s, ok, c.shape, c.ok)
		}
	}
}

// A promoted shape reads strict with confidence "learned"; fillers around
// it keep it strict; a number placeholder takes any price.
func TestLearnedOverlay(t *testing.T) {
	t.Cleanup(func() { SetLearned(nil) })
	if Read("jhatka lag gaya").Strict {
		t.Fatal("strict before learning")
	}
	skipped := SetLearned([]Learned{{Shape: "jhatka lag gaya", Kind: KindSLHit}, {Shape: "jhatka # pe", Kind: KindExit}})
	if len(skipped) != 0 {
		t.Fatalf("skipped %v", skipped)
	}
	r := Read("bhai jhatka lag gaya 😢")
	if r.StrictKind() != KindSLHit || r.Confidence != ConfLearned || !r.Intents[0].Learned {
		t.Fatalf("reading %+v", r)
	}
	if r := Read("jhatka 31.5 pe"); r.StrictKind() != KindExit || r.Slots.Prices[0] != 3150 {
		t.Fatalf("reading %+v", r)
	}
	if r := Read("jhatka lag gaya mat"); r.Strict {
		t.Fatalf("negated learned read strict: %+v", r)
	}
	SetLearned(nil)
	if Read("jhatka lag gaya").Strict {
		t.Fatal("strict after reset")
	}
}

// A learned shape never replaces a curated phrase, and a bad kind is
// skipped.
func TestLearnedNeverBeatsCurated(t *testing.T) {
	t.Cleanup(func() { SetLearned(nil) })
	skipped := SetLearned([]Learned{{Shape: "hold", Kind: KindExit}, {Shape: "xyz", Kind: "NOPE"}})
	if len(skipped) != 2 {
		t.Fatalf("skipped %v", skipped)
	}
	if k := Read("hold").Intents[0].Kind; k != KindHold {
		t.Fatalf("hold read as %s", k)
	}
}

func TestLearnedSwapRace(t *testing.T) {
	t.Cleanup(func() { SetLearned(nil) })
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			SetLearned([]Learned{{Shape: "jhatka lag gaya", Kind: KindSLHit}})
			SetLearned(nil)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			Read("bhai jhatka lag gaya")
		}
	}()
	wg.Wait()
}
