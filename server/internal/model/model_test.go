package model

import (
	"strings"
	"testing"
)

func TestReportBatchValidate(t *testing.T) {
	validBatch := func() ReportBatch {
		return ReportBatch{
			BatchID:     "batch-001",
			DeviceID:    "pixel-7a-kid",
			DeviceLabel: "Kid Pixel",
			SentAtMs:    1700000000000,
			AppSessions: []AppSession{
				{
					ID:          "app-1",
					PackageName: "com.whatsapp",
					AppLabel:    "WhatsApp",
					StartMs:     1700000000000,
					EndMs:       1700000300000,
					Category:    "foreground",
				},
			},
			PipSessions: []PipSession{
				{
					ID:           "pip-1",
					PipPackage:   "com.netflix.mediaclient",
					PipAppLabel:  "Netflix",
					UnderPackage: "com.whatsapp",
					StartMs:      1700000060000,
					EndMs:        1700000180000,
					Source:       "accessibility",
				},
			},
			MediaSessions: []MediaSession{
				{
					ID:          "med-1",
					PackageName: "com.spotify.music",
					AppLabel:    "Spotify",
					StartMs:     1700000400000,
					EndMs:       1700000900000,
					ScreenState: "locked",
					AudioOutput: "earphones_bt",
				},
			},
			Heartbeat: &Heartbeat{
				TimestampMs:               1700000900000,
				UsageAccessGranted:        true,
				NotificationAccessGranted: true,
				AccessibilityEnabled:      true,
				BatteryOptIgnored:         true,
				AppVersion:                "1.0.0",
				AndroidSDK:                35,
				DeviceModel:               "Pixel 7a",
			},
		}
	}

	cases := []struct {
		name    string
		mutate  func(*ReportBatch)
		wantErr bool
	}{
		{name: "valid full batch", mutate: func(*ReportBatch) {}, wantErr: false},
		{name: "empty batch id", mutate: func(b *ReportBatch) { b.BatchID = "" }, wantErr: true},
		{name: "invalid device id chars", mutate: func(b *ReportBatch) { b.DeviceID = "../bad" }, wantErr: true},
		{name: "non-positive sent_at_ms", mutate: func(b *ReportBatch) { b.SentAtMs = 0 }, wantErr: true},
		{name: "inverted app interval", mutate: func(b *ReportBatch) { b.AppSessions[0].EndMs = b.AppSessions[0].StartMs }, wantErr: true},
		{name: "invalid app category", mutate: func(b *ReportBatch) { b.AppSessions[0].Category = "background" }, wantErr: true},
		{name: "invalid pip source", mutate: func(b *ReportBatch) { b.PipSessions[0].Source = "guess" }, wantErr: true},
		{name: "invalid media screen state", mutate: func(b *ReportBatch) { b.MediaSessions[0].ScreenState = "off" }, wantErr: true},
		{name: "invalid media audio output", mutate: func(b *ReportBatch) { b.MediaSessions[0].AudioOutput = "hdmi" }, wantErr: true},
		{name: "duration over 24h", mutate: func(b *ReportBatch) {
			b.AppSessions[0].EndMs = b.AppSessions[0].StartMs + MaxSessionDurationMs + 1
		}, wantErr: true},
		{name: "invalid heartbeat ts", mutate: func(b *ReportBatch) { b.Heartbeat.TimestampMs = 0 }, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := validBatch()
			tc.mutate(&b)
			err := b.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestValidDeviceID(t *testing.T) {
	cases := []struct {
		name string
		id   string
		want bool
	}{
		{name: "alphanumeric with hyphen", id: "kid-phone-1", want: true},
		{name: "dots and underscores", id: "device_01.home", want: true},
		{name: "max length 64", id: strings.Repeat("a", 64), want: true},
		{name: "empty", id: "", want: false},
		{name: "too long 65", id: strings.Repeat("a", 65), want: false},
		{name: "path traversal", id: "../bad", want: false},
		{name: "whitespace", id: "kid phone", want: false},
		{name: "slash", id: "kid/phone", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidDeviceID(tc.id); got != tc.want {
				t.Fatalf("ValidDeviceID(%q) = %v, want %v", tc.id, got, tc.want)
			}
		})
	}
}

func TestNormalizeClientCertCN(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "", want: ""},
		{name: "whitespace only", raw: "   \t  ", want: ""},
		{name: "bare CN", raw: "kid-phone-1", want: "kid-phone-1"},
		{name: "bare CN with spaces", raw: "  kid-phone-1  ", want: "kid-phone-1"},
		{name: "RFC 2253 CN first", raw: "CN=kid-phone-1,O=Home", want: "kid-phone-1"},
		{name: "RFC 2253 CN middle with spaces", raw: "O=Home, CN=kid-phone-1 , C=US", want: "kid-phone-1"},
		{name: "RFC 2253 single CN", raw: "CN=kid-phone-1", want: "kid-phone-1"},
		{name: "RFC 2253 lowercase cn", raw: "o=Home,cn=kid-phone-1", want: "kid-phone-1"},
		{name: "RFC 2253 multi-valued RDN", raw: "OU=Kids+CN=kid-phone-1,O=Home", want: "kid-phone-1"},
		{name: "RFC 2253 escaped comma in O", raw: `O=Home\, Inc,CN=kid-phone-1`, want: "kid-phone-1"},
		{name: "RFC 2253 escaped comma in CN", raw: `CN=kid\,phone,O=Home`, want: "kid,phone"},
		{name: "RFC 2253 escaped plus in CN", raw: `CN=kid\+phone,O=Home`, want: "kid+phone"},
		{name: "RFC 2253 escaped backslash in CN", raw: `CN=kid\\phone,O=Home`, want: `kid\phone`},
		{name: "RFC 2253 escaped quotes and brackets in CN", raw: `CN=kid\"phone\<1\>\;\=x,O=Home`, want: `kid"phone<1>;=x`},
		{name: "RFC 2253 escaped trailing space in CN", raw: `CN=kid-phone\ ,O=Home`, want: "kid-phone "},
		{name: "RFC 2253 escaped backslash before trailing space", raw: `CN=kid-phone\\ ,O=Home`, want: `kid-phone\`},
		{name: "RFC 2253 missing CN", raw: "O=Home,C=US", want: ""},
		{name: "RFC 2253 empty CN value", raw: "CN=,O=Home", want: ""},
		{name: "OpenSSL slash CN only", raw: "/CN=kid-phone-1", want: "kid-phone-1"},
		{name: "OpenSSL slash full DN", raw: "/C=US/O=Home/CN=kid-phone-1/OU=Kids", want: "kid-phone-1"},
		{name: "OpenSSL slash lowercase cn", raw: "/O=Home/cn=kid-phone-1 ", want: "kid-phone-1"},
		{name: "OpenSSL slash missing CN", raw: "/C=US/O=Home", want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeClientCertCN(tc.raw); got != tc.want {
				t.Fatalf("NormalizeClientCertCN(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestProfileValidation(t *testing.T) {
	if !ValidProfileID("alex-1") {
		t.Fatalf("expected alex-1 to be valid")
	}
	if ValidProfileID("../bad") || ValidProfileID("") {
		t.Fatalf("expected invalid profile IDs to fail")
	}
	if err := ValidateProfileName("Alex"); err != nil {
		t.Fatalf("expected valid display name, got %v", err)
	}
	if err := ValidateProfileName("   "); err == nil {
		t.Fatalf("expected blank display name to fail")
	}
}

func TestReportBatchValidateExtended(t *testing.T) {
	baseBatch := func() ReportBatch {
		return ReportBatch{
			BatchID:  "batch-ext",
			DeviceID: "kid-1",
			SentAtMs: 1700000000000,
		}
	}
	longStr := strings.Repeat("a", 257)
	maxStr := strings.Repeat("a", 256)

	cases := []struct {
		name    string
		mutate  func(*ReportBatch)
		wantErr bool
	}{
		{
			name: "valid hotspot session broadcast",
			mutate: func(b *ReportBatch) {
				b.HotspotSessions = []HotspotSession{{
					ID:      "hs-1",
					StartMs: 1700000000000,
					EndMs:   1700000060000,
					Source:  "broadcast",
				}}
			},
		},
		{
			name: "valid hotspot session interface and notification",
			mutate: func(b *ReportBatch) {
				b.HotspotSessions = []HotspotSession{
					{ID: "hs-1", StartMs: 1700000000000, EndMs: 1700000060000, Source: "interface"},
					{ID: "hs-2", StartMs: 1700000060000, EndMs: 1700000120000, Source: "notification"},
				}
			},
		},
		{
			name: "invalid hotspot source",
			mutate: func(b *ReportBatch) {
				b.HotspotSessions = []HotspotSession{{
					ID:      "hs-bad",
					StartMs: 1700000000000,
					EndMs:   1700000060000,
					Source:  "unknown",
				}}
			},
			wantErr: true,
		},
		{
			name: "invalid hotspot interval",
			mutate: func(b *ReportBatch) {
				b.HotspotSessions = []HotspotSession{{
					ID:      "hs-bad",
					StartMs: 1700000060000,
					EndMs:   1700000000000,
					Source:  "broadcast",
				}}
			},
			wantErr: true,
		},
		{
			name: "valid integrity alerts at limit",
			mutate: func(b *ReportBatch) {
				b.IntegrityAlerts = make([]string, MaxIntegrityAlerts)
				for i := range b.IntegrityAlerts {
					b.IntegrityAlerts[i] = maxStr
				}
			},
		},
		{
			name: "too many integrity alerts",
			mutate: func(b *ReportBatch) {
				b.IntegrityAlerts = make([]string, MaxIntegrityAlerts+1)
				for i := range b.IntegrityAlerts {
					b.IntegrityAlerts[i] = "alert"
				}
			},
			wantErr: true,
		},
		{
			name: "blank integrity alert",
			mutate: func(b *ReportBatch) {
				b.IntegrityAlerts = []string{"   "}
			},
			wantErr: true,
		},
		{
			name: "integrity alert exceeds 256 bytes",
			mutate: func(b *ReportBatch) {
				b.IntegrityAlerts = []string{longStr}
			},
			wantErr: true,
		},
		{
			name: "valid heartbeat sources and bounds",
			mutate: func(b *ReportBatch) {
				b.Heartbeats = []Heartbeat{
					{TimestampMs: 1700000000000, AndroidSDK: 0, ReportIntervalMinutes: 15, Source: ""},
					{TimestampMs: 1700000001000, AndroidSDK: 34, ReportIntervalMinutes: 1440, Source: "periodic", AppVersion: maxStr, DeviceModel: maxStr},
					{TimestampMs: 1700000002000, AndroidSDK: 34, Source: "boot"},
					{TimestampMs: 1700000003000, AndroidSDK: 34, Source: "sync"},
					{TimestampMs: 1700000004000, AndroidSDK: 34, Source: "manual"},
				}
			},
		},
		{
			name: "negative android_sdk",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, AndroidSDK: -1}
			},
			wantErr: true,
		},
		{
			name: "invalid heartbeat source",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, Source: "evil"}
			},
			wantErr: true,
		},
		{
			name: "heartbeat report_interval_minutes below 5 for mobile",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, ReportIntervalMinutes: 4}
			},
			wantErr: true,
		},
		{
			name: "heartbeat report_interval_minutes 5 for mobile passes",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, ReportIntervalMinutes: 5, Platform: "android", DeviceClass: "mobile"}
			},
		},
		{
			name: "heartbeat report_interval_minutes 1 for desktop passes",
			mutate: func(b *ReportBatch) {
				b.Heartbeats = []Heartbeat{
					{TimestampMs: 1700000000000, ReportIntervalMinutes: 1, Platform: "linux", DeviceClass: "desktop", Source: "user_login"},
					{TimestampMs: 1700000060000, ReportIntervalMinutes: 1, Platform: "windows", DeviceClass: "desktop", Source: "lock"},
					{TimestampMs: 1700000120000, ReportIntervalMinutes: 1, Platform: "windows", DeviceClass: "desktop", Source: "unlock"},
				}
			},
		},
		{
			name: "heartbeat report_interval_minutes negative for desktop fails",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, ReportIntervalMinutes: -1, Platform: "linux", DeviceClass: "desktop"}
			},
			wantErr: true,
		},
		{
			name: "heartbeat report_interval_minutes above 1440",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, ReportIntervalMinutes: 1441}
			},
			wantErr: true,
		},
		{
			name: "heartbeat app_version too long",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, AppVersion: longStr}
			},
			wantErr: true,
		},
		{
			name: "heartbeat device_model too long",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, DeviceModel: longStr}
			},
			wantErr: true,
		},
		{
			name: "desktop heartbeat lifecycle sources pass",
			mutate: func(b *ReportBatch) {
				b.Heartbeats = []Heartbeat{
					{TimestampMs: 1700000000000, Source: "shutdown", DeviceClass: "desktop", Platform: "linux", OSVersion: "Debian testing"},
					{TimestampMs: 1700000060000, Source: "sleep", DeviceClass: "desktop", Platform: "windows", OSVersion: "Windows 11 24H2"},
					{TimestampMs: 1700000120000, Source: "wake", DeviceClass: "desktop", Platform: "linux"},
					{TimestampMs: 1700000180000, Source: "user_logout", DeviceClass: "desktop", Platform: "windows"},
					{TimestampMs: 1700000240000, Source: "update", DeviceClass: "desktop", Platform: "windows"},
				}
			},
		},
		{
			name: "heartbeat invalid device_class",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, DeviceClass: "tablet"}
			},
			wantErr: true,
		},
		{
			name: "heartbeat invalid platform",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, Platform: "macos"}
			},
			wantErr: true,
		},
		{
			name: "heartbeat os_version too long",
			mutate: func(b *ReportBatch) {
				b.Heartbeat = &Heartbeat{TimestampMs: 1700000000000, OSVersion: longStr}
			},
			wantErr: true,
		},
		{
			name: "app_session package_name too long",
			mutate: func(b *ReportBatch) {
				b.AppSessions = []AppSession{{
					ID: "a1", PackageName: longStr, StartMs: 1700000000000, EndMs: 1700000060000, Category: "foreground",
				}}
			},
			wantErr: true,
		},
		{
			name: "app_session app_label too long",
			mutate: func(b *ReportBatch) {
				b.AppSessions = []AppSession{{
					ID: "a1", PackageName: "com.a", AppLabel: longStr, StartMs: 1700000000000, EndMs: 1700000060000, Category: "foreground",
				}}
			},
			wantErr: true,
		},
		{
			name: "pip_session pip_package too long",
			mutate: func(b *ReportBatch) {
				b.PipSessions = []PipSession{{
					ID: "p1", PipPackage: longStr, StartMs: 1700000000000, EndMs: 1700000060000, Source: "accessibility",
				}}
			},
			wantErr: true,
		},
		{
			name: "pip_session pip_app_label too long",
			mutate: func(b *ReportBatch) {
				b.PipSessions = []PipSession{{
					ID: "p1", PipPackage: "com.a", PipAppLabel: longStr, StartMs: 1700000000000, EndMs: 1700000060000, Source: "accessibility",
				}}
			},
			wantErr: true,
		},
		{
			name: "pip_session under_package too long",
			mutate: func(b *ReportBatch) {
				b.PipSessions = []PipSession{{
					ID: "p1", PipPackage: "com.a", UnderPackage: longStr, StartMs: 1700000000000, EndMs: 1700000060000, Source: "accessibility",
				}}
			},
			wantErr: true,
		},
		{
			name: "pip_session under_app_label too long",
			mutate: func(b *ReportBatch) {
				b.PipSessions = []PipSession{{
					ID: "p1", PipPackage: "com.a", UnderAppLabel: longStr, StartMs: 1700000000000, EndMs: 1700000060000, Source: "accessibility",
				}}
			},
			wantErr: true,
		},
		{
			name: "media_session package_name too long",
			mutate: func(b *ReportBatch) {
				b.MediaSessions = []MediaSession{{
					ID: "m1", PackageName: longStr, StartMs: 1700000000000, EndMs: 1700000060000, ScreenState: "locked", AudioOutput: "speaker",
				}}
			},
			wantErr: true,
		},
		{
			name: "media_session app_label too long",
			mutate: func(b *ReportBatch) {
				b.MediaSessions = []MediaSession{{
					ID: "m1", PackageName: "com.a", AppLabel: longStr, StartMs: 1700000000000, EndMs: 1700000060000, ScreenState: "locked", AudioOutput: "speaker",
				}}
			},
			wantErr: true,
		},
		{
			name: "media_session media_title at limit passes",
			mutate: func(b *ReportBatch) {
				b.MediaSessions = []MediaSession{{
					ID: "m1", PackageName: "com.a", StartMs: 1700000000000, EndMs: 1700000060000, ScreenState: "locked", AudioOutput: "speaker", MediaTitle: maxStr, MediaArtist: maxStr,
				}}
			},
		},
		{
			name: "media_session media_title too long",
			mutate: func(b *ReportBatch) {
				b.MediaSessions = []MediaSession{{
					ID: "m1", PackageName: "com.a", StartMs: 1700000000000, EndMs: 1700000060000, ScreenState: "locked", AudioOutput: "speaker", MediaTitle: longStr,
				}}
			},
			wantErr: true,
		},
		{
			name: "media_session media_artist too long",
			mutate: func(b *ReportBatch) {
				b.MediaSessions = []MediaSession{{
					ID: "m1", PackageName: "com.a", StartMs: 1700000000000, EndMs: 1700000060000, ScreenState: "locked", AudioOutput: "speaker", MediaArtist: longStr,
				}}
			},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := baseBatch()
			tc.mutate(&b)
			err := b.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("expected validation error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}
}

func TestHeartbeatIsDesktop(t *testing.T) {
	cases := []struct {
		name        string
		platform    string
		deviceClass string
		want        bool
	}{
		{name: "empty fields", platform: "", deviceClass: "", want: false},
		{name: "android mobile", platform: "android", deviceClass: "mobile", want: false},
		{name: "desktop class alone", platform: "", deviceClass: "desktop", want: true},
		{name: "linux platform alone", platform: "linux", deviceClass: "", want: true},
		{name: "windows platform alone", platform: "windows", deviceClass: "", want: true},
		{name: "linux desktop", platform: "linux", deviceClass: "desktop", want: true},
		{name: "windows desktop", platform: "windows", deviceClass: "desktop", want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hb := Heartbeat{Platform: tc.platform, DeviceClass: tc.deviceClass}
			if got := hb.IsDesktop(); got != tc.want {
				t.Fatalf("Heartbeat{Platform:%q, DeviceClass:%q}.IsDesktop() = %v, want %v", tc.platform, tc.deviceClass, got, tc.want)
			}
		})
	}
}

func TestIsDesktopInactiveSource(t *testing.T) {
	cases := []struct {
		source string
		want   bool
	}{
		{source: "shutdown", want: true},
		{source: "sleep", want: true},
		{source: "user_logout", want: true},
		{source: "periodic", want: false},
		{source: "wake", want: false},
		{source: "user_login", want: false},
		{source: "lock", want: false},
		{source: "unlock", want: false},
		{source: "boot", want: false},
		{source: "update", want: false},
		{source: "", want: false},
	}

	for _, tc := range cases {
		t.Run("source_"+tc.source, func(t *testing.T) {
			if got := IsDesktopInactiveSource(tc.source); got != tc.want {
				t.Fatalf("IsDesktopInactiveSource(%q) = %v, want %v", tc.source, got, tc.want)
			}
		})
	}
}
