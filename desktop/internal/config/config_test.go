package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParsePairingURI(t *testing.T) {
	uri := "phonemon://pair?token=abc123&url=https%3A%2F%2Fpm.example.com%2Fingest%2Fv1&device_id=pc-linux-alex&label=Alex+Laptop&interval=30"
	got, err := ParsePairingURI(uri)
	if err != nil {
		t.Fatalf("ParsePairingURI: %v", err)
	}
	if got.Token != "abc123" || got.DeviceID != "pc-linux-alex" || got.DeviceLabel != "Alex Laptop" || got.ReportIntervalMinutes != 30 {
		t.Fatalf("unexpected pairing params: %+v", got)
	}
	if _, err := ParsePairingURI("http://example.com"); err == nil {
		t.Fatalf("expected error for non-phonemon scheme")
	}
	if _, err := ParsePairingURI("phonemon://pair?token=x&url=http://insecure.local/ingest/v1"); err == nil {
		t.Fatalf("expected error for non-https ingest URL")
	}
}

func TestConfigSaveLoadAndValidation(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := Config{
		IngestURL:             "https://pm.example.com/ingest/v1",
		ClientCertPEM:         "/etc/phonemon/client.crt",
		ClientKeyPEM:          "/etc/phonemon/client.key",
		ReportIntervalMinutes: 15,
		StateDir:              "/var/lib/phonemon",
		MonitoredUsers: []MonitoredUser{
			{Username: "alex", AccountID: "1001", DeviceID: "pc-linux-alex", DeviceLabel: "Alex Laptop"},
		},
	}
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	u, ok := loaded.FindByAccountID("1001")
	if !ok || u.DeviceID != "pc-linux-alex" {
		t.Fatalf("FindByAccountID = (%+v, %v)", u, ok)
	}
	if _, ok := loaded.FindByAccountID("1000"); ok {
		t.Fatalf("unlisted account must not match")
	}

	linkPath := filepath.Join(dir, "link.json")
	if err := os.Symlink(cfgPath, linkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if _, err := Load(linkPath); err == nil {
		t.Fatalf("expected symlink config to fail")
	}
}
