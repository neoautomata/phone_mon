//go:build linux

package daemon

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const watchdogHeartbeatStale = 45 * time.Second

// sdNotify sends a systemd notification payload over NOTIFY_SOCKET using AF_UNIX SOCK_DGRAM.
// It returns nil when NOTIFY_SOCKET is unset.
func sdNotify(state string) error {
	sock := os.Getenv("NOTIFY_SOCKET")
	if sock == "" {
		return nil
	}
	return sdNotifyTo(sock, state)
}

func sdNotifyTo(sock, state string) error {
	if sock == "" {
		return nil
	}
	addr := sock
	if strings.HasPrefix(addr, "@") {
		addr = "\x00" + addr[1:]
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{
		Name: addr,
		Net:  "unixgram",
	})
	if err != nil {
		return fmt.Errorf("dial notify socket: %w", err)
	}
	defer func() {
		// Closing a local datagram socket after write does not affect delivery.
		_ = conn.Close()
	}()
	if !strings.HasSuffix(state, "\n") {
		state += "\n"
	}
	if _, err := conn.Write([]byte(state)); err != nil {
		return fmt.Errorf("write notify state: %w", err)
	}
	return nil
}

// startWatchdog sends WATCHDOG=1 notifications at half of WATCHDOG_USEC while ctx remains active
// and heartbeatNano updates within 45 seconds.
func startWatchdog(ctx context.Context, heartbeatNano *atomic.Int64) {
	if os.Getenv("NOTIFY_SOCKET") == "" {
		return
	}
	raw := strings.TrimSpace(os.Getenv("WATCHDOG_USEC"))
	if raw == "" {
		return
	}
	usec, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || usec <= 0 {
		return
	}
	interval := time.Duration(usec/2) * time.Microsecond
	if interval < 100*time.Millisecond {
		interval = 100 * time.Millisecond
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if heartbeatNano != nil {
					last := heartbeatNano.Load()
					if last <= 0 || time.Since(time.Unix(0, last)) > watchdogHeartbeatStale {
						continue
					}
				}
				if err := sdNotify("WATCHDOG=1\n"); err != nil {
					log.Printf("systemd watchdog notify failed: %v", err)
				}
			}
		}
	}()
}
