package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"phone_mon/server/internal/storage"
)

type stubRejectionStore struct {
	storage.Store
	err error
}

func (s *stubRejectionStore) RecordSignedRejection(
	_ context.Context,
	_ string,
	_ uint64,
	_, _ string,
	_ []string,
	_ int64,
) error {
	return s.err
}

func TestHandleReportConflictStatuses(t *testing.T) {
	cases := []struct {
		name       string
		storeErr   error
		wantStatus int
		wantSubstr string
	}{
		{
			name:       "unexpected internal error returns 500",
			storeErr:   errors.New("sqlite disk full"),
			wantStatus: http.StatusInternalServerError,
			wantSubstr: "server failed to record rejection",
		},
		{
			name:       "sequence replay returns 409",
			storeErr:   storage.ErrSequenceReplay,
			wantStatus: http.StatusConflict,
			wantSubstr: "sequence number",
		},
		{
			name:       "not found returns 401",
			storeErr:   storage.ErrNotFound,
			wantStatus: http.StatusUnauthorized,
			wantSubstr: "not paired",
		},
		{
			name:       "recorded rejection returns 409 with client message",
			storeErr:   nil,
			wantStatus: http.StatusConflict,
			wantSubstr: "report contains future timestamps",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/ingest/v1/report", nil)
			rec := httptest.NewRecorder()
			store := &stubRejectionStore{err: tc.storeErr}
			handleReportConflict(
				rec,
				req,
				store,
				true,
				"dev-1",
				7,
				"future_timestamp",
				"details",
				nil,
				1700000000000,
				"report contains future timestamps",
			)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d (%s), want %d", rec.Code, rec.Body.String(), tc.wantStatus)
			}
			if !strings.Contains(rec.Body.String(), tc.wantSubstr) {
				t.Fatalf("body = %q, want substring %q", rec.Body.String(), tc.wantSubstr)
			}
		})
	}
}

func TestStreamFileDownloadRejectsSizeMismatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.apk")
	if err := os.WriteFile(path, []byte("PK\x03\x04payload"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	rec := httptest.NewRecorder()
	streamFileDownload(rec, path, "application/octet-stream", "app.apk", 999, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d (%s), want 500", rec.Code, rec.Body.String())
	}
}
