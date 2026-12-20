package netwatch

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyInterface(t *testing.T) {
	isUSB, isVPN, isBT := ClassifyInterface("usb0", "rndis_host", "up")
	if !isUSB || isVPN || isBT {
		t.Fatalf("expected rndis_host usb0 to classify as USB tether")
	}
	isUSB, isVPN, isBT = ClassifyInterface("wg0", "", "unknown")
	if isUSB || !isVPN || isBT {
		t.Fatalf("expected wg0 to classify as VPN bypass")
	}
	isUSB, isVPN, isBT = ClassifyInterface("bnep0", "", "up")
	if isUSB || isVPN || !isBT {
		t.Fatalf("expected bnep0 to classify as BT PAN")
	}
	isUSB, isVPN, isBT = ClassifyInterface("eth0", "e1000e", "down")
	if isUSB || isVPN || isBT {
		t.Fatalf("expected down interface to be ignored")
	}
}

func TestScanSysfsDetectsTetherAndVPN(t *testing.T) {
	root := t.TempDir()

	// Create loopback (must be skipped).
	mkIface(t, root, "lo", "unknown", "")
	// Create USB tethering interface with driver symlink.
	mkIface(t, root, "usb0", "up", "rndis_host")
	// Create active VPN interface.
	mkIface(t, root, "wg0", "unknown", "")
	// Create down VPN interface (must be ignored).
	mkIface(t, root, "tun0", "down", "")

	snap := ScanSysfs(root)
	if !snap.HotspotActive || snap.HotspotSource != "interface" {
		t.Fatalf("expected active interface hotspot, got %+v", snap)
	}
	if len(snap.USBTetheringIfaces) != 1 || snap.USBTetheringIfaces[0] != "usb0" {
		t.Fatalf("expected usb0 tether, got %v", snap.USBTetheringIfaces)
	}
	if len(snap.VPNBypassIfaces) != 1 || snap.VPNBypassIfaces[0] != "wg0" {
		t.Fatalf("expected wg0 VPN bypass, got %v", snap.VPNBypassIfaces)
	}

	// Nonexistent directory must return an empty snapshot without error.
	empty := ScanSysfs(filepath.Join(root, "does-not-exist"))
	if empty.HotspotActive || len(empty.VPNBypassIfaces) != 0 || len(empty.USBTetheringIfaces) != 0 {
		t.Fatalf("expected empty snapshot for missing dir, got %+v", empty)
	}
}

func mkIface(t *testing.T, sysNet, name, operState, driver string) {
	t.Helper()
	dir := filepath.Join(sysNet, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "operstate"), []byte(operState+"\n"), 0o644); err != nil {
		t.Fatalf("write operstate: %v", err)
	}
	if driver != "" {
		devDir := filepath.Join(dir, "device")
		if err := os.MkdirAll(devDir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", devDir, err)
		}
		target := filepath.Join("..", "..", "..", "drivers", driver)
		if err := os.Symlink(target, filepath.Join(devDir, "driver")); err != nil {
			t.Fatalf("symlink driver: %v", err)
		}
	}
}
