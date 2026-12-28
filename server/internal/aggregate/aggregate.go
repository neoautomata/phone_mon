// Package aggregate computes time-bucketed timelines and totals from raw sessions.
package aggregate

import (
	"math"
	"sort"
	"strings"

	"phone_mon/server/internal/model"
)

const (
	msPerMinute = 60 * 1000
	// maxBuckets caps bucket allocation while covering 31 days at 1-minute resolution (44,640).
	maxBuckets = 50000
	// checkinLeewayMs grants 5 minutes of jitter leeway before flagging a missed check-in.
	checkinLeewayMs = 5 * msPerMinute
)

type interval struct {
	start int64
	end   int64
}

// Bucket holds aggregated durations and health status for one fixed time window.
type Bucket struct {
	StartMs             int64               `json:"start_ms"`
	EndMs               int64               `json:"end_ms"`
	ScreenOnMs          int64               `json:"screen_on_ms"`
	ForegroundMs        int64               `json:"foreground_ms"`
	PipMs               int64               `json:"pip_ms"`
	LockedMediaMs       int64               `json:"locked_media_ms"`
	HotspotMs           int64               `json:"hotspot_ms"`
	Status              string              `json:"status,omitempty"` // "alive", "degraded", "inactive", or "missing"
	HeartbeatCount      int                 `json:"heartbeat_count"`
	ServerCheckinCount  int                 `json:"server_checkin_count"`
	MissedCheckin       bool                `json:"missed_checkin,omitempty"`
	TamperEvents        []model.TamperEvent `json:"tamper_events,omitempty"`
	DisabledPermissions []string            `json:"disabled_permissions,omitempty"`
	Apps                map[string]int64    `json:"apps,omitempty"`
	PipApps             map[string]int64    `json:"pip_apps,omitempty"`
	LockedApps          map[string]int64    `json:"locked_apps,omitempty"`
	MediaTitles         []string            `json:"media_titles,omitempty"`
}

// AppTotal holds total duration for one application across the queried window.
type AppTotal struct {
	PackageName string `json:"package_name"`
	AppLabel    string `json:"app_label"`
	DurationMs  int64  `json:"duration_ms"`
}

// PipPairTotal holds total picture-in-picture duration for one app pair.
type PipPairTotal struct {
	PipPackage    string `json:"pip_package"`
	PipAppLabel   string `json:"pip_app_label"`
	UnderPackage  string `json:"under_package"`
	UnderAppLabel string `json:"under_app_label"`
	DurationMs    int64  `json:"duration_ms"`
}

// LockedMediaTotal holds total locked media duration per app and audio output.
type LockedMediaTotal struct {
	PackageName string `json:"package_name"`
	AppLabel    string `json:"app_label"`
	AudioOutput string `json:"audio_output"`
	DurationMs  int64  `json:"duration_ms"`
}

// DeviceTimelineSummary holds per-device bucketed usage and totals for multi-device swimlanes.
type DeviceTimelineSummary struct {
	DeviceID            string             `json:"device_id"`
	TotalScreenOnMs     int64              `json:"total_screen_on_ms"`
	TotalForegroundMs   int64              `json:"total_foreground_ms"`
	TotalPipMs          int64              `json:"total_pip_ms"`
	TotalLockedMediaMs  int64              `json:"total_locked_media_ms"`
	TotalHotspotMs      int64              `json:"total_hotspot_ms"`
	TotalHeartbeats     int                `json:"total_heartbeats"`
	TotalServerCheckins int                `json:"total_server_checkins"`
	TotalMissedCheckins int                `json:"total_missed_checkins"`
	TotalTamperEvents   int                `json:"total_tamper_events"`
	Buckets             []Bucket           `json:"buckets"`
	AppTotals           []AppTotal         `json:"app_totals"`
	PipTotals           []PipPairTotal     `json:"pip_totals"`
	LockedMediaTotals   []LockedMediaTotal `json:"locked_media_totals"`
}

// TimelineSummary contains bucketed usage data, health status, and totals for a time range.
type TimelineSummary struct {
	WindowStartMs       int64                   `json:"window_start_ms"`
	WindowEndMs         int64                   `json:"window_end_ms"`
	BucketMinutes       int                     `json:"bucket_minutes"`
	TotalScreenOnMs     int64                   `json:"total_screen_on_ms"`
	TotalForegroundMs   int64                   `json:"total_foreground_ms"`
	TotalPipMs          int64                   `json:"total_pip_ms"`
	TotalLockedMediaMs  int64                   `json:"total_locked_media_ms"`
	TotalHotspotMs      int64                   `json:"total_hotspot_ms"`
	TotalHeartbeats     int                     `json:"total_heartbeats"`
	TotalServerCheckins int                     `json:"total_server_checkins"`
	TotalMissedCheckins int                     `json:"total_missed_checkins"`
	TotalTamperEvents   int                     `json:"total_tamper_events"`
	AliveBuckets        int                     `json:"alive_buckets"`
	DegradedBuckets     int                     `json:"degraded_buckets"`
	InactiveBuckets     int                     `json:"inactive_buckets"`
	MissingBuckets      int                     `json:"missing_buckets"`
	Buckets             []Bucket                `json:"buckets"`
	AppTotals           []AppTotal              `json:"app_totals"`
	PipTotals           []PipPairTotal          `json:"pip_totals"`
	LockedMediaTotals   []LockedMediaTotal      `json:"locked_media_totals"`
	PipSessions         []model.PipSession      `json:"pip_sessions"`
	LockedSessions      []model.MediaSession    `json:"locked_media_sessions"`
	MediaSessions       []model.MediaSession    `json:"media_sessions"`
	HotspotSessions     []model.HotspotSession  `json:"hotspot_sessions"`
	TamperEvents        []model.TamperEvent     `json:"tamper_events"`
	DeviceTimelines     []DeviceTimelineSummary `json:"device_timelines,omitempty"`
}

