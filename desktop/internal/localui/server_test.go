package localui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"phone_mon/desktop/internal/store"
)

type stubClient struct {
	fn func(ctx context.Context, req ControlRequest) (ControlResponse, error)
}

func (s stubClient) Do(ctx context.Context, req ControlRequest) (ControlResponse, error) {
	return s.fn(ctx, req)
}

func TestActionLimiterCooldown(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lim := NewActionLimiter(func() time.Time { return now })

	ok, retry := lim.Allow("sync:dev1", SyncNowCooldown)
	if !ok || retry != 0 {
		t.Fatalf("first Allow = (%v, %v), want (true, 0)", ok, retry)
	}

	now = now.Add(10 * time.Second)
	ok, retry = lim.Allow("sync:dev1", SyncNowCooldown)
	if ok || retry != 20*time.Second {
		t.Fatalf("second Allow during cooldown = (%v, %v), want (false, 20s)", ok, retry)
	}

	// Independent key is unaffected.
	ok, retry = lim.Allow("update:dev1", TriggerUpdateCooldown)
	if !ok || retry != 0 {
		t.Fatalf("independent key Allow = (%v, %v), want (true, 0)", ok, retry)
	}

	now = now.Add(20 * time.Second)
	ok, retry = lim.Allow("sync:dev1", SyncNowCooldown)
	if !ok || retry != 0 {
		t.Fatalf("Allow after cooldown = (%v, %v), want (true, 0)", ok, retry)
	}
}

func TestLocalUIServerAuthHeadersAndNoTamperOracleFields(t *testing.T) {
	var actions []string
	cli := stubClient{
		fn: func(_ context.Context, req ControlRequest) (ControlResponse, error) {
			actions = append(actions, req.Action)
			switch req.Action {
			case ActionStatus:
				return ControlResponse{
					Monitored: true,
					Status: &StatusSnapshot{
						DeviceLabel:           "Living Room PC",
						AppVersion:            "1.2.3",
						ReportIntervalMinutes: 15,
						Healthy:               true,
						LastSyncMs:            1700000000000,
						LastSyncOK:            true,
						AutoUpdateEnabled:     true,
					},
				}, nil
			case ActionActivity:
				return ControlResponse{
					Monitored: true,
					Activity: &store.LocalActivitySummary{
						DeviceID:        "pc-kid",
						TotalScreenOnMs: 3600_000,
					},
				}, nil
			case ActionSyncNow:
				return ControlResponse{
					Monitored: true,
					Action:    &ActionResult{OK: true, Message: "Sync complete."},
				}, nil
			case ActionTriggerUpdate:
				return ControlResponse{
					Monitored: true,
					Action:    &ActionResult{OK: true, Message: "PhoneMon is up to date."},
				}, nil
			default:
				return ControlResponse{Monitored: true, Error: "unknown"}, nil
			}
		},
	}

	srv, err := StartServer(cli, 0)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer func() { _ = srv.Close() }()

	parsed, err := url.Parse(srv.URL())
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	token := parsed.Query().Get("t")
	baseURL := "http://" + parsed.Host

	// Missing token on / -> 401.
	resp, err := http.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET / without token: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET / without token status = %d, want 401", resp.StatusCode)
	}

	// Valid token on / -> 200 with strict CSP and no-store.
	resp, err = http.Get(srv.URL())
	if err != nil {
		t.Fatalf("GET / with token: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / with token status = %d, want 200", resp.StatusCode)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Fatalf("unexpected CSP: %q", csp)
	}

	// Missing header token on /api/status -> 401.
	resp, err = http.Get(baseURL + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status without token: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/status without token status = %d, want 401", resp.StatusCode)
	}

	// Valid /api/status must not expose tamper-oracle keys.
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/status", nil)
	req.Header.Set("X-PhoneMon-UI-Token", token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/status: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/status status = %d, want 200", resp.StatusCode)
	}
	lower := strings.ToLower(string(body))
	for _, forbidden := range []string{"seal", "tamper", "alert", "seq", "held", "pending", "quarantine"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("status payload leaked forbidden tamper-oracle token %q: %s", forbidden, string(body))
		}
	}

	var decoded ControlResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode /api/status: %v", err)
	}
	if !decoded.Monitored || decoded.Status == nil || decoded.Status.DeviceLabel != "Living Room PC" {
		t.Fatalf("unexpected status response: %+v", decoded)
	}

	// Wrong HTTP method on /api/sync -> 405.
	req, _ = http.NewRequest(http.MethodGet, baseURL+"/api/sync", nil)
	req.Header.Set("X-PhoneMon-UI-Token", token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/sync: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/sync status = %d, want 405", resp.StatusCode)
	}

	// POST /api/sync and POST /api/update -> 200.
	for _, ep := range []string{"/api/sync", "/api/update"} {
		req, _ = http.NewRequest(http.MethodPost, baseURL+ep, nil)
		req.Header.Set("X-PhoneMon-UI-Token", token)
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", ep, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s status = %d, want 200", ep, resp.StatusCode)
		}
	}

	if len(actions) != 3 || actions[0] != ActionStatus || actions[1] != ActionSyncNow || actions[2] != ActionTriggerUpdate {
		t.Fatalf("unexpected dispatched actions: %v", actions)
	}
}

func TestTrayHelpers(t *testing.T) {
	if got := trayStatusHeader(nil); got != "PhoneMon: Connecting..." {
		t.Fatalf("nil header = %q", got)
	}
	if got := trayStatusHeader(&StatusSnapshot{Healthy: true}); got != "PhoneMon: Running" {
		t.Fatalf("healthy header = %q", got)
	}
	if got := trayStatusHeader(&StatusSnapshot{Healthy: false}); got != "PhoneMon: Attention Needed" {
		t.Fatalf("unhealthy header = %q", got)
	}
	if pix := buildCircleIconRGBA(63, 185, 80, true); len(pix) != 16*16*4 {
		t.Fatalf("icon pixel len = %d, want %d", len(pix), 16*16*4)
	}
}
