package server

import (
	"bytes"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/CyL-Cly/CodexRM/release"
)

func newHealthStaticHandler(t *testing.T) http.Handler {
	t.Helper()
	s, err := New(Config{
		DataDir:               t.TempDir(),
		WebDir:                filepath.Join("..", "web"),
		TrustLoopbackWebProxy: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s.Handler()
}

func TestHealthRouteAliases(t *testing.T) {
	handler := newHealthStaticHandler(t)
	var want []byte
	for _, path := range []string{"/api/v1/health", "/healthz", "/health"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", path, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s Cache-Control = %q, want no-store", path, got)
		}
		if got, _, _ := strings.Cut(rec.Header().Get("Content-Type"), ";"); got != "application/json" {
			t.Fatalf("%s Content-Type = %q, want application/json", path, got)
		}
		var health release.ServerHealth
		if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
			t.Fatalf("%s invalid JSON: %v", path, err)
		}
		if !health.OK || health.Service != "codexrm" {
			t.Fatalf("%s unexpected health: %+v", path, health)
		}
		if want == nil {
			want = rec.Body.Bytes()
		} else if !bytes.Equal(rec.Body.Bytes(), want) {
			t.Fatalf("%s body = %s, want %s", path, rec.Body.Bytes(), want)
		}
	}
}

func TestAppleTouchIcon(t *testing.T) {
	handler := newHealthStaticHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/apple-touch-icon.png", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("icon status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("icon Content-Type = %q, want image/png", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=86400" {
		t.Fatalf("icon Cache-Control = %q, want public, max-age=86400", got)
	}
	icon, err := png.Decode(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	if bounds := icon.Bounds(); bounds.Dx() != 180 || bounds.Dy() != 180 {
		t.Fatalf("icon dimensions = %dx%d, want 180x180", bounds.Dx(), bounds.Dy())
	}
}

func TestAppleTouchIconCacheControl(t *testing.T) {
	rec := httptest.NewRecorder()
	staticResponseHeaders(rec, httptest.NewRequest(http.MethodGet, "/apple-touch-icon.png", nil))
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=86400" {
		t.Fatalf("icon Cache-Control = %q, want public, max-age=86400", got)
	}
}
