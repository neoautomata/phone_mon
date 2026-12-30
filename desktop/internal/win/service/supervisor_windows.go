//go:build windows

package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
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
	wtsapi32                        = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSEnumerateSessionsW       = wtsapi32.NewProc("WTSEnumerateSessionsW")
	procWTSQuerySessionInformationW = wtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSFreeMemory               = wtsapi32.NewProc("WTSFreeMemory")

	userenv                     = windows.NewLazySystemDLL("userenv.dll")
	procCreateEnvironmentBlock  = userenv.NewProc("CreateEnvironmentBlock")
	procDestroyEnvironmentBlock = userenv.NewProc("DestroyEnvironmentBlock")
)

func createUserEnvironmentBlock(token windows.Token) (*uint16, func(), error) {
	var env *uint16
	r1, _, err := procCreateEnvironmentBlock.Call(
		uintptr(unsafe.Pointer(&env)),
		uintptr(token),
		0, // Do not inherit SYSTEM environment variables.
	)
	if r1 == 0 {
		return nil, nil, fmt.Errorf("CreateEnvironmentBlock: %w", err)
	}
	cleanup := func() {
		if env != nil {
			// Ignore cleanup error when destroying the temporary environment block.
			_, _, _ = procDestroyEnvironmentBlock.Call(uintptr(unsafe.Pointer(env)))
		}
	}
	return env, cleanup, nil
}

const (
	wtsCurrentServerHandle = 0
	wtsActiveState         = 0 // WTSActive
	wtsDisconnectedState   = 4 // WTSDisconnected
	wtsSessionInfoEx       = 25
	helperStaleMs          = 30 * 1000
)

type wtsSessionInfoW struct {
	SessionID      uint32
	WinStationName *uint16
	State          uint32
}

func querySessionLockState(sessionID uint32) sessionLockState {
	var info *byte
	var bytesReturned uint32
	// Win32 WTSQuerySessionInformationW returns 0 on failure.
	r1, _, _ := procWTSQuerySessionInformationW.Call(
		wtsCurrentServerHandle,
		uintptr(sessionID),
		wtsSessionInfoEx,
		uintptr(unsafe.Pointer(&info)),
		uintptr(unsafe.Pointer(&bytesReturned)),
	)
	if r1 == 0 || info == nil {
		return lockStateUnknown
	}
	defer func() {
		// WTSFreeMemory has no error return value.
		_, _, _ = procWTSFreeMemory.Call(uintptr(unsafe.Pointer(info)))
	}()
	return parseWTSInfoExLockState(unsafe.Slice(info, bytesReturned))
}

// enumerateLiveSessions returns active and disconnected non-zero WTS sessions with their
// live user SIDs and lock states. It reports whether the WTS query succeeded.
func enumerateLiveSessions() ([]liveSession, bool) {
	var pSessionInfo *wtsSessionInfoW
	var count uint32
	// Win32 WTSEnumerateSessionsW returns 0 on failure. The caller checks the bool result.
	r1, _, _ := procWTSEnumerateSessionsW.Call(
		wtsCurrentServerHandle,
		0,
		1,
		uintptr(unsafe.Pointer(&pSessionInfo)),
		uintptr(unsafe.Pointer(&count)),
	)
	if r1 == 0 {
		return nil, false
	}
	if pSessionInfo == nil || count == 0 {
		return nil, true
	}
	defer func() {
		// WTSFreeMemory has no error return value.
		_, _, _ = procWTSFreeMemory.Call(uintptr(unsafe.Pointer(pSessionInfo)))
	}()

	entries := unsafe.Slice(pSessionInfo, count)
	var out []liveSession
	for _, entry := range entries {
		if entry.SessionID == 0 {
			continue
		}
		if entry.State != wtsActiveState && entry.State != wtsDisconnectedState {
			continue
		}
		sid, sidErr := sessionUserSID(entry.SessionID)
		if sidErr != nil {
			continue
		}
		out = append(out, liveSession{
			SessionID: entry.SessionID,
			SID:       sid,
			Active:    entry.State == wtsActiveState,
			LockState: querySessionLockState(entry.SessionID),
		})
	}
	return out, true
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
	lastEventMs      map[string]int64    // accountID -> last ui-helper monotonic boot timestamp
	lastMediaEventMs map[string]int64    // accountID -> last media-helper monotonic boot timestamp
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
	h := &managedHelper{
		cancel:    cancel,
		accountID: accountID,
		deviceID:  deviceID,
	}
	s.helpers[sessionID] = h
	s.mu.Unlock()

	go s.superviseLoop(ctx, sessionID, h)
	go s.superviseMediaLoop(ctx, sessionID, h)
	go s.superviseTrayLoop(ctx, sessionID, h)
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

func (s *sessionSupervisor) IsSessionLocked(accountID string) bool {
	s.mu.Lock()
	locked := s.lockedSessions[accountID]
	s.mu.Unlock()
	return locked
}

func createKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create job object: %w", err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		// Ignore handle close error after job configuration fails.
		_ = windows.CloseHandle(job)
		return 0, fmt.Errorf("configure job object: %w", err)
	}
	return job, nil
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
	s.recordAlertLocked(deviceID, alert)
}

