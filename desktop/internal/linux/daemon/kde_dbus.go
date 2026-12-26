//go:build linux

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"phone_mon/desktop/internal/linux/ipc"
)

const (
	kwinDBusServiceName = "com.neoautomata.PhoneMonHelper"
	kwinDBusObjectPath  = "/Bridge"
	kwinDBusInterface   = "com.neoautomata.PhoneMonHelper"
	kwinDBusMember      = "ReportFocus"

	dbusMsgMethodCall   byte = 1
	dbusMsgMethodReturn byte = 2
	dbusMsgError        byte = 3

	dbusFlagNoReplyExpected byte = 0x01

	dbusFieldPath        byte = 1
	dbusFieldInterface   byte = 2
	dbusFieldMember      byte = 3
	dbusFieldErrorName   byte = 4
	dbusFieldReplySerial byte = 5
	dbusFieldDestination byte = 6
	dbusFieldSender      byte = 7
	dbusFieldSignature   byte = 8

	dbusMaxHeaderFieldsBytes = 16 * 1024
	dbusMaxBodyBytes         = 64 * 1024
)

type dbusMessage struct {
	Type        byte
	Flags       byte
	Serial      uint32
	Path        string
	Interface   string
	Member      string
	ErrorName   string
	ReplySerial uint32
	Destination string
	Sender      string
	Signature   string
	Body        []byte
	ByteOrder   binary.ByteOrder
}

// watchKWinDBus connects to the session D-Bus and receives KDE Plasma 6 KWin focus calls.
func watchKWinDBus(ctx context.Context, send func(ipc.HelperEvent)) {
	addr := strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS"))
	if addr == "" {
		return
	}
	sockAddr, err := parseDBusUnixAddress(addr)
	if err != nil {
		return
	}

	uid := os.Getuid()
	for ctx.Err() == nil {
		dialer := net.Dialer{Timeout: 3 * time.Second}
		conn, err := dialer.DialContext(ctx, "unix", sockAddr)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
				continue
			}
		}
		// Reconnect after transient bus errors until the helper context ends.
		_ = serveKWinDBusConn(ctx, conn, uid, send)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func serveKWinDBusConn(ctx context.Context, conn net.Conn, uid int, send func(ipc.HelperEvent)) error {
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			// Close the bus connection to unblock pending reads on shutdown.
			_ = conn.Close()
		case <-done:
		}
	}()
	defer func() {
		// Ignore close error on bus teardown.
		_ = conn.Close()
	}()

	br := bufio.NewReaderSize(conn, 8*1024)
	if err := dbusAuthExternal(conn, br, uid); err != nil {
		return err
	}

	var nextSerial uint32 = 1
	allocSerial := func() uint32 {
		s := nextSerial
		nextSerial++
		return s
	}

	// 1. Call org.freedesktop.DBus.Hello to register this connection on the session bus.
	helloSerial := allocSerial()
	helloMsg := encodeDBusMessage(dbusMessage{
		Type:        dbusMsgMethodCall,
		Serial:      helloSerial,
		Path:        "/org/freedesktop/DBus",
		Interface:   "org.freedesktop.DBus",
		Member:      "Hello",
		Destination: "org.freedesktop.DBus",
	})
	if _, err := conn.Write(helloMsg); err != nil {
		return fmt.Errorf("write D-Bus Hello: %w", err)
	}
	if err := waitDBusReply(br, helloSerial); err != nil {
		return fmt.Errorf("D-Bus Hello reply: %w", err)
	}

	// 2. Claim com.neoautomata.PhoneMonHelper so the KWin script can invoke ReportFocus.
	reqBody := encodeDBusRequestNameBody(kwinDBusServiceName, 0)
	reqSerial := allocSerial()
	reqMsg := encodeDBusMessage(dbusMessage{
		Type:        dbusMsgMethodCall,
		Serial:      reqSerial,
		Path:        "/org/freedesktop/DBus",
		Interface:   "org.freedesktop.DBus",
		Member:      "RequestName",
		Destination: "org.freedesktop.DBus",
		Signature:   "su",
		Body:        reqBody,
	})
	if _, err := conn.Write(reqMsg); err != nil {
		return fmt.Errorf("write D-Bus RequestName: %w", err)
	}
	if err := waitDBusReply(br, reqSerial); err != nil {
		return fmt.Errorf("D-Bus RequestName reply: %w", err)
	}

	// 3. Dispatch incoming ReportFocus method calls.
	for {
		msg, err := readDBusMessage(br)
		if err != nil {
			return err
		}
		if msg.Type != dbusMsgMethodCall {
			continue
		}
		if msg.Path != kwinDBusObjectPath || msg.Interface != kwinDBusInterface || msg.Member != kwinDBusMember {
			continue
		}
		appID, pid, keepAbove, err := parseReportFocusBody(msg.Signature, msg.Body, msg.ByteOrder)
		if err == nil {
			send(sanitizeHelperEvent(ipc.HelperEvent{
				Type:      "focus",
				AppID:     appID,
				PID:       pid,
				KeepAbove: keepAbove,
			}))
		}
		if msg.Flags&dbusFlagNoReplyExpected == 0 {
			reply := encodeDBusMessage(dbusMessage{
				Type:        dbusMsgMethodReturn,
				Serial:      allocSerial(),
				ReplySerial: msg.Serial,
				Destination: msg.Sender,
			})
			if _, err := conn.Write(reply); err != nil {
				return fmt.Errorf("write D-Bus reply: %w", err)
			}
		}
	}
}

