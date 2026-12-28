// Package netwatch inspects Windows network adapters and the Mobile Hotspot service (icssvc)
// to detect mobile hotspot, USB tethering, and VPN bypass adapters.
package netwatch

import (
	"strings"

	"phone_mon/desktop/internal/win/classify"
)

// AdapterInfo describes one Windows network adapter and its active IPv4 addresses.
type AdapterInfo struct {
	Description string
	IPv4Addrs   []string
	Up          bool
}

// Snapshot summarizes hotspot/tethering state and active VPN bypass adapters.
type Snapshot struct {
	HotspotActive bool
	HotspotSource string
	VPNAlerts     []string
}

// Evaluate classifies adapters and icssvc state into hotspot and VPN findings.
func Evaluate(icssvcRunning bool, adapters []AdapterInfo) Snapshot {
	var snap Snapshot
	seenVPN := make(map[string]struct{})

	for _, a := range adapters {
		if !a.Up {
			continue
		}
		desc := strings.TrimSpace(a.Description)
		lower := strings.ToLower(desc)

		isWifiDirect := strings.Contains(lower, "wi-fi direct") || strings.Contains(lower, "wifi direct")
		for _, ip := range a.IPv4Addrs {
			if classify.IsMobileHotspotActive(false, icssvcRunning, isWifiDirect, ip) {
				snap.HotspotActive = true
				if snap.HotspotSource == "" {
					snap.HotspotSource = "interface"
				}
			}
		}

		isTether, isVPN := classify.ClassifyAdapter(desc)
		if isTether {
			snap.HotspotActive = true
			if snap.HotspotSource == "" {
				snap.HotspotSource = "interface"
			}
		}
		if isVPN && desc != "" {
			alert := "win_vpn_adapter:" + lower
			if _, dup := seenVPN[alert]; !dup {
				seenVPN[alert] = struct{}{}
				snap.VPNAlerts = append(snap.VPNAlerts, alert)
			}
		}
	}
	return snap
}
