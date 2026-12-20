package netwatch

import "testing"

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
