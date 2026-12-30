// Package httpapi serves the public ingest endpoint and the private dashboard API.
package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"math"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"phone_mon/server/internal/aggregate"
	"phone_mon/server/internal/apkrelease"
	"phone_mon/server/internal/clientrelease"
	"phone_mon/server/internal/deviceauth"
	"phone_mon/server/internal/model"
	"phone_mon/server/internal/storage"
)

const (
	headerDeviceID  = "X-PhoneMon-Device-Id"
	headerTimestamp = "X-PhoneMon-Timestamp"
	headerSeq       = "X-PhoneMon-Seq"
	headerSignature = "X-PhoneMon-Signature"

	pairingTokenTTLMs = 10 * 60 * 1000
	maxPairBodyBytes  = 64 * 1024
	unlockKeyID       = "unlock_v1"
)

// Config holds HTTP handler dependencies and routing options.
type Config struct {
	Store             storage.Store
	StaticFS          fs.FS
	IngestPrefix      string
	ClientCertHeader  string
	RequireCertHeader bool
	RequireDeviceSig  bool
	TrustedProxies    []netip.Prefix
	APKDir            string
	UpdatesDir        string
	Version           string
	Now               func() time.Time
}

// NewHandler constructs the root HTTP handler with separated ingest and dashboard routes.
func NewHandler(cfg Config) http.Handler {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	prefix := normalizePrefix(cfg.IngestPrefix)
	certHeader := strings.TrimSpace(cfg.ClientCertHeader)

	mux := http.NewServeMux()

	mux.HandleFunc("/healthz", handleHealthz(cfg.Store))

	apkDir := strings.TrimSpace(cfg.APKDir)
	updatesDir := strings.TrimSpace(cfg.UpdatesDir)
	if apkDir == "" && updatesDir != "" {
		apkDir = filepath.Join(updatesDir, "android")
	}

	// Public ingest routes intended for reverse proxy exposure behind mTLS.
	mux.HandleFunc(prefix+"/pair", requireStore(cfg.Store, handleIngestPair(cfg.Store, certHeader, cfg.RequireCertHeader, cfg.Now)))
	mux.HandleFunc(prefix+"/report", requireStore(cfg.Store, handleIngestReport(cfg.Store, certHeader, cfg.RequireCertHeader, cfg.RequireDeviceSig, cfg.Now)))
	mux.HandleFunc(prefix+"/ping", requireStore(cfg.Store, handleIngestPing(cfg.Store, certHeader, cfg.RequireCertHeader, cfg.RequireDeviceSig, cfg.Now)))
	mux.HandleFunc(prefix+"/app/latest", requireStore(cfg.Store, handleIngestAppLatest(cfg.Store, certHeader, cfg.RequireCertHeader, cfg.RequireDeviceSig, apkDir, cfg.Now)))
	mux.HandleFunc(prefix+"/app/download", requireStore(cfg.Store, handleIngestAppDownload(cfg.Store, certHeader, cfg.RequireCertHeader, cfg.RequireDeviceSig, apkDir, cfg.Now)))
	mux.HandleFunc(prefix+"/client/{target}/latest", requireStore(cfg.Store, handleIngestClientLatest(cfg.Store, certHeader, cfg.RequireCertHeader, cfg.RequireDeviceSig, updatesDir, cfg.Now)))
	mux.HandleFunc(prefix+"/client/{target}/download/{artifact}", requireStore(cfg.Store, handleIngestClientDownload(cfg.Store, certHeader, cfg.RequireCertHeader, cfg.RequireDeviceSig, updatesDir, cfg.Now)))

	// Private dashboard API routes intended for LAN-only access.
	mux.HandleFunc("/api/v1/version", handleVersion(cfg.Version, apkDir, updatesDir))
	mux.HandleFunc("/api/v1/downloads", handleDashboardDownloads(apkDir, updatesDir))
	mux.HandleFunc("/api/v1/downloads/android", handleDashboardDownloadAndroid(apkDir))
	mux.HandleFunc("/api/v1/downloads/{target}/{artifact}", handleDashboardDownloadClient(updatesDir))
	mux.HandleFunc("/api/v1/devices", requireStore(cfg.Store, handleDevices(cfg.Store)))
	mux.HandleFunc("/api/v1/devices/rename", requireStore(cfg.Store, handleRenameDevice(cfg.Store)))
	mux.HandleFunc("/api/v1/devices/profile", requireStore(cfg.Store, handleAssignDeviceProfile(cfg.Store)))
	mux.HandleFunc("/api/v1/devices/checkin-mode", requireStore(cfg.Store, handleSetDeviceCheckinMode(cfg.Store)))
	mux.HandleFunc("/api/v1/devices/report-interval", requireStore(cfg.Store, handleSetDeviceReportInterval(cfg.Store)))
	mux.HandleFunc("/api/v1/devices/pairing", requireStore(cfg.Store, handleRevokeDevicePairing(cfg.Store)))
	mux.HandleFunc("/api/v1/pairing/start", requireStore(cfg.Store, handleStartPairing(cfg.Store, cfg.Now)))
	mux.HandleFunc("/api/v1/unlock/start", requireStore(cfg.Store, handleStartUnlock(cfg.Store, cfg.Now)))
	mux.HandleFunc("/api/v1/tamper", requireStore(cfg.Store, handleListTamperEvents(cfg.Store)))
	mux.HandleFunc("/api/v1/profiles", requireStore(cfg.Store, handleProfiles(cfg.Store, cfg.Now)))
	mux.HandleFunc("/api/v1/timeline", requireStore(cfg.Store, handleTimeline(cfg.Store, cfg.Now)))

	if cfg.StaticFS != nil {
		mux.Handle("/", http.FileServer(http.FS(cfg.StaticFS)))
	}

	return securityHeaders(trustedProxyProtect(cfg.TrustedProxies, csrfProtect(cfg.TrustedProxies, mux)))
}

type versionResponse struct {
	Version        string            `json:"version"`
	ClientVersions map[string]string `json:"client_versions,omitempty"`
}