// BuildDeviceTimelines constructs one per-device timeline summary for each device in deviceIDs
// when querying multiple devices. Single-device queries return nil.
func BuildDeviceTimelines(
	windowStartMs, windowEndMs int64,
	bucketMinutes int,
	nowMs int64,
	deviceIDs []string,
	irregularDeviceIDs []string,
	appSessions []model.AppSession,
	pipSessions []model.PipSession,
	mediaSessions []model.MediaSession,
	hotspotSessions []model.HotspotSession,
	heartbeats []model.Heartbeat,
	checkins []model.ServerCheckin,
	tamperEvents []model.TamperEvent,
) []DeviceTimelineSummary {
	if len(deviceIDs) <= 1 {
		return nil
	}
	irregularSet := make(map[string]bool, len(irregularDeviceIDs))
	for _, id := range irregularDeviceIDs {
		irregularSet[id] = true
	}

	appsByDev := make(map[string][]model.AppSession, len(deviceIDs))
	for _, s := range appSessions {
		appsByDev[s.DeviceID] = append(appsByDev[s.DeviceID], s)
	}
	pipsByDev := make(map[string][]model.PipSession, len(deviceIDs))
	for _, s := range pipSessions {
		pipsByDev[s.DeviceID] = append(pipsByDev[s.DeviceID], s)
	}
	mediaByDev := make(map[string][]model.MediaSession, len(deviceIDs))
	for _, s := range mediaSessions {
		mediaByDev[s.DeviceID] = append(mediaByDev[s.DeviceID], s)
	}
	hotspotsByDev := make(map[string][]model.HotspotSession, len(deviceIDs))
	for _, s := range hotspotSessions {
		hotspotsByDev[s.DeviceID] = append(hotspotsByDev[s.DeviceID], s)
	}
	hbsByDev := make(map[string][]model.Heartbeat, len(deviceIDs))
	for _, hb := range heartbeats {
		hbsByDev[hb.DeviceID] = append(hbsByDev[hb.DeviceID], hb)
	}
	checkinsByDev := make(map[string][]model.ServerCheckin, len(deviceIDs))
	for _, ck := range checkins {
		checkinsByDev[ck.DeviceID] = append(checkinsByDev[ck.DeviceID], ck)
	}
	tamperByDev := make(map[string][]model.TamperEvent, len(deviceIDs))
	for _, ev := range tamperEvents {
		tamperByDev[ev.DeviceID] = append(tamperByDev[ev.DeviceID], ev)
	}

	out := make([]DeviceTimelineSummary, 0, len(deviceIDs))
	for _, devID := range deviceIDs {
		var devIrregular []string
		if irregularSet[devID] {
			devIrregular = []string{devID}
		}
		sub := BuildTimeline(windowStartMs, windowEndMs, bucketMinutes, appsByDev[devID], pipsByDev[devID], mediaByDev[devID])
		AttachHotspot(&sub, hotspotsByDev[devID])
		AttachHealthWithOptions(&sub, hbsByDev[devID], checkinsByDev[devID], []string{devID}, devIrregular)
		AttachMissedCheckinsWithOptions(&sub, hbsByDev[devID], checkinsByDev[devID], nowMs, devIrregular)
		AttachTamperEvents(&sub, tamperByDev[devID])
		out = append(out, DeviceTimelineSummary{
			DeviceID:            devID,
			TotalScreenOnMs:     sub.TotalScreenOnMs,
			TotalForegroundMs:   sub.TotalForegroundMs,
			TotalPipMs:          sub.TotalPipMs,
			TotalLockedMediaMs:  sub.TotalLockedMediaMs,
			TotalHotspotMs:      sub.TotalHotspotMs,
			TotalHeartbeats:     sub.TotalHeartbeats,
			TotalServerCheckins: sub.TotalServerCheckins,
			TotalMissedCheckins: sub.TotalMissedCheckins,
			TotalTamperEvents:   sub.TotalTamperEvents,
			Buckets:             sub.Buckets,
			AppTotals:           sub.AppTotals,
			PipTotals:           sub.PipTotals,
			LockedMediaTotals:   sub.LockedMediaTotals,
		})
	}
	return out
}

