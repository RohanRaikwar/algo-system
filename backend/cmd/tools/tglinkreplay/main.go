// Command tglinkreplay replays unreplied Telegram posts through the
// current attribution rules (which open call a post belongs to) and lists
// every post linked differently from the older rule "the chat's latest
// open call", plus the posts that are now only a guess (several open
// calls, nothing in the post picks one: they wait for the LLM).
//
//	go run ./cmd/tools/tglinkreplay -db data/extract/2026-12-10/tgsignal-2026-12-10.db [-db ...] [-chat ID]
package main

import (
	"flag"
	"fmt"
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
	flag.Var(&dbs, "db", "journal file (repeat for several days)")
	chat := flag.Int64("chat", 0, "one chat id (0 = all)")
	flag.Parse()
	if len(dbs) == 0 {
		log.Fatal("give at least one -db")
	}
	ist := time.FixedZone("IST", 5*3600+1800)
	defs := tgsignal.LoadConfig().Defaults()

	total := tgsignal.LinkReplay{Kinds: map[string]int{}}
	for _, p := range dbs {
		if st, err := os.Stat(p); err != nil || st.Size() == 0 {
			log.Fatalf("%s: missing or empty", p)
		}
		j, err := tgsignal.OpenJournal(p)
		if err != nil {
			log.Fatalf("%s: %v", p, err)
		}
		rep, err := j.ReplayLinks(time.Time{}, *chat, defs, ist)
		j.Close()
		if err != nil {
			log.Fatalf("%s: %v", p, err)
		}
		total.Posts += rep.Posts
		for k, n := range rep.Kinds {
			total.Kinds[k] += n
		}
		total.Changed = append(total.Changed, rep.Changed...)
		total.Guesses = append(total.Guesses, rep.Guesses...)
	}

	fmt.Printf("%d unreplied posts with an open call, from %d file(s)\n", total.Posts, len(dbs))
	kinds := make([]string, 0, len(total.Kinds))
	for k := range total.Kinds {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		fmt.Printf("  %-8s %5d\n", k, total.Kinds[k])
	}
	show := func(title string, cs []tgsignal.LinkChange) {
		fmt.Printf("\n%s: %d\n", title, len(cs))
		for _, c := range cs {
			fmt.Printf("  %s %d:%d  latest %d → %d  %s\n      %q\n", c.SentAt.In(ist).Format("01-02 15:04"), c.ChatID, c.MsgID, c.Old, c.New, c.Label, clip(c.Text))
		}
	}
	show("Linked to another call than the latest", total.Changed)
	show("Guesses (now wait for the LLM)", total.Guesses)
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 90 {
		return string(r[:90]) + "…"
	}
	return s
}
