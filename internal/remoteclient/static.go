package remoteclient

import (
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const webviewCSP = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self' ws://127.0.0.1:* http://127.0.0.1:* blob: data:; worker-src 'self' blob:; child-src 'self' blob: data:; frame-src 'self' blob: data:; media-src 'self' blob: data:; object-src 'none'; base-uri 'self'; form-action 'self'"

var staticMIME = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".cjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".map":         "application/json; charset=utf-8",
	".wasm":        "application/wasm",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".avif":        "image/avif",
	".ico":         "image/x-icon",
	".bmp":         "image/bmp",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".otf":         "font/otf",
	".wav":         "audio/wav",
	".mp3":         "audio/mpeg",
	".ogg":         "audio/ogg",
	".mp4":         "video/mp4",
	".webm":        "video/webm",
	".txt":         "text/plain; charset=utf-8",
	".xml":         "application/xml",
	".webmanifest": "application/manifest+json",
}

func mimeForStatic(ext string) string {
	ext = strings.ToLower(ext)
	if mt, ok := staticMIME[ext]; ok {
		return mt
	}
	return "application/octet-stream"
}

func resolveWebDir(requested string) string {
	var candidates []string
	if strings.TrimSpace(requested) != "" {
		candidates = append(candidates, requested)
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "webview"),
			filepath.Join(dir, "webview", "webview"),
			filepath.Join(dir, "..", "webview"),
			filepath.Join(dir, "..", "webview", "webview"),
			filepath.Join(dir, "web"),
		)
	}
	candidates = append(candidates,
		"webview",
		filepath.Join("build", "bin", "desktop", "webview"),
		filepath.Join("build", ".work", "codex-webview", "webview"),
	)
	seen := map[string]bool{}
	for _, c := range candidates {
		abs, err := filepath.Abs(c)
		if err != nil || seen[abs] {
			continue
		}
		seen[abs] = true
		if fileExists(filepath.Join(abs, "index.html")) {
			return abs
		}
		if fileExists(filepath.Join(abs, "webview", "index.html")) {
			return filepath.Join(abs, "webview")
		}
	}
	if strings.TrimSpace(requested) != "" {
		abs, _ := filepath.Abs(requested)
		return abs
	}
	return ""
}

func (s *Server) staticHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeMethodNotAllowed(w, http.MethodGet, http.MethodHead)
			return
		}
		upath := r.URL.Path
		if upath == "/" || upath == "/index.html" {
			s.serveIndex(w, r)
			return
		}
		cleaned := path.Clean("/" + upath)
		rel := strings.TrimPrefix(cleaned, "/")
		if rel == "" || strings.Contains(rel, "\\") || strings.HasPrefix(rel, "../") || rel == ".." {
			http.NotFound(w, r)
			return
		}
		if s.webDir != "" {
			root, err := os.OpenRoot(s.webDir)
			if err == nil {
				defer root.Close()
				if fi, err := root.Stat(filepath.ToSlash(rel)); err == nil && !fi.IsDir() {
					s.serveStaticFile(w, r, root, filepath.ToSlash(rel))
					return
				}
			}
		}
		if s.opts.EmbeddedWeb != nil {
			if f, err := s.opts.EmbeddedWeb.Open(rel); err == nil {
				defer f.Close()
				if st, serr := f.Stat(); serr == nil && !st.IsDir() {
					if data, rerr := io.ReadAll(f); rerr == nil {
						w.Header().Set("Content-Type", mimeForStatic(path.Ext(rel)))
						w.Header().Set("X-Content-Type-Options", "nosniff")
						_, _ = w.Write(data)
						return
					}
				}
			}
		}
		if !strings.HasPrefix(rel, "api/") && !strings.HasPrefix(rel, "ws/") && !strings.HasPrefix(rel, "assets/") && !strings.Contains(path.Base(rel), ".") {
			s.serveIndex(w, r)
			return
		}
		http.NotFound(w, r)
	})
}

func withinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	var data []byte
	var err error
	if s.webDir != "" {
		if root, rootErr := os.OpenRoot(s.webDir); rootErr == nil {
			f, openErr := root.Open("index.html")
			if openErr == nil {
				data, err = io.ReadAll(f)
				_ = f.Close()
			} else {
				err = openErr
			}
			_ = root.Close()
		} else {
			err = rootErr
		}
	}
	if (err != nil || len(data) == 0) && s.opts.EmbeddedWeb != nil {
		data, err = fs.ReadFile(s.opts.EmbeddedWeb, "index.html")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", webviewCSP)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	if err != nil || len(data) == 0 {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<!doctype html><html><body style="font-family:system-ui;background:#181818;color:#eee;padding:32px"><h2>CodexRM 客户端</h2><p>未找到 Codex 前端资源目录（webview/index.html）。请重新安装完整客户端或检查安装目录中的 webview 文件夹。</p></body></html>`))
		return
	}
	html := string(data)
	if !strings.Contains(html, "/codexrm/preload-shim.js") {
		inject := `<link rel="stylesheet" href="/assets/c1686baad7bb.css">` +
			`<link rel="stylesheet" href="/codexrm/overlay.css">` +
			`<script src="/codexrm/capnweb-iife.js"></script>` +
			`<script src="/codexrm/project-catalog.js"></script>` +
			`<script src="/codexrm/model-catalog.js"></script>` +
			`<script src="/codexrm/preload-shim.js"></script>`
		if idx := strings.Index(html, "</head>"); idx >= 0 {
			html = html[:idx] + inject + html[idx:]
		} else {
			html = inject + html
		}
	}
	if !strings.Contains(html, "/codexrm/overlay.js") {
		overlayTag := `<script type="module" src="/codexrm/overlay.js"></script>`
		if idx := strings.Index(html, "</body>"); idx >= 0 {
			html = html[:idx] + overlayTag + html[idx:]
		} else {
			html += overlayTag
		}
	}
	_, _ = w.Write([]byte(html))
}

func (s *Server) serveStaticFile(w http.ResponseWriter, r *http.Request, root *os.Root, rel string) {
	f, err := root.Open(rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	lower := strings.ToLower(rel)
	ext := strings.ToLower(path.Ext(rel))
	if strings.HasSuffix(lower, ".codex-gzip") {
		if strings.HasPrefix(lower, "assets/locales/") {
			// Locale loaders pipe the response through DecompressionStream("gzip"),
			// so serve the raw gzip bytes without Content-Encoding.
			w.Header().Set("Content-Type", "application/gzip")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "public, max-age=86400")
			if st, serr := f.Stat(); serr == nil {
				http.ServeContent(w, r, path.Base(rel), st.ModTime(), f)
				return
			}
			_, _ = io.Copy(w, f)
			return
		}
		gz, zerr := gzip.NewReader(f)
		if zerr != nil {
			http.Error(w, "invalid compressed asset", http.StatusInternalServerError)
			return
		}
		defer gz.Close()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = io.Copy(w, gz)
		return
	}
	if ext == ".html" {
		data, rerr := io.ReadAll(f)
		if rerr != nil {
			http.Error(w, "asset read failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", webviewCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
		return
	}
	w.Header().Set("Content-Type", mimeForStatic(ext))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if strings.HasPrefix(rel, "codexrm/") || ext == ".js" || ext == ".mjs" || ext == ".css" {
		w.Header().Set("Cache-Control", "no-cache")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	if st, serr := f.Stat(); serr == nil {
		http.ServeContent(w, r, path.Base(rel), st.ModTime(), f)
		return
	}
	_, _ = io.Copy(w, f)
}