func (s *sessionSupervisor) recordAlertLocked(deviceID, alert string) {
	if alert == "" {
		return
	}
	for _, existing := range s.alerts[deviceID] {
		if existing == alert {
			return
		}
	}
	s.alerts[deviceID] = append(s.alerts[deviceID], alert)
}

func (s *sessionSupervisor) superviseLoop(ctx context.Context, sessionID uint32, helper *managedHelper) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := s.runOnce(ctx, sessionID, helper); err != nil && ctx.Err() == nil {
			var mismatch *sessionSIDMismatchError
			if errors.As(err, &mismatch) {
				log.Printf("PhoneMonService stopping ui-helper session %d (%s): %v", sessionID, helper.deviceID, err)
				s.StopSession(sessionID)
				return
			}
			log.Printf("PhoneMonService ui-helper session %d (%s) exited: %v", sessionID, helper.deviceID, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (s *sessionSupervisor) runOnce(ctx context.Context, sessionID uint32, helper *managedHelper) error {
	accountID := helper.accountID
	deviceID := helper.deviceID
	liveSID, err := sessionUserSID(sessionID)
	if err != nil {
		return fmt.Errorf("query user SID for session %d: %w", sessionID, err)
	}
	if err := verifySessionSID(sessionID, accountID, liveSID); err != nil {
		return err
	}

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
		// Ignore service token close error after process startup.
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
		// Ignore session token close error after process startup.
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
		// Ignore read pipe close error during setup rollback.
		_ = windows.CloseHandle(readPipe)
		// Ignore write pipe close error during setup rollback.
		_ = windows.CloseHandle(writePipe)
		return fmt.Errorf("clear inherit on read pipe: %w", err)
	}

	exePtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		// Ignore read pipe close error during setup rollback.
		_ = windows.CloseHandle(readPipe)
		// Ignore write pipe close error during setup rollback.
		_ = windows.CloseHandle(writePipe)
		return err
	}
	cmdLinePtr, err := windows.UTF16PtrFromString(fmt.Sprintf(`"%s" ui-helper`, exePath))
	if err != nil {
		// Ignore read pipe close error during setup rollback.
		_ = windows.CloseHandle(readPipe)
		// Ignore write pipe close error during setup rollback.
		_ = windows.CloseHandle(writePipe)
		return err
	}
	desktopPtr, err := windows.UTF16PtrFromString(`winsta0\default`)
	if err != nil {
		// Ignore read pipe close error during setup rollback.
		_ = windows.CloseHandle(readPipe)
		// Ignore write pipe close error during setup rollback.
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
		windows.CREATE_NO_WINDOW|windows.CREATE_SUSPENDED,
		nil,
		nil,
		&si,
		&pi,
	)
	// Close the parent copy of writePipe so EOF arrives when the child exits.
	_ = windows.CloseHandle(writePipe)
	if err != nil {
		// Ignore read pipe close error after process creation fails.
		_ = windows.CloseHandle(readPipe)
		return fmt.Errorf("CreateProcessAsUser session %d: %w", sessionID, err)
	}

	job, jobErr := createKillOnCloseJob()
	if jobErr != nil {
		log.Printf("PhoneMonService ui-helper session %d (%s) job setup failed: %v", sessionID, deviceID, jobErr)
	} else if assignErr := windows.AssignProcessToJobObject(job, pi.Process); assignErr != nil {
		log.Printf("PhoneMonService ui-helper session %d (%s) job assign failed: %v", sessionID, deviceID, assignErr)
		// Ignore close error on unused job handle.
		_ = windows.CloseHandle(job)
		job = 0
	}

	if _, resumeErr := windows.ResumeThread(pi.Thread); resumeErr != nil {
		// Ignore thread handle close error after resume fails.
		_ = windows.CloseHandle(pi.Thread)
		if job != 0 {
			// Ignore job termination error during startup rollback.
			_ = windows.TerminateJobObject(job, 1)
			// Ignore job handle close error during startup rollback.
			_ = windows.CloseHandle(job)
		}
		// Ignore process termination error during startup rollback.
		_ = windows.TerminateProcess(pi.Process, 1)
		// Ignore process handle close error during startup rollback.
		_ = windows.CloseHandle(pi.Process)
		// Ignore read pipe close error during startup rollback.
		_ = windows.CloseHandle(readPipe)
		return fmt.Errorf("resume ui-helper thread session %d: %w", sessionID, resumeErr)
	}
	// Close the initial thread handle because the service only tracks the process handle.
	_ = windows.CloseHandle(pi.Thread)

	doneCh := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			if job != 0 {
				// Ignore termination error if the helper job already exited.
				_ = windows.TerminateJobObject(job, 0)
			}
			// Ignore termination error if the helper process already exited.
			_ = windows.TerminateProcess(pi.Process, 0)
		case <-doneCh:
		}
	}()

	pipeFile := os.NewFile(uintptr(readPipe), "ui-helper-stdout")
	defer func() {
		close(doneCh)
		<-cancelDone
		// Ignore pipe close error during helper teardown.
		_ = pipeFile.Close()
		if job != 0 {
			// Closing the job handle terminates any remaining child processes.
			_ = windows.CloseHandle(job)
		}
		// Ignore process handle close error during helper teardown.
		_ = windows.CloseHandle(pi.Process)
	}()

	var lastNonJSONLog time.Time
	var suppressedNonJSON int
	var lastNonJSONLine string

	scanner := bufio.NewScanner(pipeFile)
	scanner.Buffer(make([]byte, 0, 16*1024), 64*1024)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		var ev uihelper.Event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			line := strings.TrimSpace(scanner.Text())
			if line != "" {
				now := time.Now()
				if lastNonJSONLog.IsZero() || now.Sub(lastNonJSONLog) >= 10*time.Second {
					log.Printf("PhoneMonService ui-helper session %d (%s) output: %s", sessionID, deviceID, line)
					lastNonJSONLog = now
					suppressedNonJSON = 0
					lastNonJSONLine = ""
				} else {
					suppressedNonJSON++
					lastNonJSONLine = line
				}
			}
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		nowMs := s.clk.WallNowMs()
		s.mu.Lock()
		if ctx.Err() != nil || s.helpers[sessionID] != helper {
			s.mu.Unlock()
			return nil
		}
		s.lastEventMs[accountID] = s.clk.BootNowMs()
		locked := s.lockedSessions[accountID]
		if !locked {
			if alert := uihelper.ApplyEvent(accountID, ev, s.eng, nowMs); alert != "" {
				s.recordAlertLocked(deviceID, alert)
			}
		}
		s.mu.Unlock()
	}
	if suppressedNonJSON > 0 {
		log.Printf("PhoneMonService ui-helper session %d (%s) output (%d suppressed, last): %s",
			sessionID, deviceID, suppressedNonJSON, lastNonJSONLine)
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("read ui-helper output: %w", err)
	}
	waitRes, waitErr := windows.WaitForSingleObject(pi.Process, 2000)
	if waitErr != nil || waitRes == uint32(windows.WAIT_TIMEOUT) {
		if job != 0 {
			// Terminate the helper job tree after wait timeout.
			_ = windows.TerminateJobObject(job, 1)
		}
		// Terminate the helper process after wait timeout.
		_ = windows.TerminateProcess(pi.Process, 1)
	}
	return nil
}

