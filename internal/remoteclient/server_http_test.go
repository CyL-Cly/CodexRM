package remoteclient

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFixtureWebDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	html := `<!doctype html><html><head><title>Fixture</title></head><body><div id="root"></div><script type="module" src="/assets/348410.abc.js"></script></body></html>`
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(html), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "348410.abc.js"), []byte("window.__fixture=1;"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "c1686baad7bb.css"), []byte("body{margin:0}"), 0644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func startTestServer(t *testing.T, opts Options) *Server {
	t.Helper()
	base := t.TempDir()
	if opts.StateDir == "" {
		opts.StateDir = filepath.Join(base, ".state")
	}
	if opts.DataDir == "" {
		opts.DataDir = filepath.Join(base, "data")
	}
	if opts.WebDir == "" {
		opts.WebDir = writeFixtureWebDir(t)
	}
	opts.EphemeralPort = true
	ctx, cancel := context.WithCancel(context.Background())
	s, err := New(ctx, opts)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if _, err := s.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		cctx, cc := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.Close(cctx)
		cc()
	})
	return s
}

func doTestRequest(t *testing.T, method, fullURL string, body []byte, contentType string, headers map[string]string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, fullURL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		if strings.EqualFold(k, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

func TestGuardAuthAndStaticRoutes(t *testing.T) {
	s := startTestServer(t, Options{})
	base := strings.TrimRight(s.URL(), "/")
	bearer := map[string]string{"Authorization": "Bearer " + s.Token(), "X-CodexRM-CSRF": "1"}

	// 1. Unauthorized bootstrap -> 401.
	code, _, _ := doTestRequest(t, "GET", base+"/api/client/bootstrap", nil, "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("unauth bootstrap status = %d, want 401", code)
	}

	// 2. Health allowed without token.
	code, _, body := doTestRequest(t, "GET", base+"/api/client/health", nil, "", nil)
	if code != http.StatusOK || !bytes.Contains(body, []byte(`"ok":true`)) {
		t.Fatalf("health status=%d body=%s", code, body)
	}

	// 3. Wrong token auth -> 401, correct token -> 200 + HttpOnly SameSite cookie.
	code, _, _ = doTestRequest(t, "POST", base+"/api/client/auth", []byte(`{"token":"wrong"}`), "application/json", map[string]string{"Origin":base})
	if code != http.StatusUnauthorized {
		t.Fatalf("wrong token auth = %d, want 401", code)
	}
	code, hdr, body := doTestRequest(t, "POST", base+"/api/client/auth", []byte(`{"token":"`+s.Token()+`"}`), "application/json", map[string]string{"Origin": base})
	if code != http.StatusOK {
		t.Fatalf("valid auth = %d body=%s", code, body)
	}
	setCookie := strings.Join(hdr.Values("Set-Cookie"), "; ")
	if !strings.Contains(setCookie, sessionCookieName+"=") || !strings.Contains(strings.ToLower(setCookie), "httponly") || !strings.Contains(strings.ToLower(setCookie), "samesite=strict") {
t.Fatal("session flags wrong")
	}

	// Cookie auth works without Bearer.
	code, _, _ = doTestRequest(t, "GET", base+"/api/client/bootstrap", nil, "", map[string]string{"Cookie": sessionCookieName + "=" + s.Token()})
	if code != http.StatusOK {
		t.Fatalf("cookie-auth bootstrap = %d, want 200", code)
	}

	// 4. Bearer auth works and bootstrap has all expected top-level keys.
	code, _, body = doTestRequest(t, "GET", base+"/api/client/bootstrap", nil, "", bearer)
	if code != http.StatusOK {
		t.Fatalf("bearer bootstrap = %d", code)
	}
	var boot map[string]any
	if json.Unmarshal(body, &boot) != nil {
		t.Fatal("bootstrap JSON invalid")
	}
	for _, k := range []string{"devices", "prefs", "activeDeviceId", "receipts", "offline", "transfers", "promptPresets", "update"} {
		if _, ok := boot[k]; !ok {
			t.Fatalf("bootstrap missing key %q: %s", k, body)
		}
	}
	if boot["webDirFound"] != true {
		t.Fatalf("webDirFound should be true: %v", boot["webDirFound"])
	}

	// 5. Wrong Origin rejected with 403.
	code, _, _ = doTestRequest(t, "GET", base+"/api/client/bootstrap", nil, "", map[string]string{"Authorization": "Bearer " + s.Token(), "Origin": "http://evil.example"})
	if code != http.StatusForbidden {
		t.Fatalf("cross-origin bootstrap = %d, want 403", code)
	}
	// Matching Origin allowed.
	code, _, _ = doTestRequest(t, "GET", base+"/api/client/bootstrap", nil, "", map[string]string{"Authorization": "Bearer " + s.Token(), "Origin": base})
	if code != http.StatusOK {
		t.Fatalf("same-origin bootstrap with Origin = %d, want 200", code)
	}
	// Non-loopback Host header rejected with 403.
	code, _, _ = doTestRequest(t, "GET", base+"/api/client/health", nil, "", map[string]string{"Host": "attacker.example"})
	if code != http.StatusForbidden {
		t.Fatalf("non-loopback Host = %d, want 403", code)
	}

	// 6. SPA index serves patched tags and clean CSP (auto-injected if missing).
	code, hdr, body = doTestRequest(t, "GET", base+"/", nil, "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET / = %d", code)
	}
	html := string(body)
	for _, tag := range []string{`id="root"`, "c1686baad7bb.css", "/codexrm/preload-shim.js", "/codexrm/overlay.js", "/codexrm/capnweb-iife.js"} {
		if !strings.Contains(html, tag) {
			t.Fatalf("served index.html missing %q:\n%s", tag, html)
		}
	}
	csp := hdr.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "https://*.stripe.com") {
		t.Fatalf("unexpected CSP: %s", csp)
	}

	// 7. Static JS MIME and traversal protection.
	code, hdr, body = doTestRequest(t, "GET", base+"/assets/348410.abc.js", nil, "", nil)
	if code != http.StatusOK || !strings.HasPrefix(hdr.Get("Content-Type"), "text/javascript") {
		t.Fatalf("asset js: status=%d ct=%s body=%s", code, hdr.Get("Content-Type"), body)
	}
	code, _, _ = doTestRequest(t, "GET", base+"/assets/..%2f..%2findex.html", nil, "", nil)
	if code == http.StatusInternalServerError {
		t.Fatal("path traversal produced 500")
	}

	// 8. Preferences round-trip and clamping.
	code, _, body = doTestRequest(t, "PUT", base+"/api/client/preferences", []byte(`{"theme":"light","fontScale":9,"wallpaperOpacity":0.3}`), "application/json", bearer)
	if code != http.StatusOK {
		t.Fatalf("PUT preferences = %d body=%s", code, body)
	}
	var prefs Preferences
	json.Unmarshal(body, &prefs)
	if prefs.Theme != "light" || prefs.FontScale > 2.0 || prefs.WallpaperOpacity != 0.3 {
		t.Fatalf("preferences merge/clamp wrong: %+v", prefs)
	}

	// 9. Wallpaper upload & fetch & delete (1x1 PNG header bytes).
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4, 5, 6}
	code, _, body = doTestRequest(t, "POST", base+"/api/client/wallpaper", pngBytes, "image/png", bearer)
	if code != http.StatusOK || !bytes.Contains(body, []byte("wallpaper")) {
		t.Fatalf("upload wallpaper status=%d body=%s", code, body)
	}
	code, _, body = doTestRequest(t, "GET", base+"/api/client/wallpaper/file", nil, "", bearer)
	if code != http.StatusOK || !bytes.Equal(body, pngBytes) {
		t.Fatalf("fetch wallpaper file mismatch: status=%d len=%d", code, len(body))
	}
	code, _, _ = doTestRequest(t, "DELETE", base+"/api/client/wallpaper", nil, "", bearer)
	if code != http.StatusOK {
		t.Fatalf("delete wallpaper = %d", code)
	}

	// 10. Persisted atoms state round-trip.
	code, _, body = doTestRequest(t, "PUT", base+"/api/client/persisted-atoms", []byte(`{"state":{"theme-mode":"dark","sidebar-open":true}}`), "application/json", bearer)
	if code != http.StatusOK {
		t.Fatalf("PUT persisted-atoms = %d body=%s", code, body)
	}
	code, _, body = doTestRequest(t, "GET", base+"/api/client/persisted-atoms", nil, "", bearer)
	if code != http.StatusOK || !bytes.Contains(body, []byte(`"sidebar-open":true`)) {
		t.Fatalf("GET persisted-atoms = %d body=%s", code, body)
	}

	// 11. QR code generation.
	code, _, body = doTestRequest(t, "POST", base+"/api/client/qr", []byte(`{"text":"codexrm://pair?code=test123"}`), "application/json", bearer)
	if code != http.StatusOK || !bytes.Contains(body, []byte(`"dataUrl":"data:image/png;base64,`)) {
		t.Fatalf("QR generation failed: status=%d body=%s", code, body)
	}

	// 12. Pair preview for cleartext link (no network claim!).
	code, _, body = doTestRequest(t, "POST", base+"/api/client/pair/preview", []byte(`{"input":"http://192.0.2.1:8080/#pair=rm2.route.abc"}`), "application/json", bearer)
	if code != http.StatusOK || !bytes.Contains(body, []byte(`"requiresCleartextWarning":true`)) {
		t.Fatalf("pair/preview cleartext flag missing: %s", body)
	}
	// Actual /pair without allowCleartext is blocked locally without touching network.
	code, _, body = doTestRequest(t, "POST", base+"/api/client/pair", []byte(`{"input":"rm2.route.abc","server":"http://192.0.2.1:8080"}`), "application/json", bearer)
	if code != http.StatusOK || !bytes.Contains(body, []byte(`"cleartextBlocked":true`)) {
		t.Fatalf("pair cleartext block failed: %s", body)
	}

	// 13. Visualization frame route isolation CSP + ticket expiry.
	s.visMu.Lock()
	s.visTickets["ticket-test-123"] = visTicket{html: `<html><body><script>document.body.dataset.ok="1";</script></body></html>`, expiresAt: nowMS() + 60000}
	s.visTickets["ticket-expired"] = visTicket{html: `<p>old</p>`, expiresAt: nowMS() - 1000}
	s.visMu.Unlock()
	code, hdr, body = doTestRequest(t, "GET", base+"/api/client/visualization/frame?ticket=ticket-test-123", nil, "", nil)
	if code != http.StatusOK || !bytes.Contains(body, []byte("document.body.dataset.ok")) {
		t.Fatalf("visualization frame status=%d body=%s", code, body)
	}
	vcsp := hdr.Get("Content-Security-Policy")
	if !strings.Contains(vcsp, "connect-src 'none'") || !strings.Contains(vcsp, "script-src 'unsafe-inline'") {
		t.Fatalf("visualization frame CSP wrong: %s", vcsp)
	}
	code, _, _ = doTestRequest(t, "GET", base+"/api/client/visualization/frame?ticket=ticket-expired", nil, "", nil)
	if code != http.StatusNotFound {
		t.Fatalf("expired visualization ticket status = %d, want 404", code)
	}

	// 14. Transfer cancel invokes context cancellation and sets status cancelled.
	ctx, cancelFn := context.WithCancel(context.Background())
	defer cancelFn()
	item := s.transfers.createItem(TransferItem{DeviceID: "d1", Name: "big.bin", Size: 1000, Status: "running", Direction: "download", Kind: "workspace-file"}, cancelFn)
	if _, err := s.transfers.cancel(item.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("transfer cancel did not cancel context")
	}
	gotItem, ok := s.transfers.get(item.ID)
	if !ok || gotItem.Status != "cancelled" {
		t.Fatalf("transfer status after cancel: %+v", gotItem)
	}
	// Subsequent items can be created without interference (slot released).
	item2 := s.transfers.createItem(TransferItem{DeviceID: "d1", Name: "next.bin", Size: 10, Status: "queued"}, func() {})
	s.transfers.setStatus(item2.ID, "done", "", filepath.Join(t.TempDir(), "next.bin"))
	doneItem, _ := s.transfers.get(item2.ID)
	if doneItem.Status != "done" {
		t.Fatalf("second transfer after cancel did not complete: %+v", doneItem)
	}
}

