package strategy

// LevelEdit is a hand edit of an open position's exits (dashboard). A zero
// field is left unchanged; -1 removes the index stop, index target, index
// trail or premium target.
type LevelEdit struct {
	IndexStop   int64 // index paise
	IndexTarget int64
	IndexTrail  int64 // index paise behind the 1m close the stop follows
	FNOSL       int64 // option premium paise
	FNOTarget   int64
}