func waitDBusReply(r io.Reader, wantSerial uint32) error {
	for {
		msg, err := readDBusMessage(r)
		if err != nil {
			return err
		}
		if msg.ReplySerial != wantSerial {
			continue
		}
		if msg.Type == dbusMsgMethodReturn {
			return nil
		}
		if msg.Type == dbusMsgError {
			return fmt.Errorf("D-Bus error %s", msg.ErrorName)
		}
	}
}

func parseDBusUnixAddress(addr string) (string, error) {
	for _, entry := range strings.Split(addr, ";") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(entry), "unix:")
		if !ok {
			continue
		}
		for _, kv := range strings.Split(rest, ",") {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			decoded, err := unescapeDBusAddrValue(v)
			if err != nil {
				return "", err
			}
			switch k {
			case "path":
				if decoded != "" {
					return decoded, nil
				}
			case "abstract":
				if decoded != "" {
					return "\x00" + decoded, nil
				}
			}
		}
	}
	return "", errors.New("no unix transport in DBUS_SESSION_BUS_ADDRESS")
}

func unescapeDBusAddrValue(s string) (string, error) {
	if !strings.Contains(s, "%") {
		return s, nil
	}
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' {
			if i+2 >= len(s) {
				return "", errors.New("invalid percent escape in D-Bus address")
			}
			b, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
			if err != nil {
				return "", fmt.Errorf("invalid percent escape in D-Bus address: %w", err)
			}
			out.WriteByte(byte(b))
			i += 2
			continue
		}
		out.WriteByte(s[i])
	}
	return out.String(), nil
}

func dbusAuthExternal(w io.Writer, br *bufio.Reader, uid int) error {
	uidHex := hex.EncodeToString([]byte(strconv.Itoa(uid)))
	if _, err := fmt.Fprintf(w, "\x00AUTH EXTERNAL %s\r\n", uidHex); err != nil {
		return fmt.Errorf("send SASL AUTH EXTERNAL: %w", err)
	}
	line, err := br.ReadString('\n')
	if err != nil {
		return fmt.Errorf("read SASL response: %w", err)
	}
	if !strings.HasPrefix(line, "OK ") {
		return fmt.Errorf("SASL auth rejected: %s", strings.TrimSpace(line))
	}
	if _, err := io.WriteString(w, "BEGIN\r\n"); err != nil {
		return fmt.Errorf("send SASL BEGIN: %w", err)
	}
	return nil
}

func encodeDBusRequestNameBody(name string, flags uint32) []byte {
	var buf bytes.Buffer
	writeDBusString(&buf, name)
	padBuffer(&buf, 4)
	// Ignore error because bytes.Buffer.Write never fails.
	_ = binary.Write(&buf, binary.LittleEndian, flags)
	return buf.Bytes()
}

