package netwatch

import "testing"

func TestEvaluateHotspotAndVPN(t *testing.T) {
	adapters := []AdapterInfo{
		{
			Description: "Microsoft Wi-Fi Direct Virtual Adapter #2",
			IPv4Addrs:   []string{"192.168.137.1"},
			Up:          true,
		},
		{
			Description: "WireGuard Tunnel",
			IPv4Addrs:   []string{"10.0.0.2"},
			Up:          true,
		},
		{
			Description: "Tailscale Tunnel",
			IPv4Addrs:   []string{"100.64.0.1"},
			Up:          false, // down adapter must be ignored
		},
	}

	snap := Evaluate(true, adapters)
	if !snap.HotspotActive || snap.HotspotSource != "interface" {
		t.Fatalf("expected active ICS hotspot with source interface, got %+v", snap)
	}
	if len(snap.VPNAlerts) != 1 || snap.VPNAlerts[0] != "win_vpn_adapter:wireguard tunnel" {
		t.Fatalf("unexpected VPNAlerts: %+v", snap.VPNAlerts)
	}

	// USB tethering works even when icssvc is stopped.
	tetherSnap := Evaluate(false, []AdapterInfo{
		{
			Description: "Remote NDIS based Internet Sharing Device",
			IPv4Addrs:   []string{"192.168.42.10"},
			Up:          true,
		},
	})
	if !tetherSnap.HotspotActive || tetherSnap.HotspotSource != "interface" {
		t.Fatalf("expected USB tether hotspot with source interface, got %+v", tetherSnap)
	}
}