// BuildTimeline splits raw sessions into fixed-width buckets and computes totals.
// BucketMinutes must be positive (for example 5 or 60).
func BuildTimeline(
	windowStartMs, windowEndMs int64,
	bucketMinutes int,
	appSessions []model.AppSession,
	pipSessions []model.PipSession,
	mediaSessions []model.MediaSession,
) TimelineSummary {
	if bucketMinutes <= 0 {
		bucketMinutes = 5
	}
	if int64(bucketMinutes) > math.MaxInt64/msPerMinute {
		return emptySummary(windowStartMs, windowEndMs, bucketMinutes)
	}
	if windowEndMs <= windowStartMs {
		return emptySummary(windowStartMs, windowEndMs, bucketMinutes)
	}

	span := uint64(windowEndMs) - uint64(windowStartMs)
	if span > math.MaxInt64 {
		return emptySummary(windowStartMs, windowEndMs, bucketMinutes)
	}

	bucketMs := int64(bucketMinutes) * msPerMinute
	ubucket := uint64(bucketMs)
	ucount := span / ubucket
	if span%ubucket != 0 {
		ucount++
	}
	if ucount == 0 || ucount > maxBuckets {
		return emptySummary(windowStartMs, windowEndMs, bucketMinutes)
	}

	count := int(ucount)
	buckets := make([]Bucket, count)
	for i := 0; i < count; i++ {
		bStart := windowStartMs + int64(i)*bucketMs
		bEnd := windowEndMs
		if windowEndMs-bStart > bucketMs {
			bEnd = bStart + bucketMs
		}
		buckets[i] = Bucket{
			StartMs: bStart,
			EndMs:   bEnd,
		}
	}

	labels := make(map[string]string)

	var screenOnIntervals []interval
	var fgAll []interval
	fgByPkg := make(map[string][]interval)

	for _, s := range appSessions {
		if s.AppLabel != "" {
			labels[s.PackageName] = s.AppLabel
		}
		clippedStart, clippedEnd, ok := clip(s.StartMs, s.EndMs, windowStartMs, windowEndMs)
		if !ok {
			continue
		}
		iv := interval{start: clippedStart, end: clippedEnd}
		if s.Category == "screen_on" {
			screenOnIntervals = append(screenOnIntervals, iv)
			continue
		}
		fgAll = append(fgAll, iv)
		fgByPkg[s.PackageName] = append(fgByPkg[s.PackageName], iv)
	}

	var totalScreenOnMs int64
	for _, iv := range mergeIntervals(screenOnIntervals) {
		totalScreenOnMs += iv.end - iv.start
		distribute(buckets, windowStartMs, bucketMs, iv.start, iv.end, func(b *Bucket, overlap int64) {
			b.ScreenOnMs += overlap
		})
	}

	var totalForegroundMs int64
	for _, iv := range mergeIntervals(fgAll) {
		totalForegroundMs += iv.end - iv.start
		distribute(buckets, windowStartMs, bucketMs, iv.start, iv.end, func(b *Bucket, overlap int64) {
			b.ForegroundMs += overlap
		})
	}

	appTotalMap := make(map[string]int64, len(fgByPkg))
	for pkg, ivs := range fgByPkg {
		var pkgTotal int64
		for _, iv := range mergeIntervals(ivs) {
			pkgTotal += iv.end - iv.start
			p := pkg
			distribute(buckets, windowStartMs, bucketMs, iv.start, iv.end, func(b *Bucket, overlap int64) {
				if b.Apps == nil {
					b.Apps = make(map[string]int64)
				}
				b.Apps[p] += overlap
			})
		}
		appTotalMap[pkg] = pkgTotal
	}

	type pipKey struct {
		pip   string
		under string
	}
	var pipAll []interval
	pipByPkg := make(map[string][]interval)
	pipByPair := make(map[pipKey][]interval)
	var clippedPip []model.PipSession

	for _, s := range pipSessions {
		if s.PipAppLabel != "" {
			labels[s.PipPackage] = s.PipAppLabel
		}
		if s.UnderPackage != "" && s.UnderAppLabel != "" {
			labels[s.UnderPackage] = s.UnderAppLabel
		}
		clippedStart, clippedEnd, ok := clip(s.StartMs, s.EndMs, windowStartMs, windowEndMs)
		if !ok {
			continue
		}
		iv := interval{start: clippedStart, end: clippedEnd}
		pipAll = append(pipAll, iv)
		pipByPkg[s.PipPackage] = append(pipByPkg[s.PipPackage], iv)
		key := pipKey{pip: s.PipPackage, under: s.UnderPackage}
		pipByPair[key] = append(pipByPair[key], iv)

		copySession := s
		copySession.StartMs = clippedStart
		copySession.EndMs = clippedEnd
		clippedPip = append(clippedPip, copySession)
	}

	var totalPipMs int64
	for _, iv := range mergeIntervals(pipAll) {
		totalPipMs += iv.end - iv.start
		distribute(buckets, windowStartMs, bucketMs, iv.start, iv.end, func(b *Bucket, overlap int64) {
			b.PipMs += overlap
		})
	}

	for pkg, ivs := range pipByPkg {
		p := pkg
		for _, iv := range mergeIntervals(ivs) {
			distribute(buckets, windowStartMs, bucketMs, iv.start, iv.end, func(b *Bucket, overlap int64) {
				if b.PipApps == nil {
					b.PipApps = make(map[string]int64)
				}
				b.PipApps[p] += overlap
			})
		}
	}

	pipTotalMap := make(map[pipKey]int64, len(pipByPair))
	for k, ivs := range pipByPair {
		pipTotalMap[k] = unionDuration(ivs)
	}

	type mediaKey struct {
		pkg    string
		output string
	}
	var lockedAll []interval
	lockedByPkg := make(map[string][]interval)
	lockedByKey := make(map[mediaKey][]interval)
	mediaTitleByEntry := make(map[string][]interval)
	var clippedLocked []model.MediaSession
	var clippedMedia []model.MediaSession

	for _, s := range mediaSessions {
		if s.AppLabel != "" {
			labels[s.PackageName] = s.AppLabel
		}
		clippedStart, clippedEnd, ok := clip(s.StartMs, s.EndMs, windowStartMs, windowEndMs)
		if !ok {
			continue
		}
		copySession := s
		copySession.StartMs = clippedStart
		copySession.EndMs = clippedEnd
		clippedMedia = append(clippedMedia, copySession)

		if titleEntry := formatMediaTitleEntry(labels, s); titleEntry != "" {
			mediaTitleByEntry[titleEntry] = append(mediaTitleByEntry[titleEntry], interval{start: clippedStart, end: clippedEnd})
		}

		if s.ScreenState != "locked" {
			continue
		}
		iv := interval{start: clippedStart, end: clippedEnd}
		lockedAll = append(lockedAll, iv)
		lockedByPkg[s.PackageName] = append(lockedByPkg[s.PackageName], iv)
		key := mediaKey{pkg: s.PackageName, output: s.AudioOutput}
		lockedByKey[key] = append(lockedByKey[key], iv)
		clippedLocked = append(clippedLocked, copySession)
	}

	if len(mediaTitleByEntry) > 0 {
		bucketTitleDurs := make([]map[string]int64, len(buckets))
		for title, ivs := range mediaTitleByEntry {
			t := title
			for _, iv := range mergeIntervals(ivs) {
				firstIdx := int((iv.start - windowStartMs) / bucketMs)
				lastIdx := int((iv.end - 1 - windowStartMs) / bucketMs)
				if firstIdx < 0 {
					firstIdx = 0
				}
				if lastIdx >= len(buckets) {
					lastIdx = len(buckets) - 1
				}
				for i := firstIdx; i <= lastIdx; i++ {
					oStart := iv.start
					if buckets[i].StartMs > oStart {
						oStart = buckets[i].StartMs
					}
					oEnd := iv.end
					if buckets[i].EndMs < oEnd {
						oEnd = buckets[i].EndMs
					}
					if oEnd > oStart {
						if bucketTitleDurs[i] == nil {
							bucketTitleDurs[i] = make(map[string]int64)
						}
						bucketTitleDurs[i][t] += oEnd - oStart
					}
				}
			}
		}
		for i, durMap := range bucketTitleDurs {
			if len(durMap) == 0 {
				continue
			}
			titles := make([]string, 0, len(durMap))
			for t := range durMap {
				titles = append(titles, t)
			}
			sort.Slice(titles, func(a, b int) bool {
				da, db := durMap[titles[a]], durMap[titles[b]]
				if da != db {
					return da > db
				}
				la, lb := strings.ToLower(titles[a]), strings.ToLower(titles[b])
				if la != lb {
					return la < lb
				}
				return titles[a] < titles[b]
			})
			buckets[i].MediaTitles = titles
		}
	}

	var totalLockedMediaMs int64
	for _, iv := range mergeIntervals(lockedAll) {
		totalLockedMediaMs += iv.end - iv.start
		distribute(buckets, windowStartMs, bucketMs, iv.start, iv.end, func(b *Bucket, overlap int64) {
			b.LockedMediaMs += overlap
		})
	}

	for pkg, ivs := range lockedByPkg {
		p := pkg
		for _, iv := range mergeIntervals(ivs) {
			distribute(buckets, windowStartMs, bucketMs, iv.start, iv.end, func(b *Bucket, overlap int64) {
				if b.LockedApps == nil {
					b.LockedApps = make(map[string]int64)
				}
				b.LockedApps[p] += overlap
			})
		}
	}

	lockedTotalMap := make(map[mediaKey]int64, len(lockedByKey))
	for k, ivs := range lockedByKey {
		lockedTotalMap[k] = unionDuration(ivs)
	}

	appTotals := make([]AppTotal, 0, len(appTotalMap))
	for pkg, dur := range appTotalMap {
		appTotals = append(appTotals, AppTotal{
			PackageName: pkg,
			AppLabel:    labelOrPkg(labels, pkg),
			DurationMs:  dur,
		})
	}
	sort.Slice(appTotals, func(i, j int) bool {
		if appTotals[i].DurationMs != appTotals[j].DurationMs {
			return appTotals[i].DurationMs > appTotals[j].DurationMs
		}
		return appTotals[i].PackageName < appTotals[j].PackageName
	})

	pipTotals := make([]PipPairTotal, 0, len(pipTotalMap))
	for k, dur := range pipTotalMap {
		underLabel := ""
		if k.under != "" {
			underLabel = labelOrPkg(labels, k.under)
		}
		pipTotals = append(pipTotals, PipPairTotal{
			PipPackage:    k.pip,
			PipAppLabel:   labelOrPkg(labels, k.pip),
			UnderPackage:  k.under,
			UnderAppLabel: underLabel,
			DurationMs:    dur,
		})
	}
	sort.Slice(pipTotals, func(i, j int) bool {
		if pipTotals[i].DurationMs != pipTotals[j].DurationMs {
			return pipTotals[i].DurationMs > pipTotals[j].DurationMs
		}
		if pipTotals[i].PipPackage != pipTotals[j].PipPackage {
			return pipTotals[i].PipPackage < pipTotals[j].PipPackage
		}
		return pipTotals[i].UnderPackage < pipTotals[j].UnderPackage
	})

	lockedTotals := make([]LockedMediaTotal, 0, len(lockedTotalMap))
	for k, dur := range lockedTotalMap {
		lockedTotals = append(lockedTotals, LockedMediaTotal{
			PackageName: k.pkg,
			AppLabel:    labelOrPkg(labels, k.pkg),
			AudioOutput: k.output,
			DurationMs:  dur,
		})
	}
	sort.Slice(lockedTotals, func(i, j int) bool {
		if lockedTotals[i].DurationMs != lockedTotals[j].DurationMs {
			return lockedTotals[i].DurationMs > lockedTotals[j].DurationMs
		}
		if lockedTotals[i].PackageName != lockedTotals[j].PackageName {
			return lockedTotals[i].PackageName < lockedTotals[j].PackageName
		}
		return lockedTotals[i].AudioOutput < lockedTotals[j].AudioOutput
	})

	if clippedPip == nil {
		clippedPip = []model.PipSession{}
	}
	if clippedLocked == nil {
		clippedLocked = []model.MediaSession{}
	}
	if clippedMedia == nil {
		clippedMedia = []model.MediaSession{}
	}

	return TimelineSummary{
		WindowStartMs:      windowStartMs,
		WindowEndMs:        windowEndMs,
		BucketMinutes:      bucketMinutes,
		TotalScreenOnMs:    totalScreenOnMs,
		TotalForegroundMs:  totalForegroundMs,
		TotalPipMs:         totalPipMs,
		TotalLockedMediaMs: totalLockedMediaMs,
		Buckets:            buckets,
		AppTotals:          appTotals,
		PipTotals:          pipTotals,
		LockedMediaTotals:  lockedTotals,
		PipSessions:        clippedPip,
		LockedSessions:     clippedLocked,
		MediaSessions:      clippedMedia,
		HotspotSessions:    []model.HotspotSession{},
	}
}

