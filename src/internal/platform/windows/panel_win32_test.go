//go:build windows

package windows

import (
	"testing"
)

func TestMonitorWorkAreas(t *testing.T) {
	areas := MonitorWorkAreas()
	if len(areas) == 0 {
		t.Fatal("expected at least one display monitor work area")
	}
	for i, a := range areas {
		if a.Right <= a.Left || a.Bottom <= a.Top {
			t.Errorf("monitor[%d] invalid DIP work area: %+v", i, a)
		}
		t.Logf("monitor[%d] id=%s work=[%.0f,%.0f..%.0f,%.0f]", i, a.ID, a.Left, a.Top, a.Right, a.Bottom)
	}
}

func TestMonitorWorkAreasReusesCallback(t *testing.T) {
	// Exceed Go's Win32 callback table capacity to catch allocation of a
	// distinct callback on every call. Enumeration only reads monitor state.
	for i := range 2100 {
		if len(MonitorWorkAreas()) == 0 {
			t.Fatalf("no monitor work areas returned at enumeration %d", i+1)
		}
	}
}
