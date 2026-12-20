//go:build linux || windows

package agentcontrol

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestControlErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connection.json")
	call := func() error {
		return Call(context.Background(), path, PairPath, struct{}{}, &Pairing{})
	}
	if err := call(); err == nil || !strings.Contains(err.Error(), "请先启动 Agent，或通过 --config 指定配置文件") || strings.Contains(err.Error(), "??") {
		t.Fatalf("unexpected connection error: %v", err)
	}
	stop, err := Serve(context.Background(), path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err := call(); err == nil || err.Error() != "Agent 返回 HTTP 503" {
		t.Fatalf("unexpected HTTP error: %v", err)
	}
}
