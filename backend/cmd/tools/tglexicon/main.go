// Command tglexicon measures how much of the tgsignal journal the lexicon
// (internal/tgsignal/lexicon) reads, so no keyword is missed:
//
//  1. missed actions: shapes the LLM read as an action and the lexicon
//     found no intent in (the next lexicon rows),
//
//  2. disagreements: strict lexicon readings the LLM read as another
//     action (wrong rows, missing negation),
//
//  3. unknown words in trade posts, most frequent first (add a spelling
//     to words.tsv or a phrase to lexicon.tsv),
//
//  4. read rate per channel.
//
//     go run ./cmd/tools/tglexicon [-db data/tgsignal.db] [-db tgsignal-2026-12-10.db.gz ...] [-days 7] [-chat ID] [-top 40]
package main

import (
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"trading-systemv1/internal/tgsignal"
)

type paths []string

func (p *paths) String() string     { return strings.Join(*p, ",") }
func (p *paths) Set(v string) error { *p = append(*p, v); return nil }

func main() {
	var dbs paths
	flag.Var(&dbs, "db", "journal file, plain or .gz (repeat for several days)")
	days := flag.Int("days", 7, "days back")
	chat := flag.Int64("chat", 0, "one chat id (0 = all)")
	top := flag.Int("top", 40, "rows per list")
	learned := flag.Bool("learned", false, "replay the LLM reads through the learner (TG_LEARN_MIN_AGREE/_DAYS) and list the shapes it would learn")
	flag.Parse()
	if len(dbs) == 0 {
		dbs = paths{envOr("TG_JOURNAL_PATH", "data/tgsignal.db")}
	}

	since := time.Now().AddDate(0, 0, -*days)
	if *learned {
		printLearned(dbs, since, *top)
		return
	}
	var rows []tgsignal.LexRow
	for _, p := range dbs {
		rs, err := readJournal(p, since, *chat)
		if err != nil {
			log.Fatalf("%s: %v", p, err)
		}
		rows = append(rows, rs...)
	}
	rep := tgsignal.LexCoverage(rows)

	fmt.Printf("%d messages since %s from %d file(s)\n\nRead rate (trade posts with an intent):\n", len(rows), since.Format("2006-01-02"), len(dbs))
	chats := make([]int64, 0, len(rep.Rate))
	for c := range rep.Rate {
		chats = append(chats, c)
	}
	sort.Slice(chats, func(a, b int) bool { return rep.Rate[chats[a]][1] > rep.Rate[chats[b]][1] })
	fmt.Printf("  %-16s %6s %6s %6s\n", "chat", "read", "posts", "%")
	for _, c := range chats {
		n := rep.Rate[c]
		fmt.Printf("  %-16d %6d %6d %5.0f%%\n", c, n[0], n[1], 100*float64(n[0])/float64(max(n[1], 1)))
	}

	fmt.Printf("\nMissed actions (LLM read an action, lexicon no intent): %d shapes\n", len(rep.Missed))
	for _, m := range head(rep.Missed, *top) {
		fmt.Printf("  %4d× %-12s chat %d  %q\n        shape: %s\n", m.Count, m.Action, m.ChatID, m.Text, m.Shape)
	}
	fmt.Printf("\nDisagreements (strict lexicon vs LLM): %d\n", len(rep.Disagree))
	for _, d := range head(rep.Disagree, *top) {
		fmt.Printf("  %d:%d  lexicon %-12s LLM %-12s %q\n", d.ChatID, d.MsgID, d.Lexicon, d.LLM, d.Text)
	}
	fmt.Printf("\nUnknown words in trade posts: %d\n", len(rep.Unknown))
	for _, w := range head(rep.Unknown, *top) {
		fmt.Printf("  %5d  %s\n", w.Count, w.Word)
	}
}

// readJournal reads one journal file; a .gz day file is unpacked to a
// temporary copy first.
func readJournal(path string, since time.Time, chat int64) ([]tgsignal.LexRow, error) {
	j, done, err := openJournal(path)
	if err != nil {
		return nil, err
	}
	defer done()
	return j.LexRows(since, chat)
}

// openJournal opens one journal file; done closes it and removes the
// unpacked copy of a .gz day file.
func openJournal(path string) (*tgsignal.Journal, func(), error) {
	if st, err := os.Stat(path); err != nil {
		return nil, nil, err
	} else if st.Size() == 0 {
		return nil, nil, fmt.Errorf("empty file (no journal)")
	}
	cleanup := func() {}
	if strings.HasSuffix(path, ".gz") {
		tmp, err := gunzip(path)
		if err != nil {
			return nil, nil, err
		}
		cleanup = func() { os.Remove(tmp) }
		path = tmp
	}
	j, err := tgsignal.OpenJournal(path)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return j, func() { j.Close(); cleanup() }, nil
}

func gunzip(path string) (string, error) {
	in, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return "", err
	}
	out, err := os.CreateTemp("", "tglexicon-*.db")
	if err != nil {
		return "", err
	}
	defer out.Close()
	if _, err := io.Copy(out, zr); err != nil {
		os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}

func head[T any](s []T, n int) []T {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// printLearned replays the journals (give the days in order) through the
// learner and lists the shapes it would hold.
func printLearned(dbs []string, since time.Time, top int) {
	cfg := tgsignal.LoadConfig()
	rp := tgsignal.NewLearnReplay(cfg.LearnMinAgree, cfg.LearnMinDays)
	for _, p := range dbs {
		j, done, err := openJournal(p)
		if err != nil {
			log.Fatalf("%s: %v", p, err)
		}
		err = rp.Feed(j, since, cfg.Defaults())
		done()
		if err != nil {
			log.Fatalf("%s: %v", p, err)
		}
	}
	shapes := rp.Shapes()
	by := map[string][]int{}
	for i, s := range shapes {
		by[s.State] = append(by[s.State], i)
	}
	fmt.Printf("%d file(s); learner: %d agree on %d days to learn\n", len(dbs), cfg.LearnMinAgree, cfg.LearnMinDays)
	for _, st := range []string{"learned", "candidate", "rejected"} {
		fmt.Printf("\n%s: %d\n", st, len(by[st]))
		for _, i := range head(by[st], top) {
			s := shapes[i]
			fmt.Printf("  %-12s %3d agree %2d disagree %d day(s)  %q  e.g. %q\n", s.Kind, s.Agree, s.Disagree, len(s.Days), s.Shape, s.Texts[len(s.Texts)-1])
			if s.Why != "" {
				fmt.Printf("      why: %s\n", s.Why)
			}
		}
	}
}
