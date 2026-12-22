//go:build windows

package service

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"phone_mon/desktop/internal/tracker"
	"phone_mon/desktop/internal/win/mediahelper"
	"phone_mon/desktop/internal/win/sysclock"
	"phone_mon/desktop/internal/win/uihelper"
)

var (
	wtsapi32                  = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSEnumerateSessionsW = wtsapi32.NewProc("WTSEnumerateSessionsW")
	procWTSFreeMemory         = wtsapi32.NewProc("WTSFreeMemory")
)

const (
	wtsCurrentServerHandle = 0
	wtsActiveState         = 0 // WTSActive
	helperStaleMs          = 30 * 1000
)

type wtsSessionInfoW struct {
	SessionID      uint32
	WinStationName *uint16
	State          uint32
}

// enumerateActiveSessions returns all currently active WTS session IDs (excluding Session 0).
func enumerateActiveSessions() []uint32 {
	var pSessionInfo uintptr
	var count uint32
	r1, _, _ := procWTSEnumerateSessionsW.Call(
		wtsCurrentServerHandle,
		0,
		1,
		uintptr(unsafe.Pointer(&pSessionInfo)),
		uintptr(unsafe.Pointer(&count)),
	)
	if r1 == 0 || pSessionInfo == 0 || count == 0 {
		return nil
	}
	defer func() {
		_, _, _ = procWTSFreeMemory.Call(pSessionInfo)
	}()

	entries := unsafe.Slice((*wtsSessionInfoW)(unsafe.Pointer(pSessionInfo)), count)
	var out []uint32
	for _, entry := range entries {
		if entry.SessionID == 0 {
			continue
		}
		if entry.State == wtsActiveState {
			out = append(out, entry.SessionID)
		}
	}
	return out
}

type managedHelper struct {
	cancel    context.CancelFunc
	accountID string
	deviceID  string
}

type sessionSupervisor struct {
	eng *tracker.Engine
	clk sysclock.Clock

	mu               sync.Mutex
	helpers          map[uint32]*managedHelper
	lastEventMs      map[string]int64    // accountID -> last ui-helper event timestamp
	lastMediaEventMs map[string]int64    // accountID -> last media-helper event timestamp
	activeMediaPkg   map[string]string   // accountID -> currently playing media package
	lockedSessions   map[string]bool     // accountID -> whether session is locked
	alerts           map[string][]string // deviceID -> pending integrity/bypass alerts
}

func newSessionSupervisor(eng *tracker.Engine, clk sysclock.Clock) *sessionSupervisor {
	return &sessionSupervisor{
		eng:              eng,
		clk:              clk,
		helpers:          make(map[uint32]*managedHelper),
		lastEventMs:      make(map[string]int64),
		lastMediaEventMs: make(map[string]int64),
		activeMediaPkg:   make(map[string]string),
		lockedSessions:   make(map[string]bool),
		alerts:           make(map[string][]string),
	}
}

func (s *sessionSupervisor) StartSession(parent context.Context, sessionID uint32, accountID, deviceID string) {
	if sessionID == 0 || accountID == "" {
		return
	}
	s.mu.Lock()
	if existing, ok := s.helpers[sessionID]; ok {
		if existing.accountID == accountID {
			s.mu.Unlock()
			return
		}
		existing.cancel()
		delete(s.helpers, sessionID)
	}
	ctx, cancel := context.WithCancel(parent)
	s.helpers[sessionID] = &managedHelper{
		cancel:    cancel,
		accountID: accountID,
		deviceID:  deviceID,
	}
	s.mu.Unlock()

	go s.superviseLoop(ctx, sessionID, accountID, deviceID)
	go s.superviseMediaLoop(ctx, sessionID, accountID, deviceID)
}

func (s *sessionSupervisor) StopSession(sessionID uint32) {
	s.mu.Lock()
	h, ok := s.helpers[sessionID]
	if ok {
		delete(s.helpers, sessionID)
		delete(s.lastEventMs, h.accountID)
		delete(s.lastMediaEventMs, h.accountID)
		delete(s.activeMediaPkg, h.accountID)
		delete(s.lockedSessions, h.accountID)
	}
	s.mu.Unlock()
	if ok {
		h.cancel()
	}
}

func (s *sessionSupervisor) StopAll() {
	s.mu.Lock()
	all := make([]*managedHelper, 0, len(s.helpers))
	for id, h := range s.helpers {
		all = append(all, h)
		delete(s.helpers, id)
	}
	s.mu.Unlock()
	for _, h := range all {
		h.cancel()
	}
}

func (s *sessionSupervisor) IsWindowTrackerHealthy(accountID string, nowMs int64) bool {
	s.mu.Lock()
	ts := s.lastEventMs[accountID]
	s.mu.Unlock()
	return ts > 0 && nowMs-ts <= helperStaleMs
}

