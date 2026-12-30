// Package syncclient implements HTTPS mTLS communication and ECDSA P-256 request signing
// against phonemon-server's /ingest/v1 endpoints.
package syncclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"phone_mon/desktop/internal/crypto"
	"phone_mon/desktop/internal/wire"
)

const (
	headerDeviceID  = "X-PhoneMon-Device-Id"
	headerTimestamp = "X-PhoneMon-Timestamp"
	headerSeq       = "X-PhoneMon-Seq"
	headerSignature = "X-PhoneMon-Signature"
)

// HTTPError represents a non-2xx HTTP response from phonemon-server.
type HTTPError struct {
	StatusCode int
	Body       string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("server returned HTTP %d: %s", e.StatusCode, e.Body)
}

// Client sends signed mTLS requests to phonemon-server.
type Client struct {
	ingestURL  string
	appVersion string
	platform   string
	httpClient *http.Client
	now        func() time.Time
}

// Options configures TLS credentials and timeouts for Client.
type Options struct {
	IngestURL     string
	ClientCertPEM string
	ClientKeyPEM  string
	CustomCAPEM   string
	AppVersion    string
	Platform      string       // "linux" or "windows"
	HTTPClient    *http.Client // Optional override for tests.
	Now           func() time.Time
}

// New constructs an mTLS HTTPS Client that enforces TLS 1.2+ and disables HTTP redirects.
func New(opts Options) (*Client, error) {
	ingest := strings.TrimRight(strings.TrimSpace(opts.IngestURL), "/")
	if !strings.HasPrefix(ingest, "https://") {
		return nil, errors.New("ingest_url must use https")
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	httpClient := opts.HTTPClient
	if httpClient == nil {
		tlsCfg, err := buildTLSConfig(opts.ClientCertPEM, opts.ClientKeyPEM, opts.CustomCAPEM)
		if err != nil {
			return nil, err
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.DialContext = (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext
		transport.TLSClientConfig = tlsCfg
		transport.TLSHandshakeTimeout = 10 * time.Second
		transport.ResponseHeaderTimeout = 15 * time.Second
		transport.DisableKeepAlives = true

		httpClient = &http.Client{
			Timeout:   30 * time.Second,
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Client{
		ingestURL:  ingest,
		appVersion: strings.TrimSpace(opts.AppVersion),
		platform:   strings.TrimSpace(opts.Platform),
		httpClient: httpClient,
		now:        nowFn,
	}, nil
}

const maxTLSFileBytes = 1 << 20

func readBoundedRegularFile(path string, maxBytes int64, privateKey bool) ([]byte, error) {
	f, err := openReadNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Read errors are checked explicitly before closing.
		_ = f.Close()
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("TLS credential path must be a regular file")
	}
	if privateKey {
		if err := checkPrivateKeyMode(info); err != nil {
			return nil, err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("file exceeds %d bytes", maxBytes)
	}
	return raw, nil
}

func buildTLSConfig(certPEMPath, keyPEMPath, customCAPEMPath string) (*tls.Config, error) {
	certPEM, err := readBoundedRegularFile(certPEMPath, maxTLSFileBytes, false)
	if err != nil {
		return nil, fmt.Errorf("read client cert PEM: %w", err)
	}
	keyPEM, err := readBoundedRegularFile(keyPEMPath, maxTLSFileBytes, true)
	if err != nil {
		return nil, fmt.Errorf("read client key PEM: %w", err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("load client cert/key PEM: %w", err)
	}
	var pool *x509.CertPool
	if strings.TrimSpace(customCAPEMPath) != "" {
		pool, err = x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		caPEM, err := readBoundedRegularFile(customCAPEMPath, maxTLSFileBytes, false)
		if err != nil {
			return nil, fmt.Errorf("read custom CA PEM: %w", err)
		}
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, errors.New("custom CA PEM contains no valid certificates")
		}
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
	}, nil
}

// Pair registers signer's public key with phonemon-server using a one-time pairing token.
func (c *Client) Pair(ctx context.Context, deviceID, deviceLabel, token string, signer crypto.Signer) (wire.PairResponse, error) {
	tsMs := c.now().UnixMilli()
	spki := signer.PublicKeySPKI()
	payload := crypto.CanonicalPairPayload(deviceID, crypto.HashToken(token), tsMs, crypto.SHA256Hex(spki))
	sig, err := signer.SignPayload(payload)
	if err != nil {
		return wire.PairResponse{}, fmt.Errorf("sign pair request: %w", err)
	}

	deviceClass := ""
	if c.platform == "linux" || c.platform == "windows" {
		deviceClass = "desktop"
	}
	reqBody := wire.PairRequest{
		PairingToken:     strings.TrimSpace(token),
		DeviceID:         deviceID,
		DeviceLabel:      deviceLabel,
		PublicKeySPKIB64: base64.StdEncoding.EncodeToString(spki),
		HardwareBacked:   signer.HardwareBacked(),
		TimestampMs:      tsMs,
		SignatureB64:     base64.StdEncoding.EncodeToString(sig),
		AppVersion:       c.appVersion,
		Platform:         c.platform,
		DeviceClass:      deviceClass,
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return wire.PairResponse{}, fmt.Errorf("marshal pair request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.ingestURL+"/pair", bytes.NewReader(raw))
	if err != nil {
		return wire.PairResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")

	respBody, err := c.doJSON(req)
	if err != nil {
		return wire.PairResponse{}, err
	}
	var out wire.PairResponse
	if err := json.Unmarshal(respBody, &out); err != nil {
		return wire.PairResponse{}, fmt.Errorf("decode pair response: %w", err)
	}
	return out, nil
}

// Ping sends a signed live check-in with explicit device_id and client_time_ms.
func (c *Client) Ping(ctx context.Context, deviceID string, seq uint64, signer crypto.Signer) (wire.PingResponse, error) {
	tsMs := c.now().UnixMilli()
	q := url.Values{}
	q.Set("device_id", deviceID)
	q.Set("client_time_ms", strconv.FormatInt(tsMs, 10))
	if c.appVersion != "" {
		q.Set("app_version", c.appVersion)
	}
	fullURL := c.ingestURL + "/ping?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return wire.PingResponse{}, err
	}
	if err := signRequest(req, deviceID, tsMs, seq, nil, signer); err != nil {
		return wire.PingResponse{}, err
	}
	respBody, err := c.doJSON(req)
	if err != nil {
		return wire.PingResponse{}, err
	}
	var out wire.PingResponse
	if err := json.Unmarshal(respBody, &out); err != nil {
		return wire.PingResponse{}, fmt.Errorf("decode ping response: %w", err)
	}
	return out, nil
}

// UploadReport sends a signed telemetry batch to POST /ingest/v1/report.
func (c *Client) UploadReport(ctx context.Context, batch wire.ReportBatch, seq uint64, signer crypto.Signer) (wire.ReportResponse, error) {
	raw, err := json.Marshal(batch)
	if err != nil {
		return wire.ReportResponse{}, fmt.Errorf("marshal report batch: %w", err)
	}
	tsMs := c.now().UnixMilli()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.ingestURL+"/report", bytes.NewReader(raw))
	if err != nil {
		return wire.ReportResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := signRequest(req, batch.DeviceID, tsMs, seq, raw, signer); err != nil {
		return wire.ReportResponse{}, err
	}
	respBody, err := c.doJSON(req)
	if err != nil {
		return wire.ReportResponse{}, err
	}
	var out wire.ReportResponse
	if len(respBody) > 0 {
		if err := json.Unmarshal(respBody, &out); err != nil {
			return wire.ReportResponse{}, fmt.Errorf("decode report response: %w", err)
		}
	}
	return out, nil
}

// GetSigned sends a GET request to relPath under ingestURL, signing it when signer is non-nil.
func (c *Client) GetSigned(ctx context.Context, relPath, deviceID string, seq uint64, signer crypto.Signer) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.ingestURL+relPath, nil)
	if err != nil {
		return nil, err
	}
	if signer != nil && deviceID != "" {
		tsMs := c.now().UnixMilli()
		if err := signRequest(req, deviceID, tsMs, seq, nil, signer); err != nil {
			return nil, err
		}
	}
	return c.doJSON(req)
}

// DownloadSigned streams a GET response body from relPath under ingestURL, signing it when signer is non-nil.
func (c *Client) DownloadSigned(ctx context.Context, relPath, deviceID string, seq uint64, signer crypto.Signer) (io.ReadCloser, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.ingestURL+relPath, nil)
	if err != nil {
		return nil, nil, err
	}
	if signer != nil && deviceID != "" {
		tsMs := c.now().UnixMilli()
		if err := signRequest(req, deviceID, tsMs, seq, nil, signer); err != nil {
			return nil, nil, err
		}
	}

	dlClient := *c.httpClient
	if dlClient.Timeout > 0 && dlClient.Timeout < 3*time.Minute {
		dlClient.Timeout = 3 * time.Minute
	}
	resp, err := dlClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Ignore body read error because the non-2xx HTTP status error takes precedence.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		// Ignore close error because the non-2xx HTTP status error takes precedence.
		_ = resp.Body.Close()
		return nil, nil, &HTTPError{
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(body)),
		}
	}
	return resp.Body, resp.Header, nil
}

func signRequest(req *http.Request, deviceID string, tsMs int64, seq uint64, rawBody []byte, signer crypto.Signer) error {
	canonical := crypto.CanonicalRequestPayload(
		req.Method,
		req.URL.Path,
		deviceID,
		tsMs,
		seq,
		crypto.SHA256Hex(rawBody),
	)
	sig, err := signer.SignPayload(canonical)
	if err != nil {
		return fmt.Errorf("sign request: %w", err)
	}
	req.Header.Set(headerDeviceID, deviceID)
	req.Header.Set(headerTimestamp, strconv.FormatInt(tsMs, 10))
	req.Header.Set(headerSeq, strconv.FormatUint(seq, 10))
	req.Header.Set(headerSignature, base64.StdEncoding.EncodeToString(sig))
	return nil
}

const maxResponseBytes = 1 << 20

func (c *Client) doJSON(req *http.Request) ([]byte, error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Response body read errors are handled explicitly below.
		_ = resp.Body.Close()
	}()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return nil, fmt.Errorf("response body exceeds %d bytes", maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPError{
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(body)),
		}
	}
	return body, nil
}