func handleVersion(buildVersion, apkDir, updatesDir string) http.HandlerFunc {
	trimmed := strings.TrimSpace(buildVersion)
	targets := []string{"linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64"}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		clientVersions := make(map[string]string)
		if rel, err := apkrelease.ResolveLatest(apkDir); err == nil && strings.TrimSpace(rel.Version) != "" {
			clientVersions["android"] = strings.TrimSpace(rel.Version)
		}
		for _, target := range targets {
			rel, err := clientrelease.ResolveLatest(updatesDir, target)
			if err != nil || strings.TrimSpace(rel.Version) == "" {
				continue
			}
			platform, _, _ := strings.Cut(target, "-")
			if platform == "" {
				continue
			}
			if _, exists := clientVersions[platform]; !exists {
				clientVersions[platform] = strings.TrimSpace(rel.Version)
			}
		}
		resp := versionResponse{Version: trimmed}
		if len(clientVersions) > 0 {
			resp.ClientVersions = clientVersions
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

type dashboardAndroidDownload struct {
	Version     string `json:"version"`
	Filename    string `json:"filename"`
	SizeBytes   int64  `json:"size_bytes"`
	SHA256      string `json:"sha256"`
	DownloadURL string `json:"download_url"`
}

type dashboardClientArtifact struct {
	Name        string `json:"name"`
	Filename    string `json:"filename"`
	SizeBytes   int64  `json:"size_bytes"`
	SHA256      string `json:"sha256"`
	DownloadURL string `json:"download_url"`
}

type dashboardClientRelease struct {
	Version   string                    `json:"version"`
	Target    string                    `json:"target"`
	Artifacts []dashboardClientArtifact `json:"artifacts"`
}

type dashboardDownloadsResponse struct {
	Android *dashboardAndroidDownload `json:"android,omitempty"`
	Clients []dashboardClientRelease  `json:"clients"`
}

func handleDashboardDownloads(apkDir, updatesDir string) http.HandlerFunc {
	targets := []string{"linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64"}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		resp := dashboardDownloadsResponse{
			Clients: make([]dashboardClientRelease, 0, len(targets)),
		}
		if rel, err := apkrelease.ResolveLatest(apkDir); err == nil {
			resp.Android = &dashboardAndroidDownload{
				Version:     rel.Version,
				Filename:    rel.Filename,
				SizeBytes:   rel.SizeBytes,
				SHA256:      rel.SHA256,
				DownloadURL: "/api/v1/downloads/android",
			}
		} else if !errors.Is(err, apkrelease.ErrNotAvailable) {
			log.Printf("dashboard list android download failed: %v", err)
		}
		for _, target := range targets {
			rel, err := clientrelease.ResolveLatest(updatesDir, target)
			if err != nil {
				if !errors.Is(err, clientrelease.ErrNotAvailable) {
					log.Printf("dashboard list client download (%s) failed: %v", target, err)
				}
				continue
			}
			arts := make([]dashboardClientArtifact, 0, len(rel.Artifacts)+1)
			if rel.Bundle != nil {
				arts = append(arts, dashboardClientArtifact{
					Name:        rel.Bundle.Name,
					Filename:    rel.Bundle.Filename,
					SizeBytes:   rel.Bundle.SizeBytes,
					SHA256:      rel.Bundle.SHA256,
					DownloadURL: "/api/v1/downloads/" + target + "/bundle",
				})
			}
			for _, a := range rel.Artifacts {
				arts = append(arts, dashboardClientArtifact{
					Name:        a.Name,
					Filename:    a.Filename,
					SizeBytes:   a.SizeBytes,
					SHA256:      a.SHA256,
					DownloadURL: "/api/v1/downloads/" + target + "/" + a.Name,
				})
			}
			resp.Clients = append(resp.Clients, dashboardClientRelease{
				Version:   rel.Version,
				Target:    rel.Target,
				Artifacts: arts,
			})
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func handleDashboardDownloadAndroid(apkDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		rel, err := apkrelease.ResolveLatest(apkDir)
		if err != nil {
			if errors.Is(err, apkrelease.ErrNotAvailable) {
				writeJSONError(w, http.StatusNotFound, "no android update is available")
				return
			}
			log.Printf("dashboard resolve android download failed: %v", err)
			writeJSONError(w, http.StatusInternalServerError, "server failed to resolve android update")
			return
		}
		streamFileDownload(w, rel.Path, "application/vnd.android.package-archive", rel.Filename, rel.SizeBytes, map[string]string{
			"X-PhoneMon-APK-Version": rel.Version,
			"X-PhoneMon-APK-SHA256":  rel.SHA256,
		})
	}
}

func handleDashboardDownloadClient(updatesDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		target := strings.TrimSpace(r.PathValue("target"))
		artifactName := strings.TrimSpace(r.PathValue("artifact"))
		var (
			rel clientrelease.Release
			art clientrelease.Artifact
			err error
		)
		if artifactName == "bundle" {
			rel, art, err = clientrelease.ResolveBundle(updatesDir, target)
		} else {
			rel, art, err = clientrelease.ResolveArtifact(updatesDir, target, artifactName)
		}
		if err != nil {
			if errors.Is(err, clientrelease.ErrInvalidTarget) || errors.Is(err, clientrelease.ErrInvalidArtifact) {
				writeJSONError(w, http.StatusBadRequest, "unsupported client target or artifact")
				return
			}
			if errors.Is(err, clientrelease.ErrNotAvailable) {
				writeJSONError(w, http.StatusNotFound, "no client update is available")
				return
			}
			log.Printf("dashboard resolve client download (%s/%s) failed: %v", target, artifactName, err)
			writeJSONError(w, http.StatusInternalServerError, "server failed to resolve client artifact")
			return
		}
		streamFileDownload(w, art.Path, "application/octet-stream", art.Filename, art.SizeBytes, map[string]string{
			"X-PhoneMon-Client-Version":  rel.Version,
			"X-PhoneMon-Artifact-SHA256": art.SHA256,
		})
	}
}

func streamFileDownload(w http.ResponseWriter, filePath, contentType, filename string, sizeBytes int64, extraHeaders map[string]string) {
	linfo, err := os.Lstat(filePath)
	if err != nil {
		log.Printf("stat download file failed: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "server failed to open download file")
		return
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		log.Printf("download file %q is not a regular file", filePath)
		writeJSONError(w, http.StatusInternalServerError, "server failed to open download file")
		return
	}

	f, err := openNoFollowReadOnly(filePath)
	if err != nil {
		log.Printf("open download file failed: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "server failed to open download file")
		return
	}
	defer func() {
		// Ignore close error on this read-only file handle because streaming already completed.
		_ = f.Close()
	}()

	info, err := f.Stat()
	if err != nil {
		log.Printf("stat open download file failed: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "server failed to open download file")
		return
	}
	if !info.Mode().IsRegular() {
		log.Printf("open download file %q is not a regular file", filePath)
		writeJSONError(w, http.StatusInternalServerError, "server failed to open download file")
		return
	}
	if info.Size() != sizeBytes {
		log.Printf("download file %q size changed from %d to %d", filePath, sizeBytes, info.Size())
		writeJSONError(w, http.StatusInternalServerError, "server failed to open download file")
		return
	}

	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Now().Add(2 * time.Minute)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		log.Printf("set download write deadline failed: %v", err)
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Content-Length", strconv.FormatInt(sizeBytes, 10))
	w.Header().Set("Cache-Control", "no-store")
	for k, v := range extraHeaders {
		w.Header().Set(k, v)
	}
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, io.LimitReader(f, sizeBytes)); err != nil {
		log.Printf("stream download file failed: %v", err)
	}
}

func handleHealthz(store storage.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET or HEAD method")
			return
		}
		if store == nil {
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "error"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := store.Ping(ctx); err != nil {
			if r.Method == http.MethodHead {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "error"})
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

// requireStore fails closed with HTTP 503 when a handler has no storage backend.
func requireStore(store storage.Store, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if store == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "storage backend is unavailable")
			return
		}
		next(w, r)
	}
}

func normalizePrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/ingest/v1"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimRight(p, "/")
}

func handleIngestPing(
	store storage.Store,
	certHeader string,
	requireCert bool,
	requireDeviceSig bool,
	now func() time.Time,
) http.HandlerFunc {
	// Keep pre-pairing connectivity checks open for unpaired devices even when requireDeviceSig is true.
	_ = requireDeviceSig
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		if store == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "storage backend is unavailable")
			return
		}
		cn, errStatus, errMsg := extractClientCertCN(r, certHeader, requireCert)
		if errStatus != 0 {
			writeJSONError(w, errStatus, errMsg)
			return
		}
		deviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
		if deviceID != "" && !model.ValidDeviceID(deviceID) {
			writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		nowMs := now().UnixMilli()
		var (
			hasPhoneTime       bool
			phoneTimeMs        int64
			clockDriftDetected bool
		)
		rawClientTime := strings.TrimSpace(r.URL.Query().Get("phone_time_ms"))
		if rawClientTime == "" {
			rawClientTime = strings.TrimSpace(r.URL.Query().Get("client_time_ms"))
		}
		if rawClientTime != "" {
			parsed, err := strconv.ParseInt(rawClientTime, 10, 64)
			if err != nil || parsed <= 0 {
				writeJSONError(w, http.StatusBadRequest, "phone_time_ms must be a positive integer")
				return
			}
			hasPhoneTime = true
			phoneTimeMs = parsed
		}

		if status, msg := checkDuplicateAuthHeaders(r); status != 0 {
			writeJSONError(w, status, msg)
			return
		}

		hdrDeviceID := strings.TrimSpace(r.Header.Get(headerDeviceID))
		hasAnySigHeader := len(r.Header.Values(headerDeviceID)) > 0 ||
			len(r.Header.Values(headerTimestamp)) > 0 ||
			len(r.Header.Values(headerSeq)) > 0 ||
			len(r.Header.Values(headerSignature)) > 0

		resolvedDeviceID := deviceID
		if resolvedDeviceID == "" && hdrDeviceID != "" && model.ValidDeviceID(hdrDeviceID) {
			resolvedDeviceID = hdrDeviceID
		}
		if resolvedDeviceID == "" && cn != "" && store != nil {
			foundID, err := store.ResolveDeviceByCertCN(r.Context(), cn)
			if err == nil {
				resolvedDeviceID = foundID
			} else if !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, storage.ErrAmbiguousDevice) {
				writeJSONError(w, http.StatusInternalServerError, "server failed to resolve device")
				return
			}
		}

		pairedVerified := false
		var signedSeq uint64
		if hasAnySigHeader {
			if deviceID != "" && hdrDeviceID != "" && deviceID != hdrDeviceID {
				recordTamperBestEffort(r, store, deviceID, "ping_device_mismatch", "ping query device_id differs from header device_id", nowMs)
				writeJSONError(w, http.StatusUnauthorized, "signed device_id does not match query")
				return
			}
			sigDevID := hdrDeviceID
			if sigDevID == "" {
				sigDevID = resolvedDeviceID
			}
			if !model.ValidDeviceID(sigDevID) {
				recordTamperBestEffort(r, store, auditDeviceID(resolvedDeviceID, cn), "sig_invalid_device", "signed ping omits a valid device_id", nowMs)
				writeJSONError(w, http.StatusUnauthorized, "signed ping omits a valid device_id")
				return
			}
			seq, _, errStatus, errMsg := verifySignedRequest(r, store, sigDevID, nil, nowMs)
			if errStatus != 0 {
				writeJSONError(w, errStatus, errMsg)
				return
			}
			signedSeq = seq
			pairedVerified = true
			deviceID = sigDevID
			resolvedDeviceID = sigDevID
		} else if resolvedDeviceID != "" {
			_, keyErr := store.GetDeviceKey(r.Context(), resolvedDeviceID)
			if keyErr == nil {
				recordTamperBestEffort(r, store, resolvedDeviceID, "ping_unsigned", "paired device sent unsigned ping", nowMs)
				writeJSONError(w, http.StatusUnauthorized, "paired device requires a signed ping")
				return
			}
			if !errors.Is(keyErr, storage.ErrNotFound) {
				writeJSONError(w, http.StatusInternalServerError, "server failed to load device key")
				return
			}
		}
		if store != nil {
			var err error
			if pairedVerified {
				err = store.RecordSignedServerCheckin(r.Context(), deviceID, "ping", cn, nowMs, signedSeq)
			} else {
				err = store.RecordServerCheckin(r.Context(), deviceID, "ping", cn, nowMs)
			}
			if err != nil {
				if errors.Is(err, storage.ErrSequenceReplay) {
					recordTamperBestEffort(r, store, deviceID, "ping_seq_replay", "ping sequence number is not newer than last accepted sequence", nowMs)
					writeJSONError(w, http.StatusConflict, "request sequence number repeats or decreases")
					return
				}
				if errors.Is(err, storage.ErrNotFound) {
					recordTamperBestEffort(r, store, deviceID, "ping_unpaired", "device is not paired with a hardware key", nowMs)
					writeJSONError(w, http.StatusUnauthorized, "device is not paired")
					return
				}
				if errors.Is(err, storage.ErrDeviceOwnerMismatch) {
					recordTamperBestEffort(r, store, deviceID, "ping_cert_mismatch", "client cert CN does not own device_id", nowMs)
					writeJSONError(w, http.StatusForbidden, "client certificate does not own device_id")
					return
				}
				writeJSONError(w, http.StatusInternalServerError, "server failed to record check-in")
				return
			}
		}
		if hasPhoneTime && !isWithinClockSkew(nowMs, phoneTimeMs, deviceauth.MaxClockSkewMs) {
			clockDriftDetected = true
			auditDev := auditDeviceID(resolvedDeviceID, cn)
			driftSec := (phoneTimeMs - nowMs) / 1000
			recordTamperBestEffort(
				r,
				store,
				auditDev,
				"ping_clock_drift",
				"phone clock drifted "+strconv.FormatInt(driftSec, 10)+"s from server time on ping",
				nowMs,
			)
		}
		resp := map[string]any{
			"status":               "ok",
			"server_time_ms":       nowMs,
			"client_cert_cn":       cn,
			"paired_verified":      pairedVerified,
			"clock_drift_detected": clockDriftDetected,
		}
		if pairedVerified && store != nil {
			if appVer := strings.TrimSpace(r.URL.Query().Get("app_version")); appVer != "" && len(appVer) <= 256 {
				if err := store.UpdateDeviceMetadata(r.Context(), deviceID, appVer, "", "", nowMs); err != nil && !errors.Is(err, storage.ErrNotFound) {
					log.Printf("phonemon: update ping app_version failed for device=%s: %v", deviceID, err)
				}
			}
			// Omit the optional unlock key on lookup failure because the ping already succeeded.
			if unlockPubB64, err := getUnlockPublicKeyB64(r, store, now); err == nil && unlockPubB64 != "" {
				resp["unlock_public_key_spki_b64"] = unlockPubB64
			}
			// Omit the optional report cursor on lookup failure because the ping already succeeded.
			if lastReportedPointMs, err := store.GetDeviceLastReportedPoint(r.Context(), deviceID); err == nil && lastReportedPointMs > 0 {
				resp["last_reported_point_ms"] = lastReportedPointMs
			}
		}
		if resolvedDeviceID != "" && store != nil {
			if configuredInterval, err := store.GetDeviceReportInterval(r.Context(), resolvedDeviceID); err == nil && configuredInterval > 0 {
				resp["report_interval_minutes"] = configuredInterval
			}
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func handleIngestAppLatest(
	store storage.Store,
	certHeader string,
	requireCert bool,
	requireDeviceSig bool,
	apkDir string,
	now func() time.Time,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		if !authenticateIngestAppRequest(w, r, store, certHeader, requireCert, requireDeviceSig, "app_latest", now) {
			return
		}
		rel, err := apkrelease.ResolveLatest(apkDir)
		if err != nil {
			if errors.Is(err, apkrelease.ErrNotAvailable) {
				writeJSONError(w, http.StatusNotFound, "no android update is available")
				return
			}
			log.Printf("resolve android update failed: %v", err)
			writeJSONError(w, http.StatusInternalServerError, "server failed to resolve android update")
			return
		}
		writeJSON(w, http.StatusOK, rel)
	}
}

