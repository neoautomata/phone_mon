package localui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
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

func closeBody(t *testing.T, resp *http.Response) {
	t.Helper()
	// Drain unread response bytes so keep-alive connections return cleanly before Close.
	_, _ = io.Copy(io.Discard, resp.Body)
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close response body: %v", err)
	}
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
	defer func() {
		if err := srv.Close(); err != nil {
			t.Errorf("srv.Close: %v", err)
		}
	}()

	launchURL := srv.URL()
	parsed, err := url.Parse(launchURL)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	baseURL := "http://" + parsed.Host

	noRedirectClient := &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer noRedirectClient.CloseIdleConnections()

	// Missing cookie and nonce on / -> 401.
	resp, err := noRedirectClient.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET / without auth: %v", err)
	}
	closeBody(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET / without auth status = %d, want 401", resp.StatusCode)
	}

	// Valid single-use nonce on / -> 303 See Other with HttpOnly SameSite=Strict cookie.
	resp, err = noRedirectClient.Get(launchURL)
	if err != nil {
		t.Fatalf("GET /?t=nonce: %v", err)
	}
	closeBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("GET /?t=nonce status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Fatalf("Location = %q, want /", loc)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if rp := resp.Header.Get("Referrer-Policy"); rp != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", rp)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "object-src 'none'") {
		t.Fatalf("unexpected CSP: %q", csp)
	}
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "phonemon_ui" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("expected HttpOnly SameSite=Strict phonemon_ui cookie, got %+v", sessionCookie)
	}

	// Replaying the consumed nonce must fail with 401.
	resp, err = noRedirectClient.Get(launchURL)
	if err != nil {
		t.Fatalf("replay GET /?t=nonce: %v", err)
	}
	closeBody(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replay GET /?t=nonce status = %d, want 401", resp.StatusCode)
	}

	// Authenticated browser client holding the session cookie.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	baseParsed, err := url.Parse(baseURL)
	if err != nil {
		t.Fatalf("parse baseURL: %v", err)
	}
	jar.SetCookies(baseParsed, []*http.Cookie{sessionCookie})
	authedClient := &http.Client{Jar: jar}
	defer authedClient.CloseIdleConnections()

	// GET / with valid session cookie -> 200 HTML.
	resp, err = authedClient.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET / with cookie: %v", err)
	}
	htmlBody, err := io.ReadAll(resp.Body)
	closeBody(t, resp)
	if err != nil {
		t.Fatalf("read / body: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(htmlBody), "PhoneMon") {
		t.Fatalf("GET / with cookie = (%d, len=%d), want 200 HTML", resp.StatusCode, len(htmlBody))
	}

	// Static CSS and JS endpoints serve assets and set Allow on 405.
	for _, tc := range []struct {
		path string
		ct   string
	}{
		{"/app.css", "text/css"},
		{"/app.js", "application/javascript"},
	} {
		resp, err = authedClient.Get(baseURL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		assetBody, readErr := io.ReadAll(resp.Body)
		closeBody(t, resp)
		if readErr != nil {
			t.Fatalf("read %s: %v", tc.path, readErr)
		}
		if resp.StatusCode != http.StatusOK || len(assetBody) == 0 || !strings.Contains(resp.Header.Get("Content-Type"), tc.ct) {
			t.Fatalf("GET %s = (%d, %q, len=%d)", tc.path, resp.StatusCode, resp.Header.Get("Content-Type"), len(assetBody))
		}
		req, err := http.NewRequest(http.MethodPost, baseURL+tc.path, nil)
		if err != nil {
			t.Fatalf("NewRequest POST %s: %v", tc.path, err)
		}
		resp, err = authedClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", tc.path, err)
		}
		closeBody(t, resp)
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodGet {
			t.Fatalf("POST %s = (%d, Allow=%q), want (405, GET)", tc.path, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}

	// Missing cookie on /api/status (even with CSRF header) -> 401.
	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/status", nil)
	if err != nil {
		t.Fatalf("NewRequest unauthed /api/status: %v", err)
	}
	req.Header.Set("X-PhoneMon-UI", "1")
	resp, err = noRedirectClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/status without cookie: %v", err)
	}
	closeBody(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/status without cookie status = %d, want 401", resp.StatusCode)
	}

	// Cookie without X-PhoneMon-UI: 1 header -> 401.
	resp, err = authedClient.Get(baseURL + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status without CSRF header: %v", err)
	}
	closeBody(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/status without CSRF header status = %d, want 401", resp.StatusCode)
	}

	// Valid /api/status with cookie + X-PhoneMon-UI: 1 must not expose tamper-oracle keys.
	req, err = http.NewRequest(http.MethodGet, baseURL+"/api/status", nil)
	if err != nil {
		t.Fatalf("NewRequest /api/status: %v", err)
	}
	req.Header.Set("X-PhoneMon-UI", "1")
	resp, err = authedClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/status: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	closeBody(t, resp)
	if err != nil {
		t.Fatalf("read /api/status body: %v", err)
	}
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

	// Wrong HTTP method on /api/sync -> 405 with Allow: POST.
	req, err = http.NewRequest(http.MethodGet, baseURL+"/api/sync", nil)
	if err != nil {
		t.Fatalf("NewRequest GET /api/sync: %v", err)
	}
	req.Header.Set("X-PhoneMon-UI", "1")
	resp, err = authedClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/sync: %v", err)
	}
	closeBody(t, resp)
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodPost {
		t.Fatalf("GET /api/sync = (%d, Allow=%q), want (405, POST)", resp.StatusCode, resp.Header.Get("Allow"))
	}

	// POST /api/sync and POST /api/update -> 200.
	for _, ep := range []string{"/api/sync", "/api/update"} {
		req, err = http.NewRequest(http.MethodPost, baseURL+ep, nil)
		if err != nil {
			t.Fatalf("NewRequest POST %s: %v", ep, err)
		}
		req.Header.Set("X-PhoneMon-UI", "1")
		resp, err = authedClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", ep, err)
		}
		closeBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s status = %d, want 200", ep, resp.StatusCode)
		}
	}

	if len(actions) != 3 || actions[0] != ActionStatus || actions[1] != ActionSyncNow || actions[2] != ActionTriggerUpdate {
		t.Fatalf("unexpected dispatched actions: %v", actions)
	}
}

