package insertproto

import "testing"

func TestPhysicalKeyPhasesAreIndependentAndRestartAfterRelease(t *testing.T) {
	var keys KeyPhaseTracker
	for _, step := range []struct {
		vk   uint32
		down bool
		want KeyPhase
	}{
		{0x09, true, PhaseDown}, {0x09, true, PhaseRepeat},
		{0x20, true, PhaseDown}, {0x09, true, PhaseRepeat},
		{0x09, false, PhaseUp}, {0x20, true, PhaseRepeat},
		{0x09, true, PhaseDown}, {0x20, false, PhaseUp},
		{300, true, PhaseDown}, {300, false, PhaseUp},
	} {
		if got := keys.Observe(step.vk, step.down); got != step.want {
			t.Fatalf("vk=%d down=%t got phase %d want %d", step.vk, step.down, got, step.want)
		}
	}
	keys.Reset()
	if got := keys.Observe(0x09, true); got != PhaseDown {
		t.Fatal("reset retained a held key")
	}
}

func TestTypingHistoryTracksWindowAndFocusedControl(t *testing.T) {
	var history TypingContextTracker
	a := TypingContext{WindowID: 10, FocusControlID: 11, ThreadID: 1}
	b := TypingContext{WindowID: 10, FocusControlID: 12, ThreadID: 1}
	c := TypingContext{WindowID: 20, FocusControlID: 21, ThreadID: 2}
	if history.Observe(a) || history.Observe(a) {
		t.Fatal("unchanged field must keep partial alias")
	}
	if !history.Observe(b) {
		t.Fatal("same-window different field must invalidate history")
	}
	if !history.Observe(c) {
		t.Fatal("new foreground window must invalidate history")
	}
	if !history.Observe(TypingContext{}) {
		t.Fatal("lost focus must invalidate history")
	}
	history.Reset()
	if history.Observe(a) {
		t.Fatal("pointer reset should start a new context")
	}
}