func (s *sessionSupervisor) superviseMediaLoop(ctx context.Context, sessionID uint32, helper *managedHelper) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := s.runMediaOnce(ctx, sessionID, helper); err != nil && ctx.Err() == nil {
			var mismatch *sessionSIDMismatchError
			if errors.As(err, &mismatch) {
				log.Printf("PhoneMonService stopping media-helper session %d (%s): %v", sessionID, helper.deviceID, err)
				s.StopSession(sessionID)
				return
			}
			log.Printf("PhoneMonService media-helper session %d (%s) exited: %v", sessionID, helper.deviceID, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func (s *sessionSupervisor) runMediaOnce(ctx context.Context, sessionID uint32, helper *managedHelper) error {
	accountID := helper.accountID
	deviceID := helper.deviceID
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}

	var userToken windows.Token
	if err := windows.WTSQueryUserToken(sessionID, &userToken); err != nil {
		return fmt.Errorf("WTSQueryUserToken session %d: %w", sessionID, err)
	}
	defer func() {
		// Ignore user token close error after process startup.
		_ = userToken.Close()
	}()

	tu, err := userToken.GetTokenUser()
	if err != nil {
		return fmt.Errorf("read user token SID for session %d: %w", sessionID, err)
	}
	if err := verifySessionSID(sessionID, accountID, tu.User.Sid.String()); err != nil {
		return err
	}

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
		// Ignore primary token close error after process startup.
		_ = primaryToken.Close()
	}()

	env, destroyEnv, err := createUserEnvironmentBlock(primaryToken)
	if err != nil {
		return fmt.Errorf("create media environment session %d: %w", sessionID, err)
	}
	defer destroyEnv()

	sa := windows.SecurityAttributes{
		Length:        uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		InheritHandle: 1,
	}
	var readPipe, writePipe windows.Handle
	if err := windows.CreatePipe(&readPipe, &writePipe, &sa, 0); err != nil {
		return fmt.Errorf("create media stdout pipe: %w", err)
	}
	if err := windows.SetHandleInformation(readPipe, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		// Ignore read pipe close error during setup rollback.
		_ = windows.CloseHandle(readPipe)
		// Ignore write pipe close error during setup rollback.
		_ = windows.CloseHandle(writePipe)
		return fmt.Errorf("clear inherit on media read pipe: %w", err)
	}

	exePtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		// Ignore read pipe close error during setup rollback.
		_ = windows.CloseHandle(readPipe)
		// Ignore write pipe close error during setup rollback.
		_ = windows.CloseHandle(writePipe)
		return err
	}
	cmdLinePtr, err := windows.UTF16PtrFromString(fmt.Sprintf(`"%s" media-helper`, exePath))
	if err != nil {
		// Ignore read pipe close error during setup rollback.
		_ = windows.CloseHandle(readPipe)
		// Ignore write pipe close error during setup rollback.
		_ = windows.CloseHandle(writePipe)
		return err
	}
	desktopPtr, err := windows.UTF16PtrFromString(`winsta0\default`)
	if err != nil {
		// Ignore read pipe close error during setup rollback.
		_ = windows.CloseHandle(readPipe)
		// Ignore write pipe close error during setup rollback.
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
		windows.CREATE_NO_WINDOW|windows.CREATE_SUSPENDED|windows.CREATE_UNICODE_ENVIRONMENT,
		env,
		nil,
		&si,
		&pi,
	)
	// Close the parent copy of writePipe so EOF arrives when the child exits.
	_ = windows.CloseHandle(writePipe)
	if err != nil {
		// Ignore read pipe close error after process creation fails.
		_ = windows.CloseHandle(readPipe)
		return fmt.Errorf("CreateProcessAsUser media session %d: %w", sessionID, err)
	}

	job, jobErr := createKillOnCloseJob()
	if jobErr != nil {
		log.Printf("PhoneMonService media-helper session %d (%s) job setup failed: %v", sessionID, deviceID, jobErr)
	} else if assignErr := windows.AssignProcessToJobObject(job, pi.Process); assignErr != nil {
		log.Printf("PhoneMonService media-helper session %d (%s) job assign failed: %v", sessionID, deviceID, assignErr)
		// Ignore close error on unused job handle.
		_ = windows.CloseHandle(job)
		job = 0
	}

	if _, resumeErr := windows.ResumeThread(pi.Thread); resumeErr != nil {
		// Ignore thread handle close error after resume fails.
		_ = windows.CloseHandle(pi.Thread)
		if job != 0 {
			// Ignore job termination error during startup rollback.
			_ = windows.TerminateJobObject(job, 1)
			// Ignore job handle close error during startup rollback.
			_ = windows.CloseHandle(job)
		}
		// Ignore process termination error during startup rollback.
		_ = windows.TerminateProcess(pi.Process, 1)
		// Ignore process handle close error during startup rollback.
		_ = windows.CloseHandle(pi.Process)
		// Ignore read pipe close error during startup rollback.
		_ = windows.CloseHandle(readPipe)
		return fmt.Errorf("resume media-helper thread session %d: %w", sessionID, resumeErr)
	}
	// Close the initial thread handle because the service only tracks the process handle.
	_ = windows.CloseHandle(pi.Thread)

	doneCh := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			if job != 0 {
				// Ignore termination error if the helper job already exited.
				_ = windows.TerminateJobObject(job, 0)
			}
			// Ignore termination error if the helper process already exited.
			_ = windows.TerminateProcess(pi.Process, 0)
		case <-doneCh:
		}
	}()

	pipeFile := os.NewFile(uintptr(readPipe), "media-helper-stdout")
	defer func() {
		close(doneCh)
		<-cancelDone
		// Ignore pipe close error during helper teardown.
		_ = pipeFile.Close()
		if job != 0 {
			// Closing the job handle terminates any remaining child processes such as powershell.exe.
			_ = windows.CloseHandle(job)
		}
		// Ignore process handle close error during helper teardown.
		_ = windows.CloseHandle(pi.Process)
	}()

	var lastNonJSONLog time.Time
	var suppressedNonJSON int
	var lastNonJSONLine string

	scanner := bufio.NewScanner(pipeFile)
	scanner.Buffer(make([]byte, 0, 16*1024), 64*1024)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		var ev mediahelper.Event
		if err := json.Unmarshal(scanner.Bytes(), &ev); err != nil {
			line := strings.TrimSpace(scanner.Text())
			if line != "" {
				now := time.Now()
				if lastNonJSONLog.IsZero() || now.Sub(lastNonJSONLog) >= 10*time.Second {
					log.Printf("PhoneMonService media-helper session %d (%s) output: %s", sessionID, deviceID, line)
					lastNonJSONLog = now
					suppressedNonJSON = 0
					lastNonJSONLine = ""
				} else {
					suppressedNonJSON++
					lastNonJSONLine = line
				}
			}
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		nowMs := s.clk.WallNowMs()
		s.mu.Lock()
		if ctx.Err() != nil || s.helpers[sessionID] != helper {
			s.mu.Unlock()
			return nil
		}
		s.lastMediaEventMs[accountID] = s.clk.BootNowMs()
		locked := s.lockedSessions[accountID]
		prevPkg := s.activeMediaPkg[accountID]
		nextPkg := mediahelper.ApplyEvent(accountID, locked, ev, s.eng, nowMs, prevPkg)
		s.activeMediaPkg[accountID] = nextPkg
		s.mu.Unlock()
	}
	if suppressedNonJSON > 0 {
		log.Printf("PhoneMonService media-helper session %d (%s) output (%d suppressed, last): %s",
			sessionID, deviceID, suppressedNonJSON, lastNonJSONLine)
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("read media-helper output: %w", err)
	}
	waitRes, waitErr := windows.WaitForSingleObject(pi.Process, 2000)
	if waitErr != nil || waitRes == uint32(windows.WAIT_TIMEOUT) {
		if job != 0 {
			// Terminate the helper job tree after wait timeout.
			_ = windows.TerminateJobObject(job, 1)
		}
		// Terminate the helper process after wait timeout.
		_ = windows.TerminateProcess(pi.Process, 1)
	}
	return nil
}

