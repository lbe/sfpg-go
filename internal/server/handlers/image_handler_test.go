package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// --- ImageByID Tests ---

func TestImageByID_BreadcrumbError(t *testing.T) {
	qh := &breadcrumbErrorQueries{}
	gh := setupTestGalleryHandlers(t, qh)

	req := httptest.NewRequest(http.MethodGet, "/image/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()

	gh.ImageByID(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected status 500, got %d", w.Code)
	}
}

func TestImageByID_Success(t *testing.T) {
	qh := &fakeHandlerQueries{}
	gh := setupTestGalleryHandlers(t, qh)

	req := httptest.NewRequest(http.MethodGet, "/image/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()

	gh.ImageByID(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}
	// HX-Push-URL should be set for image views so history entries are created
	pushURL := w.Header().Get("HX-Push-URL")
	if pushURL == "" {
		t.Error("expected HX-Push-URL to be set for image view")
	}
}