func encodeDBusMessage(m dbusMessage) []byte {
	var fields bytes.Buffer
	appendField := func(code byte, sig string, writeVal func(*bytes.Buffer)) {
		padBuffer(&fields, 8)
		fields.WriteByte(code)
		fields.WriteByte(byte(len(sig)))
		fields.WriteString(sig)
		fields.WriteByte(0)
		writeVal(&fields)
	}
	if m.Path != "" {
		appendField(dbusFieldPath, "o", func(b *bytes.Buffer) { writeDBusString(b, m.Path) })
	}
	if m.Interface != "" {
		appendField(dbusFieldInterface, "s", func(b *bytes.Buffer) { writeDBusString(b, m.Interface) })
	}
	if m.Member != "" {
		appendField(dbusFieldMember, "s", func(b *bytes.Buffer) { writeDBusString(b, m.Member) })
	}
	if m.ErrorName != "" {
		appendField(dbusFieldErrorName, "s", func(b *bytes.Buffer) { writeDBusString(b, m.ErrorName) })
	}
	if m.ReplySerial != 0 {
		appendField(dbusFieldReplySerial, "u", func(b *bytes.Buffer) {
			padBuffer(b, 4)
			// Ignore error because bytes.Buffer.Write never fails.
			_ = binary.Write(b, binary.LittleEndian, m.ReplySerial)
		})
	}
	if m.Destination != "" {
		appendField(dbusFieldDestination, "s", func(b *bytes.Buffer) { writeDBusString(b, m.Destination) })
	}
	if m.Sender != "" {
		appendField(dbusFieldSender, "s", func(b *bytes.Buffer) { writeDBusString(b, m.Sender) })
	}
	if m.Signature != "" {
		appendField(dbusFieldSignature, "g", func(b *bytes.Buffer) {
			b.WriteByte(byte(len(m.Signature)))
			b.WriteString(m.Signature)
			b.WriteByte(0)
		})
	}

	var out bytes.Buffer
	out.WriteByte('l')
	out.WriteByte(m.Type)
	out.WriteByte(m.Flags)
	out.WriteByte(1)
	var hdrNums [12]byte
	binary.LittleEndian.PutUint32(hdrNums[0:4], uint32(len(m.Body)))
	binary.LittleEndian.PutUint32(hdrNums[4:8], m.Serial)
	binary.LittleEndian.PutUint32(hdrNums[8:12], uint32(fields.Len()))
	out.Write(hdrNums[:])
	out.Write(fields.Bytes())
	padBuffer(&out, 8)
	out.Write(m.Body)
	return out.Bytes()
}

func readDBusMessage(r io.Reader) (dbusMessage, error) {
	var hdr [16]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return dbusMessage{}, err
	}
	var bo binary.ByteOrder
	switch hdr[0] {
	case 'l':
		bo = binary.LittleEndian
	case 'B':
		bo = binary.BigEndian
	default:
		return dbusMessage{}, fmt.Errorf("invalid D-Bus endianness 0x%x", hdr[0])
	}
	if hdr[3] != 1 {
		return dbusMessage{}, fmt.Errorf("unsupported D-Bus version %d", hdr[3])
	}
	bodyLen := bo.Uint32(hdr[4:8])
	serial := bo.Uint32(hdr[8:12])
	fieldsLen := bo.Uint32(hdr[12:16])
	if fieldsLen > dbusMaxHeaderFieldsBytes {
		return dbusMessage{}, fmt.Errorf("D-Bus header fields too large: %d", fieldsLen)
	}
	if bodyLen > dbusMaxBodyBytes {
		return dbusMessage{}, fmt.Errorf("D-Bus body too large: %d", bodyLen)
	}

	paddedFields := (int(fieldsLen) + 7) &^ 7
	fieldsBuf := make([]byte, paddedFields)
	if _, err := io.ReadFull(r, fieldsBuf); err != nil {
		return dbusMessage{}, err
	}
	body := make([]byte, bodyLen)
	if bodyLen > 0 {
		if _, err := io.ReadFull(r, body); err != nil {
			return dbusMessage{}, err
		}
	}

	msg := dbusMessage{
		Type:      hdr[1],
		Flags:     hdr[2],
		Serial:    serial,
		Body:      body,
		ByteOrder: bo,
	}
	if err := parseDBusHeaderFields(fieldsBuf[:fieldsLen], bo, &msg); err != nil {
		return dbusMessage{}, err
	}
	return msg, nil
}

func parseDBusHeaderFields(data []byte, bo binary.ByteOrder, msg *dbusMessage) error {
	pos := 0
	for pos < len(data) {
		pos = alignOffset(pos, 8)
		if pos >= len(data) {
			break
		}
		code := data[pos]
		pos++
		if pos >= len(data) {
			return errors.New("truncated D-Bus header variant signature")
		}
		sigLen := int(data[pos])
		pos++
		if pos+sigLen+1 > len(data) {
			return errors.New("truncated D-Bus header variant signature bytes")
		}
		sig := string(data[pos : pos+sigLen])
		pos += sigLen + 1

		switch sig {
		case "o", "s":
			val, next, err := readDBusStringAt(data, pos, bo)
			if err != nil {
				return err
			}
			pos = next
			switch code {
			case dbusFieldPath:
				msg.Path = val
			case dbusFieldInterface:
				msg.Interface = val
			case dbusFieldMember:
				msg.Member = val
			case dbusFieldErrorName:
				msg.ErrorName = val
			case dbusFieldDestination:
				msg.Destination = val
			case dbusFieldSender:
				msg.Sender = val
			}
		case "u":
			pos = alignOffset(pos, 4)
			if pos+4 > len(data) {
				return errors.New("truncated D-Bus uint32 header field")
			}
			val := bo.Uint32(data[pos : pos+4])
			pos += 4
			if code == dbusFieldReplySerial {
				msg.ReplySerial = val
			}
		case "g":
			if pos >= len(data) {
				return errors.New("truncated D-Bus signature header field")
			}
			slen := int(data[pos])
			pos++
			if pos+slen+1 > len(data) {
				return errors.New("truncated D-Bus signature header bytes")
			}
			val := string(data[pos : pos+slen])
			pos += slen + 1
			if code == dbusFieldSignature {
				msg.Signature = val
			}
		case "y":
			if pos+1 > len(data) {
				return errors.New("truncated D-Bus byte header field")
			}
			pos++
		case "n", "q":
			pos = alignOffset(pos, 2)
			if pos+2 > len(data) {
				return errors.New("truncated D-Bus int16 header field")
			}
			pos += 2
		case "b", "i", "h":
			pos = alignOffset(pos, 4)
			if pos+4 > len(data) {
				return errors.New("truncated D-Bus int32 header field")
			}
			pos += 4
		case "x", "t", "d":
			pos = alignOffset(pos, 8)
			if pos+8 > len(data) {
				return errors.New("truncated D-Bus int64 header field")
			}
			pos += 8
		default:
			return fmt.Errorf("unsupported D-Bus header field signature %q", sig)
		}
	}
	return nil
}

