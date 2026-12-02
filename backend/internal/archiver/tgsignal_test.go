package archiver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/tgsignal"
)

// Remove deletes a stored file, so the fake also serves MEGA retention.
func (f *fakeUploader) Remove(_ context.Context, dir []string, name string) error {
	err := os.Remove(filepath.Join(append(append([]string{f.dir}, dir...), name)...))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// Telegram messages over 10 days: each day goes to MEGA as its own file,
// MEGA keeps the last 7 days, the server only the archived day.
func TestTGJournalToMegaSevenDays(t *testing.T) {
	up := &fakeUploader{dir: t.TempDir()}
	s := newTestService(t, up)
	s.remover = up
	s.cfg.TGJournalPath = filepath.Join(filepath.Dir(s.cfg.CandlesPath), "tgsignal.db")
	s.cfg.KeepTGDays, s.cfg.TGMegaDays = 1, 7

	j, err := tgsignal.OpenJournal(s.cfg.TGJournalPath)
	if err != nil {
		t.Fatal(err)
	}
	for d := 0; d < 10; d++ { // Sep 27 … Oct 6, 11:00 IST
		day := time.Date(2026, 9, 27+d, 11, 0, 0, 0, markethours.IST)
		for i := 0; i < 2; i++ {
			if err := j.Record(tgsignal.Entry{ChatID: 1, MsgID: d*10 + i, SentAt: day.Add(time.Duration(i) * time.Minute),
				Text: "BUY NIFTY", Verdict: tgsignal.VerdictSent}); err != nil {
				t.Fatal(err)
			}
		}
	}
	j.Close()

	if err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var uploaded []string
	for _, n := range up.names {
		if strings.Contains(n, "/tgsignal-") {
			uploaded = append(uploaded, n)
		}
	}
	if len(uploaded) != 10 || uploaded[0] != "algo-archive/2026/09/27/tgsignal-2026-09-27.db.gz" {
		t.Fatalf("uploaded %v", uploaded)
	}
	exists := func(day string) bool {
		_, err := os.Stat(filepath.Join(up.dir, "algo-archive", strings.ReplaceAll(day, "-", "/"), "tgsignal-"+day+".db.gz"))
		return err == nil
	}
	for _, day := range []string{"2026-09-27", "2026-09-28", "2026-09-29"} {
		if exists(day) {
			t.Errorf("%s still in MEGA", day)
		}
	}
	for _, day := range []string{"2026-09-30", "2026-10-03", "2026-10-06"} {
		if !exists(day) {
			t.Errorf("%s missing from MEGA", day)
		}
	}
	// One day file holds only that day's rows.
	if n := countGz(t, filepath.Join(up.dir, "algo-archive/2026/10/03/tgsignal-2026-10-03.db.gz"), "SELECT COUNT(*) FROM messages"); n != 2 {
		t.Fatalf("Oct 3 file rows %d", n)
	}
	// The server keeps only the archived day (Oct 6).
	if n := count(t, s.cfg.TGJournalPath, "SELECT COUNT(*) FROM messages"); n != 2 {
		t.Fatalf("local rows %d, want today's 2", n)
	}
	if n := count(t, s.cfg.TGJournalPath, "SELECT COUNT(*) FROM messages WHERE msg_id >= 90"); n != 2 {
		t.Fatal("local rows are not today's")
	}

	// A second run uploads nothing again and deletes nothing twice.
	up.names = nil
	if err := s.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, n := range up.names {
		if strings.Contains(n, "/tgsignal-") {
			t.Fatalf("uploaded again: %s", n)
		}
	}
	// Other sources keep every MEGA day.
	if _, err := os.Stat(filepath.Join(up.dir, "algo-archive/2026/10/05/signals-2026-10-05.db.gz")); err != nil {
		t.Fatalf("journal file removed: %v", err)
	}
}

// countGz counts rows in a gzipped day file.
func countGz(t *testing.T, gz, q string) int {
	t.Helper()
	raw := filepath.Join(t.TempDir(), "day.db")
	if err := gunzipFile(gz, raw); err != nil {
		t.Fatal(err)
	}
	return count(t, raw, q)
}