func handleIngestAppDownload(
	store storage.Store,
	certHeader string,
	requireCert bool,
	requireDeviceSig bool,
	apkDir string,
	now func() time.Time,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		if !authenticateIngestAppRequest(w, r, store, certHeader, requireCert, requireDeviceSig, "app_download", now) {
			return
		}
		rel, err := apkrelease.ResolveLatest(apkDir)
		if err != nil {
			if errors.Is(err, apkrelease.ErrNotAvailable) {
				writeJSONError(w, http.StatusNotFound, "no android update is available")
				return
			}
			log.Printf("resolve android update for download failed: %v", err)
			writeJSONError(w, http.StatusInternalServerError, "server failed to resolve android update")
			return
		}

		streamFileDownload(w, rel.Path, "application/vnd.android.package-archive", rel.Filename, rel.SizeBytes, map[string]string{
			"X-PhoneMon-APK-Version": rel.Version,
			"X-PhoneMon-APK-SHA256":  rel.SHA256,
		})
	}
}

func handleIngestClientLatest(
	store storage.Store,
	certHeader string,
	requireCert bool,
	requireDeviceSig bool,
	updatesDir string,
	now func() time.Time,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		if !authenticateIngestAppRequest(w, r, store, certHeader, requireCert, requireDeviceSig, "client_latest", now) {
			return
		}
		target := strings.TrimSpace(r.PathValue("target"))
		rel, err := clientrelease.ResolveLatest(updatesDir, target)
		if err != nil {
			if errors.Is(err, clientrelease.ErrInvalidTarget) {
				writeJSONError(w, http.StatusBadRequest, "unsupported client target")
				return
			}
			if errors.Is(err, clientrelease.ErrNotAvailable) {
				writeJSONError(w, http.StatusNotFound, "no client update is available")
				return
			}
			log.Printf("resolve client update (%s) failed: %v", target, err)
			writeJSONError(w, http.StatusInternalServerError, "server failed to resolve client update")
			return
		}
		writeJSON(w, http.StatusOK, rel)
	}
}

func handleIngestClientDownload(
	store storage.Store,
	certHeader string,
	requireCert bool,
	requireDeviceSig bool,
	updatesDir string,
	now func() time.Time,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		if !authenticateIngestAppRequest(w, r, store, certHeader, requireCert, requireDeviceSig, "client_download", now) {
			return
		}
		target := strings.TrimSpace(r.PathValue("target"))
		artifactName := strings.TrimSpace(r.PathValue("artifact"))
		rel, art, err := clientrelease.ResolveArtifact(updatesDir, target, artifactName)
		if err != nil {
			if errors.Is(err, clientrelease.ErrInvalidTarget) || errors.Is(err, clientrelease.ErrInvalidArtifact) {
				writeJSONError(w, http.StatusBadRequest, "unsupported client target or artifact")
				return
			}
			if errors.Is(err, clientrelease.ErrNotAvailable) {
				writeJSONError(w, http.StatusNotFound, "no client update is available")
				return
			}
			log.Printf("resolve client artifact (%s/%s) failed: %v", target, artifactName, err)
			writeJSONError(w, http.StatusInternalServerError, "server failed to resolve client artifact")
			return
		}

		streamFileDownload(w, art.Path, "application/octet-stream", art.Filename, art.SizeBytes, map[string]string{
			"X-PhoneMon-Client-Version":  rel.Version,
			"X-PhoneMon-Artifact-SHA256": art.SHA256,
		})
	}
}

