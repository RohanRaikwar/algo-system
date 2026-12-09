//go:build llmeval

// Manual check of the LLM prompt against this group's real message formats.
// It calls the live API (costs tokens), so it is behind a build tag:
//
//	set -a; source ../.env.prod; set +a
//	go test -tags llmeval ./internal/tgsignal/ -run TestLLMEval -v
//
// Run it after any change to llmSystemPrompt. Every call must come out
// SENT [AGREE]; "Sl ctc kar lena" FOLLOW_UP move_sl; the rest NOISE/SKIPPED.
package tgsignal

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// evalCtx is a trade context as tgsignal builds it for a waiting call.
const evalCtx = ctxHeader + `
Call 13:27 (msg 185): BUY NIFTY 24050 PE above 154.00 SL 147.00 targets 159.00,165.00
Our state: waiting for the caller to confirm the entry
Caller price posts: none
Earlier messages:
13:28 "Active hone ka wait karna or sideways market h to apne Risk pe trade karna" → none
The new message replies to this call's thread.`

// evalCtxUnreplied is LIVELONG HARI's call #192855 (Dec 8) with a new
// message that replies to nothing, as tgsignal builds it.
const evalCtxUnreplied = ctxHeader + `
Call 14:50 (msg 192855): BUY NIFTY 25950 CE above 30.00 SL 15.00 targets 45.00
Our state: confirmed, buying
Caller price posts: 31.00 … 34.60 (5 posts)
The new message replies to nothing; this is the chat's only open call.`

func TestLLMEval(t *testing.T) {
	r := NewOpenAIReader(os.Getenv("TG_LLM_BASE_URL"), os.Getenv("TG_LLM_API_KEY"), os.Getenv("TG_LLM_MODEL"), os.Getenv("TG_LLM_REASONING"))
	disc := "\n\n\nWait for entry\n\nDisclaimer: Investments in securities markets are subject to market risks. All trade ideas and information shared are for educational and informational purposes only and do not constitute investment advice"
	call := "F&O | ⚡ INTRADAY\n\n🟢 BUY NIFTY PE 22800\n\n💰 Entry: Near Above 172.00\n🎯 Target:1st: ₹184.00 ,2nd:194\n🛑 Stop Loss: ₹166.00" + disc
	for _, c := range []struct{ text, reply string }{
		{"https://www.youtube.com/live/kGTwad3ycYw?si=ofQYc8xIAQgdGbkE\nAjao bhai aaj mast maje ane bale hai", ""},
		{call, ""},
		{"F&O | ⚡ INTRADAY\n\n🟢 BUY NIFTY PE 22750\n\n💰 Entry: Near Above 191.00\n🎯 Target:1st: ₹202.00 , 2ND:221\n🛑 Stop Loss: ₹182.00\n\n\nWait for entry\n\nCandle closing ka wait karna" + disc, ""},
		{"F&O | ⚡ INTRADAY\n\n🟢 BUY NIFTY CE 22700\n\n💰 Entry: Near Above 152.00\n🎯 Target:1st: ₹163.00 ,2nd:193\n🛑 Stop Loss: ₹146.00" + disc, ""},
		{"Wait for entry", call},
		{"Sl ctc kar lena", call},
		{"Kuchh profit book kar lena", call},
		{"jaldi niklo bhai", call},
		{"nikal jao abhi", call},
		{"bahar aa jao sab", call},
		{"Abi active nhi hua h wait karna", call},
		{"First target done ✔️", call},
		// With a trade context: "not active yet" is noise, "Active" activates.
		{"Abi active nhi hua h wait karna", evalCtx},
		{"Active hone ka wait karna", evalCtx},
		{"Entry active ho gyi le lo", evalCtx},
		{"Gold buy 2400 sl 2390", evalCtx},
		// Dec 8, unreplied (LIVELONG HARI): want noise, noise, exit.
		{"Trade reverse from support", evalCtxUnreplied},
		{"Buy 1/2 lots only", evalCtxUnreplied},
		{"Exit 28-29", evalCtxUnreplied},
		// Dec 9 TRADING PATHSALA #140663: want new_call, trigger 390, confidence high.
		{"SENSEX 84400 CE\n\nWatch Above 390\n\nTGT VIP\n\nSL VIP", ""},
	} {
		fmt.Printf("MSG: %.50q\n  => %s\n", c.text, Explain(context.Background(), r, c.text, c.reply, c.reply != "", Defaults{SLPct: 10}))
		time.Sleep(3 * time.Second)
	}
}

