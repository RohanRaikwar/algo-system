package tgsignal

import "testing"

func TestConfirmPrice(t *testing.T) {
	for text, want := range map[string]int64{
		"Buy at 121":          12100,
		"buy @ 115.5":         11550,
		"Active 215":          21500,
		"121":                 12100,
		"Buy SENSEX 83300 CE": 0,
		"Active":              0,
	} {
		if got := confirmPrice(text); got != want {
			t.Errorf("%q: %d, want %d", text, got, want)
		}
	}
}