func emptySummary(windowStartMs, windowEndMs int64, bucketMinutes int) TimelineSummary {
	return TimelineSummary{
		WindowStartMs:     windowStartMs,
		WindowEndMs:       windowEndMs,
		BucketMinutes:     bucketMinutes,
		Buckets:           []Bucket{},
		AppTotals:         []AppTotal{},
		PipTotals:         []PipPairTotal{},
		LockedMediaTotals: []LockedMediaTotal{},
		PipSessions:       []model.PipSession{},
		LockedSessions:    []model.MediaSession{},
		MediaSessions:     []model.MediaSession{},
		HotspotSessions:   []model.HotspotSession{},
	}
}

func formatMediaTitleEntry(labels map[string]string, s model.MediaSession) string {
	if s.MediaTitle == "" && s.MediaArtist == "" {
		return ""
	}
	appName := s.AppLabel
	if appName == "" {
		appName = labelOrPkg(labels, s.PackageName)
	}
	track := s.MediaTitle
	if s.MediaArtist != "" {
		if track != "" {
			track += " — " + s.MediaArtist
		} else {
			track = s.MediaArtist
		}
	}
	if appName == "" {
		return track
	}
	return appName + ": " + track
}

func mergeIntervals(in []interval) []interval {
	if len(in) == 0 {
		return nil
	}
	sorted := make([]interval, len(in))
	copy(sorted, in)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].start != sorted[j].start {
			return sorted[i].start < sorted[j].start
		}
		return sorted[i].end < sorted[j].end
	})
	merged := make([]interval, 0, len(sorted))
	cur := sorted[0]
	for _, iv := range sorted[1:] {
		if iv.start <= cur.end {
			if iv.end > cur.end {
				cur.end = iv.end
			}
			continue
		}
		merged = append(merged, cur)
		cur = iv
	}
	merged = append(merged, cur)
	return merged
}

