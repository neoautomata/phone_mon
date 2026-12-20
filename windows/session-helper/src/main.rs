//! Per-session Windows helper for PhoneMonService.
//!
//! Currently emits authenticated 5-second JSON keepalives as a scaffold for live UI and media hooks.
//! PhoneMonService runs the helper in two privilege-separated modes inside an allowlisted user session:
//! - `--mode ui`: Runs at High Integrity (SYSTEM in Session N) so UIPI blocks standard users
//!   from sending WM_CLOSE or opening handles. Future hook target covers foreground windows,
//!   UWP AUMIDs, PiP overlays, idle state, secondary desktops, and fullscreen D3D state.
//! - `--mode media`: Runs under the monitored user token with hardened process DACLs.
//!   Future hook target covers WinRT GSMTC media metadata, WASAPI audio peaks,
//!   audio endpoint form factors, and NetworkOperatorTetheringManager.

use serde::Serialize;
use std::env;
use std::io::{self, Write};
#[cfg(windows)]
use std::time::{Duration, SystemTime, UNIX_EPOCH};

const BUILD_VERSION: &str = env!("PHONEMON_VERSION");

#[derive(Debug, Clone, PartialEq, Eq)]
enum HelperMode {
    Ui,
    Media,
}

#[derive(Debug, Serialize)]
struct HelperEvent {
    #[serde(rename = "type")]
    event_type: &'static str,
    ts_ms: u128,
    #[serde(skip_serializing_if = "Option::is_none")]
    mode: Option<&'static str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    process_name: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pid: Option<u32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    keep_above: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    fullscreen_d3d: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    secondary_desktop: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    playing: Option<bool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    audio_output: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    media_title: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    media_artist: Option<String>,
}

fn wants_version(args: &[String]) -> bool {
    args.iter().skip(1).any(|a| a == "--version" || a == "-V")
}

fn parse_mode(args: &[String]) -> Result<HelperMode, String> {
    let mut i = 1;
    while i < args.len() {
        if args[i] == "--mode" && i + 1 < args.len() {
            return match args[i + 1].as_str() {
                "ui" => Ok(HelperMode::Ui),
                "media" => Ok(HelperMode::Media),
                other => Err(format!("unsupported mode: {other}")),
            };
        }
        i += 1;
    }
    Err("missing required --mode <ui|media> flag".to_string())
}

#[cfg(windows)]
fn now_ms() -> u128 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis())
        .unwrap_or(0)
}

fn emit_event<W: Write>(writer: &mut W, ev: &HelperEvent) -> io::Result<()> {
    let line = serde_json::to_string(ev)
        .map_err(|e| io::Error::new(io::ErrorKind::InvalidData, e.to_string()))?;
    writeln!(writer, "{line}")?;
    writer.flush()
}

#[cfg(windows)]
fn run_windows_loop(mode: HelperMode) -> io::Result<()> {
    let mut out = io::stdout().lock();
    let mode_label = match mode {
        HelperMode::Ui => "ui",
        HelperMode::Media => "media",
    };
    loop {
        emit_event(
            &mut out,
            &HelperEvent {
                event_type: "keepalive",
                ts_ms: now_ms(),
                mode: Some(mode_label),
                process_name: None,
                pid: None,
                keep_above: None,
                fullscreen_d3d: None,
                secondary_desktop: None,
                playing: None,
                audio_output: None,
                media_title: None,
                media_artist: None,
            },
        )?;
        std::thread::sleep(Duration::from_secs(5));
    }
}

#[cfg(not(windows))]
fn run_windows_loop(_mode: HelperMode) -> io::Result<()> {
    Err(io::Error::new(
        io::ErrorKind::Unsupported,
        "phonemon-session-helper runs only on Windows 10/11",
    ))
}

fn main() {
    let args: Vec<String> = env::args().collect();
    if wants_version(&args) {
        println!("{BUILD_VERSION}");
        return;
    }
    let mode = match parse_mode(&args) {
        Ok(m) => m,
        Err(msg) => {
            eprintln!("Error: {msg}");
            std::process::exit(2);
        }
    };
    if let Err(err) = run_windows_loop(mode) {
        eprintln!("Error: {err}");
        std::process::exit(1);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_valid_and_invalid_modes() {
        assert_eq!(
            parse_mode(&["bin".into(), "--mode".into(), "ui".into()]),
            Ok(HelperMode::Ui)
        );
        assert_eq!(
            parse_mode(&["bin".into(), "--mode".into(), "media".into()]),
            Ok(HelperMode::Media)
        );
        assert!(parse_mode(&["bin".into()]).is_err());
        assert!(parse_mode(&["bin".into(), "--mode".into(), "bad".into()]).is_err());
    }

    #[test]
    fn detects_version_flag_and_embeds_build_version() {
        assert!(wants_version(&["bin".into(), "--version".into()]));
        assert!(wants_version(&["bin".into(), "-V".into()]));
        assert!(!wants_version(&["bin".into(), "--mode".into(), "ui".into()]));
        assert!(BUILD_VERSION.len() >= 15);
        assert_eq!(&BUILD_VERSION[4..5], ".");
        assert_eq!(&BUILD_VERSION[7..8], ".");
        assert_eq!(&BUILD_VERSION[10..11], "_");
    }

    #[test]
    fn emits_valid_json_line() {
        let mut buf = Vec::new();
        let ev = HelperEvent {
            event_type: "keepalive",
            ts_ms: 1700000000000,
            mode: Some("ui"),
            process_name: None,
            pid: None,
            keep_above: None,
            fullscreen_d3d: None,
            secondary_desktop: None,
            playing: None,
            audio_output: None,
            media_title: None,
            media_artist: None,
        };
        emit_event(&mut buf, &ev).expect("emit_event");
        let text = String::from_utf8(buf).expect("utf8");
        assert!(text.contains("\"type\":\"keepalive\""));
        assert!(text.ends_with('\n'));
    }
}
