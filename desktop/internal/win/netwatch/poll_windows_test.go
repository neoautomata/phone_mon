//go:build windows

package netwatch

import (
	"testing"

	"phone_mon/desktop/internal/wire"
)

func TestPollWindowsAdapters(t *testing.T) {
	snap := Poll()
	if snap.HotspotActive && !wire.ValidHotspotSource(snap.HotspotSource) {
		t.Fatalf("Poll() returned invalid HotspotSource %q", snap.HotspotSource)
	}
}
