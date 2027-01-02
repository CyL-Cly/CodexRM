// Package desktopapp runs the private loopback backend owned by the desktop shell.
package desktopapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/release"
)

type object = map[string]any

type server struct {
	ctx       context.Context
	opts      Options
	store     *store
	host      desktopHost
	devices   atomic.Int32
	updateMu  sync.Mutex
	events    hub
	restartMu sync.Mutex
	mu        sync.RWMutex
	session   *session
	codex     codexInfo
}

func handshake(w io.Writer, value any) error {
	if err := json.NewEncoder(w).Encode(value); err != nil {
		return err
	}
	if f, ok := w.(interface{ Flush() error }); ok {
		return f.Flush()
	}
	return nil
}

func Run(parent context.Context, opts Options) (err error) {
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	announced := false
	defer func() {
		if err != nil && !announced {
			_ = handshake(opts.Stdout, object{"type": "error", "message": err.Error()})
		}
	}()
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", opts.Port))
	if err != nil {
		return fmt.Errorf("desktop listener: %w", err)
	}
	defer ln.Close()
	if opts.StateDir == "" {
		switch {
		case opts.ConfigPath != "":
			opts.StateDir = filepath.Dir(opts.ConfigPath)
		case opts.DataDir != "":
			opts.StateDir = opts.DataDir
		default:
			dir, err := os.UserConfigDir()
			if err != nil {
				return err
			}
			opts.StateDir = filepath.Join(dir, "CodexRM", ".state")
		}
		if opts.Mock {
			opts.StateDir = filepath.Join(opts.StateDir, "desktop-mock")
		}
	}
	if err := os.MkdirAll(opts.StateDir, 0700); err != nil {
		return fmt.Errorf("desktop state directory: %w", err)
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	s := &server{ctx: ctx, opts: opts, store: openStore(opts.StateDir, opts.Mock)}
	if err = s.configure(); err != nil {
		return err
	}
	defer s.stopCodex()
	err = s.restart()
	if parent.Err() != nil {
		return nil
	}
	// Keep the desktop available to diagnose a missing CLI and retry startup.
	if err != nil && opts.Mock {
		return err
	}
	var wg sync.WaitGroup
	var hostErr error
	if s.host != nil {
		wg.Add(2)
		go func() { defer wg.Done(); hostErr = s.host.Run(ctx); cancel() }()
		go func() { defer wg.Done(); s.watchHost() }()
	}
	g := guard{host: ln.Addr().String(), token: newToken()}
	httpd := &http.Server{Handler: g.protect(s.routes(g), staticHandler(opts.WebDir)),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 45 * time.Second, IdleTimeout: 90 * time.Second,
		MaxHeaderBytes: 32 << 10}
	done := make(chan error, 1)
	go func() { done <- httpd.Serve(ln); cancel() }()
	defer func() {
		cancel()
		s.events.close()
		shutdown, stop := context.WithTimeout(context.Background(), 4*time.Second)
		defer stop()
		if httpd.Shutdown(shutdown) != nil {
			_ = httpd.Close()
		}
		serveErr := <-done
		wg.Wait()
		if err == nil && !errors.Is(serveErr, http.ErrServerClosed) {
			err = serveErr
		}
		if err == nil {
			err = hostErr
		}
	}()
	_, info := s.current()
	announced = true
	if err = handshake(opts.Stdout, ready{"ready", "http://" + g.host + "/", g.token, release.VersionName, release.VersionCode, opts.Mock, info.Found, info.Path}); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func (s *server) routes(g guard) http.Handler {
	mux := http.NewServeMux()
	methods := map[string][]string{"auth": {"POST"}}
	route := func(method, path string, h http.HandlerFunc) {
		mux.HandleFunc(method+" "+prefix+path, h)
		methods[path] = append(methods[path], method)
		if method == http.MethodGet {
			methods[path] = append(methods[path], http.MethodHead)
		}
	}
	route("GET", "ws", s.socket(g))
	route("GET", "bootstrap", s.bootstrap)
	route("GET", "preferences", func(w http.ResponseWriter, _ *http.Request) { respond(w, s.store.preferences()) })
	route("PUT", "preferences", s.store.putPrefs)
	route("GET", "workspaces", s.workspaceList)
	route("POST", "workspaces", s.changeWorkspace)
	route("DELETE", "workspaces", s.changeWorkspace)
	route("GET", "fs/list", listFiles)
	route("GET", "diff", s.diff)
	route("POST", "codex/restart", func(w http.ResponseWriter, r *http.Request) {
		if s.restart() != nil {
			fail(w, 503, "Codex could not be started")
			return
		}
		_, info := s.current()
		respond(w, object{"ok": true, "codex": info})
	})
	rpc := func(method, path string, handler func(*session, http.ResponseWriter, *http.Request)) {
		route(method, path, func(w http.ResponseWriter, r *http.Request) {
			c, info := s.current()
			if c == nil {
				fail(w, 503, info.Error)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			handler(c, w, r.WithContext(ctx))
		})
	}
	rpc("GET", "threads", (*session).threads)
	rpc("POST", "threads", (*session).create)
	rpc("GET", "threads/{id}", (*session).detail)
	rpc("PATCH", "threads/{id}", mutate((*session).patch))
	rpc("DELETE", "threads/{id}", mutate((*session).archive))
	rpc("POST", "threads/{id}/archive", mutate((*session).archive))
	rpc("POST", "threads/{id}/messages", mutate((*session).send))
	rpc("POST", "threads/{id}/interrupt", (*session).interrupt)
	rpc("POST", "approvals/{id}", (*session).resolve)
	rpc("POST", "user-input/{id}", (*session).resolve)
	rpc("GET", "models", (*session).models)
	s.hostRoutes(route)
	// Method-specific patterns win over these JSON error handlers. POST auth
	// is handled by the guard before dispatch.
	for path, allowed := range methods {
		allow := strings.Join(allowed, ", ")
		mux.HandleFunc(prefix+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Allow", allow)
			fail(w, http.StatusMethodNotAllowed, "method not allowed")
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fail(w, 404, "unknown desktop API") })
	return mux
}

func (s *server) appInfo() appInfo {
	return appInfo{release.VersionName, release.VersionCode, s.opts.Mock, runtime.GOOS, runtime.GOARCH}
}

func (s *server) bootstrap(w http.ResponseWriter, r *http.Request) {
	c, info := s.current()
	b := bootstrap{App: s.appInfo(), Codex: info, Preferences: s.store.preferences(), Threads: []thread{}, Models: []model{}, Relay: s.relay(), Update: s.update()}
	b.DevicesCount = b.Relay.DevicesCount
	if c != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		if threads, err := c.list(ctx, false); err == nil {
			b.Threads = threads
		} else {
			b.Codex.Error = "Could not load conversations"
		}
		if models, err := c.modelList(ctx); err == nil {
			b.Models = models
		} else {
			b.Codex.Error = "Could not load models"
		}
	}
	b.Workspaces = s.store.workspaces(b.Threads)
	respond(w, b)
}

func decode(w http.ResponseWriter, r *http.Request, value any, limit int64) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	if d.Decode(value) != nil || d.Decode(new(any)) != io.EOF {
		fail(w, 400, "invalid or oversized JSON request")
		return false
	}
	return true
}
func respond(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	respond(w, object{"error": msg})
}
func ok(w http.ResponseWriter) { respond(w, object{"ok": true}) }
