package lexicon

import (
	"bufio"
	"os"
	"reflect"
	"strings"
	"testing"
)

type goldenCase struct {
	line    int
	text    string
	intents []string // "!" prefix = negated
	strict  bool
}

func loadCases(t testing.TB) []goldenCase {
	t.Helper()
	f, err := os.Open("testdata/cases.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []goldenCase
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		n++
		l := sc.Text()
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		p := strings.Split(l, "\t")
		if len(p) != 3 {
			t.Fatalf("cases.tsv:%d: want 3 columns: %q", n, l)
		}
		c := goldenCase{line: n, text: strings.ReplaceAll(p[0], `\n`, "\n"), strict: p[2] == "y"}
		if p[1] != "-" {
			c.intents = strings.Split(p[1], ",")
		}
		out = append(out, c)
	}
	return out
}

func kinds(r Reading) []string {
	var out []string
	for _, in := range r.Intents {
		k := in.Kind
		if in.Negated {
			k = "!" + k
		}
		out = append(out, k)
	}
	return out
}

// Every golden message reads as its row says.
func TestGoldenCases(t *testing.T) {
	for _, c := range loadCases(t) {
		r := Read(c.text)
		if got := kinds(r); !reflect.DeepEqual(got, c.intents) || r.Strict != c.strict {
			t.Errorf("cases.tsv:%d %q: intents %v strict %v, want %v strict %v (unknown %v)",
				c.line, c.text, got, r.Strict, c.intents, c.strict, r.Unknown)
		}
	}
}

// Every lexicon row is read by at least one golden case, so no phrase is
// added without a message that proves it.
func TestEveryRowHasCase(t *testing.T) {
	hit := map[string]bool{}
	for _, c := range loadCases(t) {
		for _, in := range Read(c.text).Intents {
			hit[in.Kind+"\t"+in.Phrase] = true
		}
	}
	for _, row := range defaultLexicon.rows {
		if !hit[row.kind+"\t"+row.phrase] {
			t.Errorf("lexicon.tsv:%d %s %q: no case in testdata/cases.tsv", row.line, row.kind, row.phrase)
		}
	}
}

// Every intent has a case in English and one in Hindi typed in English
// letters: a case is Hindi when it has a word only Hindi uses.
func TestEveryIntentBothForms(t *testing.T) {
	en, hi := map[string]bool{}, map[string]bool{}
	for _, c := range loadCases(t) {
		r := Read(c.text)
		for _, in := range r.Intents {
			if hindi(c.text) {
				hi[in.Kind] = true
			} else {
				en[in.Kind] = true
			}
		}
	}
	for _, k := range Kinds {
		if !en[k] {
			t.Errorf("%s: no English case", k)
		}
		if !hi[k] && k != KindPromo && k != KindResult && k != KindBuy {
			t.Errorf("%s: no Hindi case", k)
		}
	}
}

var hindiWords = map[string]bool{"karo": true, "kar": true, "lo": true, "lena": true, "do": true, "abhi": true, "ab": true, "bhai": true,
	"niklo": true, "nikalo": true, "nikal": true, "bahar": true, "jao": true, "aao": true, "gaya": true, "gya": true, "gyi": true,
	"pe": true, "par": true, "mat": true, "nahi": true, "nhi": true, "aadha": true, "pehla": true, "dusra": true, "teesra": true,
	"sab": true, "saare": true, "lag": true, "badlo": true, "chhod": true, "chodo": true, "pakad": true, "pakdo": true, "rakho": true,
	"aur": true, "kharido": true, "ruko": true, "ka": true, "lelo": true, "le": true, "hai": true, "h": true, "zabardast": true, "ke": true,
	"kal": true, "liye": true}

func hindi(text string) bool {
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !(r >= 'a' && r <= 'z') }) {
		if hindiWords[w] {
			return true
		}
	}
	return false
}

func TestSlots(t *testing.T) {
	for _, tc := range []struct {
		text string
		want Slots
	}{
		{"Exit 28-29", Slots{Prices: []int64{2800, 2900}, Ranges: [][2]int64{{2800, 2900}}}},
		{"EXIT @ 28.5", Slots{Prices: []int64{2850}}},
		{"Active ₹191", Slots{Prices: []int64{19100}}},
		{"📊280 𝗧𝗼 350", Slots{Prices: []int64{28000, 35000}, Ranges: [][2]int64{{28000, 35000}}}},
		{"TGT 210/230", Slots{Prices: []int64{21000, 23000}, Ranges: [][2]int64{{21000, 23000}}}},
		{"25950 CE exit now", Slots{Strike: 25950, Opt: "CE"}},
		{"PE 26000 book", Slots{Strike: 26000, Opt: "PE"}},
		{"NIFTY 26000 put", Slots{Strike: 26000, Opt: "PE", Underlying: "NIFTY"}},
		{"bank nifty 52000 call", Slots{Strike: 52000, Opt: "CE", Underlying: "BANKNIFTY"}},
		{"sl 195 par le aao", Slots{Prices: []int64{19500}}},
		{"T2 done", Slots{Ordinal: 2}},
		{"dusra target hit", Slots{Ordinal: 2}},
		{"40 points profit", Slots{Points: []int64{4000}}},
		{"50% book", Slots{Percent: []int64{50}}},
		{"２８０ fire", Slots{Prices: []int64{28000}}},
	} {
		if got := Read(tc.text).Slots; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: slots %+v, want %+v", tc.text, got, tc.want)
		}
	}
}

// Unknown lists the words no row or spelling covers: coverage output.
func TestUnknown(t *testing.T) {
	r := Read("exit kar do sab gold se")
	if !reflect.DeepEqual(r.Unknown, []string{"gold", "se"}) {
		t.Fatalf("unknown %v", r.Unknown)
	}
}

func TestHint(t *testing.T) {
	if h := Read("Exit 28-29").Hint(); h != "EXIT (exit), prices 28–29" {
		t.Fatalf("hint %q", h)
	}
	if h := Read("exit mat karo").Hint(); h != "not EXIT (exit)" {
		t.Fatalf("hint %q", h)
	}
	if h := Read("good morning").Hint(); h != "" {
		t.Fatalf("hint %q", h)
	}
}

func TestStrictKind(t *testing.T) {
	if k := Read("Jaldi niklo 🔥🔥").StrictKind(); k != KindExit {
		t.Fatalf("kind %q", k)
	}
	if k := Read("exit mat karo").StrictKind(); k != "" {
		t.Fatalf("kind %q", k)
	}
}

func BenchmarkRead(b *testing.B) {
	texts := []string{"bhai abhi bahar aa jao", "Abi active nhi hua h wait karna", "Entry modify 175\nTG 185/200/220",
		"SENSEX 84400 CE\n\nWatch Above 390\n\nTGT VIP\n\nSL VIP", "➡️192🔥🔥", "good morning everyone, aaj market strong hai"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Read(texts[i%len(texts)])
	}
}
