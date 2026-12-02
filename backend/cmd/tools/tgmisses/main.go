// Command tgmisses lists the Telegram messages the regex could not read
// and the LLM did (calls, follow-ups, targets), grouped by channel and
// message shape (numbers masked), most frequent first, with each
// channel's code read rate. The top shapes are the next regex rules.
//
//	go run ./cmd/tools/tgmisses [-days 7] [-chat ID] [-db data/tgsignal.db] [-top 30]
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"time"

	"trading-systemv1/internal/tgsignal"
)

func main() {
	days := flag.Int("days", 7, "days back")
	chat := flag.Int64("chat", 0, "one chat id (0 = all)")
	path := flag.String("db", envOr("TG_JOURNAL_PATH", "data/tgsignal.db"), "tgsignal journal")
	top := flag.Int("top", 30, "shapes to list")
	flag.Parse()

	if _, err := os.Stat(*path); err != nil {
		log.Fatalf("journal %s: %v", *path, err)
	}
	j, err := tgsignal.OpenJournal(*path)
	if err != nil {
		log.Fatal(err)
	}
	defer j.Close()
	since := time.Now().AddDate(0, 0, -*days)
	misses, counts, err := j.Misses(since, *chat)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Readings since %s (code = regex or local format, LLM = only the LLM read it)\n\n", since.Format("2006-01-02"))
	chats := make([]int64, 0, len(counts))
	for c := range counts {
		chats = append(chats, c)
	}
	sort.Slice(chats, func(a, b int) bool { return counts[chats[a]][1] > counts[chats[b]][1] })
	fmt.Printf("%-16s %6s %6s %7s\n", "chat", "code", "LLM", "code %")
	for _, c := range chats {
		n := counts[c]
		fmt.Printf("%-16d %6d %6d %6.0f%%\n", c, n[0], n[1], 100*float64(n[0])/float64(max(n[0]+n[1], 1)))
	}

	groups := tgsignal.GroupMisses(misses)
	fmt.Printf("\n%d misses in %d shapes", len(misses), len(groups))
	if len(groups) > *top {
		fmt.Printf(", top %d", *top)
		groups = groups[:*top]
	}
	fmt.Println(":")
	for _, g := range groups {
		fmt.Printf("\n%4d× %-9s chat %d\n      shape: %s\n      last:  %q (%s)\n      LLM:   %s\n",
			g.Count, g.Kind, g.ChatID, g.Shape, g.Last.Text, g.Last.SentAt.Format("01-02 15:04"), g.Last.LLM)
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