func authenticateIngestAppRequest(
	w http.ResponseWriter,
	r *http.Request,
	store storage.Store,
	certHeader string,
	requireCert bool,
	requireDeviceSig bool,
	endpoint string,
	now func() time.Time,
) bool {
	if store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "storage backend is unavailable")
		return false
	}
	cn, errStatus, errMsg := extractClientCertCN(r, certHeader, requireCert)
	if errStatus != 0 {
		writeJSONError(w, errStatus, errMsg)
		return false
	}
	deviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
	if deviceID != "" && !model.ValidDeviceID(deviceID) {
		writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
		return false
	}
	if status, msg := checkDuplicateAuthHeaders(r); status != 0 {
		writeJSONError(w, status, msg)
		return false
	}

	nowMs := now().UnixMilli()
	hdrDeviceID := strings.TrimSpace(r.Header.Get(headerDeviceID))
	hasAnySigHeader := len(r.Header.Values(headerDeviceID)) > 0 ||
		len(r.Header.Values(headerTimestamp)) > 0 ||
		len(r.Header.Values(headerSeq)) > 0 ||
		len(r.Header.Values(headerSignature)) > 0

	resolvedDeviceID := deviceID
	if resolvedDeviceID == "" && hdrDeviceID != "" && model.ValidDeviceID(hdrDeviceID) {
		resolvedDeviceID = hdrDeviceID
	}
	if resolvedDeviceID == "" && cn != "" {
		foundID, err := store.ResolveDeviceByCertCN(r.Context(), cn)
		if err == nil {
			resolvedDeviceID = foundID
		} else if !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, storage.ErrAmbiguousDevice) {
			writeJSONError(w, http.StatusInternalServerError, "server failed to resolve device")
			return false
		}
	}

	if hasAnySigHeader {
		if deviceID != "" && hdrDeviceID != "" && deviceID != hdrDeviceID {
			recordTamperBestEffort(r, store, deviceID, endpoint+"_device_mismatch", "query device_id differs from header device_id", nowMs)
			writeJSONError(w, http.StatusUnauthorized, "signed device_id does not match query")
			return false
		}
		sigDevID := hdrDeviceID
		if sigDevID == "" {
			sigDevID = resolvedDeviceID
		}
		if !model.ValidDeviceID(sigDevID) {
			recordTamperBestEffort(r, store, auditDeviceID(resolvedDeviceID, cn), "sig_invalid_device", "signed update request omits a valid device_id", nowMs)
			writeJSONError(w, http.StatusUnauthorized, "signed update request omits a valid device_id")
			return false
		}
		seq, _, errStatus, errMsg := verifySignedRequest(r, store, sigDevID, nil, nowMs)
		if errStatus != 0 {
			writeJSONError(w, errStatus, errMsg)
			return false
		}
		if err := store.RecordSignedServerCheckin(r.Context(), sigDevID, endpoint, cn, nowMs, seq); err != nil {
			if errors.Is(err, storage.ErrSequenceReplay) {
				recordTamperBestEffort(r, store, sigDevID, endpoint+"_seq_replay", "update request sequence number is not newer than last accepted sequence", nowMs)
				writeJSONError(w, http.StatusConflict, "request sequence number repeats or decreases")
				return false
			}
			if errors.Is(err, storage.ErrNotFound) {
				recordTamperBestEffort(r, store, sigDevID, endpoint+"_unpaired", "device is not paired with a hardware key", nowMs)
				writeJSONError(w, http.StatusUnauthorized, "device is not paired")
				return false
			}
			if errors.Is(err, storage.ErrDeviceOwnerMismatch) {
				recordTamperBestEffort(r, store, sigDevID, endpoint+"_cert_mismatch", "client cert CN does not own device_id", nowMs)
				writeJSONError(w, http.StatusForbidden, "client certificate does not own device_id")
				return false
			}
			writeJSONError(w, http.StatusInternalServerError, "server failed to record check-in")
			return false
		}
		return true
	}

	if requireDeviceSig {
		recordTamperBestEffort(r, store, auditDeviceID(resolvedDeviceID, cn), endpoint+"_unsigned", "update request lacks device signature headers", nowMs)
		writeJSONError(w, http.StatusUnauthorized, "update endpoint requires a signed request")
		return false
	}
	if resolvedDeviceID != "" && store != nil {
		_, keyErr := store.GetDeviceKey(r.Context(), resolvedDeviceID)
		if keyErr == nil {
			recordTamperBestEffort(r, store, resolvedDeviceID, endpoint+"_unsigned", "paired device sent unsigned update request", nowMs)
			writeJSONError(w, http.StatusUnauthorized, "paired device requires a signed update request")
			return false
		}
		if !errors.Is(keyErr, storage.ErrNotFound) {
			writeJSONError(w, http.StatusInternalServerError, "server failed to load device key")
			return false
		}
	}
	return true
}

func auditDeviceID(deviceID, cn string) string {
	if deviceID != "" {
		return deviceID
	}
	if cn != "" {
		return cn
	}
	return "unknown"
}

func handleIngestPair(
	store storage.Store,
	certHeader string,
	requireCert bool,
	now func() time.Time,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the POST method")
			return
		}
		cn, errStatus, errMsg := extractClientCertCN(r, certHeader, requireCert)
		if errStatus != 0 {
			writeJSONError(w, errStatus, errMsg)
			return
		}

		var req model.PairRequest
		if status, msg := decodeSingleJSON(w, r, maxPairBodyBytes, &req); status != 0 {
			writeJSONError(w, status, msg)
			return
		}
		req.DeviceID = strings.TrimSpace(req.DeviceID)
		req.DeviceLabel = strings.TrimSpace(req.DeviceLabel)
		req.PairingToken = strings.TrimSpace(req.PairingToken)
		req.AppVersion = strings.TrimSpace(req.AppVersion)
		req.Platform = strings.TrimSpace(req.Platform)
		req.DeviceClass = strings.TrimSpace(req.DeviceClass)
		if !model.ValidDeviceID(req.DeviceID) {
			writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		if len(req.DeviceLabel) > 128 {
			writeJSONError(w, http.StatusBadRequest, "device_label must not exceed 128 characters")
			return
		}
		if len(req.AppVersion) > 256 {
			writeJSONError(w, http.StatusBadRequest, "app_version must not exceed 256 bytes")
			return
		}
		switch req.Platform {
		case "", "android", "linux", "windows":
		default:
			writeJSONError(w, http.StatusBadRequest, "platform must be android, linux, or windows")
			return
		}
		switch req.DeviceClass {
		case "", "mobile", "desktop":
		default:
			writeJSONError(w, http.StatusBadRequest, "device_class must be mobile or desktop")
			return
		}
		if req.PairingToken == "" {
			writeJSONError(w, http.StatusBadRequest, "pairing_token is required")
			return
		}
		nowMs := now().UnixMilli()
		if !isWithinClockSkew(nowMs, req.TimestampMs, deviceauth.MaxClockSkewMs) {
			recordTamperBestEffort(r, store, req.DeviceID, "pair_clock_skew", "pairing timestamp outside allowed window", nowMs)
			writeJSONError(w, http.StatusUnauthorized, "pairing timestamp exceeds allowed clock skew")
			return
		}

		spkiDER, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.PublicKeySPKIB64))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "public_key_spki_b64 contains invalid base64")
			return
		}
		pubKey, err := deviceauth.ParseECDSAP256PublicKey(spkiDER)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		sigDER, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.SignatureB64))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "signature_b64 contains invalid base64")
			return
		}

		tokenHash := deviceauth.HashToken(req.PairingToken)
		spkiHash := deviceauth.SHA256Hex(spkiDER)
		canonical := deviceauth.CanonicalPairPayload(req.DeviceID, tokenHash, req.TimestampMs, spkiHash)
		if !deviceauth.VerifySignature(pubKey, canonical, sigDER) {
			recordTamperBestEffort(r, store, req.DeviceID, "pair_invalid_sig", "proof-of-possession signature failed", nowMs)
			writeJSONError(w, http.StatusUnauthorized, "pairing signature is invalid")
			return
		}

		attestJSON := ""
		if len(req.AttestationChainB64) > 0 && len(req.AttestationChainB64) <= 10 {
			// Leave attestation metadata empty on marshal failure because the chain is optional diagnostic data.
			if raw, err := json.Marshal(req.AttestationChainB64); err == nil {
				attestJSON = string(raw)
			}
		}

		unlockPubB64, err := getUnlockPublicKeyB64(r, store, now)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "server failed to load unlock key")
			return
		}

		fingerprint := deviceauth.KeyFingerprint(spkiDER)
		if err := store.CompletePairing(
			r.Context(),
			tokenHash,
			req.DeviceID,
			req.DeviceLabel,
			cn,
			spkiDER,
			fingerprint,
			req.HardwareBacked,
			attestJSON,
			nowMs,
		); err != nil {
			if errors.Is(err, storage.ErrInvalidPairingToken) {
				recordTamperBestEffort(r, store, req.DeviceID, "pair_invalid_token", "invalid, expired, or reused pairing token", nowMs)
				writeJSONError(w, http.StatusUnauthorized, "pairing token is invalid, expired, or used")
				return
			}
			if errors.Is(err, storage.ErrAlreadyPaired) {
				recordTamperBestEffort(r, store, req.DeviceID, "pair_already_paired", "re-pairing attempted on paired device", nowMs)
				writeJSONError(w, http.StatusConflict, "device is already paired")
				return
			}
			if errors.Is(err, storage.ErrDeviceOwnerMismatch) {
				recordTamperBestEffort(r, store, req.DeviceID, "pair_cert_mismatch", "client cert CN does not own device_id", nowMs)
				writeJSONError(w, http.StatusForbidden, "client certificate does not own device_id")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "server failed to complete pairing")
			return
		}

		if err := store.UpdateDeviceMetadata(r.Context(), req.DeviceID, req.AppVersion, req.Platform, req.DeviceClass, nowMs); err != nil && !errors.Is(err, storage.ErrNotFound) {
			log.Printf("phonemon: update paired device metadata failed for device=%s: %v", req.DeviceID, err)
		}

		lastReportedPointMs, err := store.GetDeviceLastReportedPoint(r.Context(), req.DeviceID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "server failed to load device report cursor")
			return
		}
		pairResp := map[string]any{
			"status":                     "paired",
			"device_id":                  req.DeviceID,
			"key_fingerprint":            fingerprint,
			"hardware_backed":            req.HardwareBacked,
			"unlock_public_key_spki_b64": unlockPubB64,
			"last_reported_point_ms":     lastReportedPointMs,
		}
		if configuredInterval, err := store.GetDeviceReportInterval(r.Context(), req.DeviceID); err == nil && configuredInterval > 0 {
			pairResp["report_interval_minutes"] = configuredInterval
		}
		writeJSON(w, http.StatusOK, pairResp)
	}
}