func TestStaticCodexGzipLocalesServedRaw(t *testing.T) {
	dir := writeFixtureWebDir(t)
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write([]byte(`["hello"]`)); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	localeDir := filepath.Join(dir, "assets", "locales")
	blockDir := filepath.Join(dir, "assets", "learning-block")
	if err := os.MkdirAll(localeDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(blockDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localeDir, "zh-CN.keys.json.codex-gzip"), gzBuf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blockDir, "demo.json.codex-gzip"), gzBuf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	s := startTestServer(t, Options{WebDir: dir})
	base := strings.TrimRight(s.URL(), "/")

	code, hdr, body := doTestRequest(t, "GET", base+"/assets/locales/zh-CN.keys.json.codex-gzip", nil, "", nil)
	if code != http.StatusOK {
		t.Fatalf("locale codex-gzip status=%d", code)
	}
	if hdr.Get("Content-Encoding") != "" {
		t.Fatalf("locale codex-gzip must not set Content-Encoding, got %q", hdr.Get("Content-Encoding"))
	}
	if !bytes.Equal(body, gzBuf.Bytes()) {
		t.Fatalf("locale codex-gzip was modified instead of served raw (len=%d want=%d)", len(body), gzBuf.Len())
	}
	if cc := hdr.Get("Cache-Control"); cc != "public, max-age=86400" || strings.Contains(cc, "immutable") {
		t.Fatalf("locale codex-gzip Cache-Control = %q, want public, max-age=86400 without immutable", cc)
	}
	if ct := hdr.Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("locale codex-gzip Content-Type = %q, want application/gzip", ct)
	}

	code, hdr, body = doTestRequest(t, "GET", base+"/assets/learning-block/demo.json.codex-gzip", nil, "", nil)
	if code != http.StatusOK || string(body) != `["hello"]` || !strings.Contains(hdr.Get("Content-Type"), "application/json") {
		t.Fatalf("non-locale codex-gzip unexpected: status=%d ct=%q body=%q", code, hdr.Get("Content-Type"), body)
	}
}

