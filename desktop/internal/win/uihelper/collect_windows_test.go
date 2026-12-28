//go:build windows

package uihelper

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRunEmitsKeepaliveAndSamplesSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	var buf bytes.Buffer
	if err := Run(ctx, &buf); err != nil {
		t.Fatalf("Run(): %v", err)
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) == 0 || lines[0] == "" {
		t.Fatalf("expected at least one JSON event from uihelper.Run, got empty output")
	}
	var ev Event
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
		t.Fatalf("unmarshal initial event %q: %v", lines[0], err)
	}
	if ev.Type != "keepalive" || ev.TSMs <= 0 {
		t.Fatalf("unexpected initial event: %+v", ev)
	}

	idle := sessionIdleMs()
	if idle < 0 {
		t.Fatalf("sessionIdleMs() = %d, want >= 0", idle)
	}
	sample := sampleSession(time.Now().UnixMilli())
	if sample.Type != "focus" {
		t.Fatalf("sampleSession().Type = %q, want focus", sample.Type)
	}
}