// TestLLMEvalFastContext reads trade-context messages with the fast model
// (TG_LLM_CTX_MODEL, key and URL default to the primary's) and prints
// each reading with its API time. Want: activate for "Entry active ho gyi
// le lo"/"Active", exit for the niklo/bahar lines, move_sl for "Sl ctc",
// noise (or about_call false) for the rest.
//
//	go test -tags llmeval ./internal/tgsignal/ -run TestLLMEvalFastContext -v
func TestLLMEvalFastContext(t *testing.T) {
	c := LoadConfig()
	if c.LLMCtx.Model == "" {
		t.Skip("TG_LLM_CTX_MODEL not set")
	}
	e := c.ctxEndpoint()
	r := NewFastContextReader(e.BaseURL, e.APIKey, e.Model, c.LLMCtxReason)
	held := strings.Replace(evalCtx, "waiting for the caller to confirm the entry", "bought, position open", 1)
	for _, m := range []struct{ text, ctx string }{
		{"Abi active nhi hua h wait karna", evalCtx},
		{"Active hone ka wait karna", evalCtx},
		{"Entry active ho gyi le lo", evalCtx},
		{"Active 🔥🔥", evalCtx},
		{"Gold buy 2400 sl 2390", evalCtx},
		{"Sl ctc kar lena", held},
		{"Kuchh profit book kar lena", held},
		{"jaldi niklo bhai", held},
		{"bahar aa jao sab", held},
		{"First target done ✔️", held},
		{"Safe trader exit kar sakte h", held},
		// Emoji-only replies: want target_hit, sl_hit, cancel, noise.
		{"✅✅", held},
		{"😵", held},
		{"❌", evalCtx},
		{"🔥🔥🔥", held},
		// Dec 8, unreplied: want noise about=true, noise about=true, exit.
		{"Trade reverse from support", evalCtxUnreplied},
		{"Buy 1/2 lots only", evalCtxUnreplied},
		{"Exit 28-29", evalCtxUnreplied},
		// Dec 9 TRADING PATHSALA #140663: want new_call, trigger 390, confidence high.
		{"SENSEX 84400 CE\n\nWatch Above 390\n\nTGT VIP\n\nSL VIP", ""},
	} {
		start := time.Now()
		res, err := r.Read(context.Background(), m.text, m.ctx)
		fmt.Printf("%-40.40q %5dms  %s %s about=%v conf=%s err=%v (%s)\n", m.text, time.Since(start).Milliseconds(), res.Kind, res.Action, res.AboutCall, res.Confidence, err, res.Reason)
		time.Sleep(2 * time.Second)
	}
}

// TestLLMEvalProvider reads the eval messages and Dec 7's misses with any
// OpenAI-compatible provider (a second model for TG_LLM_<n>_*) and prints
// each verdict with its API time.
//
//	EVAL_BASE_URL=https://generativelanguage.googleapis.com/v1beta/openai \
//	EVAL_MODEL=gemini-3.5-flash-lite EVAL_API_KEY=… \
//	go test -tags llmeval ./internal/tgsignal/ -run TestLLMEvalProvider -v
func TestLLMEvalProvider(t *testing.T) {
	base, key, model := os.Getenv("EVAL_BASE_URL"), os.Getenv("EVAL_API_KEY"), os.Getenv("EVAL_MODEL")
	if base == "" || key == "" || model == "" {
		t.Skip("EVAL_BASE_URL, EVAL_API_KEY, EVAL_MODEL not set")
	}
	r := NewOpenAIReader(base, key, model, "")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	if err := r.CheckModel(ctx); err != nil {
		cancel()
		t.Fatalf("CheckModel: %v", err)
	}
	cancel()
	call := "F&O | ⚡ INTRADAY\n\n🟢 BUY NIFTY PE 22800\n\n💰 Entry: Near Above 172.00\n🎯 Target:1st: ₹184.00 ,2nd:194\n🛑 Stop Loss: ₹166.00"
	defs := Defaults{SLPoints: map[string]int64{"NIFTY": 10, "SENSEX": 30, "BANKNIFTY": 30}}
	var ms []int64
	for _, c := range []struct{ text, reply string }{
		{"📊 SENSEX 84600 CE (10 DEC)\n\n📈 BUY ABOVE :  380\n\n🎯 TARGET : PREMIUM \n\n☠️ SL :  PREMIUM", ""},
		{"NIFTY 26000 CE\nBuy Above ₹200++\nSL - 188\n\nTGT - 211-220++", ""},
		{"Buy Above ₹200++", ""},
		{"LTM 4500 ce\n\nBuy 185\n\nTgt paid Sl paid", ""},
		{"Look look\n\nOne more new entry in 25900 pe\n\nBuy 180\n\nTrade running 200\n\nAgain big profit\n\nJoin fast", ""},
		{"NIFTY 25900 PE 📊\n\nBUY. Range 175-80\n\nSL. 160\n\nTARGET 195+🎯", ""},
		{call, ""},
		{"Sl ctc kar lena", call},
		{"jaldi niklo bhai", call},
		{"Active 🔥", evalCtx},
		{"Good morning traders, market opens in 10 minutes", ""},
	} {
		start := time.Now()
		line := Explain(context.Background(), r, c.text, c.reply, c.reply != "", defs)
		d := time.Since(start).Milliseconds()
		ms = append(ms, d)
		fmt.Printf("MSG: %.50q\n  %5dms => %s\n", c.text, d, line)
	}
	slices.Sort(ms)
	fmt.Printf("p50 %dms, max %dms over %d reads\n", ms[len(ms)/2], ms[len(ms)-1], len(ms))
}
