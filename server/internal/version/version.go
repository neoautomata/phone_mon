// Package version resolves the PhoneMon build version string.
package version

import (
	"os"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	timeLayout      = "2006.01.02_1504"
	shortHashLength = 7
)

var (
	buildVersionRe = regexp.MustCompile(`^(\d{4}\.\d{2}\.\d{2}_\d{4})(?:-([0-9a-fA-F]{4,40}))?$`)
	semverRe       = regexp.MustCompile(`^(\d+)\.(\d+)(?:\.(\d+))?$`)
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

func normalizeToken(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 2 && (trimmed[0] == 'v' || trimmed[0] == 'V') && trimmed[1] >= '0' && trimmed[1] <= '9' {
		return trimmed[1:]
	}
	return trimmed
}

// IsParseable reports whether raw matches the build-timestamp or semver version format.
func IsParseable(raw string) bool {
	tok := normalizeToken(raw)
	if tok == "" {
		return false
	}
	return buildVersionRe.MatchString(tok) || semverRe.MatchString(tok)
}

// IsRollback reports whether current is strictly older than previous across PhoneMon
// build-timestamp (YYYY.MM.DD_HHMM[-hash]) and semver (X.Y[.Z]) version formats.
// It returns false when either version is empty, unparseable, equal, or from the same commit hash.
func IsRollback(previous, current string) bool {
	prev := normalizeToken(previous)
	curr := normalizeToken(current)
	if prev == "" || curr == "" || strings.EqualFold(prev, curr) {
		return false
	}

	prevBuild := buildVersionRe.FindStringSubmatch(prev)
	currBuild := buildVersionRe.FindStringSubmatch(curr)
	if prevBuild != nil && currBuild != nil {
		prevTs, prevHash := prevBuild[1], strings.ToLower(prevBuild[2])
		currTs, currHash := currBuild[1], strings.ToLower(currBuild[2])
		if prevHash != "" && currHash != "" && prevHash == currHash {
			return false
		}
		return currTs < prevTs
	}

	prevSem := semverRe.FindStringSubmatch(prev)
	currSem := semverRe.FindStringSubmatch(curr)
	if prevBuild != nil && currSem != nil {
		return true
	}
	if prevSem != nil && currBuild != nil {
		return false
	}
	if prevSem != nil && currSem != nil {
		for i := 1; i <= 3; i++ {
			p := parseSemverPart(prevSem[i])
			c := parseSemverPart(currSem[i])
			if c < p {
				return true
			}
			if c > p {
				return false
			}
		}
		return false
	}
	return false
}

func parseSemverPart(s string) int {
	if s == "" {
		return 0
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return v
}
