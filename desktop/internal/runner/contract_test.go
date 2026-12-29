package runner

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"phone_mon/desktop/internal/config"
	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/store"
	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/win/classify"
	"phone_mon/desktop/internal/win/mediahelper"
	"phone_mon/desktop/internal/win/netwatch"
	"phone_mon/desktop/internal/win/uihelper"
	"phone_mon/desktop/internal/wire"
)

// TestWindowsProducersProduceServerValidBatch drives all Windows telemetry producers
// (foreground, PiP, media, hotspot, and every desktop heartbeat lifecycle source) through
// tracker.Engine and Coordinator and verifies that the emitted ReportBatch passes wire.Validate.
func TestWindowsProducersProduceServerValidBatch(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("st.Close: %v", closeErr)
		}
	})

	signer, err := crypto.NewSoftwareSigner()
	if err != nil {
		t.Fatalf("NewSoftwareSigner: %v", err)
	}

	const sid = "S-1-5-21-1000-1001"
	user := config.MonitoredUser{
		Username:    "kid",
		AccountID:   sid,
		DeviceID:    "win-kid-1",
		DeviceLabel: "Family PC (kid)",
	}
	cfg := config.Config{
		IngestURL:             "https://phonemon.example/ingest/v1",
		ReportIntervalMinutes: 1,
		StateDir:              t.TempDir(),
		MonitoredUsers:        []config.MonitoredUser{user},
	}

	baseWall := int64(1_760_000_000_000)
	clk := &fakeClock{wallMs: baseWall, bootMs: 100_000, bootID: "win-boot-contract"}
	eng := tracker.NewEngine(map[string]string{sid: user.DeviceID})
	tr := &fakeTransport{pingResp: wire.PingResponse{Status: "ok", ServerTimeMs: baseWall}}
	coord := New(cfg, PlatformInfo{
		AppVersion:  "2026.12.28_0001",
		DeviceModel: "FAMILY-PC",
		Platform:    "windows",
		OSVersion:   "Windows",
	}, clk, eng, st, tr, map[string]crypto.Signer{user.DeviceID: signer})

	// 1. UI helper focus + PiP + bypass alert.
	uihelper.ApplyEvent(sid, uihelper.Event{
		Type:     "focus",
		TSMs:     baseWall,
		ExePath:  `C:\Program Files\Google\Chrome\Application\chrome.exe`,
		PipAppID: "win.vlc.exe",
		PipLabel: "VLC",
		IdleMs:   500,
	}, eng, baseWall)

	// 2. Media helper with WASAPI audio output classification.
	audioOut := classify.AudioOutput(`SWD\MMDEVAPI\{0.0.0.00000000}.{1111}\BTHENUM`, classify.FormFactorHeadphones)
	prevMedia := mediahelper.ApplyEvent(sid, false, mediahelper.Event{
		Type:        "media",
		TSMs:        baseWall,
		Playing:     true,
		SourceApp:   "SpotifyAB.SpotifyMusic_zpdnekdrzrea0!Spotify",
		Title:       "Track",
		Artist:      "Artist",
		AudioOutput: audioOut,
	}, eng, baseWall, "")

	// 3. Windows ICS hotspot and USB tethering adapters.
	icsSnap := netwatch.Evaluate(true, []netwatch.AdapterInfo{{
		Description: "Microsoft Wi-Fi Direct Virtual Adapter #2",
		IPv4Addrs:   []string{"192.168.137.1"},
		Up:          true,
	}})
	eng.SetHotspot(sid, icsSnap.HotspotActive, icsSnap.HotspotSource, baseWall)

	clk.wallMs += 5_000
	clk.bootMs += 5_000
	tetherSnap := netwatch.Evaluate(false, []netwatch.AdapterInfo{{
		Description: "Remote NDIS based Internet Sharing Device",
		IPv4Addrs:   []string{"192.168.42.10"},
		Up:          true,
	}})
	eng.SetHotspot(sid, tetherSnap.HotspotActive, tetherSnap.HotspotSource, clk.wallMs)

	clk.wallMs += 5_000
	clk.bootMs += 5_000
	mediahelper.ApplyEvent(sid, false, mediahelper.Event{Type: "media", TSMs: clk.wallMs, Playing: false}, eng, clk.wallMs, prevMedia)

	// 4. Flush every desktop lifecycle heartbeat source.
	health := HealthStatus{
		SessionMonitorOK:  true,
		MediaHelperOK:     true,
		WindowTrackerOK:   true,
		ServiceWatchdogOK: true,
	}
	sources := []string{"boot", "user_login", "periodic", "lock", "unlock", "sleep", "wake", "update", "user_logout", "shutdown"}
	for _, src := range sources {
		clk.wallMs += 2_000
		clk.bootMs += 2_000
		if err := coord.FlushAndRecord(ctx, user, src, health, nil); err != nil {
			t.Fatalf("FlushAndRecord(%q): %v", src, err)
		}
	}

	tr.pingResp.ServerTimeMs = clk.wallMs
	if err := coord.SyncUser(ctx, user); err != nil {
		t.Fatalf("SyncUser: %v", err)
	}
	if tr.uploadCnt != 1 {
		t.Fatalf("expected 1 uploaded batch, got %d", tr.uploadCnt)
	}

	batch := tr.lastBatch
	if err := batch.Validate(); err != nil {
		t.Fatalf("uploaded Windows batch failed wire.Validate: %v\nbatch=%+v", err, batch)
	}
	if len(batch.AppSessions) == 0 || len(batch.PipSessions) == 0 || len(batch.MediaSessions) == 0 || len(batch.HotspotSessions) == 0 {
		t.Fatalf("expected all session categories populated, got app=%d pip=%d media=%d hotspot=%d",
			len(batch.AppSessions), len(batch.PipSessions), len(batch.MediaSessions), len(batch.HotspotSessions))
	}
	if len(batch.Heartbeats) != len(sources) {
		t.Fatalf("Heartbeats len = %d, want %d", len(batch.Heartbeats), len(sources))
	}
}

