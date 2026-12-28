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

// Server serves the embedded local status and 7-day activity UI on 127.0.0.1 with
// per-launch token authentication and optional idle auto-shutdown.
type Server struct {
	client      Client
	token       string
	ln          net.Listener
	httpSrv     *http.Server
	idleTimeout time.Duration

	mu      sync.Mutex
	lastHit time.Time
	closed  bool
	doneCh  chan struct{}
}

// StartServer starts a loopback-only local UI server backed by client.
func StartServer(client Client, idleTimeout time.Duration) (*Server, error) {
	tokBytes := make([]byte, 24)
	if _, err := rand.Read(tokBytes); err != nil {
		return nil, fmt.Errorf("generate UI token: %w", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen local UI: %w", err)
	}
	s := &Server{
		client:      client,
		token:       hex.EncodeToString(tokBytes),
		ln:          ln,
		idleTimeout: idleTimeout,
		lastHit:     time.Now(),
		doneCh:      make(chan struct{}),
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
	}

	go func() {
		defer close(s.doneCh)
		_ = s.httpSrv.Serve(ln)
	}()

	if idleTimeout > 0 {
		go s.idleWatchdog()
	}
	return s, nil
}

// URL returns the authenticated loopback URL for opening in a browser.
func (s *Server) URL() string {
	return fmt.Sprintf("http://%s/?t=%s", s.ln.Addr().String(), s.token)
}

// Done is closed when the local UI HTTP server exits.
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
	return s.httpSrv.Shutdown(ctx)
}

func (s *Server) touch() {
	s.mu.Lock()
	s.lastHit = time.Now()
	s.mu.Unlock()
}

func (s *Server) idleWatchdog() {
	ticker := time.NewTicker(15 * time.Second)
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
				_ = s.Close()
				return
			}
		}
	}
}

func (s *Server) validToken(got string) bool {
	return len(got) == len(s.token) && subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1
}

func (s *Server) withHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.touch()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; base-uri 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.validToken(r.URL.Query().Get("t")) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(uiHTML)
}

func (s *Server) handleCSS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write(uiCSS)
}

func (s *Server) handleJS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	_, _ = w.Write(uiJS)
}

func (s *Server) handleAPI(method, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if !s.validToken(r.Header.Get("X-PhoneMon-UI-Token")) {
			writeLocalJSON(w, http.StatusUnauthorized, ControlResponse{Error: "unauthorized"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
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
	_ = json.NewEncoder(w).Encode(v)
}

const defaultUIIdleTimeout = 10 * time.Minute

// RunUI verifies that the calling user is monitored, starts the ephemeral local UI server,
// opens the default browser, and blocks until ctx cancels or the server times out.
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
	mu  sync.Mutex
	srv *Server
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
	url := l.srv.URL()
	l.mu.Unlock()
	return OpenBrowser(url)
}

func (l *uiLauncher) Close() {
	l.mu.Lock()
	srv := l.srv
	l.srv = nil
	l.mu.Unlock()
	if srv != nil {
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
