package localui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

//go:embed ui.html
var uiHTML []byte

//go:embed ui.css
var uiCSS []byte

//go:embed ui.js
var uiJS []byte

// Server serves the embedded local status and 7-day activity UI on 127.0.0.1.
// It uses a single-use open nonce, an HttpOnly session cookie, and optional idle shutdown.
type Server struct {
	client            Client
	sessionToken      string
	ln                net.Listener
	httpSrv           *http.Server
	idleTimeout       time.Duration
	idleCheckInterval time.Duration

	mu          sync.Mutex
	launchNonce string
	lastHit     time.Time
	closed      bool
	doneCh      chan struct{}
}

func randomHex(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// StartServer starts a loopback-only local UI server backed by client.
func StartServer(client Client, idleTimeout time.Duration) (*Server, error) {
	return startServerWithInterval(client, idleTimeout, 15*time.Second)
}

func startServerWithInterval(client Client, idleTimeout, checkInterval time.Duration) (*Server, error) {
	sessionToken, err := randomHex(24)
	if err != nil {
		return nil, fmt.Errorf("generate UI session token: %w", err)
	}
	launchNonce, err := randomHex(24)
	if err != nil {
		return nil, fmt.Errorf("generate UI open nonce: %w", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen local UI: %w", err)
	}
	if checkInterval <= 0 {
		checkInterval = 15 * time.Second
	}
	s := &Server{
		client:            client,
		sessionToken:      sessionToken,
		launchNonce:       launchNonce,
		ln:                ln,
		idleTimeout:       idleTimeout,
		idleCheckInterval: checkInterval,
		lastHit:           time.Now(),
		doneCh:            make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/app.css", s.handleCSS)
	mux.HandleFunc("/app.js", s.handleJS)
	mux.HandleFunc("/api/status", s.handleAPI(http.MethodGet, ActionStatus))
	mux.HandleFunc("/api/activity", s.handleAPI(http.MethodGet, ActionActivity))
	mux.HandleFunc("/api/sync", s.handleAPI(http.MethodPost, ActionSyncNow))
	mux.HandleFunc("/api/update", s.handleAPI(http.MethodPost, ActionTriggerUpdate))

	s.httpSrv = &http.Server{
		Handler:           s.withHeaders(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      35 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}

	go func() {
		defer close(s.doneCh)
		// Serve returns http.ErrServerClosed on normal shutdown. The doneCh channel notifies callers.
		_ = s.httpSrv.Serve(ln)
	}()

	if idleTimeout > 0 {
		go s.idleWatchdog()
	}
	return s, nil
}

// URL returns the current single-use loopback URL for opening in a browser.
func (s *Server) URL() string {
	s.mu.Lock()
	nonce := s.launchNonce
	s.mu.Unlock()
	return fmt.Sprintf("http://%s/?t=%s", s.ln.Addr().String(), nonce)
}

// LaunchURL generates a fresh single-use nonce and returns the loopback URL for opening in a browser.
func (s *Server) LaunchURL() (string, error) {
	nonce, err := randomHex(24)
	if err != nil {
		return "", fmt.Errorf("generate UI open nonce: %w", err)
	}
	s.mu.Lock()
	s.launchNonce = nonce
	s.mu.Unlock()
	return fmt.Sprintf("http://%s/?t=%s", s.ln.Addr().String(), nonce), nil
}

// Done returns a channel that closes when the local UI HTTP server exits.
func (s *Server) Done() <-chan struct{} {
	return s.doneCh
}

// Close shuts down the local UI server immediately.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.httpSrv.Shutdown(ctx); err != nil {
		return s.httpSrv.Close()
	}
	return nil
}

func (s *Server) touch() {
	s.mu.Lock()
	s.lastHit = time.Now()
	s.mu.Unlock()
}

func (s *Server) idleWatchdog() {
	ticker := time.NewTicker(s.idleCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.doneCh:
			return
		case <-ticker.C:
			s.mu.Lock()
			idle := time.Since(s.lastHit)
			s.mu.Unlock()
			if idle >= s.idleTimeout {
				// Ignore close error on idle shutdown because the watchdog is exiting.
				_ = s.Close()
				return
			}
		}
	}
}

func (s *Server) consumeLaunchNonce(got string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.launchNonce == "" || len(got) != len(s.launchNonce) {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.launchNonce)) != 1 {
		return false
	}
	s.launchNonce = ""
	return true
}

func (s *Server) validSessionCookie(r *http.Request) bool {
	cookie, err := r.Cookie("phonemon_ui")
	if err != nil {
		return false
	}
	return len(cookie.Value) == len(s.sessionToken) &&
		subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(s.sessionToken)) == 1
}

func (s *Server) withHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.touch()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Query().Has("t") {
		if !s.consumeLaunchNonce(r.URL.Query().Get("t")) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		// nosemgrep: go.lang.security.audit.net.cookie-missing-secure.cookie-missing-secure -- loopback 127.0.0.1 plain HTTP UI.
		http.SetCookie(w, &http.Cookie{
			Name:     "phonemon_ui",
			Value:    s.sessionToken,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !s.validSessionCookie(r) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Ignore write error when the local browser disconnects before receiving the static asset.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter -- static compile-time embedded asset.
	_, _ = w.Write(uiHTML)
}

func (s *Server) handleCSS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	// Ignore write error when the local browser disconnects before receiving the static asset.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter -- static compile-time embedded asset.
	_, _ = w.Write(uiCSS)
}

func (s *Server) handleJS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	// Ignore write error when the local browser disconnects before receiving the static asset.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter -- static compile-time embedded asset.
	_, _ = w.Write(uiJS)
}