func unionDuration(in []interval) int64 {
	var total int64
	for _, iv := range mergeIntervals(in) {
		total += iv.end - iv.start
	}
	return total
}

func clip(start, end, winStart, winEnd int64) (int64, int64, bool) {
	if end <= winStart || start >= winEnd {
		return 0, 0, false
	}
	if start < winStart {
		start = winStart
	}
	if end > winEnd {
		end = winEnd
	}
	if end <= start {
		return 0, 0, false
	}
	return start, end, true
}

func distribute(buckets []Bucket, windowStartMs, bucketMs, startMs, endMs int64, add func(*Bucket, int64)) {
	firstIdx := int((startMs - windowStartMs) / bucketMs)
	lastIdx := int((endMs - 1 - windowStartMs) / bucketMs)
	if firstIdx < 0 {
		firstIdx = 0
	}
	if lastIdx >= len(buckets) {
		lastIdx = len(buckets) - 1
	}
	for i := firstIdx; i <= lastIdx; i++ {
		oStart := startMs
		if buckets[i].StartMs > oStart {
			oStart = buckets[i].StartMs
		}
		oEnd := endMs
		if buckets[i].EndMs < oEnd {
			oEnd = buckets[i].EndMs
		}
		if oEnd > oStart {
			add(&buckets[i], oEnd-oStart)
		}
	}
}

func labelOrPkg(labels map[string]string, pkg string) string {
	if lbl, ok := labels[pkg]; ok && lbl != "" {
		return lbl
	}
	return pkg
}

const heartbeatGraceMs = 5 * msPerMinute

// AttachHealth populates per-bucket heartbeat status, disabled permissions, and server check-in counts.
// Pass expectedDeviceIDs so assigned profile devices with zero heartbeats mark buckets as missing.
func AttachHealth(
	summary *TimelineSummary,
	heartbeats []model.Heartbeat,
	checkins []model.ServerCheckin,
	expectedDeviceIDs ...string,
) {
	AttachHealthWithOptions(summary, heartbeats, checkins, expectedDeviceIDs, nil)
}

