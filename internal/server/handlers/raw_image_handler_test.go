package handlers

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lbe/sfpg-go/internal/gallerydb"
)

// --- RawImageByID Tests ---

func TestRawImageByID_PathTraversal(t *testing.T) {
	qh := &fakeHandlerQueries{FileView: gallerydb.FileView{ID: 1, Path: "../evil.jpg", FolderID: sql.NullInt64{Int64: 1, Valid: true}}}
	gh := setupTestGalleryHandlers(t, qh)

	req := httptest.NewRequest(http.MethodGet, "/raw-image/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()

	gh.RawImageByID(w, req)

	if w.Code != http.StatusForbidden {
		t.Errorf("expected status 403, got %d", w.Code)
	}
}

func TestRawImageByID_AllowsValidPath(t *testing.T) {
	imagesDir := t.TempDir()
	filePath := filepath.Join(imagesDir, "ok.jpg")
	if err := os.WriteFile(filePath, []byte("ok"), 0o644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	qh := &fakeHandlerQueries{FileView: gallerydb.FileView{ID: 1, Path: "ok.jpg", FolderID: sql.NullInt64{Int64: 1, Valid: true}}}
	gh := setupTestGalleryHandlers(t, qh)
	gh.galleryOps.(*mockGalleryOps).ImgDir = imagesDir

	req := httptest.NewRequest(http.MethodGet, "/raw-image/1", nil)
	req.SetPathValue("id", "1")
	w := httptest.NewRecorder()

	gh.RawImageByID(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}
	if !strings.Contains(w.Header().Get("Content-Type"), "image/jpeg") && !strings.Contains(w.Header().Get("Content-Type"), "image/") {
		t.Errorf("expected image content type, got %s", w.Header().Get("Content-Type"))
	}
}
