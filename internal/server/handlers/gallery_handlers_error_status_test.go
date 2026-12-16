package handlers

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"testing"
)

// TestGalleryHandlers_ErrorStatus checks the status each gallery handler
// returns when the ID does not parse or the item is missing (404), or no
// database connection is available or the query fails (500).
func TestGalleryHandlers_ErrorStatus(t *testing.T) {
	type handler func(*GalleryHandlers, http.ResponseWriter, *http.Request)
	dbErr := errors.New("db error")
	tests := []struct {
		name    string
		serve   handler
		path    string // its last element is the id path value
		queries *fakeHandlerQueries
		noConn  bool // DBRoPool.Get fails
		want    int
	}{
		{"GalleryByID/InvalidID", (*GalleryHandlers).GalleryByID, "/gallery/abc", &fakeHandlerQueries{}, false, http.StatusNotFound},
		{"GalleryByID/DBConnectionError", (*GalleryHandlers).GalleryByID, "/gallery/1", &fakeHandlerQueries{}, true, http.StatusInternalServerError},

		{"ImageByID/InvalidID", (*GalleryHandlers).ImageByID, "/image/abc", &fakeHandlerQueries{}, false, http.StatusNotFound},
		{"ImageByID/DBConnectionError", (*GalleryHandlers).ImageByID, "/image/1", &fakeHandlerQueries{}, true, http.StatusInternalServerError},
		{"ImageByID/NotFound", (*GalleryHandlers).ImageByID, "/image/1", &fakeHandlerQueries{GetFileViewByIDErr: sql.ErrNoRows}, false, http.StatusNotFound},
		{"ImageByID/DBError", (*GalleryHandlers).ImageByID, "/image/1", &fakeHandlerQueries{GetFileViewByIDErr: dbErr}, false, http.StatusInternalServerError},

		{"RawImageByID/InvalidID", (*GalleryHandlers).RawImageByID, "/raw-image/abc", &fakeHandlerQueries{}, false, http.StatusNotFound},
		{"RawImageByID/DBConnectionError", (*GalleryHandlers).RawImageByID, "/raw-image/1", &fakeHandlerQueries{}, true, http.StatusInternalServerError},
		{"RawImageByID/NotFound", (*GalleryHandlers).RawImageByID, "/raw-image/1", &fakeHandlerQueries{GetFileViewByIDErr: sql.ErrNoRows}, false, http.StatusNotFound},
		{"RawImageByID/DBError", (*GalleryHandlers).RawImageByID, "/raw-image/1", &fakeHandlerQueries{GetFileViewByIDErr: dbErr}, false, http.StatusInternalServerError},

		{"LightboxByID/InvalidID", (*GalleryHandlers).LightboxByID, "/lightbox/abc", &fakeHandlerQueries{}, false, http.StatusNotFound},
		{"LightboxByID/DBConnectionError", (*GalleryHandlers).LightboxByID, "/lightbox/1", &fakeHandlerQueries{}, true, http.StatusInternalServerError},

		{"InfoBoxFolder/InvalidID", (*GalleryHandlers).InfoBoxFolder, "/info/folder/abc", &fakeHandlerQueries{}, false, http.StatusNotFound},
		{"InfoBoxFolder/DBConnectionError", (*GalleryHandlers).InfoBoxFolder, "/info/folder/1", &fakeHandlerQueries{}, true, http.StatusInternalServerError},
		{"InfoBoxFolder/NotFound", (*GalleryHandlers).InfoBoxFolder, "/info/folder/1", &fakeHandlerQueries{GetFolderByIDErr: sql.ErrNoRows}, false, http.StatusNotFound},
		{"InfoBoxFolder/DBError", (*GalleryHandlers).InfoBoxFolder, "/info/folder/1", &fakeHandlerQueries{GetFolderByIDErr: dbErr}, false, http.StatusInternalServerError},

		{"InfoBoxImage/InvalidID", (*GalleryHandlers).InfoBoxImage, "/info/image/abc", &fakeHandlerQueries{}, false, http.StatusNotFound},
		{"InfoBoxImage/DBConnectionError", (*GalleryHandlers).InfoBoxImage, "/info/image/1", &fakeHandlerQueries{}, true, http.StatusInternalServerError},
		{"InfoBoxImage/NotFound", (*GalleryHandlers).InfoBoxImage, "/info/image/1", &fakeHandlerQueries{GetFileViewByIDErr: sql.ErrNoRows}, false, http.StatusNotFound},
		{"InfoBoxImage/DBError", (*GalleryHandlers).InfoBoxImage, "/info/image/1", &fakeHandlerQueries{GetFileViewByIDErr: dbErr}, false, http.StatusInternalServerError},

		{"ThumbnailByID/InvalidID", (*GalleryHandlers).ThumbnailByID, "/thumbnail/abc", &fakeHandlerQueries{}, false, http.StatusNotFound},
		{"ThumbnailByID/DBConnectionError", (*GalleryHandlers).ThumbnailByID, "/thumbnail/1", &fakeHandlerQueries{}, true, http.StatusInternalServerError},
		{"ThumbnailByID/DBError", (*GalleryHandlers).ThumbnailByID, "/thumbnail/1", &fakeHandlerQueries{ThumbByFileErr: dbErr}, false, http.StatusInternalServerError},

		{"FolderThumbnailByID/InvalidID", (*GalleryHandlers).FolderThumbnailByID, "/thumbnail/folder/abc", &fakeHandlerQueries{}, false, http.StatusNotFound},
		{"FolderThumbnailByID/DBConnectionError", (*GalleryHandlers).FolderThumbnailByID, "/thumbnail/folder/1", &fakeHandlerQueries{}, true, http.StatusInternalServerError},
		{"FolderThumbnailByID/DBError", (*GalleryHandlers).FolderThumbnailByID, "/thumbnail/folder/1", &fakeHandlerQueries{GetFolderByIDErr: dbErr}, false, http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := setupTestGalleryHandlers(t, tt.queries)
			if tt.noConn {
				gh.DBRoPool = errConnPool{getErr: errors.New("no db")}
			}
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req.SetPathValue("id", path.Base(tt.path))
			w := httptest.NewRecorder()

			tt.serve(gh, w, req)

			if w.Code != tt.want {
				t.Errorf("status = %d, want %d", w.Code, tt.want)
			}
		})
	}
}