func (s *sessionSupervisor) superviseTrayLoop(ctx context.Context, sessionID uint32, helper *managedHelper) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := s.runTrayOnce(ctx, sessionID, helper.accountID, helper.deviceID); err != nil && ctx.Err() == nil {
			var mismatch *sessionSIDMismatchError
			if errors.As(err, &mismatch) {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func (s *sessionSupervisor) runTrayOnce(ctx context.Context, sessionID uint32, accountID, _ string) error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}

	var userToken windows.Token
	if err := windows.WTSQueryUserToken(sessionID, &userToken); err != nil {
		return fmt.Errorf("WTSQueryUserToken session %d: %w", sessionID, err)
	}
	defer func() {
		// Ignore user token close error after tray startup.
		_ = userToken.Close()
	}()

	tu, err := userToken.GetTokenUser()
	if err != nil {
		return fmt.Errorf("read user token SID for session %d: %w", sessionID, err)
	}
	if err := verifySessionSID(sessionID, accountID, tu.User.Sid.String()); err != nil {
		return err
	}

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
		// Ignore primary token close error after tray startup.
		_ = primaryToken.Close()
	}()

	env, destroyEnv, err := createUserEnvironmentBlock(primaryToken)
	if err != nil {
		return fmt.Errorf("create tray environment session %d: %w", sessionID, err)
	}
	defer destroyEnv()

	exePtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return err
	}
	cmdLinePtr, err := windows.UTF16PtrFromString(fmt.Sprintf(`"%s" tray`, exePath))
	if err != nil {
		return err
	}
	desktopPtr, err := windows.UTF16PtrFromString(`winsta0\default`)
	if err != nil {
		return err
	}

	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = desktopPtr

	var pi windows.ProcessInformation
	if err := windows.CreateProcessAsUser(
		primaryToken,
		exePtr,
		cmdLinePtr,
		nil,
		nil,
		false,
		windows.CREATE_NO_WINDOW|windows.CREATE_SUSPENDED|windows.CREATE_UNICODE_ENVIRONMENT,
		env,
		nil,
		&si,
		&pi,
	); err != nil {
		return fmt.Errorf("CreateProcessAsUser tray session %d: %w", sessionID, err)
	}

	job, jobErr := createKillOnCloseJob()
	if jobErr == nil {
		if assignErr := windows.AssignProcessToJobObject(job, pi.Process); assignErr != nil {
			// Ignore close error on unused job handle.
			_ = windows.CloseHandle(job)
			job = 0
		}
	}

	if _, resumeErr := windows.ResumeThread(pi.Thread); resumeErr != nil {
		// Ignore thread handle close error after resume fails.
		_ = windows.CloseHandle(pi.Thread)
		if job != 0 {
			// Ignore job termination error during tray startup rollback.
			_ = windows.TerminateJobObject(job, 1)
			// Ignore job handle close error during tray startup rollback.
			_ = windows.CloseHandle(job)
		}
		// Ignore process termination error during tray startup rollback.
		_ = windows.TerminateProcess(pi.Process, 1)
		// Ignore process handle close error during tray startup rollback.
		_ = windows.CloseHandle(pi.Process)
		return fmt.Errorf("resume tray thread session %d: %w", sessionID, resumeErr)
	}
	// Close the initial thread handle because the supervisor only tracks the process handle.
	_ = windows.CloseHandle(pi.Thread)

	doneCh := make(chan struct{})
	cancelDone := make(chan struct{})
	go func() {
		defer close(cancelDone)
		select {
		case <-ctx.Done():
			if job != 0 {
				// Ignore termination error if the tray job already exited.
				_ = windows.TerminateJobObject(job, 0)
			}
			// Ignore termination error if the tray process already exited.
			_ = windows.TerminateProcess(pi.Process, 0)
		case <-doneCh:
		}
	}()

	// Wait until the tray process exits. The supervisor loop restarts it if ctx stays active.
	_, _ = windows.WaitForSingleObject(pi.Process, windows.INFINITE)
	close(doneCh)
	<-cancelDone
	if job != 0 {
		// Closing the job handle terminates any remaining tray child processes.
		_ = windows.CloseHandle(job)
	}
	// Ignore process handle close error during tray teardown.
	_ = windows.CloseHandle(pi.Process)
	return nil
}
