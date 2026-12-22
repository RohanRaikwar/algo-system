package tgsignal

import (
	"regexp"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/tgsignal/lexicon"
)

// The local reads of a follow-up: each one is the older whole-message
// regex or a strict lexicon reading (internal/tgsignal/lexicon: English
// and Hindi typed in English letters, negation aware). Strict means the
// whole message is that one instruction plus fillers ("bhai abhi bahar aa
// jao"), so a longer or negated post ("exit mat karo") still goes to the
// LLM.

// lexStrict reports whether text is strictly one of kinds.
func lexStrict(text string, kinds ...string) bool {
	k := lexicon.Read(text).StrictKind()
	if k == "" {
		return false
	}
	for _, x := range kinds {
		if k == x {
			return true
		}
	}
	return false
}

// saysNextDay: the call is for the next session, not today ("BTST",
// "for tomorrow", "kal", "next day"). NEXT_DAY is a tag kind (never
// strict), so scan the intents rather than the strict read.
func saysNextDay(text string) bool {
	for _, in := range lexicon.Read(text).Intents {
		if in.Kind == lexicon.KindNextDay && !in.Negated {
			return true
		}
	}
	return false
}

// saysActive: the caller confirms the entry ("Active", "Active 215",
// "entry le lo", "active ho gaya").
func saysActive(text string) bool {
	return reActive.MatchString(text) || reActivePrice.MatchString(text) || lexStrict(text, lexicon.KindActive)
}

// reHeading is a post that only announces the next trade: an index name
// and "entry", "trade" or "call" ("Nifty entry", then the call itself).
var reHeading = regexp.MustCompile(`(?i)^[^\p{L}\p{N}]*(?:nifty(?:\s*50)?|bank\s*nifty|sensex)\s+(?:entry|trade|call)[^\p{L}\p{N}]*$`)

func isHeading(text string) bool { return reHeading.MatchString(text) }

// saysWait: not at this price ("Wait for price", "abhi mat lo").
func saysWait(text string) bool {
	return reWaitPrice.MatchString(text) || lexStrict(text, lexicon.KindWait)
}

// saysExit reports whether text only says to get out of the trade:
// "Exit", "Exit 28-29", "niklo", "bahar aa jao", "sl hit", "all targets
// done".
func saysExit(text string) bool {
	return reFastExit.MatchString(text) || reExitAt.MatchString(text) ||
		lexStrict(text, lexicon.KindExit, lexicon.KindSLHit, lexicon.KindAllTargets)
}

// saysCTC: stop to cost ("Sl ctc kar lena", "sl cost pe").
func saysCTC(text string) bool {
	return reLocalCTC.MatchString(text) || lexStrict(text, lexicon.KindCTC)
}

// saysCancel: drop the call ("Avoid", "call cancel", "chhod do").
func saysCancel(text string) bool {
	return reLocalCancel.MatchString(text) || lexStrict(text, lexicon.KindCancel)
}

// saysTargetStep: one numbered target is done ("T1 done", "dusra target
// hit"); context only.
func saysTargetStep(text string) bool {
	return reTargetStep.MatchString(text) || lexStrict(text, lexicon.KindTargetStep)
}

// lexSLAt is the stop price of a strict "sl 120 pe" / "stop loss 120 pe"
// in paise, 0 if none.
func lexSLAt(text string) int64 {
	r := lexicon.Read(text)
	if r.StrictKind() != lexicon.KindSLMove || len(r.Slots.Prices) != 1 {
		return 0
	}
	return r.Slots.Prices[0]
}

// lexExitAction is the follow-up of a strict lexicon exit, "" if none.
func lexExitAction(text string) model.TGFollowUpAction {
	switch lexicon.Read(text).StrictKind() {
	case lexicon.KindSLHit:
		return model.TGSLHit
	case lexicon.KindAllTargets:
		return model.TGTargetHit
	case lexicon.KindExit:
		return model.TGExit
	}
	return ""
}

// lexActivePrice is the price of a strict "Active 215" in paise, 0 if
// none.
func lexActivePrice(text string) int64 {
	r := lexicon.Read(text)
	if r.StrictKind() != lexicon.KindActive || len(r.Slots.Prices) != 1 {
		return 0
	}
	return r.Slots.Prices[0]
}

// lexExitPrice is the caller's price in a strict exit ("Exit 28-29" →
// 28), 0 if none.
func lexExitPrice(text string) int64 {
	r := lexicon.Read(text)
	if r.StrictKind() != lexicon.KindExit || len(r.Slots.Prices) == 0 {
		return 0
	}
	return r.Slots.Prices[0]
}

// lexWorthLLM reports whether the lexicon finds any intent or a contract
// in text: the LLM gate besides llmKeywords.
func lexWorthLLM(text string) bool {
	r := lexicon.Read(text)
	return r.Any() || r.Slots.Strike > 0
}

// ruleHint is the lexicon reading of a context message for the LLM
// prompt, "" when it finds nothing.
func ruleHint(text string) string {
	h := lexicon.Read(text).Hint()
	if h == "" {
		return ""
	}
	return "\nRule read of the new message (a hint; you decide): " + h
}
