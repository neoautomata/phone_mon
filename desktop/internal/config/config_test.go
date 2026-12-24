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
	gotMin, err := ParsePairingURI("phonemon://pair?token=abc123&interval=1")
	if err != nil || gotMin.ReportIntervalMinutes != 1 {
		t.Fatalf("ParsePairingURI interval=1: got (%+v, %v)", gotMin, err)
	}
	if _, err := ParsePairingURI("phonemon://pair?token=abc123&interval=0"); err == nil {
		t.Fatalf("expected error for interval=0")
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

	// Verify saved config file permissions are 0600.
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("Stat saved config: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("saved config mode = %o, want 0600", info.Mode().Perm())
	}
}

func TestConfigLoadRejectsNonRegularAndTrailingJSON(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir); err == nil {
		t.Fatalf("expected directory path to fail")
	}

	trailingPath := filepath.Join(dir, "trailing.json")
	raw := `{"ingest_url":"https://pm.example.com/ingest/v1","client_cert_pem":"/c.crt","client_key_pem":"/c.key","report_interval_minutes":15,"state_dir":"/var/lib/pm","monitored_users":[]} {"extra":1}`
	if err := os.WriteFile(trailingPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := Load(trailingPath); err == nil {
		t.Fatalf("expected trailing JSON token to fail")
	}
}

func TestConfigValidateRejectsBadURLsAndP12(t *testing.T) {
	base := Config{
		IngestURL:             "https://pm.example.com/ingest/v1",
		ClientCertPEM:         "/etc/phonemon/client.crt",
		ClientKeyPEM:          "/etc/phonemon/client.key",
		ReportIntervalMinutes: 15,
		StateDir:              "/var/lib/phonemon",
	}

	badURLs := []string{
		"https://user:pass@pm.example.com/ingest/v1",
		"https://pm.example.com/ingest/v1?foo=bar",
		"https://pm.example.com/ingest/v1?",
		"https://pm.example.com/ingest/v1#frag",
		"https://pm.example.com/ingest/v1#",
	}
	for _, u := range badURLs {
		c := base
		c.IngestURL = u
		if err := c.Validate(); err == nil {
			t.Errorf("expected Validate to reject ingest_url %q", u)
		}
	}

	p12Cfg := base
	p12Cfg.ClientCertPEM = ""
	p12Cfg.ClientKeyPEM = ""
	p12Cfg.ClientCertP12 = "/etc/phonemon/client.p12"
	if err := p12Cfg.Validate(); err == nil {
		t.Fatalf("expected Validate to reject client_cert_p12")
	}
}
