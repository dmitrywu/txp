package insertproto

// ActivationMode matches the five template activation modes of TXP v1.
type ActivationMode string

const (
	ModeImmediate ActivationMode = "immediate"
	ModeSpace     ActivationMode = "space"
	ModeTab       ActivationMode = "tab"
	ModeEnter     ActivationMode = "enter"
	ModeManual    ActivationMode = "manual"
)

// KeyPhase represents a physical key transition in the keyboard hook.
type KeyPhase uint8

const (
	PhaseDown KeyPhase = iota
	PhaseRepeat
	PhaseUp
)

// ConfirmKey identifies a confirming delimiter key.
type ConfirmKey string

const (
	ConfirmSpace ConfirmKey = "space"
	ConfirmTab   ConfirmKey = "tab"
	ConfirmEnter ConfirmKey = "enter"
)

// KeyStepResult describes how the hook must handle a single key event.
type KeyStepResult struct {
	Absorb       bool
	TriggerFired bool
	Replay       bool
}

// ActivationTracker tracks full down/repeat/up absorption for confirming keys
// so that an absorbed confirmation key is never replayed after busy or late failure.
type ActivationTracker struct {
	absorbedKey ConfirmKey
	active      bool
}

// HandleConfirmKey evaluates a confirmation key event.
// When matched on KeyDown, the key enters absorbed state until KeyUp.
// Repeats and KeyUp of an absorbed key are absorbed unconditionally without replay.
func (a *ActivationTracker) HandleConfirmKey(key ConfirmKey, phase KeyPhase, matchReady bool, executorBusy bool) KeyStepResult {
	if a.active && a.absorbedKey == key {
		switch phase {
		case PhaseRepeat:
			return KeyStepResult{Absorb: true}
		case PhaseUp:
			a.active = false
			a.absorbedKey = ""
			return KeyStepResult{Absorb: true}
		case PhaseDown:
			// New press while previous release was missed: reset before evaluating.
			a.active = false
			a.absorbedKey = ""
		}
	}

	if phase != PhaseDown || !matchReady {
		return KeyStepResult{Absorb: false}
	}

	if executorBusy {
		// Busy executor rejects without queueing and passes the ordinary key through,
		// or if already matched as a confirmation key, never replays later.
		return KeyStepResult{Absorb: false, TriggerFired: false, Replay: false}
	}

	a.active = true
	a.absorbedKey = key
	return KeyStepResult{Absorb: true, TriggerFired: true, Replay: false}
}

// IsAbsorbing reports whether a confirming key cycle is currently being absorbed.
func (a *ActivationTracker) IsAbsorbing() bool {
	return a.active
}
