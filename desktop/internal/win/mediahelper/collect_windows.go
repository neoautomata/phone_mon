//go:build windows

package mediahelper

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

const maxMediaStderrBytes = 16 * 1024

const psMediaPollScript = `
$ErrorActionPreference = 'SilentlyContinue'
[void][Windows.Media.Control.GlobalSystemMediaTransportControlsSessionManager, Windows.Media.Control, ContentType=WindowsRuntime]
[void][System.Runtime.WindowsRuntimeSystemExtensions]
function Await-WinRT($op, $resultType) {
    $m = [System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object { $_.Name -eq 'AsTask' -and $_.IsGenericMethod -and $_.GetParameters().Count -eq 1 } | Select-Object -First 1
    $t = $m.MakeGenericMethod($resultType).Invoke($null, @($op))
    $t.Wait(3000) | Out-Null
    if ($t.IsCompleted -and -not $t.IsFaulted) { return $t.Result }
    return $null
}
$mgr = $null
while ($true) {
    if ($null -eq $mgr) {
        $mgr = Await-WinRT ([Windows.Media.Control.GlobalSystemMediaTransportControlsSessionManager]::RequestAsync()) ([Windows.Media.Control.GlobalSystemMediaTransportControlsSessionManager])
    }
    $playing = $false
    $src = ''
    $title = ''
    $artist = ''
    if ($null -ne $mgr) {
        $sess = $mgr.GetCurrentSession()
        if ($null -ne $sess) {
            $pb = $sess.GetPlaybackInfo()
            if ($null -ne $pb -and $pb.PlaybackStatus -eq [Windows.Media.Control.GlobalSystemMediaTransportControlsSessionPlaybackStatus]::Playing) {
                $playing = $true
                $src = [string]$sess.SourceAppUserModelId
                $props = Await-WinRT ($sess.TryGetMediaPropertiesAsync()) ([Windows.Media.Control.GlobalSystemMediaTransportControlsSessionMediaProperties])
                if ($null -ne $props) {
                    $title = [string]$props.Title
                    $artist = [string]$props.Artist
                }
            }
        }
    }
    @{ playing = $playing; source_app = $src; title = $title; artist = $artist } | ConvertTo-Json -Compress
    Start-Sleep -Seconds 5
}
`

type rawPSMedia struct {
	Playing   bool   `json:"playing"`
	SourceApp string `json:"source_app"`
	Title     string `json:"title"`
	Artist    string `json:"artist"`
}

type limitedStderrWriter struct {
	dst       io.Writer
	remaining int
}

func (w *limitedStderrWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return len(p), nil
	}
	chunk := p
	if len(chunk) > w.remaining {
		chunk = chunk[:w.remaining]
	}
	w.remaining -= len(chunk)
	// Ignore stderr write errors because media telemetry does not depend on stderr forwarding.
	_, _ = w.dst.Write(chunk)
	return len(p), nil
}

func powershellPath() string {
	root, err := windows.GetSystemWindowsDirectory()
	if err != nil || strings.TrimSpace(root) == "" {
		root = `C:\Windows`
	}
	return filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
}

// Run polls Windows WinRT GSMTC media playback and audio output in the user session.
// It writes newline-delimited JSON Event records to w until the caller cancels ctx.
func Run(ctx context.Context, w io.Writer) error {
	enc := json.NewEncoder(w)
	if err := enc.Encode(Event{Type: "keepalive", TSMs: time.Now().UnixMilli()}); err != nil {
		return err
	}

	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command -- The path comes from GetSystemWindowsDirectory and psMediaPollScript is a compile-time constant.
	cmd := exec.CommandContext(
		ctx,
		powershellPath(),
		"-NoProfile",
		"-NonInteractive",
		"-WindowStyle", "Hidden",
		"-Command", psMediaPollScript,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Stderr = &limitedStderrWriter{dst: os.Stderr, remaining: maxMediaStderrBytes}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("create media powershell pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start media powershell helper: %w", err)
	}
	waited := false
	defer func() {
		if waited {
			return
		}
		if cmd.Process != nil {
			// Ignore kill error because the PowerShell process may already have exited.
			_ = cmd.Process.Kill()
		}
		// Ignore wait error during early exit because the caller already returns an encode error.
		_ = cmd.Wait()
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 8*1024), 64*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var raw rawPSMedia
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			continue
		}
		audioOut := "speaker"
		if raw.Playing {
			audioOut = queryDefaultAudioOutput()
		}
		ev := Event{
			Type:        "media",
			TSMs:        time.Now().UnixMilli(),
			Playing:     raw.Playing,
			SourceApp:   raw.SourceApp,
			Title:       raw.Title,
			Artist:      raw.Artist,
			AudioOutput: audioOut,
		}
		if err := enc.Encode(ev); err != nil {
			return fmt.Errorf("encode media event: %w", err)
		}
	}
	scanErr := scanner.Err()
	waited = true
	waitErr := cmd.Wait()
	if scanErr != nil && ctx.Err() == nil {
		return fmt.Errorf("read media helper output: %w", scanErr)
	}
	if waitErr != nil && ctx.Err() == nil {
		return fmt.Errorf("media powershell helper exited: %w", waitErr)
	}
	return nil
}
