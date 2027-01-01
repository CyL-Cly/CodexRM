package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func staticRequest(handler http.Handler, method, target, encoding string, headers http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "https://example.com"+target, nil)
	if encoding != "" {
		req.Header.Set("Accept-Encoding", encoding)
	}
	for key, values := range headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestGzipStaticMarkdown(t *testing.T) {
	handler := newHealthStaticHandler(t)
	raw, err := os.ReadFile(filepath.Join("..", "web", "chat-markdown.js"))
	if err != nil {
		t.Fatal(err)
	}
	const asset = "/chat-markdown.js?v=20270101-1"
	rec := staticRequest(handler, "GET", asset, "br, GZip; q=0.8", nil)
	h := rec.Result().Header
	if rec.Code != 200 || h.Get("Content-Encoding") != "gzip" || h.Get("Vary") != "Accept-Encoding" ||
		h.Get("Content-Length") != "" || !strings.Contains(h.Get("Cache-Control"), "immutable") {
		t.Fatalf("gzip response: %d %v", rec.Code, h)
	}
	if rec.Body.Len() >= len(raw)/2 {
		t.Fatalf("gzip size %d, original %d", rec.Body.Len(), len(raw))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	if decoded, err := io.ReadAll(zr); err != nil || !bytes.Equal(decoded, raw) {
		t.Fatalf("gzip round trip failed: decoded %d bytes, err=%v", len(decoded), err)
	}
	modified := h.Get("Last-Modified")
	if modified == "" {
		t.Fatal("missing Last-Modified")
	}

	for _, tc := range []struct {
		name, method, encoding string
		headers                http.Header
		status                 int
		body                   []byte
	}{
		{"identity", "GET", "", nil, 200, raw},
		{"disabled", "GET", "br, gzip;q=0, *;q=1", nil, 200, raw},
		{"zero weight", "GET", "GZIP ; Q = 0.000", nil, 200, raw},
		{"wildcard", "GET", "*", nil, 200, raw},
		{"other coding", "GET", "x-gzip", nil, 200, raw},
		{"range", "GET", "gzip", http.Header{"Range": {"bytes=3-9"}}, 206, raw[3:10]},
		{"empty range", "GET", "gzip", http.Header{"Range": {""}}, 200, raw},
		{"modified since", "GET", "gzip", http.Header{"If-Modified-Since": {modified}}, 304, nil},
		{"any validator", "GET", "gzip", http.Header{"If-None-Match": {"*"}}, 304, nil},
		{"head", "HEAD", "gzip", nil, 200, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := staticRequest(handler, tc.method, asset, tc.encoding, tc.headers)
			h := got.Result().Header
			if got.Code != tc.status || h.Get("Content-Encoding") != "" || h.Get("Vary") != "Accept-Encoding" ||
				!bytes.Equal(got.Body.Bytes(), tc.body) {
				t.Fatalf("response: %d %v, body length %d", got.Code, h, got.Body.Len())
			}
			if got.Code == 200 && h.Get("Content-Length") != strconv.Itoa(len(raw)) {
				t.Fatalf("identity Content-Length = %q", h.Get("Content-Length"))
			}
		})
	}
}

func TestGzipStaticExclusions(t *testing.T) {
	handler := newHealthStaticHandler(t)
	for _, tc := range []struct {
		path string
		code int
	}{
		{"/apple-touch-icon.png", 200},
		{"/api/v1/health", 200},
		{"/api/unknown.json", 404},
		{"/missing.js", 404},
	} {
		rec := staticRequest(handler, "GET", tc.path, "gzip", nil)
		if rec.Code != tc.code || rec.Header().Get("Content-Encoding") != "" ||
			bytes.HasPrefix(rec.Body.Bytes(), []byte{0x1f, 0x8b}) {
			t.Fatalf("%s: %d %v", tc.path, rec.Code, rec.Header())
		}
	}
	for _, path := range []string{"/api/a.json", "/updates/a.js", "/a.png", "/a.ico", "/a.zip", "/a.apk"} {
		if compressibleStaticPath(path) {
			t.Errorf("unexpected compression for %s", path)
		}
	}
	for _, path := range []string{"/", "/asset.js", "/asset.mjs", "/asset.css", "/asset.html", "/asset.svg", "/asset.json", "/asset.webmanifest", "/asset.txt"} {
		if !compressibleStaticPath(path) {
			t.Errorf("missing compression for %s", path)
		}
	}
}

func TestGzipStaticValidatorsAndExistingEncoding(t *testing.T) {
	handler := gzipStatic(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/encoded.js" {
			w.Header().Set("Content-Encoding", "br")
		}
		w.Header().Set("ETag", `"version"`)
		http.ServeContent(w, r, "asset.js", time.Time{}, strings.NewReader("asset"))
	}))
	rec := staticRequest(handler, "GET", "/asset.js", "gzip", nil)
	tag := rec.Header().Get("ETag")
	if tag != `W/"version"` || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("transformed response: %v", rec.Header())
	}
	rec = staticRequest(handler, "GET", "/asset.js", "gzip", http.Header{"If-None-Match": {tag}})
	if rec.Code != 304 || rec.Body.Len() != 0 || rec.Header().Get("ETag") != tag || rec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("conditional response: %d %v, body length %d", rec.Code, rec.Header(), rec.Body.Len())
	}
	rec = staticRequest(handler, "GET", "/encoded.js", "gzip", nil)
	if rec.Header().Get("Content-Encoding") != "br" || rec.Header().Get("ETag") != `"version"` || rec.Body.String() != "asset" {
		t.Fatalf("changed pre-encoded response: %d %v", rec.Code, rec.Header())
	}
}
