package cachelite_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// TestHTTPCacheMiddleware_ConcurrentLookupPath verifies that concurrent
// requests for a cached page, as preload makes, are all served from the cache
// with the cached body.
func TestHTTPCacheMiddleware_ConcurrentLookupPath(t *testing.T) {
	db := createTestDBPool(t)

	const payload = "<html><body>concurrent cache payload</body></html>"
	var handlerCalls atomic.Int64
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlerCalls.Add(1)
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(payload))
	})

	cfg := defaultConfig()
	cfg.CacheableRoutes = []string{"/gallery"}
	mw := createTestMiddlewareWithSubmit(t, db, cfg).Middleware(handler)

	// Every request asks for the gallery-content variant, the one preload warms.
	newRequest := func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/gallery/123", nil)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", "gallery-content")
		return req
	}

	// Prime the cache; the test middleware stores the entry before returning.
	prime := httptest.NewRecorder()
	mw.ServeHTTP(prime, newRequest())
	if got := prime.Header().Get("X-Cache"); got != "MISS" {
		t.Fatalf("prime request X-Cache = %q, want MISS", got)
	}

	const workers = 24
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			w := httptest.NewRecorder()
			mw.ServeHTTP(w, newRequest())
			if w.Code != http.StatusOK {
				t.Errorf("status = %d, want %d", w.Code, http.StatusOK)
			}
			if got := w.Header().Get("X-Cache"); got != "HIT" {
				t.Errorf("X-Cache = %q, want HIT", got)
			}
			if got := w.Body.String(); got != payload {
				t.Errorf("body = %q, want %q", got, payload)
			}
		})
	}
	wg.Wait()

	if n := handlerCalls.Load(); n != 1 {
		t.Errorf("handler called %d times, want 1 (the prime only)", n)
	}
}
