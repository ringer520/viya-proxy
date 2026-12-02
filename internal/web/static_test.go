package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestStaticHandlerBlocksDirListingAndRawBr(t *testing.T) {
	payload := strings.Repeat("console.log('viya');", 80)
	fsys := fstest.MapFS{
		"index.html":        {Data: []byte("<html>ok</html>")},
		"assets/app.js":     {Data: []byte(payload)},
		"assets/app.js.br":  {Data: []byte("br-compressed-bytes")},
	}
	h := newStaticHandler(fsys)

	// Directory request must fall back to index.html rather than listing /assets/.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<html>ok</html>") {
		t.Fatalf("expected SPA fallback for /assets/, got %d: %q", rec.Code, rec.Body.String())
	}

	// Raw .br precompressed sidecar files must not be served directly.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app.js.br", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for raw .br file, got %d", rec.Code)
	}

	// Compressible asset sends Vary: Accept-Encoding on both 200 and 304.
	req := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	req.Header.Set("Accept-Encoding", "br")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "br" {
		t.Fatalf("expected br 200 response, got %d encoding=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("missing Vary: Accept-Encoding on 200 response: %v", rec.Header())
	}
	etag := rec.Header().Get("ETag")

	req304 := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", rec304.Code)
	}
	if !strings.Contains(rec304.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("missing Vary: Accept-Encoding on 304 response: %v", rec304.Header())
	}
}

func TestAcceptsEncodingTokenMatching(t *testing.T) {
	if acceptsEncoding("brzip, identity", "br") {
		t.Fatal("prefix match falsely accepted brzip for br")
	}
	if acceptsEncoding("gzip;q=0, identity", "gzip") {
		t.Fatal("q=0 must reject gzip")
	}
	if !acceptsEncoding("deflate, gzip;q=0.8, br;q=1.0", "br") {
		t.Fatal("exact br token should match")
	}
}
