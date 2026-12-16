package insertproto

// KeyPhaseTracker maps the down/up notifications from WH_KEYBOARD_LL to a
// physical press, its repeats, and release. It is owned by the hook thread.
// KBDLLHOOKSTRUCT does not contain WM_KEYDOWN's previous-key-state lParam bit.
type KeyPhaseTracker struct {
	down [256]bool
}

func (k *KeyPhaseTracker) Observe(virtualKey uint32, down bool) KeyPhase {
	if virtualKey >= uint32(len(k.down)) {
		if down {
			return PhaseDown
		}
		return PhaseUp
	}
	if !down {
		k.down[virtualKey] = false
		return PhaseUp
	}
	if k.down[virtualKey] {
		return PhaseRepeat
	}
	k.down[virtualKey] = true
	return PhaseDown
}

func (k *KeyPhaseTracker) Reset() { k.down = [256]bool{} }

// TypingContext identifies the editor that received the accumulated physical
// text. Generations belong to the insert executor and are not part of this key.
type TypingContext struct {
	WindowID       uintptr
	FocusControlID uintptr
	ThreadID       uint32
}

// TypingContextTracker is owned by the hook's message-loop thread. Observe
// reports when text history must be dropped, including a same-window field
// change. Reset is used for pointer navigation, even within the same field.
type TypingContextTracker struct {
	last TypingContext
	seen bool
}

func (t *TypingContextTracker) Observe(current TypingContext) bool {
	changed := t.seen && t.last != current
	t.last, t.seen = current, true
	return changed
}

func (t *TypingContextTracker) Reset() {
	t.last, t.seen = TypingContext{}, false
}