// AttachHealthWithOptions populates per-bucket heartbeat status, disabled permissions, and server check-in counts.
// Devices listed in irregularDeviceIDs classify uncovered buckets as inactive instead of missing.
func AttachHealthWithOptions(
	summary *TimelineSummary,
	heartbeats []model.Heartbeat,
	checkins []model.ServerCheckin,
	expectedDeviceIDs []string,
	irregularDeviceIDs []string,
) {
	if summary == nil || len(summary.Buckets) == 0 {
		return
	}

	sortedHBs := make([]model.Heartbeat, len(heartbeats))
	copy(sortedHBs, heartbeats)
	sort.Slice(sortedHBs, func(i, j int) bool {
		return sortedHBs[i].TimestampMs < sortedHBs[j].TimestampMs
	})

	var totalHBs int
	for _, hb := range sortedHBs {
		if hb.TimestampMs >= summary.WindowStartMs && hb.TimestampMs < summary.WindowEndMs {
			totalHBs++
		}
	}
	var totalCheckins int
	for _, ck := range checkins {
		if ck.ReceivedAtMs >= summary.WindowStartMs && ck.ReceivedAtMs < summary.WindowEndMs {
			totalCheckins++
		}
	}
	summary.TotalHeartbeats = totalHBs
	summary.TotalServerCheckins = totalCheckins

	bucketMs := int64(summary.BucketMinutes) * msPerMinute
	if bucketMs <= 0 {
		bucketMs = 5 * msPerMinute
	}

	for _, hb := range sortedHBs {
		if hb.TimestampMs >= summary.WindowStartMs && hb.TimestampMs < summary.WindowEndMs {
			idx := int((hb.TimestampMs - summary.WindowStartMs) / bucketMs)
			if idx >= 0 && idx < len(summary.Buckets) {
				summary.Buckets[idx].HeartbeatCount++
			}
		}
	}
	for _, ck := range checkins {
		if ck.ReceivedAtMs >= summary.WindowStartMs && ck.ReceivedAtMs < summary.WindowEndMs {
			idx := int((ck.ReceivedAtMs - summary.WindowStartMs) / bucketMs)
			if idx >= 0 && idx < len(summary.Buckets) {
				summary.Buckets[idx].ServerCheckinCount++
			}
		}
	}

	devIndex := make(map[string]int, len(expectedDeviceIDs))
	for _, devID := range expectedDeviceIDs {
		if devID != "" {
			if _, ok := devIndex[devID]; !ok {
				devIndex[devID] = len(devIndex)
			}
		}
	}
	for _, hb := range sortedHBs {
		if hb.DeviceID != "" {
			if _, ok := devIndex[hb.DeviceID]; !ok {
				devIndex[hb.DeviceID] = len(devIndex)
			}
		}
	}
	irregularSet := make(map[string]struct{}, len(irregularDeviceIDs))
	for _, devID := range irregularDeviceIDs {
		if devID != "" {
			irregularSet[devID] = struct{}{}
			if _, ok := devIndex[devID]; !ok {
				devIndex[devID] = len(devIndex)
			}
		}
	}
	multiDevice := len(devIndex) > 1

	covered := make([]bool, len(summary.Buckets))
	inactive := make([]bool, len(summary.Buckets))
	var devCovered [][]bool
	var devInactive [][]bool
	if multiDevice {
		devCovered = make([][]bool, len(devIndex))
		devInactive = make([][]bool, len(devIndex))
		for d := range devCovered {
			devCovered[d] = make([]bool, len(summary.Buckets))
			devInactive[d] = make([]bool, len(summary.Buckets))
		}
	}
	disabledSets := make([]map[string]struct{}, len(summary.Buckets))

	hbsByDev := make(map[string][]model.Heartbeat)
	for _, hb := range sortedHBs {
		hbsByDev[hb.DeviceID] = append(hbsByDev[hb.DeviceID], hb)
	}

	for _, hb := range sortedHBs {
		intervalMin := hb.ReportIntervalMinutes
		if intervalMin <= 0 {
			intervalMin = model.DefaultReportIntervalMinutes
		}
		covStart := hb.TimestampMs - int64(intervalMin)*msPerMinute
		covEnd := hb.TimestampMs + heartbeatGraceMs
		clippedStart, clippedEnd, ok := clip(covStart, covEnd, summary.WindowStartMs, summary.WindowEndMs)
		if !ok {
			continue
		}
		disabled := disabledPermissions(hb)
		firstIdx := int((clippedStart - summary.WindowStartMs) / bucketMs)
		lastIdx := int((clippedEnd - 1 - summary.WindowStartMs) / bucketMs)
		if firstIdx < 0 {
			firstIdx = 0
		}
		if lastIdx >= len(summary.Buckets) {
			lastIdx = len(summary.Buckets) - 1
		}
		dIdx, hasDev := devIndex[hb.DeviceID]
		for i := firstIdx; i <= lastIdx; i++ {
			if multiDevice {
				if hasDev {
					devCovered[dIdx][i] = true
				}
			} else {
				covered[i] = true
			}
			if len(disabled) > 0 {
				if disabledSets[i] == nil {
					disabledSets[i] = make(map[string]struct{}, len(disabled))
				}
				for _, perm := range disabled {
					disabledSets[i][perm] = struct{}{}
				}
			}
		}
	}

	for devID, devHBs := range hbsByDev {
		dIdx, hasDev := devIndex[devID]
		for _, iv := range desktopInactiveIntervals(devHBs, summary.WindowEndMs) {
			clippedStart, clippedEnd, ok := clip(iv.start, iv.end, summary.WindowStartMs, summary.WindowEndMs)
			if !ok {
				continue
			}
			firstIdx := int((clippedStart - summary.WindowStartMs) / bucketMs)
			lastIdx := int((clippedEnd - 1 - summary.WindowStartMs) / bucketMs)
			if firstIdx < 0 {
				firstIdx = 0
			}
			if lastIdx >= len(summary.Buckets) {
				lastIdx = len(summary.Buckets) - 1
			}
			for i := firstIdx; i <= lastIdx; i++ {
				if multiDevice {
					if hasDev {
						devInactive[dIdx][i] = true
					}
				} else {
					inactive[i] = true
				}
			}
		}
	}

	for devID := range irregularSet {
		dIdx, hasDev := devIndex[devID]
		for i := range summary.Buckets {
			if multiDevice {
				if hasDev {
					devInactive[dIdx][i] = true
				}
			} else {
				inactive[i] = true
			}
		}
	}

	if multiDevice {
		for i := range summary.Buckets {
			allAccounted := true
			anyCovered := false
			for d := range devCovered {
				if devCovered[d][i] {
					anyCovered = true
				} else if !devInactive[d][i] {
					allAccounted = false
					break
				}
			}
			if allAccounted {
				if anyCovered {
					covered[i] = true
				} else {
					inactive[i] = true
				}
			}
		}
	}

	var alive, degraded, inactiveCount, missing int
	for i := range summary.Buckets {
		if covered[i] {
			if len(disabledSets[i]) > 0 {
				summary.Buckets[i].Status = "degraded"
				perms := make([]string, 0, len(disabledSets[i]))
				for p := range disabledSets[i] {
					perms = append(perms, p)
				}
				sort.Strings(perms)
				summary.Buckets[i].DisabledPermissions = perms
				degraded++
			} else {
				summary.Buckets[i].Status = "alive"
				alive++
			}
			continue
		}
		if inactive[i] {
			summary.Buckets[i].Status = "inactive"
			inactiveCount++
			continue
		}
		summary.Buckets[i].Status = "missing"
		missing++
	}
	summary.AliveBuckets = alive
	summary.DegradedBuckets = degraded
	summary.InactiveBuckets = inactiveCount
	summary.MissingBuckets = missing
}