func (s *sessionSupervisor) IsMediaHelperHealthy(accountID string, nowMs int64) bool {
	s.mu.Lock()
	ts := s.lastMediaEventMs[accountID]
	s.mu.Unlock()
	return ts > 0 && nowMs-ts <= helperStaleMs
}

func (s *sessionSupervisor) SetSessionLocked(accountID string, locked bool) {
	s.mu.Lock()
	s.lockedSessions[accountID] = locked
	s.mu.Unlock()
}

func (s *sessionSupervisor) RecordAlert(deviceID, alert string) {
	s.recordAlert(deviceID, alert)
}

func (s *sessionSupervisor) DrainAlerts(deviceID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.alerts[deviceID]
	delete(s.alerts, deviceID)
	return out
}

func (s *sessionSupervisor) recordAlert(deviceID, alert string) {
	if alert == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.alerts[deviceID] {
		if existing == alert {
			return
		}
	}
	s.alerts[deviceID] = append(s.alerts[deviceID], alert)
}

func (s *sessionSupervisor) superviseLoop(ctx context.Context, sessionID uint32, accountID, deviceID string) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := s.runOnce(ctx, sessionID, accountID, deviceID); err != nil && ctx.Err() == nil {
			log.Printf("PhoneMonService ui-helper session %d (%s) exited: %v", sessionID, deviceID, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *sessionSupervisor) runOnce(ctx context.Context, sessionID uint32, accountID, deviceID string) error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}

	var sysToken windows.Token
	if err := windows.OpenProcessToken(
		windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_QUERY,
		&sysToken,
	); err != nil {
		return fmt.Errorf("open service token: %w", err)
	}
	defer func() {
		_ = sysToken.Close()
	}()

	var sessToken windows.Token
	if err := windows.DuplicateTokenEx(
		sysToken,
		windows.MAXIMUM_ALLOWED,
		nil,
		windows.SecurityIdentification,
		windows.TokenPrimary,
		&sessToken,
	); err != nil {
		return fmt.Errorf("duplicate service token: %w", err)
	}
	defer func() {
		_ = sessToken.Close()
	}()

	if err := windows.SetTokenInformation(
		sessToken,
		windows.TokenSessionId,
		(*byte)(unsafe.Pointer(&sessionID)),
		uint32(unsafe.Sizeof(sessionID)),
	); err != nil {
		return fmt.Errorf("set token session %d: %w", sessionID, err)
	}

	sa := windows.SecurityAttributes{
		Length:        uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		InheritHandle: 1,
	}
	var readPipe, writePipe windows.Handle
	if err := windows.CreatePipe(&readPipe, &writePipe, &sa, 0); err != nil {
		return fmt.Errorf("create stdout pipe: %w", err)
	}
	// Do not inherit the read end into the child process.
	if err := windows.SetHandleInformation(readPipe, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		_ = windows.CloseHandle(readPipe)
		_ = windows.CloseHandle(writePipe)
		return fmt.Errorf("clear inherit on read pipe: %w", err)
	}

	exePtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		_ = windows.CloseHandle(readPipe)
		_ = windows.CloseHandle(writePipe)
		return err
	}
	cmdLinePtr, err := windows.UTF16PtrFromString(fmt.Sprintf(`"%s" ui-helper`, exePath))
	if err != nil {
		_ = windows.CloseHandle(readPipe)
		_ = windows.CloseHandle(writePipe)
		return err
	}
	desktopPtr, err := windows.UTF16PtrFromString(`winsta0\default`)
	if err != nil {
		_ = windows.CloseHandle(readPipe)
		_ = windows.CloseHandle(writePipe)
		return err
	}

	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = desktopPtr
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdOutput = writePipe
	si.StdErr = writePipe

	var pi windows.ProcessInformation
	err = windows.CreateProcessAsUser(
		sessToken,
		exePtr,
		cmdLinePtr,
		nil,
		nil,
		true,
		windows.CREATE_NO_WINDOW,
		nil,
		nil,
		&si,
		&pi,
	)
	// Close the parent's copy of writePipe so EOF arrives when the child exits.
	_ = windows.CloseHandle(writePipe)
	if err != nil {
		_ = windows.CloseHandle(readPipe)
		return fmt.Errorf("CreateProcessAsUser session %d: %w", sessionID, err)
	}
	_ = windows.CloseHandle(pi.Thread)
	defer func() {
		_ = windows.CloseHandle(pi.Process)
	}()

	doneCh := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = windows.TerminateProcess(pi.Process, 0)
		case <-doneCh:
		}
	}()

	pipeFile := os.NewFile(uintptr(readPipe), "ui-helper-stdout")
	defer func() {
		close(doneCh)
		_ = pipeFile.Close()
	}()

	scanner := bufio.NewScanner(pipeFile)
	scanner.Buffer(make([]byte, 0, 16*1024), 64*1024)
	for scanner.Scan() {
		var ev uihelper.Event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			continue
		}
		nowMs := s.clk.WallNowMs()
		s.mu.Lock()
		s.lastEventMs[accountID] = nowMs
		s.mu.Unlock()
		if alert := uihelper.ApplyEvent(accountID, ev, s.eng, nowMs); alert != "" {
			s.recordAlert(deviceID, alert)
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("read ui-helper output: %w", err)
	}
	_, _ = windows.WaitForSingleObject(pi.Process, 2000)
	return nil
}

