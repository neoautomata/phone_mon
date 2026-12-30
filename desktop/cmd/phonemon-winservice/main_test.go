//go:build windows

package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"phone_mon/desktop/internal/config"
)

func TestApplyExplicitPairFlags(t *testing.T) {
	cases := []struct {
		name               string
		initial            config.Config
		visited            map[string]bool
		pairURIHasInterval bool
		ingestURL          string
		certPEM            string
		keyPEM             string
		caPEM              string
		interval           int
		respInterval       int
		want               config.Config
	}{
		{
			name: "preserves existing values when no flags visited and respInterval is zero",
			initial: config.Config{
				IngestURL:             "https://old.example/ingest/v1",
				ClientCertPEM:         `C:\ProgramData\PhoneMon\old.crt`,
				ClientKeyPEM:          `C:\ProgramData\PhoneMon\old.key`,
				CustomCAPEM:           `C:\ProgramData\PhoneMon\old-ca.crt`,
				ReportIntervalMinutes: 15,
			},
			visited:      map[string]bool{},
			ingestURL:    "https://new.example/ingest/v1",
			certPEM:      `C:\ProgramData\PhoneMon\new.crt`,
			keyPEM:       `C:\ProgramData\PhoneMon\new.key`,
			caPEM:        `C:\ProgramData\PhoneMon\new-ca.crt`,
			interval:     5,
			respInterval: 0,
			want: config.Config{
				IngestURL:             "https://old.example/ingest/v1",
				ClientCertPEM:         `C:\ProgramData\PhoneMon\old.crt`,
				ClientKeyPEM:          `C:\ProgramData\PhoneMon\old.key`,
				CustomCAPEM:           `C:\ProgramData\PhoneMon\old-ca.crt`,
				ReportIntervalMinutes: 15,
			},
		},
		{
			name: "applies all explicitly visited flags over existing config and respInterval",
			initial: config.Config{
				IngestURL:             "https://old.example/ingest/v1",
				ClientCertPEM:         `C:\ProgramData\PhoneMon\old.crt`,
				ClientKeyPEM:          `C:\ProgramData\PhoneMon\old.key`,
				CustomCAPEM:           `C:\ProgramData\PhoneMon\old-ca.crt`,
				ReportIntervalMinutes: 15,
			},
			visited: map[string]bool{
				"url":      true,
				"cert-pem": true,
				"key-pem":  true,
				"ca-pem":   true,
				"interval": true,
			},
			ingestURL:    "https://new.example/ingest/v1",
			certPEM:      `C:\ProgramData\PhoneMon\new.crt`,
			keyPEM:       `C:\ProgramData\PhoneMon\new.key`,
			caPEM:        `C:\ProgramData\PhoneMon\new-ca.crt`,
			interval:     10,
			respInterval: 30,
			want: config.Config{
				IngestURL:             "https://new.example/ingest/v1",
				ClientCertPEM:         `C:\ProgramData\PhoneMon\new.crt`,
				ClientKeyPEM:          `C:\ProgramData\PhoneMon\new.key`,
				CustomCAPEM:           `C:\ProgramData\PhoneMon\new-ca.crt`,
				ReportIntervalMinutes: 10,
			},
		},
		{
			name: "uses pairURI interval over respInterval when interval flag not visited",
			initial: config.Config{
				ReportIntervalMinutes: 15,
			},
			visited:            map[string]bool{},
			pairURIHasInterval: true,
			interval:           20,
			respInterval:       45,
			want: config.Config{
				ReportIntervalMinutes: 20,
			},
		},
		{
			name: "uses server respInterval when neither interval flag nor pairURI sets it",
			initial: config.Config{
				ReportIntervalMinutes: 15,
			},
			visited:      map[string]bool{},
			interval:     15,
			respInterval: 30,
			want: config.Config{
				ReportIntervalMinutes: 30,
			},
		},
		{
			name: "ignores out-of-range server respInterval",
			initial: config.Config{
				ReportIntervalMinutes: 15,
			},
			visited:      map[string]bool{},
			interval:     15,
			respInterval: config.MaxReportIntervalMinutes + 1,
			want: config.Config{
				ReportIntervalMinutes: 15,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.initial
			applyExplicitPairFlags(
				&cfg,
				tc.visited,
				tc.pairURIHasInterval,
				tc.ingestURL,
				tc.certPEM,
				tc.keyPEM,
				tc.caPEM,
				tc.interval,
				tc.respInterval,
			)
			if !reflect.DeepEqual(cfg, tc.want) {
				t.Fatalf("applyExplicitPairFlags() = %+v, want %+v", cfg, tc.want)
			}
		})
	}
}

func TestRunPairFlagValidation(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		wantUsage bool
		wantSub   string
	}{
		{
			name:      "missing required flags",
			args:      []string{},
			wantUsage: true,
			wantSub:   "set -user, -device-id, -url, and -token (or -pair-uri)",
		},
		{
			name:      "positional argument rejected",
			args:      []string{"extra"},
			wantUsage: true,
			wantSub:   "pair accepts no positional arguments",
		},
		{
			name:      "interval below minimum rejected",
			args:      []string{"-user", "kid", "-device-id", "pc-kid", "-url", "https://example.com/ingest/v1", "-token", "tok", "-interval", "0"},
			wantUsage: true,
			wantSub:   "interval must be between",
		},
		{
			name:      "interval above maximum rejected",
			args:      []string{"-user", "kid", "-device-id", "pc-kid", "-url", "https://example.com/ingest/v1", "-token", "tok", "-interval", "1441"},
			wantUsage: true,
			wantSub:   "interval must be between",
		},
		{
			name:      "invalid pair-uri rejected",
			args:      []string{"-user", "kid", "-pair-uri", "not-a-valid-uri"},
			wantUsage: false,
			wantSub:   "phonemon://",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := runPair(tc.args)
			if err == nil {
				t.Fatalf("runPair(%v) succeeded, want error containing %q", tc.args, tc.wantSub)
			}
			var ue usageError
			if gotUsage := errors.As(err, &ue); gotUsage != tc.wantUsage {
				t.Fatalf("errors.As(usageError) = %v, want %v (err=%v)", gotUsage, tc.wantUsage, err)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("runPair(%v) error = %q, want substring %q", tc.args, err.Error(), tc.wantSub)
			}
		})
	}
}