func handleIngestReport(
	store storage.Store,
	certHeader string,
	requireCert bool,
	requireDeviceSig bool,
	now func() time.Time,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the POST method")
			return
		}
		cn, errStatus, errMsg := extractClientCertCN(r, certHeader, requireCert)
		if errStatus != 0 {
			writeJSONError(w, errStatus, errMsg)
			return
		}

		body := http.MaxBytesReader(w, r.Body, model.MaxBatchBytes)
		defer func() {
			// Request body close errors do not affect an already decoded or rejected response.
			_ = body.Close()
		}()

		rawBody, err := io.ReadAll(body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeJSONError(w, http.StatusRequestEntityTooLarge, "request body exceeds the size limit")
				return
			}
			writeJSONError(w, http.StatusBadRequest, "server failed to read request body")
			return
		}

		dec := json.NewDecoder(bytes.NewReader(rawBody))
		dec.DisallowUnknownFields()

		var batch model.ReportBatch
		if err := dec.Decode(&batch); err != nil {
			writeJSONError(w, http.StatusBadRequest, "request body contains invalid JSON")
			return
		}
		if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "request body must contain one JSON object")
			return
		}
		if err := batch.Validate(); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}

		if status, msg := checkDuplicateAuthHeaders(r); status != 0 {
			writeJSONError(w, status, msg)
			return
		}

		nowMs := now().UnixMilli()
		needSig := requireDeviceSig
		if !needSig {
			_, keyErr := store.GetDeviceKey(r.Context(), batch.DeviceID)
			if keyErr == nil {
				needSig = true
			} else if !errors.Is(keyErr, storage.ErrNotFound) {
				writeJSONError(w, http.StatusInternalServerError, "server failed to load device key")
				return
			}
		}

		var (
			signedSeq uint64
			lastSeq   uint64
		)
		if needSig {
			seq, prevSeq, sigStatus, sigMsg := verifySignedRequest(r, store, batch.DeviceID, rawBody, nowMs)
			if sigStatus != 0 {
				writeJSONError(w, sigStatus, sigMsg)
				return
			}
			signedSeq = seq
			lastSeq = prevSeq
		}

		if cn != "" {
			existingCN, ownerErr := store.GetDeviceCertCN(r.Context(), batch.DeviceID)
			if ownerErr != nil && !errors.Is(ownerErr, storage.ErrNotFound) {
				writeJSONError(w, http.StatusInternalServerError, "server failed to load device owner")
				return
			}
			if ownerErr == nil && existingCN != "" && existingCN != cn {
				recordTamperBestEffort(r, store, batch.DeviceID, "report_cert_mismatch", "client cert CN does not own device_id", nowMs)
				writeJSONError(w, http.StatusForbidden, "client certificate does not own device_id")
				return
			}
		}
		if needSig && signedSeq <= lastSeq {
			recordTamperBestEffort(r, store, batch.DeviceID, "report_seq_replay", "sequence number is not newer than last accepted sequence", nowMs)
			writeJSONError(w, http.StatusConflict, "request sequence number repeats or decreases")
			return
		}

		if !isWithinClockSkew(nowMs, batch.SentAtMs, deviceauth.MaxClockSkewMs) {
			handleReportConflict(
				w, r, store, needSig, batch.DeviceID, signedSeq,
				"report_clock_drift",
				"report sent_at_ms differs from server time by more than 5 minutes",
				batch.IntegrityAlerts,
				nowMs,
				"report sent_at_ms exceeds 5-minute clock drift limit",
			)
			return
		}
		if batchHasFutureTimestamp(batch, nowMs+deviceauth.MaxClockSkewMs) {
			handleReportConflict(
				w, r, store, needSig, batch.DeviceID, signedSeq,
				"report_future_data",
				"report contains timestamps more than 5 minutes in the future",
				batch.IntegrityAlerts,
				nowMs,
				"report contains future data beyond the 5-minute limit",
			)
			return
		}

		var inserted bool
		if needSig {
			inserted, err = store.SaveSignedBatch(r.Context(), batch, cn, nowMs, signedSeq)
		} else {
			inserted, err = store.SaveBatch(r.Context(), batch, cn, nowMs)
		}
		if err != nil {
			if errors.Is(err, storage.ErrDeviceOwnerMismatch) {
				recordTamperBestEffort(r, store, batch.DeviceID, "report_cert_mismatch", "client cert CN does not own device_id", nowMs)
				writeJSONError(w, http.StatusForbidden, "client certificate does not own device_id")
				return
			}
			if errors.Is(err, storage.ErrSequenceReplay) {
				recordTamperBestEffort(r, store, batch.DeviceID, "report_seq_replay", "sequence number is not newer than last accepted sequence", nowMs)
				writeJSONError(w, http.StatusConflict, "request sequence number repeats or decreases")
				return
			}
			if errors.Is(err, storage.ErrBackdatedReport) {
				handleReportConflict(
					w, r, store, needSig, batch.DeviceID, signedSeq,
					"report_backdated_data",
					"report contains data older than the most recently reported point",
					batch.IntegrityAlerts,
					nowMs,
					"report contains past data before the most recently reported point",
				)
				return
			}
			if errors.Is(err, storage.ErrNotFound) {
				recordTamperBestEffort(r, store, batch.DeviceID, "report_unpaired", "device is not paired with a hardware key", nowMs)
				writeJSONError(w, http.StatusUnauthorized, "device is not paired")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "server failed to store the report batch")
			return
		}
		status := "accepted"
		if !inserted {
			status = "duplicate"
		}
		resp := map[string]any{
			"status":   status,
			"batch_id": batch.BatchID,
		}
		if needSig {
			// Omit the optional unlock key on lookup failure because the server already stored the batch.
			if unlockPubB64, err := getUnlockPublicKeyB64(r, store, now); err == nil && unlockPubB64 != "" {
				resp["unlock_public_key_spki_b64"] = unlockPubB64
			}
		}
		if configuredInterval, err := store.GetDeviceReportInterval(r.Context(), batch.DeviceID); err == nil && configuredInterval > 0 {
			resp["report_interval_minutes"] = configuredInterval
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func checkDuplicateAuthHeaders(r *http.Request) (int, string) {
	for _, name := range []string{headerDeviceID, headerTimestamp, headerSeq, headerSignature} {
		if len(r.Header.Values(name)) > 1 {
			return http.StatusBadRequest, "request includes duplicate device signature headers"
		}
	}
	return 0, ""
}

func verifySignedRequest(
	r *http.Request,
	store storage.Store,
	deviceID string,
	rawBody []byte,
	nowMs int64,
) (uint64, uint64, int, string) {
	if status, msg := checkDuplicateAuthHeaders(r); status != 0 {
		return 0, 0, status, msg
	}
	hdrDev := strings.TrimSpace(r.Header.Get(headerDeviceID))
	if hdrDev != "" && hdrDev != deviceID {
		recordTamperBestEffort(r, store, deviceID, "sig_device_mismatch", "header device_id differs from payload device_id", nowMs)
		return 0, 0, http.StatusUnauthorized, "signed device_id does not match payload"
	}
	tsRaw := strings.TrimSpace(r.Header.Get(headerTimestamp))
	seqRaw := strings.TrimSpace(r.Header.Get(headerSeq))
	sigRaw := strings.TrimSpace(r.Header.Get(headerSignature))
	if tsRaw == "" || seqRaw == "" || sigRaw == "" {
		recordTamperBestEffort(r, store, deviceID, "sig_missing", "request omits required device signature headers", nowMs)
		return 0, 0, http.StatusUnauthorized, "request omits required device signature headers"
	}
	tsMs, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil || !isWithinClockSkew(nowMs, tsMs, deviceauth.MaxClockSkewMs) {
		details := "signed timestamp outside allowed skew"
		if err == nil && tsMs > 0 {
			driftSec := tsMs/1000 - nowMs/1000
			details = "signed timestamp drifted " + strconv.FormatInt(driftSec, 10) + "s from server time (outside allowed skew)"
		}
		recordTamperBestEffort(r, store, deviceID, "sig_clock_skew", details, nowMs)
		return 0, 0, http.StatusUnauthorized, "signed timestamp exceeds allowed clock skew"
	}
	seq, err := strconv.ParseUint(seqRaw, 10, 64)
	if err != nil || seq == 0 || seq > math.MaxInt64 {
		recordTamperBestEffort(r, store, deviceID, "sig_invalid_seq", "sequence header is not a valid positive integer", nowMs)
		return 0, 0, http.StatusUnauthorized, "request sequence header is invalid"
	}
	sigDER, err := base64.StdEncoding.DecodeString(sigRaw)
	if err != nil {
		recordTamperBestEffort(r, store, deviceID, "sig_invalid_b64", "signature header contains invalid base64", nowMs)
		return 0, 0, http.StatusUnauthorized, "request signature contains invalid base64"
	}

	if store == nil {
		return 0, 0, http.StatusServiceUnavailable, "storage backend is unavailable"
	}
	keyRec, err := store.GetDeviceKey(r.Context(), deviceID)
	if errors.Is(err, storage.ErrNotFound) {
		recordTamperBestEffort(r, store, deviceID, "sig_unpaired", "device is not paired with a hardware key", nowMs)
		return 0, 0, http.StatusUnauthorized, "device is not paired"
	}
	if err != nil {
		return 0, 0, http.StatusInternalServerError, "server failed to load device key"
	}
	pubKey, err := deviceauth.ParseECDSAP256PublicKey(keyRec.PublicKeySPKI)
	if err != nil {
		return 0, 0, http.StatusInternalServerError, "stored device key is invalid"
	}

	bodyHash := deviceauth.SHA256Hex(rawBody)
	canonical := deviceauth.CanonicalRequestPayload(r.Method, r.URL.Path, deviceID, tsMs, seq, bodyHash)
	if !deviceauth.VerifySignature(pubKey, canonical, sigDER) {
		recordTamperBestEffort(r, store, deviceID, "sig_invalid", "ECDSA P-256 signature is invalid", nowMs)
		return 0, 0, http.StatusUnauthorized, "device signature is invalid"
	}
	return seq, keyRec.LastSeq, 0, ""
}

func handleReportConflict(
	w http.ResponseWriter,
	r *http.Request,
	store storage.Store,
	needSig bool,
	deviceID string,
	seq uint64,
	eventType, details string,
	integrityAlerts []string,
	nowMs int64,
	clientMsg string,
) {
	if needSig && store != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		err := store.RecordSignedRejection(ctx, deviceID, seq, eventType, details, integrityAlerts, nowMs)
		if errors.Is(err, storage.ErrSequenceReplay) {
			writeJSONError(w, http.StatusConflict, "request sequence number repeats or decreases")
			return
		}
		if errors.Is(err, storage.ErrNotFound) {
			writeJSONError(w, http.StatusUnauthorized, "device is not paired")
			return
		}
		if err != nil {
			log.Printf("phonemon: signed rejection write failed for device=%s type=%s: %v", deviceID, eventType, err)
			writeJSONError(w, http.StatusInternalServerError, "server failed to record rejection")
			return
		}
		writeJSONError(w, http.StatusConflict, clientMsg)
		return
	}
	recordTamperBestEffort(r, store, deviceID, eventType, details, nowMs)
	writeJSONError(w, http.StatusConflict, clientMsg)
}

