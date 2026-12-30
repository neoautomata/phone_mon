//go:build windows

package netwatch

import "testing"

func TestIsServiceRunning_NonexistentServiceReturnsFalse(t *testing.T) {
	if isServiceRunning("PhoneMonNonexistentServiceForTest") {
		t.Fatal("isServiceRunning returned true for a nonexistent service")
	}
}
