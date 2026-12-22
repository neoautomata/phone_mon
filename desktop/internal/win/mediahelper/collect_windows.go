//go:build windows

package mediahelper

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"phone_mon/desktop/internal/win/classify"
)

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
function Get-AudioHint {
    $devs = Get-CimInstance Win32_SoundDevice | Where-Object { $_.Status -eq 'OK' }
    foreach ($d in $devs) {
        $id = [string]$d.PNPDeviceID
        $name = [string]$d.Name
        if ($id -match 'BTHENUM|BTHHFENUM' -or $name -match 'Bluetooth|AirPods|Buds|Headset') {
            return @{ id = 'BTHENUM\AUDIO'; ff = 3 }
        }
        if ($name -match 'Headphone|Headset|Earphone') {
            return @{ id = 'HDAUDIO\HEADPHONES'; ff = 3 }
        }
    }
    return @{ id = 'HDAUDIO\SPEAKER'; ff = 2 }
}
$mgr = Await-WinRT ([Windows.Media.Control.GlobalSystemMediaTransportControlsSessionManager]::RequestAsync()) ([Windows.Media.Control.GlobalSystemMediaTransportControlsSessionManager])
while ($true) {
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
    $aud = Get-AudioHint
    @{ playing = $playing; source_app = $src; title = $title; artist = $artist; audio_id = $aud.id; audio_ff = $aud.ff } | ConvertTo-Json -Compress
    Start-Sleep -Seconds 5
}
`

type rawPSMedia struct {
	Playing   bool   `json:"playing"`
	SourceApp string `json:"source_app"`
	Title     string `json:"title"`
	Artist    string `json:"artist"`
	AudioID   string `json:"audio_id"`
	AudioFF   int    `json:"audio_ff"`
}

// Run polls Windows WinRT GSMTC media playback and audio output in the current user session
// and writes newline-delimited JSON Event records to w until ctx is canceled.
func Run(ctx context.Context, w io.Writer) error {
	enc := json.NewEncoder(w)
	if err := enc.Encode(Event{Type: "keepalive", TSMs: time.Now().UnixMilli()}); err != nil {
		return err
	}

	cmd := exec.CommandContext(
		ctx,
		"powershell.exe",
		"-NoProfile",
		"-NonInteractive",
		"-WindowStyle", "Hidden",
		"-Command", psMediaPollScript,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("create media powershell pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start media powershell helper: %w", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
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
		ev := Event{
			Type:        "media",
			TSMs:        time.Now().UnixMilli(),
			Playing:     raw.Playing,
			SourceApp:   raw.SourceApp,
			Title:       raw.Title,
			Artist:      raw.Artist,
			AudioOutput: classify.AudioOutput(raw.AudioID, raw.AudioFF),
		}
		if err := enc.Encode(ev); err != nil {
			return fmt.Errorf("encode media event: %w", err)
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("read media helper output: %w", err)
	}
	return nil
}
