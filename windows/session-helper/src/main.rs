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

use std::env;
use std::fmt::Write as _;
use std::io::{self, Write};
#[cfg(windows)]
use std::time::{Duration, SystemTime, UNIX_EPOCH};

const BUILD_VERSION: &str = env!("PHONEMON_VERSION");

#[derive(Debug, Clone, PartialEq, Eq)]
enum HelperMode {
    Ui,
    Media,
}

#[derive(Debug)]
struct HelperEvent {
    event_type: &'static str,
    ts_ms: u128,
    mode: Option<&'static str>,
    process_name: Option<String>,
    pid: Option<u32>,
    keep_above: Option<bool>,
    fullscreen_d3d: Option<bool>,
    secondary_desktop: Option<bool>,
    playing: Option<bool>,
    audio_output: Option<String>,
    media_title: Option<String>,
    media_artist: Option<String>,
}

fn push_json_string(out: &mut String, value: &str) {
    out.push('"');
    for ch in value.chars() {
        match ch {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\u{08}' => out.push_str("\\b"),
            '\u{0c}' => out.push_str("\\f"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if (c as u32) < 0x20 => {
                let _ = write!(out, "\\u{:04x}", c as u32);
            }
            c => out.push(c),
        }
    }
    out.push('"');
}

fn push_opt_str(out: &mut String, key: &str, value: Option<&str>) {
    if let Some(v) = value {
        out.push(',');
        push_json_string(out, key);
        out.push(':');
        push_json_string(out, v);
    }
}

fn push_opt_bool(out: &mut String, key: &str, value: Option<bool>) {
    if let Some(v) = value {
        out.push(',');
        push_json_string(out, key);
        out.push(':');
        out.push_str(if v { "true" } else { "false" });
    }
}

fn push_opt_u32(out: &mut String, key: &str, value: Option<u32>) {
    if let Some(v) = value {
        out.push(',');
        push_json_string(out, key);
        out.push(':');
        let _ = write!(out, "{v}");
    }
}

fn format_event_json(ev: &HelperEvent) -> String {
    let mut out = String::with_capacity(128);
    out.push_str("{\"type\":");
    push_json_string(&mut out, ev.event_type);
    out.push_str(",\"ts_ms\":");
    let _ = write!(out, "{}", ev.ts_ms);
    push_opt_str(&mut out, "mode", ev.mode);
    push_opt_str(&mut out, "process_name", ev.process_name.as_deref());
    push_opt_u32(&mut out, "pid", ev.pid);
    push_opt_bool(&mut out, "keep_above", ev.keep_above);
    push_opt_bool(&mut out, "fullscreen_d3d", ev.fullscreen_d3d);
    push_opt_bool(&mut out, "secondary_desktop", ev.secondary_desktop);
    push_opt_bool(&mut out, "playing", ev.playing);
    push_opt_str(&mut out, "audio_output", ev.audio_output.as_deref());
    push_opt_str(&mut out, "media_title", ev.media_title.as_deref());
    push_opt_str(&mut out, "media_artist", ev.media_artist.as_deref());
    out.push('}');
    out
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
    let line = format_event_json(ev);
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
        assert_eq!(
            text,
            "{\"type\":\"keepalive\",\"ts_ms\":1700000000000,\"mode\":\"ui\"}\n"
        );
    }

    #[test]
    fn serializes_all_fields_and_escapes_json_strings() {
        let ev = HelperEvent {
            event_type: "media",
            ts_ms: 42,
            mode: Some("media"),
            process_name: Some("C:\\Program Files\\App\\app.exe".to_string()),
            pid: Some(1234),
            keep_above: Some(true),
            fullscreen_d3d: Some(false),
            secondary_desktop: Some(false),
            playing: Some(true),
            audio_output: Some("earphones_bt".to_string()),
            media_title: Some("Track \"A\"\nLine\t2\u{08}\u{0c}\r\u{00}\u{1f}".to_string()),
            media_artist: Some("Artist – Café".to_string()),
        };
        let got = format_event_json(&ev);
        assert_eq!(
            got,
            concat!(
                "{\"type\":\"media\",\"ts_ms\":42,\"mode\":\"media\",",
                "\"process_name\":\"C:\\\\Program Files\\\\App\\\\app.exe\",",
                "\"pid\":1234,\"keep_above\":true,\"fullscreen_d3d\":false,",
                "\"secondary_desktop\":false,\"playing\":true,",
                "\"audio_output\":\"earphones_bt\",",
                "\"media_title\":\"Track \\\"A\\\"\\nLine\\t2\\b\\f\\r\\u0000\\u001f\",",
                "\"media_artist\":\"Artist – Café\"}"
            )
        );
    }
}
