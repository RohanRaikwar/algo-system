// Command tgstatereplay runs the calls of Telegram journals through
// tgsignal's current call state and the shared state machine
// (internal/tgcall) and lists where they differ. Read-only on the calls.
//
//	go run ./cmd/tools/tgstatereplay -db data/extract/2026-12-10/tgsignal-2026-12-10.db [-db ...] [-chat ID]
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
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
	calls, diffs := 0, 0
	for _, p := range dbs {
		if st, err := os.Stat(p); err != nil || st.Size() == 0 {
			log.Fatalf("%s: missing or empty", p)
		}
		j, err := tgsignal.OpenJournal(p)
		if err != nil {
			log.Fatalf("%s: %v", p, err)
		}
		rep, err := j.ReplayStates(time.Time{}, *chat, defs, ist)
		j.Close()
		if err != nil {
			log.Fatalf("%s: %v", p, err)
		}
		calls += rep.Calls
		diffs += len(rep.Diffs)
		for _, d := range rep.Diffs {
			fmt.Printf("%s  %s  after %s: now %q, shared state %q\n", d.TS.In(ist).Format("01-02 15:04:05"), d.Call, d.Event, d.Have, d.Want)
		}
	}
	fmt.Printf("%d calls, %d differences, from %d file(s)\n", calls, diffs, len(dbs))
}
