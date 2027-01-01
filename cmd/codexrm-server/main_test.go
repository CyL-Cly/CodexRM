package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/release"
	"github.com/CyL-Cly/CodexRM/server"
)

func TestShutdownDrainsHealthBeforeClosingStore(t *testing.T) {
	cfg := server.Config{DataDir: t.TempDir()}
	srv, err := server.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	draining := make(chan struct{})
	handler := srv.Handler()
	h := newHTTPServer(listener.Addr().String(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel() // Signal shutdown while /health is still in flight.
		select {
		case <-draining:
		case <-time.After(2 * time.Second):
			t.Error("HTTP shutdown did not start")
			return
		}
		if other, err := server.New(cfg); err == nil {
			other.Close()
			t.Error("store lock released before HTTP request finished")
		}
		handler.ServeHTTP(w, r)
	}))
	h.RegisterOnShutdown(func() { close(draining) })
	done := make(chan error, 1)
	go func() { done <- serve(ctx, srv, h, listener) }()

	client := http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get("http://" + h.Addr + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var health release.ServerHealth
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil || resp.StatusCode != http.StatusOK || !health.OK {
		t.Fatalf("health response during shutdown: %s, ok=%t, err=%v", resp.Status, health.OK, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("server failed to finish shutdown")
	}
	reopened, err := server.New(cfg)
	if err != nil {
		t.Fatalf("store still locked after shutdown: %v", err)
	}
	reopened.Close()
}

func TestHTTPServerReadLimits(t *testing.T) {
	srv := newHTTPServer("127.0.0.1:0", http.NotFoundHandler())
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout != 30*time.Second {
		t.Fatalf("ReadTimeout = %v", srv.ReadTimeout)
	}
	if srv.IdleTimeout != 90*time.Second {
		t.Fatalf("IdleTimeout = %v", srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != 1<<20 {
		t.Fatalf("MaxHeaderBytes = %d", srv.MaxHeaderBytes)
	}
	if srv.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout must not interrupt updates or WebSockets: %v", srv.WriteTimeout)
	}
}

func TestResolveWebDirRequiresIndexOnDisk(t *testing.T) {
	if _, err := resolveWebDir(t.TempDir()); err == nil {
		t.Fatal("empty web directory accepted")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte("disk UI"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := resolveWebDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) {
		t.Fatalf("web directory is not absolute: %q", got)
	}
}
