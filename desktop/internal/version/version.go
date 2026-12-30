// Package version resolves the PhoneMon desktop build version string.
package version

import (
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

const (
	timeLayout      = "2006.01.02_1504"
	shortHashLength = 7
)

// Version holds the build version injected with -ldflags at link time.
// When empty, String derives the version from Go VCS metadata or the binary timestamp.
var Version string

var (
	resolveOnce sync.Once
	cached      string
)

// String returns the build version in YYYY.MM.DD_HHMM-<commit_hash> or YYYY.MM.DD_HHMM format.
func String() string {
	resolveOnce.Do(func() {
		// Ignore the ok boolean because Resolve handles a nil BuildInfo gracefully.
		info, _ := debug.ReadBuildInfo()
		cached = Resolve(Version, info, executableModTime, time.Now)
	})
	return cached
}

// Resolve computes the version string from injected metadata, Go build info, or fallback clocks.
func Resolve(
	injected string,
	info *debug.BuildInfo,
	execModTime func() (time.Time, error),
	now func() time.Time,
) string {
	if trimmed := strings.TrimSpace(injected); trimmed != "" {
		return trimmed
	}

	var vcsTimeRaw string
	var vcsRevRaw string
	if info != nil {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.time":
				vcsTimeRaw = strings.TrimSpace(setting.Value)
			case "vcs.revision":
				vcsRevRaw = strings.TrimSpace(setting.Value)
			}
		}
	}

	ts := resolveTimestamp(vcsTimeRaw, execModTime, now)
	formatted := ts.UTC().Format(timeLayout)
	if hash := shortCommitHash(vcsRevRaw); hash != "" {
		return formatted + "-" + hash
	}
	return formatted
}

func resolveTimestamp(
	vcsTimeRaw string,
	execModTime func() (time.Time, error),
	now func() time.Time,
) time.Time {
	if vcsTimeRaw != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, vcsTimeRaw); err == nil {
			return parsed.UTC()
		}
	}
	if execModTime != nil {
		if modTime, err := execModTime(); err == nil && !modTime.IsZero() {
			return modTime.UTC()
		}
	}
	if now != nil {
		return now().UTC()
	}
	return time.Now().UTC()
}

func shortCommitHash(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return ""
		}
	}
	lower := strings.ToLower(trimmed)
	if len(lower) > shortHashLength {
		return lower[:shortHashLength]
	}
	return lower
}

func executableModTime() (time.Time, error) {
	exePath, err := os.Executable()
	if err != nil {
		return time.Time{}, err
	}
	st, err := os.Stat(exePath)
	if err != nil {
		return time.Time{}, err
	}
	return st.ModTime().UTC(), nil
}