func desktopInactiveIntervals(sortedDevHBs []model.Heartbeat, endBoundMs int64) []interval {
	var out []interval
	for i, hb := range sortedDevHBs {
		if !hb.IsDesktop() || !model.IsDesktopInactiveSource(hb.Source) {
			continue
		}
		ivStart := hb.TimestampMs
		ivEnd := endBoundMs
		if i+1 < len(sortedDevHBs) {
			nextHB := sortedDevHBs[i+1]
			if nextHB.TimestampMs < ivEnd {
				ivEnd = nextHB.TimestampMs
			}
		}
		if ivEnd > ivStart {
			out = append(out, interval{start: ivStart, end: ivEnd})
		}
	}
	return out
}

func disabledPermissions(hb model.Heartbeat) []string {
	var out []string
	if hb.IsDesktop() {
		if !hb.UsageAccessGranted {
			out = append(out, "session_monitor")
		}
		if !hb.NotificationAccessGranted {
			out = append(out, "media_helper")
		}
		if !hb.AccessibilityEnabled {
			out = append(out, "window_tracker")
		}
		if !hb.BatteryOptIgnored {
			out = append(out, "service_watchdog")
		}
		return out
	}
	if !hb.UsageAccessGranted {
		out = append(out, "usage")
	}
	if !hb.NotificationAccessGranted {
		out = append(out, "notifications")
	}
	if !hb.AccessibilityEnabled {
		out = append(out, "accessibility")
	}
	if !hb.BatteryOptIgnored {
		out = append(out, "battery_opt")
	}
	return out
}

// AttachMissedCheckins flags buckets where an expected periodic server check-in did not arrive
// within the device report interval plus a 5-minute leeway.
func AttachMissedCheckins(
	summary *TimelineSummary,
	heartbeats []model.Heartbeat,
	checkins []model.ServerCheckin,
	nowMs int64,
) {
	AttachMissedCheckinsWithOptions(summary, heartbeats, checkins, nowMs, nil)
}