func (s *sessionSupervisor) superviseMediaLoop(ctx context.Context, sessionID uint32, accountID, deviceID string) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := s.runMediaOnce(ctx, sessionID, accountID, deviceID); err != nil && ctx.Err() == nil {
			log.Printf("PhoneMonService media-helper session %d (%s) exited: %v", sessionID, deviceID, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func (s *sessionSupervisor) runMediaOnce(ctx context.Context, sessionID uint32, accountID, deviceID string) error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}

	var userToken windows.Token
	if err := windows.WTSQueryUserToken(sessionID, &userToken); err != nil {
		return fmt.Errorf("WTSQueryUserToken session %d: %w", sessionID, err)
	}
	defer func() {
		_ = userToken.Close()
	}()

	var primaryToken windows.Token
	if err := windows.DuplicateTokenEx(
		userToken,
		windows.MAXIMUM_ALLOWED,
		nil,
		windows.SecurityIdentification,
		windows.TokenPrimary,
		&primaryToken,
	); err != nil {
		return fmt.Errorf("duplicate user token: %w", err)
	}
	defer func() {
		_ = primaryToken.Close()
	}()

	sa := windows.SecurityAttributes{
		Length:        uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		InheritHandle: 1,
	}
	var readPipe, writePipe windows.Handle
	if err := windows.CreatePipe(&readPipe, &writePipe, &sa, 0); err != nil {
		return fmt.Errorf("create media stdout pipe: %w", err)
	}
	if err := windows.SetHandleInformation(readPipe, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		_ = windows.CloseHandle(readPipe)
		_ = windows.CloseHandle(writePipe)
		return fmt.Errorf("clear inherit on media read pipe: %w", err)
	}

	exePtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		_ = windows.CloseHandle(readPipe)
		_ = windows.CloseHandle(writePipe)
		return err
	}
	cmdLinePtr, err := windows.UTF16PtrFromString(fmt.Sprintf(`"%s" media-helper`, exePath))
	if err != nil {
		_ = windows.CloseHandle(readPipe)
		_ = windows.CloseHandle(writePipe)
		return err
	}
	desktopPtr, err := windows.UTF16PtrFromString(`winsta0\default`)
	if err != nil {
		_ = windows.CloseHandle(readPipe)
		_ = windows.CloseHandle(writePipe)
		return err
	}

	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = desktopPtr
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdOutput = writePipe
	si.StdErr = writePipe

	var pi windows.ProcessInformation
	err = windows.CreateProcessAsUser(
		primaryToken,
		exePtr,
		cmdLinePtr,
		nil,
		nil,
		true,
		windows.CREATE_NO_WINDOW,
		nil,
		nil,
		&si,
		&pi,
	)
	_ = windows.CloseHandle(writePipe)
	if err != nil {
		_ = windows.CloseHandle(readPipe)
		return fmt.Errorf("CreateProcessAsUser media session %d: %w", sessionID, err)
	}
	_ = windows.CloseHandle(pi.Thread)
	defer func() {
		_ = windows.CloseHandle(pi.Process)
	}()

	doneCh := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = windows.TerminateProcess(pi.Process, 0)
		case <-doneCh:
		}
	}()

	pipeFile := os.NewFile(uintptr(readPipe), "media-helper-stdout")
	defer func() {
		close(doneCh)
		_ = pipeFile.Close()
	}()

	scanner := bufio.NewScanner(pipeFile)
	scanner.Buffer(make([]byte, 0, 16*1024), 64*1024)
	for scanner.Scan() {
		var ev mediahelper.Event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			continue
		}
		nowMs := s.clk.WallNowMs()
		s.mu.Lock()
		s.lastMediaEventMs[accountID] = nowMs
		locked := s.lockedSessions[accountID]
		prevPkg := s.activeMediaPkg[accountID]
		s.mu.Unlock()

		nextPkg := mediahelper.ApplyEvent(accountID, locked, ev, s.eng, nowMs, prevPkg)
		s.mu.Lock()
		s.activeMediaPkg[accountID] = nextPkg
		s.mu.Unlock()
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("read media-helper output: %w", err)
	}
	_, _ = windows.WaitForSingleObject(pi.Process, 2000)
	return nil
}