func recordTamperBestEffort(r *http.Request, store storage.Store, deviceID, eventType, details string, nowMs int64) {
	if store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
	defer cancel()
	if err := store.RecordTamperEvent(ctx, deviceID, eventType, details, nowMs); err != nil {
		log.Printf("phonemon: tamper event write failed for device=%s type=%s: %v", deviceID, eventType, err)
	}
}

func batchHasFutureTimestamp(batch model.ReportBatch, maxAllowedMs int64) bool {
	for _, s := range batch.AppSessions {
		if s.StartMs > maxAllowedMs || s.EndMs > maxAllowedMs {
			return true
		}
	}
	for _, s := range batch.PipSessions {
		if s.StartMs > maxAllowedMs || s.EndMs > maxAllowedMs {
			return true
		}
	}
	for _, s := range batch.MediaSessions {
		if s.StartMs > maxAllowedMs || s.EndMs > maxAllowedMs {
			return true
		}
	}
	for _, s := range batch.HotspotSessions {
		if s.StartMs > maxAllowedMs || s.EndMs > maxAllowedMs {
			return true
		}
	}
	if batch.Heartbeat != nil && batch.Heartbeat.TimestampMs > maxAllowedMs {
		return true
	}
	for _, hb := range batch.Heartbeats {
		if hb.TimestampMs > maxAllowedMs {
			return true
		}
	}
	return false
}

func isWithinClockSkew(nowMs, tsMs, maxSkewMs int64) bool {
	if tsMs <= 0 || maxSkewMs < 0 {
		return false
	}
	if nowMs < math.MinInt64+maxSkewMs {
		return tsMs <= nowMs+maxSkewMs
	}
	if nowMs > math.MaxInt64-maxSkewMs {
		return tsMs >= nowMs-maxSkewMs
	}
	return tsMs >= nowMs-maxSkewMs && tsMs <= nowMs+maxSkewMs
}

func handleStartPairing(store storage.Store, now func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the POST method")
			return
		}
		var req struct {
			DeviceID string `json:"device_id"`
		}
		if r.ContentLength != 0 {
			if status, msg := decodeSingleJSON(w, r, maxControlBodyBytes, &req); status != 0 {
				writeJSONError(w, status, msg)
				return
			}
		}
		req.DeviceID = strings.TrimSpace(req.DeviceID)
		if req.DeviceID != "" && !model.ValidDeviceID(req.DeviceID) {
			writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		plain, hash, err := deviceauth.GeneratePairingToken()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "server failed to generate pairing token")
			return
		}
		nowMs := now().UnixMilli()
		expiresAtMs := nowMs + pairingTokenTTLMs
		if err := store.CreatePairingToken(r.Context(), hash, req.DeviceID, nowMs, expiresAtMs); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "server failed to store pairing token")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"pairing_token": plain,
			"device_id":     req.DeviceID,
			"expires_at_ms": expiresAtMs,
		})
	}
}

func getUnlockPublicKeyB64(r *http.Request, store storage.Store, now func() time.Time) (string, error) {
	if store == nil {
		return "", nil
	}
	_, pubDER, err := store.GetOrCreateServerKey(
		r.Context(),
		unlockKeyID,
		now().UnixMilli(),
		deviceauth.GenerateECDSAP256KeyPair,
	)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(pubDER), nil
}

func handleStartUnlock(store storage.Store, now func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the POST method")
			return
		}
		var req struct {
			DeviceID string `json:"device_id"`
		}
		if r.ContentLength != 0 {
			if status, msg := decodeSingleJSON(w, r, maxControlBodyBytes, &req); status != 0 {
				writeJSONError(w, status, msg)
				return
			}
		}
		req.DeviceID = strings.TrimSpace(req.DeviceID)
		if req.DeviceID != "" && !model.ValidDeviceID(req.DeviceID) {
			writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		nowMs := now().UnixMilli()
		privDER, _, err := store.GetOrCreateServerKey(
			r.Context(),
			unlockKeyID,
			nowMs,
			deviceauth.GenerateECDSAP256KeyPair,
		)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "server failed to load unlock key")
			return
		}
		privKey, err := deviceauth.ParseECDSAP256PrivateKey(privDER)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "stored unlock key is invalid")
			return
		}
		nonce, err := deviceauth.GenerateUnlockNonce()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "server failed to generate unlock nonce")
			return
		}
		payload := deviceauth.CanonicalUnlockPayload(req.DeviceID, nowMs, nonce)
		sigDER, err := deviceauth.SignPayload(privKey, payload)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "server failed to sign unlock code")
			return
		}
		sigB64u := base64.RawURLEncoding.EncodeToString(sigDER)
		qrURI := "phonemon://unlock?ts=" + strconv.FormatInt(nowMs, 10) +
			"&nonce=" + url.QueryEscape(nonce) +
			"&sig=" + url.QueryEscape(sigB64u)
		if req.DeviceID != "" {
			qrURI += "&device_id=" + url.QueryEscape(req.DeviceID)
		}
		expiresAtMs := nowMs + deviceauth.UnlockWindowMs
		writeJSON(w, http.StatusOK, map[string]any{
			"device_id":      req.DeviceID,
			"issued_at_ms":   nowMs,
			"expires_at_ms":  expiresAtMs,
			"window_ms":      deviceauth.UnlockWindowMs,
			"nonce":          nonce,
			"signature_b64u": sigB64u,
			"qr_uri":         qrURI,
		})
	}
}