// parseReportFocusBody decodes KWin ReportFocus(appId, pid, keepAbove) arguments.
func parseReportFocusBody(sig string, body []byte, bo binary.ByteOrder) (string, int, bool, error) {
	if len(sig) != 3 || sig[0] != 's' || sig[2] != 'b' {
		return "", 0, false, fmt.Errorf("unexpected ReportFocus signature %q", sig)
	}
	appID, pos, err := readDBusStringAt(body, 0, bo)
	if err != nil {
		return "", 0, false, err
	}

	var pid int
	switch sig[1] {
	case 'i':
		pos = alignOffset(pos, 4)
		if pos+4 > len(body) {
			return "", 0, false, errors.New("truncated int32 pid")
		}
		v := int32(bo.Uint32(body[pos : pos+4]))
		pos += 4
		if v > 0 {
			pid = int(v)
		}
	case 'u':
		pos = alignOffset(pos, 4)
		if pos+4 > len(body) {
			return "", 0, false, errors.New("truncated uint32 pid")
		}
		v := bo.Uint32(body[pos : pos+4])
		pos += 4
		if v <= math.MaxInt32 {
			pid = int(v)
		}
	case 'x':
		pos = alignOffset(pos, 8)
		if pos+8 > len(body) {
			return "", 0, false, errors.New("truncated int64 pid")
		}
		v := int64(bo.Uint64(body[pos : pos+8]))
		pos += 8
		if v > 0 && v <= math.MaxInt32 {
			pid = int(v)
		}
	case 't':
		pos = alignOffset(pos, 8)
		if pos+8 > len(body) {
			return "", 0, false, errors.New("truncated uint64 pid")
		}
		v := bo.Uint64(body[pos : pos+8])
		pos += 8
		if v <= math.MaxInt32 {
			pid = int(v)
		}
	case 'd':
		pos = alignOffset(pos, 8)
		if pos+8 > len(body) {
			return "", 0, false, errors.New("truncated float64 pid")
		}
		v := math.Float64frombits(bo.Uint64(body[pos : pos+8]))
		pos += 8
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 && v <= math.MaxInt32 {
			pid = int(v)
		}
	default:
		return "", 0, false, fmt.Errorf("unsupported pid type %q in ReportFocus", sig[1])
	}

	pos = alignOffset(pos, 4)
	if pos+4 > len(body) {
		return "", 0, false, errors.New("truncated bool keepAbove")
	}
	keepAbove := bo.Uint32(body[pos:pos+4]) != 0
	return appID, pid, keepAbove, nil
}

func writeDBusString(buf *bytes.Buffer, s string) {
	padBuffer(buf, 4)
	// Ignore error because bytes.Buffer.Write never fails.
	_ = binary.Write(buf, binary.LittleEndian, uint32(len(s)))
	buf.WriteString(s)
	buf.WriteByte(0)
}

func readDBusStringAt(data []byte, pos int, bo binary.ByteOrder) (string, int, error) {
	pos = alignOffset(pos, 4)
	if pos+4 > len(data) {
		return "", 0, errors.New("truncated D-Bus string length")
	}
	n := int(bo.Uint32(data[pos : pos+4]))
	pos += 4
	if n < 0 || pos+n+1 > len(data) {
		return "", 0, errors.New("truncated D-Bus string payload")
	}
	return string(data[pos : pos+n]), pos + n + 1, nil
}

func alignOffset(pos, align int) int {
	rem := pos % align
	if rem == 0 {
		return pos
	}
	return pos + (align - rem)
}

func padBuffer(buf *bytes.Buffer, align int) {
	for buf.Len()%align != 0 {
		buf.WriteByte(0)
	}
}
