//go:build linux

// Package sysclock provides Linux CLOCK_BOOTTIME, boot ID, and timerfd wall-clock jump notifications.
package sysclock

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	tfdTimerAbstime           = 1 << 0
	tfdTimerCancelOnSet       = 1 << 1
	farFutureYears      int64 = 10
)

// Clock implements runner.SystemClock using Linux kernel clocks.
type Clock struct{}

// WallNowMs returns current UTC wall-clock time in Unix milliseconds.
func (Clock) WallNowMs() int64 {
	return time.Now().UnixMilli()
}

// BootNowMs returns CLOCK_BOOTTIME in milliseconds, which advances across suspend and hibernate.
func (Clock) BootNowMs() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts); err != nil {
		return 0
	}
	return ts.Sec*1000 + ts.Nsec/1_000_000
}

// MonotonicNowMs returns CLOCK_MONOTONIC in milliseconds, which pauses during suspend and hibernate.
func (Clock) MonotonicNowMs() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return 0
	}
	return ts.Sec*1000 + ts.Nsec/1_000_000
}

// BootID returns the kernel boot UUID from /proc/sys/kernel/random/boot_id.
func (Clock) BootID() string {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// WatchClockSet monitors discontinuous CLOCK_REALTIME changes (manual edits, NTP steps
// correcting BIOS clock drift, or suspend/resume) using TFD_TIMER_CANCEL_ON_SET.
// Callers must compare delta wall time against delta CLOCK_BOOTTIME before raising an alert.
func WatchClockSet(ctx context.Context, onEvent func()) error {
	fd, err := unix.TimerfdCreate(unix.CLOCK_REALTIME, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC)
	if err != nil {
		return err
	}
	defer func() {
		// Ignore close error on timerfd teardown.
		_ = unix.Close(fd)
	}()

	arm := func() error {
		target := time.Now().Add(time.Duration(farFutureYears) * 365 * 24 * time.Hour)
		spec := unix.ItimerSpec{
			Value: unix.Timespec{Sec: target.Unix(), Nsec: 0},
		}
		return unix.TimerfdSettime(fd, tfdTimerAbstime|tfdTimerCancelOnSet, &spec, nil)
	}
	if err := arm(); err != nil {
		return err
	}

	pollFds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	var buf [8]byte
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, err := unix.Poll(pollFds, 1000)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return err
		}
		if n == 0 {
			continue
		}
		_, rerr := unix.Read(fd, (*[8]byte)(unsafe.Pointer(&buf[0]))[:])
		if errors.Is(rerr, unix.ECANCELED) {
			if onEvent != nil {
				onEvent()
			}
			if err := arm(); err != nil {
				return err
			}
			continue
		}
		if rerr != nil && !errors.Is(rerr, unix.EAGAIN) {
			return rerr
		}
		if err := arm(); err != nil {
			return err
		}
	}
}