func TestHandleAPIExtendsTimeoutForUpdateAction(t *testing.T) {
	deadlines := make(map[string]time.Duration)
	cli := stubClient{
		fn: func(ctx context.Context, req ControlRequest) (ControlResponse, error) {
			if dl, ok := ctx.Deadline(); ok {
				deadlines[req.Action] = time.Until(dl)
			}
			return ControlResponse{
				Monitored: true,
				Action:    &ActionResult{OK: true, Message: "ok"},
			}, nil
		},
	}

	srv, err := StartServer(cli, 0)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer func() {
		if err := srv.Close(); err != nil {
			t.Errorf("srv.Close: %v", err)
		}
	}()

	launchURL := srv.URL()
	parsed, err := url.Parse(launchURL)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	baseURL := "http://" + parsed.Host

	noRedirect := &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer noRedirect.CloseIdleConnections()

	resp, err := noRedirect.Get(launchURL)
	if err != nil {
		t.Fatalf("GET launchURL: %v", err)
	}
	closeBody(t, resp)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar.New: %v", err)
	}
	baseParsed, err := url.Parse(baseURL)
	if err != nil {
		t.Fatalf("parse baseURL: %v", err)
	}
	jar.SetCookies(baseParsed, resp.Cookies())
	authed := &http.Client{Jar: jar}
	defer authed.CloseIdleConnections()

	for _, ep := range []string{"/api/sync", "/api/update"} {
		req, err := http.NewRequest(http.MethodPost, baseURL+ep, nil)
		if err != nil {
			t.Fatalf("NewRequest %s: %v", ep, err)
		}
		req.Header.Set("X-PhoneMon-UI", "1")
		res, err := authed.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", ep, err)
		}
		closeBody(t, res)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("POST %s status = %d, want 200", ep, res.StatusCode)
		}
	}

	if got := deadlines[ActionSyncNow]; got <= 0 || got > 35*time.Second {
		t.Fatalf("ActionSyncNow timeout = %v, want <= 35s", got)
	}
	if got := deadlines[ActionTriggerUpdate]; got < 3*time.Minute {
		t.Fatalf("ActionTriggerUpdate timeout = %v, want >= 3m", got)
	}
}

func TestIdleWatchdogClosesServer(t *testing.T) {
	cli := stubClient{
		fn: func(_ context.Context, _ ControlRequest) (ControlResponse, error) {
			return ControlResponse{Monitored: true}, nil
		},
	}
	srv, err := startServerWithInterval(cli, 15*time.Millisecond, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("startServerWithInterval: %v", err)
	}
	defer func() {
		if err := srv.Close(); err != nil {
			t.Errorf("srv.Close: %v", err)
		}
	}()

	select {
	case <-srv.Done():
	case <-time.After(2 * time.Second):
		t.Fatalf("expected idleWatchdog to close server")
	}
}

func TestUILauncherIssuesFreshNoncePerOpen(t *testing.T) {
	cli := stubClient{
		fn: func(_ context.Context, _ ControlRequest) (ControlResponse, error) {
			return ControlResponse{Monitored: true}, nil
		},
	}
	var opened []string
	launcher := &uiLauncher{
		openBrowser: func(u string) error {
			opened = append(opened, u)
			return nil
		},
	}
	defer launcher.Close()

	if err := launcher.Open(cli); err != nil {
		t.Fatalf("first Open: %v", err)
	}
	if err := launcher.Open(cli); err != nil {
		t.Fatalf("second Open: %v", err)
	}
	if len(opened) != 2 || opened[0] == opened[1] {
		t.Fatalf("expected 2 distinct launch URLs, got %v", opened)
	}

	noRedirect := &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer noRedirect.CloseIdleConnections()
	resp, err := noRedirect.Get(opened[1])
	if err != nil {
		t.Fatalf("GET second launch URL: %v", err)
	}
	closeBody(t, resp)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("GET second launch URL status = %d, want 303", resp.StatusCode)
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
	if got := trayTooltipText(nil); got != "PhoneMon: Connecting..." {
		t.Fatalf("nil tooltip = %q", got)
	}
	if got := trayTooltipText(&StatusSnapshot{Healthy: true, LastSyncMs: 0}); !strings.Contains(got, "Sync pending") {
		t.Fatalf("pending tooltip = %q", got)
	}
	if got := trayTooltipText(&StatusSnapshot{Healthy: true, LastSyncMs: 1700000000000, LastSyncOK: true}); !strings.Contains(got, "Last sync") || strings.Contains(got, "retrying") {
		t.Fatalf("ok tooltip = %q", got)
	}
	if got := trayTooltipText(&StatusSnapshot{Healthy: false, LastSyncMs: 1700000000000, LastSyncOK: false}); !strings.Contains(got, "retrying") {
		t.Fatalf("retrying tooltip = %q", got)
	}
	if pix := buildCircleIconRGBA(63, 185, 80, true); len(pix) != 16*16*4 {
		t.Fatalf("icon pixel len = %d, want %d", len(pix), 16*16*4)
	}
}
