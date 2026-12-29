package version

import (
	"errors"
	"regexp"
	"runtime/debug"
	"testing"
	"time"
)

func TestResolve(t *testing.T) {
	fixedNow := func() time.Time {
		return time.Date(2026, 12, 20, 19, 45, 0, 0, time.UTC)
	}
	fixedMod := func() (time.Time, error) {
		return time.Date(2026, 12, 19, 8, 5, 0, 0, time.UTC), nil
	}
	failMod := func() (time.Time, error) {
		return time.Time{}, errors.New("stat failed")
	}

	tests := []struct {
		name     string
		injected string
		info     *debug.BuildInfo
		modTime  func() (time.Time, error)
		now      func() time.Time
		want     string
	}{
		{
			name:     "injected with commit hash wins",
			injected: "2026.12.20_1932-abc1234",
			info: &debug.BuildInfo{
				Settings: []debug.BuildSetting{
					{Key: "vcs.time", Value: "2025-01-01T00:00:00Z"},
					{Key: "vcs.revision", Value: "deadbeef1234567890"},
				},
			},
			modTime: fixedMod,
			now:     fixedNow,
			want:    "2026.12.20_1932-abc1234",
		},
		{
			name:     "injected trims whitespace",
			injected: "  2026.12.20_1932  ",
			modTime:  fixedMod,
			now:      fixedNow,
			want:     "2026.12.20_1932",
		},
		{
			name: "vcs time and revision format UTC and 7-char lowercase hash",
			info: &debug.BuildInfo{
				Settings: []debug.BuildSetting{
					{Key: "vcs.time", Value: "2026-05-04T09:07:30+02:00"},
					{Key: "vcs.revision", Value: "A1B2C3D4E5F60718293A"},
				},
			},
			modTime: fixedMod,
			now:     fixedNow,
			want:    "2026.05.04_0707-a1b2c3d",
		},
		{
			name: "vcs time without revision omits hash",
			info: &debug.BuildInfo{
				Settings: []debug.BuildSetting{
					{Key: "vcs.time", Value: "2026-05-04T07:07:30Z"},
				},
			},
			modTime: fixedMod,
			now:     fixedNow,
			want:    "2026.05.04_0707",
		},
		{
			name: "invalid vcs revision is ignored",
			info: &debug.BuildInfo{
				Settings: []debug.BuildSetting{
					{Key: "vcs.time", Value: "2026-05-04T07:07:30Z"},
					{Key: "vcs.revision", Value: "not-a-hex-hash!"},
				},
			},
			modTime: fixedMod,
			now:     fixedNow,
			want:    "2026.05.04_0707",
		},
		{
			name:    "missing vcs info uses executable modtime",
			info:    &debug.BuildInfo{},
			modTime: fixedMod,
			now:     fixedNow,
			want:    "2026.12.19_0805",
		},
		{
			name:    "missing vcs info and failed stat uses now clock",
			info:    nil,
			modTime: failMod,
			now:     fixedNow,
			want:    "2026.12.20_1945",
		},
		{
			name: "invalid vcs time falls back to modtime with valid revision",
			info: &debug.BuildInfo{
				Settings: []debug.BuildSetting{
					{Key: "vcs.time", Value: "invalid-time"},
					{Key: "vcs.revision", Value: "0123456789abcdef"},
				},
			},
			modTime: fixedMod,
			now:     fixedNow,
			want:    "2026.12.19_0805-0123456",
		},
		{
			name: "short revision shorter than 7 chars is kept",
			info: &debug.BuildInfo{
				Settings: []debug.BuildSetting{
					{Key: "vcs.time", Value: "2026-05-04T07:07:30Z"},
					{Key: "vcs.revision", Value: "abc12"},
				},
			},
			modTime: fixedMod,
			now:     fixedNow,
			want:    "2026.05.04_0707-abc12",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Resolve(tc.injected, tc.info, tc.modTime, tc.now)
			if got != tc.want {
				t.Fatalf("Resolve() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExecutableModTime(t *testing.T) {
	modTime, err := executableModTime()
	if err != nil {
		t.Fatalf("executableModTime() failed: %v", err)
	}
	if modTime.IsZero() {
		t.Fatalf("executableModTime() returned zero time")
	}
	if modTime.Location() != time.UTC {
		t.Fatalf("executableModTime() location = %v, want UTC", modTime.Location())
	}
}

func TestString(t *testing.T) {
	first := String()
	if first == "" {
		t.Fatalf("String() returned empty string")
	}
	pattern := regexp.MustCompile(`^\d{4}\.\d{2}\.\d{2}_\d{4}(?:-[0-9a-f]{1,7})?$`)
	if !pattern.MatchString(first) {
		t.Fatalf("String() = %q, does not match expected version format", first)
	}
	second := String()
	if second != first {
		t.Fatalf("String() is not cached consistently: first=%q second=%q", first, second)
	}
}

func TestIsRollback(t *testing.T) {
	tests := []struct {
		name string
		prev string
		curr string
		want bool
	}{
		{name: "empty previous", prev: "", curr: "2026.12.20_0900", want: false},
		{name: "empty current", prev: "2026.12.28_1200", curr: "", want: false},
		{name: "identical build version", prev: "2026.12.28_1200-abc1234", curr: "2026.12.28_1200-abc1234", want: false},
		{name: "build timestamp upgrade", prev: "2026.12.20_0900-1111111", curr: "2026.12.28_1200-2222222", want: false},
		{name: "build timestamp rollback", prev: "2026.12.28_1200-2222222", curr: "2026.12.20_0900-1111111", want: true},
		{name: "same commit hash built earlier is not rollback", prev: "2026.12.28_1205-abc1234", curr: "2026.12.28_1200-ABC1234", want: false},
		{name: "build timestamp to legacy semver is rollback", prev: "2026.12.28_1200-abc1234", curr: "1.2.3", want: true},
		{name: "legacy semver to build timestamp is upgrade", prev: "1.2.3", curr: "2026.12.28_1200-abc1234", want: false},
		{name: "semver rollback major", prev: "2.0.0", curr: "1.9.9", want: true},
		{name: "semver rollback minor", prev: "1.5.0", curr: "v1.4.9", want: true},
		{name: "semver rollback patch", prev: "1.5.2", curr: "1.5.1", want: true},
		{name: "semver upgrade", prev: "1.5.2", curr: "1.5.3", want: false},
		{name: "semver two-part equal", prev: "1.5.0", curr: "1.5", want: false},
		{name: "unparseable test version ignored", prev: "2026.12.28_1200-abc1234", curr: "0.0.0-test", want: false},
		{name: "unknown string ignored", prev: "dev", curr: "2026.12.20_0900", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsRollback(tc.prev, tc.curr); got != tc.want {
				t.Fatalf("IsRollback(%q, %q) = %v, want %v", tc.prev, tc.curr, got, tc.want)
			}
		})
	}
}

func TestIsParseable(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "build version with hash", raw: "2026.12.28_1200-2222222", want: true},
		{name: "build version without hash", raw: "2026.12.28_1200", want: true},
		{name: "build version with v prefix and spaces", raw: " v2026.12.28_1200-AbCdEf1 ", want: true},
		{name: "build version with 40 char hash", raw: "2026.12.28_1200-0123456789abcdef0123456789abcdef01234567", want: true},
		{name: "build version with short 3 char hash", raw: "2026.12.28_1200-abc", want: false},
		{name: "semver 3 part", raw: "1.2.3", want: true},
		{name: "semver 2 part", raw: "1.2", want: true},
		{name: "semver with v prefix", raw: "v1.2.3", want: true},
		{name: "semver with uppercase V prefix", raw: "V2.0", want: true},
		{name: "empty", raw: "", want: false},
		{name: "whitespace only", raw: "   ", want: false},
		{name: "dev string", raw: "dev", want: false},
		{name: "test semver suffix", raw: "0.0.0-test", want: false},
		{name: "single v prefix", raw: "v", want: false},
		{name: "single integer", raw: "1", want: false},
		{name: "four part version", raw: "1.2.3.4", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsParseable(tc.raw); got != tc.want {
				t.Fatalf("IsParseable(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}
