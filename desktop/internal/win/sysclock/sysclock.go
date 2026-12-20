//go:build windows

// Package sysclock provides Windows GetTickCount64 (which advances across S3 sleep,
// S4 hibernate, and Modern Standby) and boot session identification.
package sysclock

import (
	"fmt"
	"time"

	"golang.org/x/sys/windows"
)

var (
	kernel32      = windows.NewLazySystemDLL("kernel32.dll")
	procGetTick64 = kernel32.NewProc("GetTickCount64")
)

// Clock implements runner.SystemClock on Windows 10 and 11.
type Clock struct {
	bootID string
}

// New creates a Windows Clock with a boot identifier derived from the current boot epoch.
func New() Clock {
	c := Clock{}
	// Approximate the boot epoch to 1-minute resolution. This value changes on reboot.
	bootEpochMin := (c.WallNowMs() - c.BootNowMs()) / 60000
	c.bootID = fmt.Sprintf("win-boot-%d", bootEpochMin)
	return c
}

// WallNowMs returns current UTC wall-clock time in Unix milliseconds.
func (Clock) WallNowMs() int64 {
	return time.Now().UnixMilli()
}

// BootNowMs returns GetTickCount64 in milliseconds, which includes sleep and hibernate time.
func (Clock) BootNowMs() int64 {
	// GetTickCount64 never fails on Windows, so ignore secondary return values.
	ret, _, _ := procGetTick64.Call()
	return int64(ret)
}

// BootID returns the boot session identifier.
func (c Clock) BootID() string {
	return c.bootID
}