func handleRevokeDevicePairing(store storage.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			w.Header().Set("Allow", http.MethodDelete)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the DELETE method")
			return
		}
		deviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
		if !model.ValidDeviceID(deviceID) {
			writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		if err := store.RevokeDevicePairing(r.Context(), deviceID); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "paired device does not exist")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "server failed to revoke device pairing")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":    "unpaired",
			"device_id": deviceID,
		})
	}
}

func handleListTamperEvents(store storage.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		if store == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "storage backend is unavailable")
			return
		}
		q := r.URL.Query()
		limit := 50
		if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
			parsed, err := strconv.Atoi(rawLimit)
			if err != nil || parsed < 1 || parsed > 500 {
				writeJSONError(w, http.StatusBadRequest, "limit must be between 1 and 500")
				return
			}
			limit = parsed
		}
		deviceID := strings.TrimSpace(q.Get("device_id"))
		if deviceID != "" && !model.ValidDeviceID(deviceID) {
			writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		eventType := strings.TrimSpace(q.Get("event_type"))
		if eventType != "" && !model.ValidDeviceID(eventType) {
			writeJSONError(w, http.StatusBadRequest, "event_type must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		events, err := store.ListTamperEventsFiltered(r.Context(), deviceID, eventType, limit)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "server failed to load tamper events")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"events": events,
		})
	}
}

func handleDevices(store storage.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			devices, err := store.ListDevices(r.Context())
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "server failed to load devices")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"devices": devices,
			})
		case http.MethodDelete:
			deviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
			if !model.ValidDeviceID(deviceID) {
				writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
				return
			}
			if err := store.DeleteDevice(r.Context(), deviceID); err != nil {
				if errors.Is(err, storage.ErrNotFound) {
					writeJSONError(w, http.StatusNotFound, "device does not exist")
					return
				}
				writeJSONError(w, http.StatusInternalServerError, "server failed to delete device")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":    "deleted",
				"device_id": deviceID,
			})
		default:
			w.Header().Set("Allow", "GET, DELETE")
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires GET or DELETE")
		}
	}
}

func handleRenameDevice(store storage.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the POST method")
			return
		}
		var req struct {
			DeviceID    string `json:"device_id"`
			DeviceLabel string `json:"device_label"`
		}
		if status, msg := decodeSingleJSON(w, r, maxControlBodyBytes, &req); status != 0 {
			writeJSONError(w, status, msg)
			return
		}
		req.DeviceID = strings.TrimSpace(req.DeviceID)
		req.DeviceLabel = strings.TrimSpace(req.DeviceLabel)
		if !model.ValidDeviceID(req.DeviceID) {
			writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		if req.DeviceLabel == "" || len(req.DeviceLabel) > 128 {
			writeJSONError(w, http.StatusBadRequest, "device_label must contain 1 to 128 characters")
			return
		}
		if err := store.RenameDevice(r.Context(), req.DeviceID, req.DeviceLabel); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "device does not exist")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "server failed to rename device")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":       "renamed",
			"device_id":    req.DeviceID,
			"device_label": req.DeviceLabel,
		})
	}
}

const maxControlBodyBytes = 16 * 1024

func decodeSingleJSON(w http.ResponseWriter, r *http.Request, limit int64, dst any) (int, string) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return http.StatusUnsupportedMediaType, "request requires Content-Type application/json"
	}
	body := http.MaxBytesReader(w, r.Body, limit)
	defer func() {
		// Request body close errors do not affect an already decoded or rejected response.
		_ = body.Close()
	}()
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return http.StatusRequestEntityTooLarge, "request body exceeds the size limit"
		}
		return http.StatusBadRequest, "request body contains invalid JSON"
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return http.StatusRequestEntityTooLarge, "request body exceeds the size limit"
		}
		return http.StatusBadRequest, "request body must contain one JSON object"
	}
	return 0, ""
}

func handleProfiles(store storage.Store, now func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			profiles, err := store.ListProfiles(r.Context())
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "server failed to load profiles")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"profiles": profiles})
		case http.MethodPost:
			var req struct {
				ProfileID   string `json:"profile_id"`
				DisplayName string `json:"display_name"`
			}
			if status, msg := decodeSingleJSON(w, r, maxControlBodyBytes, &req); status != 0 {
				writeJSONError(w, status, msg)
				return
			}
			req.ProfileID = strings.TrimSpace(req.ProfileID)
			req.DisplayName = strings.TrimSpace(req.DisplayName)
			if !model.ValidProfileID(req.ProfileID) {
				writeJSONError(w, http.StatusBadRequest, "profile_id must match [a-zA-Z0-9._-]{1,64}")
				return
			}
			if err := model.ValidateProfileName(req.DisplayName); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			if err := store.UpsertProfile(r.Context(), req.ProfileID, req.DisplayName, now().UnixMilli()); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "server failed to save the profile")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":       "saved",
				"profile_id":   req.ProfileID,
				"display_name": req.DisplayName,
			})
		case http.MethodDelete:
			profileID := strings.TrimSpace(r.URL.Query().Get("profile_id"))
			if !model.ValidProfileID(profileID) {
				writeJSONError(w, http.StatusBadRequest, "profile_id must match [a-zA-Z0-9._-]{1,64}")
				return
			}
			if err := store.DeleteProfile(r.Context(), profileID); err != nil {
				if errors.Is(err, storage.ErrNotFound) {
					writeJSONError(w, http.StatusNotFound, "profile does not exist")
					return
				}
				writeJSONError(w, http.StatusInternalServerError, "server failed to delete the profile")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":     "deleted",
				"profile_id": profileID,
			})
		default:
			w.Header().Set("Allow", "GET, POST, DELETE")
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires GET, POST, or DELETE")
		}
	}
}

func handleAssignDeviceProfile(store storage.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the POST method")
			return
		}
		var req struct {
			DeviceID  string `json:"device_id"`
			ProfileID string `json:"profile_id"`
		}
		if status, msg := decodeSingleJSON(w, r, maxControlBodyBytes, &req); status != 0 {
			writeJSONError(w, status, msg)
			return
		}
		req.DeviceID = strings.TrimSpace(req.DeviceID)
		req.ProfileID = strings.TrimSpace(req.ProfileID)
		if !model.ValidDeviceID(req.DeviceID) {
			writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		if req.ProfileID != "" && !model.ValidProfileID(req.ProfileID) {
			writeJSONError(w, http.StatusBadRequest, "profile_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		if err := store.AssignDeviceProfile(r.Context(), req.DeviceID, req.ProfileID); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "device or profile does not exist")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "server failed to assign the device")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "assigned",
			"device_id":  req.DeviceID,
			"profile_id": req.ProfileID,
		})
	}
}

func handleSetDeviceCheckinMode(store storage.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the POST method")
			return
		}
		var req struct {
			DeviceID          string `json:"device_id"`
			IrregularCheckins bool   `json:"irregular_checkins"`
		}
		if status, msg := decodeSingleJSON(w, r, maxControlBodyBytes, &req); status != 0 {
			writeJSONError(w, status, msg)
			return
		}
		req.DeviceID = strings.TrimSpace(req.DeviceID)
		if !model.ValidDeviceID(req.DeviceID) {
			writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		if err := store.SetDeviceIrregularCheckins(r.Context(), req.DeviceID, req.IrregularCheckins); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "device does not exist")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "server failed to update device check-in mode")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":             "updated",
			"device_id":          req.DeviceID,
			"irregular_checkins": req.IrregularCheckins,
		})
	}
}