// TestDesktopSourceLiteralsMatchServerContract parses all non-test Go files under
// desktop/internal (including Windows-only build-tagged files) and verifies that every
// string-literal source passed to FlushAndRecord, HandleLifecycleTransition, SetPip,
// and SetHotspot is accepted by the server ingest schema.
func TestDesktopSourceLiteralsMatchServerContract(t *testing.T) {
	internalRoot := filepath.Join("..")
	fset := token.NewFileSet()
	checked := 0

	err := filepath.WalkDir(internalRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			var argIdx int
			var validator func(string) bool
			var kind string
			switch sel.Sel.Name {
			case "FlushAndRecord", "HandleLifecycleTransition":
				argIdx = 2
				validator = wire.ValidHeartbeatSource
				kind = "heartbeat"
			case "SetPip":
				argIdx = 5
				validator = func(s string) bool { return s == "" || wire.ValidPipSource(s) }
				kind = "pip"
			case "SetHotspot":
				argIdx = 2
				validator = func(s string) bool { return s == "" || wire.ValidHotspotSource(s) }
				kind = "hotspot"
			default:
				return true
			}
			if argIdx >= len(call.Args) {
				return true
			}
			lit, ok := call.Args[argIdx].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, unquoteErr := strconv.Unquote(lit.Value)
			if unquoteErr != nil {
				t.Errorf("%s: failed to unquote %s literal %s: %v", fset.Position(lit.Pos()), kind, lit.Value, unquoteErr)
				return true
			}
			checked++
			if !validator(val) {
				t.Errorf("%s: invalid %s source literal %q in %s()", fset.Position(lit.Pos()), kind, val, sel.Sel.Name)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir(%s): %v", internalRoot, err)
	}
	if checked == 0 {
		t.Fatalf("expected to check at least one desktop source literal, checked 0")
	}
}
