package server

import (
	"compress/gzip"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

func (s *Server) secureWebRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !s.cfg.TrustLoopbackWebProxy {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	protos := r.Header.Values("X-Forwarded-Proto")
	return err == nil && net.ParseIP(host).IsLoopback() && len(protos) == 1 && protos[0] == "https"
}

func (s *Server) webHandler() http.Handler {
	files := gzipStatic(http.FileServer(http.Dir(s.cfg.WebDir)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.secureWebRequest(r) {
			files.ServeHTTP(w, r)
			return
		}
		// This is the static-web fallback only. API routes, WebSockets and
		// update manifests are handled separately by the relay mux.
		w.Header().Del("Service-Worker-Allowed")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		if r.Method != http.MethodHead {
			_, _ = fmt.Fprintln(w, "如需使用网页控制需要使用https")
		}
	})
}

func compressibleStaticPath(name string) bool {
	if strings.HasPrefix(name, "/api/") || strings.HasPrefix(name, "/updates/") {
		return false
	}
	if name == "/" || strings.HasSuffix(name, "/") {
		return true
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".js", ".mjs", ".css", ".html", ".svg", ".json", ".webmanifest", ".txt":
		return true
	}
	return false
}

func acceptsStaticGzip(h http.Header) bool {
	accepted := false
	for _, value := range h.Values("Accept-Encoding") {
		for item := range strings.SplitSeq(value, ",") {
			coding, params, weighted := strings.Cut(item, ";")
			if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
				continue
			}
			if weighted {
				name, value, _ := strings.Cut(params, "=")
				q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if !strings.EqualFold(strings.TrimSpace(name), "q") || err != nil || !(q > 0 && q <= 1) {
					return false
				}
			}
			accepted = true
		}
	}
	return accepted
}

func gzipStatic(files http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if compressibleStaticPath(r.URL.Path) {
			w.Header().Add("Vary", "Accept-Encoding")
			if r.Method == http.MethodGet && len(r.Header.Values("Range")) == 0 && acceptsStaticGzip(r.Header) {
				gw := &staticGzipWriter{ResponseWriter: w}
				defer gw.close()
				w = gw
			}
		}
		files.ServeHTTP(w, r)
	})
}

var staticGzipPool = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

type staticGzipWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	wroteHeader bool
}

func (w *staticGzipWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	h := w.Header()
	// FileServer has already evaluated preconditions (including weak
	// If-None-Match comparisons). Keep the same weak validator on a 304.
	if (status == http.StatusOK || status == http.StatusNotModified) && h.Get("Content-Encoding") == "" {
		if tag := h.Get("ETag"); strings.HasPrefix(tag, `"`) {
			h.Set("ETag", "W/"+tag)
		}
		if status == http.StatusOK {
			h.Del("Content-Length")
			h.Del("Accept-Ranges")
			h.Set("Content-Encoding", "gzip")
			w.gz = staticGzipPool.Get().(*gzip.Writer)
			w.gz.Reset(w.ResponseWriter)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *staticGzipWriter) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.gz != nil {
		return w.gz.Write(data)
	}
	return w.ResponseWriter.Write(data)
}

func (w *staticGzipWriter) close() {
	if w.gz != nil {
		_ = w.gz.Close()
		w.gz.Reset(io.Discard)
		staticGzipPool.Put(w.gz)
	}
}
