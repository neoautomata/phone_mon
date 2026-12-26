//go:build linux

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"math"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"phone_mon/desktop/internal/linux/ipc"
)

func TestParseDBusUnixAddress(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "unix:path=/run/user/1000/bus", want: "/run/user/1000/bus"},
		{in: "unix:path=/run/user/1000/bus%20dir,guid=1234", want: "/run/user/1000/bus dir"},
		{in: "unix:abstract=/tmp/dbus-abc", want: "\x00/tmp/dbus-abc"},
		{in: "tcp:host=127.0.0.1;unix:path=/tmp/bus", want: "/tmp/bus"},
		{in: "tcp:host=127.0.0.1", wantErr: true},
		{in: "unix:path=/tmp/%ZZ", wantErr: true},
	}
	for _, tc := range cases {
		got, err := parseDBusUnixAddress(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("parseDBusUnixAddress(%q) succeeded (%q), want error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("parseDBusUnixAddress(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
}

func buildReportFocusBodyInt32(appID string, pid int32, keepAbove bool) []byte {
	var buf bytes.Buffer
	writeDBusString(&buf, appID)
	padBuffer(&buf, 4)
	var tmp [4]byte
	binary.LittleEndian.PutUint32(tmp[:], uint32(pid))
	buf.Write(tmp[:])
	padBuffer(&buf, 4)
	var b uint32
	if keepAbove {
		b = 1
	}
	binary.LittleEndian.PutUint32(tmp[:], b)
	buf.Write(tmp[:])
	return buf.Bytes()
}

func buildReportFocusBodyFloat64(appID string, pid float64, keepAbove bool) []byte {
	var buf bytes.Buffer
	writeDBusString(&buf, appID)
	padBuffer(&buf, 8)
	var tmp8 [8]byte
	binary.LittleEndian.PutUint64(tmp8[:], math.Float64bits(pid))
	buf.Write(tmp8[:])
	padBuffer(&buf, 4)
	var b uint32
	if keepAbove {
		b = 1
	}
	var tmp4 [4]byte
	binary.LittleEndian.PutUint32(tmp4[:], b)
	buf.Write(tmp4[:])
	return buf.Bytes()
}

func TestParseReportFocusBody(t *testing.T) {
	app, pid, ka, err := parseReportFocusBody("sib", buildReportFocusBodyInt32("org.mozilla.firefox", 4321, true), binary.LittleEndian)
	if err != nil || app != "org.mozilla.firefox" || pid != 4321 || !ka {
		t.Fatalf("parseReportFocusBody(sib) = (%q, %d, %v, %v)", app, pid, ka, err)
	}

	app, pid, ka, err = parseReportFocusBody("sdb", buildReportFocusBodyFloat64("org.kde.konsole", 9876, false), binary.LittleEndian)
	if err != nil || app != "org.kde.konsole" || pid != 9876 || ka {
		t.Fatalf("parseReportFocusBody(sdb) = (%q, %d, %v, %v)", app, pid, ka, err)
	}

	if _, _, _, err := parseReportFocusBody("ssb", nil, binary.LittleEndian); err == nil {
		t.Fatalf("expected error for invalid signature ssb")
	}
	if _, _, _, err := parseReportFocusBody("sib", []byte{1, 2}, binary.LittleEndian); err == nil {
		t.Fatalf("expected error for truncated body")
	}
}

func TestServeKWinDBusConnLoopback(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "bus")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() {
		// Ignore close error during test teardown.
		_ = ln.Close()
	}()

	const testUID = 1001
	wantAuth := "AUTH EXTERNAL " + hex.EncodeToString([]byte(strconv.Itoa(testUID)))

	serverErrCh := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			serverErrCh <- err
			return
		}
		defer func() {
			// Ignore close error during mock bus teardown.
			_ = conn.Close()
		}()
		br := bufio.NewReader(conn)

		// 1. Read leading NUL byte + AUTH EXTERNAL line.
		nul, err := br.ReadByte()
		if err != nil || nul != 0 {
			serverErrCh <- err
			return
		}
		authLine, err := br.ReadString('\n')
		if err != nil || strings.TrimSpace(authLine) != wantAuth {
			serverErrCh <- err
			return
		}
		if _, err := conn.Write([]byte("OK 0123456789abcdef\r\n")); err != nil {
			serverErrCh <- err
			return
		}
		beginLine, err := br.ReadString('\n')
		if err != nil || strings.TrimSpace(beginLine) != "BEGIN" {
			serverErrCh <- err
			return
		}

		// 2. Expect Hello method call and send METHOD_RETURN.
		hello, err := readDBusMessage(br)
		if err != nil || hello.Member != "Hello" {
			serverErrCh <- err
			return
		}
		helloReply := encodeDBusMessage(dbusMessage{
			Type:        dbusMsgMethodReturn,
			Serial:      10,
			ReplySerial: hello.Serial,
		})
		if _, err := conn.Write(helloReply); err != nil {
			serverErrCh <- err
			return
		}

		// 3. Expect RequestName("com.neoautomata.PhoneMonHelper") and send METHOD_RETURN.
		req, err := readDBusMessage(br)
		if err != nil || req.Member != "RequestName" {
			serverErrCh <- err
			return
		}
		reqName, _, err := readDBusStringAt(req.Body, 0, req.ByteOrder)
		if err != nil || reqName != kwinDBusServiceName {
			serverErrCh <- err
			return
		}
		reqReply := encodeDBusMessage(dbusMessage{
			Type:        dbusMsgMethodReturn,
			Serial:      11,
			ReplySerial: req.Serial,
		})
		if _, err := conn.Write(reqReply); err != nil {
			serverErrCh <- err
			return
		}

		// 4. Send two ReportFocus calls (sib and sdb) and expect METHOD_RETURN for each.
		call1 := encodeDBusMessage(dbusMessage{
			Type:      dbusMsgMethodCall,
			Serial:    100,
			Path:      kwinDBusObjectPath,
			Interface: kwinDBusInterface,
			Member:    kwinDBusMember,
			Sender:    ":1.42",
			Signature: "sib",
			Body:      buildReportFocusBodyInt32("org.mozilla.firefox", 5555, true),
		})
		if _, err := conn.Write(call1); err != nil {
			serverErrCh <- err
			return
		}
		rep1, err := readDBusMessage(br)
		if err != nil || rep1.Type != dbusMsgMethodReturn || rep1.ReplySerial != 100 || rep1.Destination != ":1.42" {
			serverErrCh <- err
			return
		}

		call2 := encodeDBusMessage(dbusMessage{
			Type:      dbusMsgMethodCall,
			Serial:    101,
			Path:      kwinDBusObjectPath,
			Interface: kwinDBusInterface,
			Member:    kwinDBusMember,
			Sender:    ":1.42",
			Signature: "sdb",
			Body:      buildReportFocusBodyFloat64("code", 6666, false),
		})
		if _, err := conn.Write(call2); err != nil {
			serverErrCh <- err
			return
		}
		rep2, err := readDBusMessage(br)
		if err != nil || rep2.Type != dbusMsgMethodReturn || rep2.ReplySerial != 101 {
			serverErrCh <- err
			return
		}
		serverErrCh <- nil
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	clientConn, err := net.DialTimeout("unix", sockPath, time.Second)
	if err != nil {
		t.Fatalf("dial unix: %v", err)
	}

	evCh := make(chan ipc.HelperEvent, 4)
	go func() {
		// Server closes the socket after verifying both replies.
		_ = serveKWinDBusConn(ctx, clientConn, testUID, func(ev ipc.HelperEvent) {
			evCh <- ev
		})
	}()

	if err := <-serverErrCh; err != nil {
		t.Fatalf("mock D-Bus server error: %v", err)
	}

	ev1 := <-evCh
	if ev1.Type != "focus" || ev1.AppID != "org.mozilla.firefox" || ev1.PID != 5555 || !ev1.KeepAbove {
		t.Fatalf("unexpected first focus event: %+v", ev1)
	}
	ev2 := <-evCh
	if ev2.Type != "focus" || ev2.AppID != "code" || ev2.PID != 6666 || ev2.KeepAbove {
		t.Fatalf("unexpected second focus event: %+v", ev2)
	}
}
