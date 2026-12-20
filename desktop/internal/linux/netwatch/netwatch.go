// Package netwatch detects Wi-Fi hotspots, inbound phone USB tethering, and VPN bypass interfaces.
package netwatch

import (
	"os"
	"path/filepath"
	"strings"
)

// NetworkSnapshot summarizes active hotspot and network-bypass indicators on Linux.
type NetworkSnapshot struct {
	HotspotActive      bool
	HotspotSource      string
	USBTetheringIfaces []string
	VPNBypassIfaces    []string
}

var usbTetherDrivers = map[string]bool{
	"rndis_host": true,
	"cdc_ether":  true,
	"cdc_ncm":    true,
	"ipheth":     true,
}

// ClassifyInterface inspects one interface name, driver name, and operstate.
func ClassifyInterface(name, driver, operState string) (isUSBTether, isVPN, isBTPAN bool) {
	if !strings.EqualFold(operState, "up") && !strings.EqualFold(operState, "unknown") {
		return false, false, false
	}
	lower := strings.ToLower(name)
	if usbTetherDrivers[strings.ToLower(driver)] {
		return true, false, false
	}
	if strings.HasPrefix(lower, "bnep") || strings.HasPrefix(lower, "pan") {
		return false, false, true
	}
	if strings.HasPrefix(lower, "tun") ||
		strings.HasPrefix(lower, "wg") ||
		strings.HasPrefix(lower, "tailscale") ||
		strings.HasPrefix(lower, "cloudflarewarp") ||
		strings.HasPrefix(lower, "proton") {
		return false, true, false
	}
	return false, false, false
}

// ScanSysfs scans /sys/class/net (or a test directory) for USB tethering, Bluetooth PAN, and VPN interfaces.
func ScanSysfs(sysClassNet string) NetworkSnapshot {
	if sysClassNet == "" {
		sysClassNet = "/sys/class/net"
	}
	entries, err := os.ReadDir(sysClassNet)
	if err != nil {
		return NetworkSnapshot{}
	}
	var snap NetworkSnapshot
	for _, e := range entries {
		name := e.Name()
		if name == "lo" {
			continue
		}
		ifaceDir := filepath.Join(sysClassNet, name)
		oper := ""
		if operRaw, err := os.ReadFile(filepath.Join(ifaceDir, "operstate")); err == nil {
			oper = strings.TrimSpace(string(operRaw))
		}
		driver := ""
		if target, err := os.Readlink(filepath.Join(ifaceDir, "device", "driver")); err == nil {
			driver = filepath.Base(target)
		}
		isUSB, isVPN, isBT := ClassifyInterface(name, driver, oper)
		if isUSB {
			snap.USBTetheringIfaces = append(snap.USBTetheringIfaces, name)
			snap.HotspotActive = true
			snap.HotspotSource = "interface"
		}
		if isBT {
			snap.HotspotActive = true
			snap.HotspotSource = "interface"
		}
		if isVPN {
			snap.VPNBypassIfaces = append(snap.VPNBypassIfaces, name)
		}
	}
	return snap
}