func TestStaticCacheControlAndCSPHeaders(t *testing.T) {
	dir := writeFixtureWebDir(t)
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("assets/async/509236.test.mjs", "export default 1;")
	mustWrite("codexrm/preload-shim.js", "window.__shim=1;")
	mustWrite("assets/logo.png", "png-bytes")
	mustWrite("assets/locales/zh-CN.keys.json.codex-gzip", "raw-gzip-placeholder")
	mustWrite("sub/page.html", "<!doctype html><html><body>sub</body></html>")

	s := startTestServer(t, Options{WebDir: dir})
	base := strings.TrimRight(s.URL(), "/")

	for _, p := range []string{
		"/assets/348410.abc.js",
		"/assets/async/509236.test.mjs",
		"/codexrm/preload-shim.js",
		"/assets/c1686baad7bb.css",
	} {
		code, hdr, _ := doTestRequest(t, "GET", base+p, nil, "", nil)
		cc := hdr.Get("Cache-Control")
		if code != http.StatusOK || cc != "no-cache" || strings.Contains(cc, "immutable") {
			t.Fatalf("GET %s status=%d Cache-Control=%q, want no-cache without immutable", p, code, cc)
		}
	}

	code, hdr, _ := doTestRequest(t, "GET", base+"/assets/logo.png", nil, "", nil)
	if code != http.StatusOK || hdr.Get("Cache-Control") != "public, max-age=86400" || strings.Contains(hdr.Get("Cache-Control"), "immutable") {
		t.Fatalf("png Cache-Control = %q, want public, max-age=86400 without immutable", hdr.Get("Cache-Control"))
	}

	code, hdr, body := doTestRequest(t, "GET", base+"/assets/locales/zh-CN.keys.json.codex-gzip", nil, "", nil)
	if code != http.StatusOK || string(body) != "raw-gzip-placeholder" {
		t.Fatalf("locale gzip status=%d body=%q", code, body)
	}
	if hdr.Get("Content-Type") != "application/gzip" {
		t.Fatalf("locale gzip Content-Type = %q, want application/gzip", hdr.Get("Content-Type"))
	}
	if hdr.Get("Content-Encoding") != "" {
		t.Fatalf("locale gzip must not set Content-Encoding, got %q", hdr.Get("Content-Encoding"))
	}
	if cc := hdr.Get("Cache-Control"); cc != "public, max-age=86400" || strings.Contains(cc, "immutable") {
		t.Fatalf("locale gzip Cache-Control = %q, want public, max-age=86400 without immutable", cc)
	}

	for _, p := range []string{"/", "/index.html", "/sub/page.html", "/settings"} {
		code, hdr, _ = doTestRequest(t, "GET", base+p, nil, "", nil)
		if code != http.StatusOK {
			t.Fatalf("GET %s status=%d, want 200", p, code)
		}
		if csp := hdr.Get("Content-Security-Policy"); csp != webviewCSP {
			t.Fatalf("GET %s CSP changed: got %q want %q", p, csp, webviewCSP)
		}
		if cc := hdr.Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("GET %s Cache-Control = %q, want no-cache", p, cc)
		}
	}
}