func handleSetDeviceReportInterval(store storage.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the POST method")
			return
		}
		var req struct {
			DeviceID              string `json:"device_id"`
			ReportIntervalMinutes int    `json:"report_interval_minutes"`
		}
		if status, msg := decodeSingleJSON(w, r, maxControlBodyBytes, &req); status != 0 {
			writeJSONError(w, status, msg)
			return
		}
		req.DeviceID = strings.TrimSpace(req.DeviceID)
		if !model.ValidDeviceID(req.DeviceID) {
			writeJSONError(w, http.StatusBadRequest, "device_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		platform, deviceClass, err := store.GetDevicePlatform(r.Context(), req.DeviceID)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "device does not exist")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "server failed to load device platform")
			return
		}
		if err := model.ValidateReportInterval(req.ReportIntervalMinutes, platform, deviceClass); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := store.SetDeviceReportInterval(r.Context(), req.DeviceID, req.ReportIntervalMinutes); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "device does not exist")
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "server failed to update device report interval")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":                  "updated",
			"device_id":               req.DeviceID,
			"report_interval_minutes": req.ReportIntervalMinutes,
		})
	}
}

const maxTimelineDevices = 64

func parseTimelineDeviceIDs(raw []string) ([]string, error) {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		id := strings.TrimSpace(entry)
		if id == "" {
			continue
		}
		if !model.ValidDeviceID(id) {
			return nil, errors.New("device_id must match [a-zA-Z0-9._-]{1,64}")
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
		if len(out) > maxTimelineDevices {
			return nil, errors.New("query must not include more than 64 device_id values")
		}
	}
	return out, nil
}

func handleTimeline(store storage.Store, now func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSONError(w, http.StatusMethodNotAllowed, "endpoint requires the GET method")
			return
		}
		if store == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "storage backend is unavailable")
			return
		}
		q := r.URL.Query()
		deviceIDs, err := parseTimelineDeviceIDs(q["device_id"])
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		profileID := strings.TrimSpace(q.Get("profile_id"))
		if len(deviceIDs) == 0 && profileID == "" {
			writeJSONError(w, http.StatusBadRequest, "query must include device_id or profile_id")
			return
		}
		if len(deviceIDs) > 0 && profileID != "" {
			writeJSONError(w, http.StatusBadRequest, "query must not include both device_id and profile_id")
			return
		}
		if profileID != "" && !model.ValidProfileID(profileID) {
			writeJSONError(w, http.StatusBadRequest, "profile_id must match [a-zA-Z0-9._-]{1,64}")
			return
		}
		startMs, err := strconv.ParseInt(q.Get("start_ms"), 10, 64)
		if err != nil || startMs <= 0 {
			writeJSONError(w, http.StatusBadRequest, "start_ms must be a positive integer")
			return
		}
		endMs, err := strconv.ParseInt(q.Get("end_ms"), 10, 64)
		if err != nil || endMs <= startMs {
			writeJSONError(w, http.StatusBadRequest, "end_ms must exceed start_ms")
			return
		}
		if endMs-startMs > 31*24*60*60*1000 {
			writeJSONError(w, http.StatusBadRequest, "query range must not exceed 31 days")
			return
		}
		bucketMin := 5
		if raw := q.Get("bucket_minutes"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > 1440 {
				writeJSONError(w, http.StatusBadRequest, "bucket_minutes must be between 1 and 1440")
				return
			}
			bucketMin = parsed
		}

		var data storage.TimelineData
		if profileID != "" {
			data, err = store.QueryProfileTimelineData(r.Context(), profileID, startMs, endMs)
			if errors.Is(err, storage.ErrNotFound) {
				writeJSONError(w, http.StatusNotFound, "profile does not exist")
				return
			}
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "server failed to query timeline data")
				return
			}
		} else if len(deviceIDs) == 1 {
			data, err = store.QueryDeviceTimelineData(r.Context(), deviceIDs[0], startMs, endMs)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "server failed to query timeline data")
				return
			}
		} else {
			data, err = store.QueryDevicesTimelineData(r.Context(), deviceIDs, startMs, endMs)
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, "server failed to query timeline data")
				return
			}
		}
		nowMs := now().UnixMilli()
		summary := aggregate.BuildTimeline(startMs, endMs, bucketMin, data.AppSessions, data.PipSessions, data.MediaSessions)
		aggregate.AttachHotspot(&summary, data.HotspotSessions)
		aggregate.AttachHealthWithOptions(&summary, data.Heartbeats, data.ServerCheckins, data.DeviceIDs, data.IrregularDeviceIDs)
		aggregate.AttachMissedCheckinsWithOptions(&summary, data.Heartbeats, data.ServerCheckins, nowMs, data.IrregularDeviceIDs)
		aggregate.AttachTamperEvents(&summary, data.TamperEvents)
		summary.DeviceTimelines = aggregate.BuildDeviceTimelines(
			startMs, endMs, bucketMin, nowMs,
			data.DeviceIDs, data.IrregularDeviceIDs,
			data.AppSessions, data.PipSessions, data.MediaSessions, data.HotspotSessions,
			data.Heartbeats, data.ServerCheckins, data.TamperEvents,
		)
		writeJSON(w, http.StatusOK, summary)
	}
}

func extractClientCertCN(r *http.Request, headerName string, required bool) (string, int, string) {
	if headerName == "" {
		if required {
			return "", http.StatusUnauthorized, "request omits the client certificate header"
		}
		return "", 0, ""
	}
	vals := r.Header.Values(headerName)
	if len(vals) > 1 {
		return "", http.StatusBadRequest, "request includes duplicate client certificate headers"
	}
	if len(vals) == 0 {
		if required {
			return "", http.StatusUnauthorized, "request omits the client certificate header"
		}
		return "", 0, ""
	}
	cn := model.NormalizeClientCertCN(vals[0])
	if cn == "" {
		if required {
			return "", http.StatusUnauthorized, "request omits the client certificate header"
		}
		return "", 0, ""
	}
	return cn, 0, ""
}

func trustedProxyProtect(trusted []netip.Prefix, next http.Handler) http.Handler {
	if len(trusted) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !remoteAddrAllowed(r.RemoteAddr, trusted) {
			writeJSONError(w, http.StatusForbidden, "untrusted proxy")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func remoteAddrAllowed(remoteAddr string, trusted []netip.Prefix) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func csrfProtect(trusted []netip.Prefix, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/") && isMutatingMethod(r.Method) {
			if errMsg := validateSameOrigin(r, trusted); errMsg != "" {
				writeJSONError(w, http.StatusForbidden, errMsg)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodDelete, http.MethodPut, http.MethodPatch:
		return true
	default:
		return false
	}
}

func forwardedProtoHasHTTPS(r *http.Request) bool {
	for _, raw := range r.Header.Values("X-Forwarded-Proto") {
		for _, part := range strings.Split(raw, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "https") {
				return true
			}
		}
	}
	return false
}

func validateSameOrigin(r *http.Request, trusted []netip.Prefix) string {
	requireHTTPS := r.TLS != nil || (len(trusted) > 0 && forwardedProtoHasHTTPS(r))
	sfsVals := r.Header.Values("Sec-Fetch-Site")
	if len(sfsVals) > 0 {
		if len(sfsVals) > 1 {
			return "server rejects cross-site request"
		}
		sfs := strings.TrimSpace(sfsVals[0])
		if sfs != "same-origin" && sfs != "none" {
			return "server rejects cross-site request"
		}
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 0 {
		if len(origins) > 1 {
			return "server rejects mismatched origin"
		}
		originURL, err := url.Parse(strings.TrimSpace(origins[0]))
		if err != nil ||
			(originURL.Scheme != "http" && originURL.Scheme != "https") ||
			(requireHTTPS && originURL.Scheme != "https") ||
			originURL.User != nil ||
			originURL.Host == "" ||
			originURL.Path != "" ||
			originURL.RawQuery != "" ||
			originURL.Fragment != "" ||
			!strings.EqualFold(originURL.Host, r.Host) {
			return "server rejects mismatched origin"
		}
	}
	if len(sfsVals) == 0 && len(origins) == 0 {
		if refs := r.Header.Values("Referer"); len(refs) > 0 {
			if len(refs) > 1 {
				return "server rejects mismatched origin"
			}
			refURL, err := url.Parse(strings.TrimSpace(refs[0]))
			if err != nil ||
				(refURL.Scheme != "http" && refURL.Scheme != "https") ||
				(requireHTTPS && refURL.Scheme != "https") ||
				refURL.User != nil ||
				refURL.Host == "" ||
				!strings.EqualFold(refURL.Host, r.Host) {
				return "server rejects mismatched origin"
			}
		}
	}
	return ""
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusInternalServerError)
		// The handler cannot recover write errors after it sends the response headers.
		_, _ = w.Write([]byte(`{"error":"server failed to encode response"}` + "\n"))
		return
	}
	data = append(data, '\n')
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	// The handler cannot recover write errors after it sends the response headers.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter -- writeJSON writes JSON-encoded bytes with application/json and nosniff.
	_, _ = w.Write(data)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
