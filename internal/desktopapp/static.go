package desktopapp

import (
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/CyL-Cly/CodexRM/desktop"
)

const placeholderHTML = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>CodexRM Desktop</title><style>body{font:15px system-ui,sans-serif;background:#171717;color:#eee;margin:0;display:grid;place-items:center;min-height:100vh}main{max-width:42rem;padding:2rem;text-align:center}code{color:#9cdcfe}</style></head><body><main><h1>CodexRM Desktop</h1><p>桌面前端尚未安装。后端已在 <code>127.0.0.1</code> 上运行。</p></main></body></html>`

func serveFSFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) bool {
	f, err := fsys.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if ext := path.Ext(name); ext != "" {
		if ctype := mime.TypeByExtension(ext); ctype != "" {
			w.Header().Set("Content-Type", ctype)
		}
	}
	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, name, info.ModTime(), rs)
		return true
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return false
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return true
}

func staticHandler(dir string) http.Handler {
	overrideRoot := sync.OnceValue(func() string {
		if dir == "" {
			return ""
		}
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return filepath.Clean(dir)
		}
		return ""
	})
	embedded := sync.OnceValue(func() fs.FS {
		sub, err := desktop.WebFS()
		if err != nil {
			return nil
		}
		return sub
	})
	diskFallback := sync.OnceValue(func() string {
		exe, _ := os.Executable()
		for _, candidate := range []string{filepath.Join(filepath.Dir(exe), "..", "web"), filepath.Join("desktop", "web")} {
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				return filepath.Clean(candidate)
			}
		}
		return ""
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if name == "" {
			name = "index.html"
		}
		if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") {
			http.NotFound(w, r)
			return
		}
		tryDisk := func(base string) bool {
			if base == "" {
				return false
			}
			for _, file := range []string{name, "index.html"} {
				f, err := os.OpenInRoot(base, filepath.FromSlash(file))
				if err == nil {
					defer f.Close()
					if info, err := f.Stat(); err == nil && info.Mode().IsRegular() {
						http.ServeContent(w, r, file, info.ModTime(), f)
						return true
					}
				}
				if path.Ext(name) != "" {
					break
				}
			}
			return false
		}
		if tryDisk(overrideRoot()) {
			return
		}
		if sub := embedded(); sub != nil {
			for _, file := range []string{name, "index.html"} {
				if serveFSFile(w, r, sub, file) {
					return
				}
				if path.Ext(name) != "" {
					break
				}
			}
		}
		if tryDisk(diskFallback()) {
			return
		}
		if path.Ext(name) != "" && name != "index.html" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(placeholderHTML))
	})
}
