//go:build windows

// Package sysclock provides Windows GetTickCount64 (which advances across S3 sleep,
// S4 hibernate, and Modern Standby) and boot session identification.
package sysclock

import (
	"fmt"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                     = windows.NewLazySystemDLL("kernel32.dll")
	procGetTick64                = kernel32.NewProc("GetTickCount64")
	ntdll                        = windows.NewLazySystemDLL("ntdll.dll")
	procNtQuerySystemInformation = ntdll.NewProc("NtQuerySystemInformation")
)

const systemBootEnvironmentInformation = 0x5A

// systemBootEnvironmentInfo mirrors Windows SYSTEM_BOOT_ENVIRONMENT_INFORMATION.
type systemBootEnvironmentInfo struct {
	BootIdentifier windows.GUID
	FirmwareType   uint32
	_              uint32
	BootFlags      uint64
}

// Clock implements runner.SystemClock on Windows 10 and 11.
type Clock struct {
	bootID string
}

// New creates a Windows Clock with a kernel-fixed boot identifier.
// It falls back to a boot-epoch estimate only when NtQuerySystemInformation fails.
func New() Clock {
	c := Clock{}
	if id, ok := queryKernelBootID(); ok {
		c.bootID = id
		return c
	}
	// Approximate the boot epoch to 1-minute resolution. This value changes on reboot.
	bootEpochMin := (c.WallNowMs() - c.BootNowMs()) / 60000
	c.bootID = fmt.Sprintf("win-boot-%d", bootEpochMin)
	return c
}

func queryKernelBootID() (string, bool) {
	if procNtQuerySystemInformation.Find() != nil {
		return "", false
	}
	var info systemBootEnvironmentInfo
	var retLen uint32
	// NtQuerySystemInformation returns an NTSTATUS in status and does not set GetLastError.
	status, _, _ := procNtQuerySystemInformation.Call(
		systemBootEnvironmentInformation,
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if status != 0 || info.BootIdentifier == (windows.GUID{}) {
		return "", false
	}
	guid := strings.ToLower(strings.Trim(info.BootIdentifier.String(), "{}"))
	return "win-boot-" + guid, true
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