// AttachMissedCheckinsWithOptions flags missed check-in buckets while skipping devices in irregularDeviceIDs.
func AttachMissedCheckinsWithOptions(
	summary *TimelineSummary,
	heartbeats []model.Heartbeat,
	checkins []model.ServerCheckin,
	nowMs int64,
	irregularDeviceIDs []string,
) {
	if summary == nil || len(summary.Buckets) == 0 || len(checkins) == 0 {
		return
	}
	bucketMs := int64(summary.BucketMinutes) * msPerMinute
	if bucketMs <= 0 {
		bucketMs = 5 * msPerMinute
	}

	horizonMs := summary.WindowEndMs
	if nowMs > 0 && nowMs < horizonMs {
		horizonMs = nowMs
	}
	if horizonMs <= summary.WindowStartMs {
		return
	}

	checkinsByDev := make(map[string][]model.ServerCheckin)
	for _, ck := range checkins {
		checkinsByDev[ck.DeviceID] = append(checkinsByDev[ck.DeviceID], ck)
	}
	hbsByDev := make(map[string][]model.Heartbeat)
	for _, hb := range heartbeats {
		hbsByDev[hb.DeviceID] = append(hbsByDev[hb.DeviceID], hb)
	}
	for devID := range hbsByDev {
		devHBs := hbsByDev[devID]
		sort.Slice(devHBs, func(i, j int) bool {
			return devHBs[i].TimestampMs < devHBs[j].TimestampMs
		})
		hbsByDev[devID] = devHBs
	}

	irregularSet := make(map[string]struct{}, len(irregularDeviceIDs))
	for _, devID := range irregularDeviceIDs {
		if devID != "" {
			irregularSet[devID] = struct{}{}
		}
	}

	devIDs := make([]string, 0, len(checkinsByDev))
	for devID := range checkinsByDev {
		devIDs = append(devIDs, devID)
	}
	sort.Strings(devIDs)

	for _, devID := range devIDs {
		if _, irregular := irregularSet[devID]; irregular {
			continue
		}
		sorted := checkinsByDev[devID]
		sort.Slice(sorted, func(i, j int) bool {
			return sorted[i].ReceivedAtMs < sorted[j].ReceivedAtMs
		})

		devHBs := hbsByDev[devID]
		if len(devHBs) == 0 && devID != "" {
			devHBs = hbsByDev[""]
		}

		inactiveSpans := desktopInactiveIntervals(devHBs, horizonMs)
		findInactiveSpan := func(tsMs int64) (interval, bool) {
			for _, iv := range inactiveSpans {
				if tsMs >= iv.start && tsMs < iv.end {
					return iv, true
				}
			}
			return interval{}, false
		}

		markMissedRange := func(startCheckinMs, endBoundMs int64) {
			if endBoundMs <= startCheckinMs || endBoundMs <= summary.WindowStartMs {
				return
			}
			expectedIntervalMs := resolveExpectedIntervalMs(devHBs, startCheckinMs)
			if endBoundMs-startCheckinMs <= expectedIntervalMs+checkinLeewayMs {
				return
			}
			firstExpected := startCheckinMs + expectedIntervalMs
			if firstExpected < summary.WindowStartMs {
				diff := summary.WindowStartMs - firstExpected
				steps := diff / expectedIntervalMs
				firstExpected += steps * expectedIntervalMs
				if firstExpected < summary.WindowStartMs {
					firstExpected += expectedIntervalMs
				}
			}
			for expectedMs := firstExpected; expectedMs < horizonMs && expectedMs+checkinLeewayMs < endBoundMs; {
				if iv, ok := findInactiveSpan(expectedMs); ok {
					expectedIntervalMs = resolveExpectedIntervalMs(devHBs, iv.end)
					expectedMs = iv.end + expectedIntervalMs
					continue
				}
				idx := int((expectedMs - summary.WindowStartMs) / bucketMs)
				if idx >= 0 && idx < len(summary.Buckets) {
					summary.Buckets[idx].MissedCheckin = true
					summary.TotalMissedCheckins++
				}
				expectedMs += expectedIntervalMs
			}
		}

		for i := 0; i < len(sorted)-1; i++ {
			markMissedRange(sorted[i].ReceivedAtMs, sorted[i+1].ReceivedAtMs)
		}
		lastMs := sorted[len(sorted)-1].ReceivedAtMs
		if lastMs < horizonMs {
			markMissedRange(lastMs, horizonMs)
		}
	}
}

func resolveExpectedIntervalMs(sortedHBs []model.Heartbeat, atMs int64) int64 {
	expectedMin := model.DefaultReportIntervalMinutes
	for _, hb := range sortedHBs {
		if hb.TimestampMs > atMs {
			break
		}
		if hb.ReportIntervalMinutes >= 1 {
			expectedMin = hb.ReportIntervalMinutes
		}
	}
	return int64(expectedMin) * msPerMinute
}

// AttachTamperEvents places audit and integrity events into matching timeline buckets.
func AttachTamperEvents(summary *TimelineSummary, events []model.TamperEvent) {
	if summary == nil {
		return
	}
	if summary.TamperEvents == nil {
		summary.TamperEvents = []model.TamperEvent{}
	}
	if len(summary.Buckets) == 0 || len(events) == 0 {
		return
	}
	bucketMs := int64(summary.BucketMinutes) * msPerMinute
	if bucketMs <= 0 {
		bucketMs = 5 * msPerMinute
	}
	inWindow := make([]model.TamperEvent, 0, len(events))
	for _, ev := range events {
		if ev.TimestampMs < summary.WindowStartMs || ev.TimestampMs >= summary.WindowEndMs {
			continue
		}
		inWindow = append(inWindow, ev)
		idx := int((ev.TimestampMs - summary.WindowStartMs) / bucketMs)
		if idx >= 0 && idx < len(summary.Buckets) {
			summary.Buckets[idx].TamperEvents = append(summary.Buckets[idx].TamperEvents, ev)
		}
	}
	summary.TamperEvents = inWindow
	summary.TotalTamperEvents = len(inWindow)
}

// AttachHotspot distributes merged hotspot sessions across timeline buckets and computes total hotspot duration.
func AttachHotspot(summary *TimelineSummary, hotspotSessions []model.HotspotSession) {
	if summary == nil {
		return
	}
	if summary.HotspotSessions == nil {
		summary.HotspotSessions = []model.HotspotSession{}
	}
	if len(summary.Buckets) == 0 || len(hotspotSessions) == 0 {
		return
	}

	bucketMs := int64(summary.BucketMinutes) * msPerMinute
	if bucketMs <= 0 {
		bucketMs = 5 * msPerMinute
	}

	var intervals []interval
	clipped := make([]model.HotspotSession, 0, len(hotspotSessions))
	for _, s := range hotspotSessions {
		cStart, cEnd, ok := clip(s.StartMs, s.EndMs, summary.WindowStartMs, summary.WindowEndMs)
		if !ok {
			continue
		}
		intervals = append(intervals, interval{start: cStart, end: cEnd})
		cp := s
		cp.StartMs = cStart
		cp.EndMs = cEnd
		clipped = append(clipped, cp)
	}

	merged := mergeIntervals(intervals)
	summary.TotalHotspotMs = unionDuration(merged)
	summary.HotspotSessions = clipped
	for _, iv := range merged {
		distribute(summary.Buckets, summary.WindowStartMs, bucketMs, iv.start, iv.end, func(b *Bucket, overlap int64) {
			b.HotspotMs += overlap
		})
	}
}