func (s *Server) handleAPI(method, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.Header().Set("Allow", method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if !s.validSessionCookie(r) || r.Header.Get("X-PhoneMon-UI") != "1" {
			writeLocalJSON(w, http.StatusUnauthorized, ControlResponse{Error: "unauthorized"})
			return
		}
		timeout := 30 * time.Second
		if action == ActionTriggerUpdate {
			timeout = 3*time.Minute + 10*time.Second
			// Extend the response write deadline beyond Server.WriteTimeout for update downloads.
			// Ignore ErrUnsupported because test ResponseRecorders do not support SetWriteDeadline.
			if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(3*time.Minute + 15*time.Second)); err != nil && !errors.Is(err, errors.ErrUnsupported) {
				writeLocalJSON(w, http.StatusInternalServerError, ControlResponse{Error: "PhoneMon service is unavailable"})
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		resp, err := s.client.Do(ctx, ControlRequest{Action: action})
		if err != nil {
			writeLocalJSON(w, http.StatusBadGateway, ControlResponse{Error: "PhoneMon service is unavailable"})
			return
		}
		if resp.Error != "" {
			writeLocalJSON(w, http.StatusBadRequest, resp)
			return
		}
		writeLocalJSON(w, http.StatusOK, resp)
	}
}

func writeLocalJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	// Ignore encode error when the local browser closes the connection mid-response.
	_ = json.NewEncoder(w).Encode(v)
}

const defaultUIIdleTimeout = 10 * time.Minute

// RunUI checks that PhoneMon monitors the calling user and starts the local UI server.
// It opens the default browser and blocks until ctx cancels or the server times out.
func RunUI(ctx context.Context, client Client) error {
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	resp, err := client.Do(checkCtx, ControlRequest{Action: ActionStatus})
	cancel()
	if err != nil {
		return fmt.Errorf("connect to PhoneMon service: %w", err)
	}
	if !resp.Monitored {
		return errors.New("this user account is not monitored by PhoneMon")
	}

	srv, err := StartServer(client, defaultUIIdleTimeout)
	if err != nil {
		return err
	}
	defer func() {
		// Ignore close error on UI exit.
		_ = srv.Close()
	}()

	if err := OpenBrowser(srv.URL()); err != nil {
		return fmt.Errorf("open browser: %w", err)
	}

	select {
	case <-ctx.Done():
		return nil
	case <-srv.Done():
		return nil
	}
}

type uiLauncher struct {
	mu          sync.Mutex
	srv         *Server
	openBrowser func(string) error
}

func (l *uiLauncher) Open(client Client) error {
	l.mu.Lock()
	if l.srv != nil {
		select {
		case <-l.srv.Done():
			l.srv = nil
		default:
		}
	}
	if l.srv == nil {
		srv, err := StartServer(client, defaultUIIdleTimeout)
		if err != nil {
			l.mu.Unlock()
			return err
		}
		l.srv = srv
	}
	srv := l.srv
	opener := l.openBrowser
	l.mu.Unlock()

	url, err := srv.LaunchURL()
	if err != nil {
		return err
	}
	if opener == nil {
		opener = OpenBrowser
	}
	return opener(url)
}

func (l *uiLauncher) Close() {
	l.mu.Lock()
	srv := l.srv
	l.srv = nil
	l.mu.Unlock()
	if srv != nil {
		// Ignore close error during tray teardown.
		_ = srv.Close()
	}
}

type trayVisualState int

const (
	trayStateUnavailable trayVisualState = iota
	trayStateHealthy
	trayStateAttention
)

func classifyTrayState(st *StatusSnapshot) trayVisualState {
	if st == nil {
		return trayStateUnavailable
	}
	if st.Healthy {
		return trayStateHealthy
	}
	return trayStateAttention
}

func trayStatusHeader(st *StatusSnapshot) string {
	switch classifyTrayState(st) {
	case trayStateHealthy:
		return "PhoneMon: Running"
	case trayStateAttention:
		return "PhoneMon: Attention Needed"
	default:
		return "PhoneMon: Connecting..."
	}
}

func trayTooltipText(st *StatusSnapshot) string {
	header := trayStatusHeader(st)
	if st == nil {
		return header
	}
	if st.LastSyncMs > 0 {
		t := time.UnixMilli(st.LastSyncMs).Local().Format("15:04")
		if st.LastSyncOK {
			return fmt.Sprintf("%s (Last sync %s)", header, t)
		}
		return fmt.Sprintf("%s (Last sync %s, retrying)", header, t)
	}
	return fmt.Sprintf("%s (Sync pending)", header)
}

// buildCircleIconRGBA builds a 16x16 circle icon in 32-bit pixels.
// When argbBigEndian is true, pixels are ARGB big-endian (StatusNotifierItem format).
// Otherwise pixels are BGRA little-endian (Win32 DIB/CreateBitmap format).
func buildCircleIconRGBA(r, g, b byte, argbBigEndian bool) []byte {
	const size = 16
	buf := make([]byte, size*size*4)
	const cx, cy = 7.5, 7.5
	const outerR2 = 6.5 * 6.5
	const innerR2 = 5.0 * 5.0
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx := float64(x) - cx
			dy := float64(y) - cy
			d2 := dx*dx + dy*dy
			var a, cr, cg, cb byte
			if d2 <= innerR2 {
				a, cr, cg, cb = 255, r, g, b
			} else if d2 <= outerR2 {
				a, cr, cg, cb = 255, 255, 255, 255
			}
			off := (y*size + x) * 4
			if argbBigEndian {
				buf[off+0] = a
				buf[off+1] = cr
				buf[off+2] = cg
				buf[off+3] = cb
			} else {
				buf[off+0] = cb
				buf[off+1] = cg
				buf[off+2] = cr
				buf[off+3] = a
			}
		}
	}
	return buf
}
