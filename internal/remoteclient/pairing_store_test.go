package remoteclient

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/clientconfig"
)

func TestParsePairingInput(t *testing.T) {
	code := "rm2.route_test_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	cases := []struct {
		name      string
		raw       string
		fallback  string
		wantCode  string
		wantSrv   string
		wantKind  string
		wantClear bool
		wantErr   bool
	}{
		{name: "secure code default relay", raw: code, wantCode: code, wantSrv: clientconfig.DefaultRelayServer, wantKind: "secure"},
		{name: "secure code with fallback https", raw: code, fallback: "https://relay.example.com/", wantCode: code, wantSrv: "https://relay.example.com", wantKind: "secure"},
		{name: "secure code with cleartext fallback", raw: code, fallback: "http://127.0.0.1:18080", wantCode: code, wantSrv: "http://127.0.0.1:18080", wantKind: "secure", wantClear: true},
		{name: "fragment link", raw: "https://relay.example.com/rm#pair=" + code, wantCode: code, wantSrv: "https://relay.example.com/rm", wantKind: "secure"},
		{name: "query link", raw: "https://relay.example.com/rm?pair=" + code, wantCode: code, wantSrv: "https://relay.example.com/rm", wantKind: "secure"},
		{name: "http link cleartext", raw: "http://192.168.1.5:8080/#pair=" + code, wantCode: code, wantSrv: "http://192.168.1.5:8080", wantKind: "secure", wantClear: true},
		{name: "deep link codexrm", raw: "codexrm://pair?code=" + code + "&server=https%3A%2F%2Frelay.example.com", wantCode: code, wantSrv: "https://relay.example.com", wantKind: "secure"},
		{name: "deep link codexrm default fallback", raw: "codexrm://open?code=" + code, wantCode: code, wantSrv: clientconfig.DefaultRelayServer, wantKind: "secure"},
		{name: "manual short code", raw: "123-456", fallback: "https://relay.example.com", wantCode: "123-456", wantSrv: "https://relay.example.com", wantKind: "manual"},
		{name: "reject empty", raw: "   ", wantErr: true},
		{name: "reject embedded space", raw: "rm2.abc def", wantErr: true},
		{name: "reject userinfo", raw: "https://user:pass@relay.example.com/#pair=" + code, wantErr: true},
		{name: "reject non-http scheme", raw: "ftp://relay.example.com/#pair=" + code, wantErr: true},
		{name: "reject link without pair", raw: "https://relay.example.com/app", wantErr: true},
		{name: "reject deep link without code", raw: "codexrm://open?server=https://relay.example.com", wantErr: true},
		{name: "reject oversized", raw: strings.Repeat("a", 5000), wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParsePairingInput(tc.raw, tc.fallback)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Code != tc.wantCode || got.Server != tc.wantSrv || got.Kind != tc.wantKind || got.RequiresCleartext != tc.wantClear {
				t.Fatalf("mismatch: got %+v, want code=%q srv=%q kind=%q clear=%v", got, tc.wantCode, tc.wantSrv, tc.wantKind, tc.wantClear)
			}
		})
	}
}

func TestStoreDPAPIAndPersistence(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".state")
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	sec1 := deviceSecrets{Token: "tok-secret-UNIQUE-ALPHA-9876543210", Key: bytes.Repeat([]byte{0xAB}, 32)}
	sec2 := deviceSecrets{Token: "tok-secret-UNIQUE-BETA-1234567890", Key: bytes.Repeat([]byte{0xCD}, 32)}
	d1 := PairedDevice{ID: "dev-1", Server: "https://one.example", AgentID: "ag-1", Alias: "One", Model: "gpt-x", Effort: "high", Sandbox: "read-only", ClientID: "cl-1"}
	d2 := PairedDevice{ID: "dev-2", Server: "https://two.example", AgentID: "ag-2", Alias: "Two", Model: "mock-codex", Effort: "medium", Sandbox: "workspace-write", ClientID: "cl-2"}
	if err := st.saveDevice(d1, &sec1); err != nil {
		t.Fatal(err)
	}
	if err := st.saveDevice(d2, &sec2); err != nil {
		t.Fatal(err)
	}

	rawSec, err := os.ReadFile(filepath.Join(dir, "secrets.dat"))
	if err != nil {
		t.Fatal(err)
	}
	rawDev, err := os.ReadFile(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if bytes.Contains(rawSec, []byte(sec1.Token)) || bytes.Contains(rawSec, sec1.Key) {
			t.Fatal("secrets.dat leaks plaintext token or Noise key without DPAPI protection")
		}
	}
	if bytes.Contains(rawDev, []byte(sec1.Token)) || bytes.Contains(rawDev, []byte(sec2.Token)) {
		t.Fatal("devices.json leaks tokens")
	}

	pref := defaultPreferences()
	pref.Theme = "light"
	pref.FontScale = 1.15
	pref.WallpaperOpacity = 0.25
	pref.LastDeviceID = "dev-2"
	st.putPreferences(pref)

	st.putDraft(Draft{DeviceID: "dev-1", Workspace: "ws", ThreadID: "th-1", Text: "draft text", Attachments: []DraftFile{{Name: "a.png", Size: 10}}})
	st.upsertReceipt(DeliveryReceipt{DeliveryID: "del-1", ClientMsgID: "cm-1", DeviceID: "dev-1", Status: "confirmed", Kind: "turn"})
	st.upsertReceipt(DeliveryReceipt{DeliveryID: "del-2", ClientMsgID: "cm-2", DeviceID: "dev-1", Status: "queued", Kind: "turn"})
	offline, err := st.addOffline(OfflineMessage{DeviceID: "dev-1", ThreadID: "th-1", Text: "queued message"})
	if err != nil || offline.ID == "" || offline.Status != "queued" {
		t.Fatalf("addOffline: %+v %v", offline, err)
	}

	st2, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(st2.listDevices()) != 2 {
		t.Fatalf("expected 2 devices, got %d", len(st2.listDevices()))
	}
	gotSec, ok := st2.getSecrets("dev-1")
	if !ok || gotSec.Token != sec1.Token || !bytes.Equal(gotSec.Key, sec1.Key) {
t.Fatal("protected storage round-trip failed")
	}
	st2.updateDevice("dev-1", func(d *PairedDevice) { d.Alias = "Renamed PC"; d.Model = "gpt-new" })
	st3, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := st3.getDevice("dev-1"); !ok || d.Alias != "Renamed PC" || d.Model != "gpt-new" {
		t.Fatalf("updated device not persisted: %+v", d)
	}
	if st3.preferences().Theme != "light" || st3.preferences().LastDeviceID != "dev-2" || st3.preferences().FontScale < 1.14 {
		t.Fatalf("preferences not persisted: %+v", st3.preferences())
	}
	if len(st3.listDrafts("dev-1")) != 1 || len(st3.listReceipts("dev-1", 10)) != 2 {
		t.Fatal("drafts or receipts not persisted")
	}
	if len(st3.listOffline("dev-1")) != 1 {
		t.Fatal("offline queue not persisted")
	}
	if !st3.removeDevice("dev-2") {
		t.Fatal("removeDevice returned false")
	}
	if _, ok := st3.getSecrets("dev-2"); ok {
		t.Fatal("removed device secrets still present")
	}
	if len(st3.listDevices()) != 1 {
		t.Fatal("device list after removal mismatch")
	}
}

func TestRevokeOutcomesAndQueue(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/client/revoke" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer good-token":
			w.WriteHeader(http.StatusOK)
		case "Bearer unauthorized-token":
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer bad-request-token":
			w.WriteHeader(http.StatusBadRequest)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		token string
		want  string
	}{
		{"good-token", "done"},
		{"unauthorized-token", "done"},
		{"bad-request-token", "failed"},
		{"server-error-token", "wait_for_network"},
	} {
		res := executeRevoke(ctx, srv.URL, tc.token)
		if res.Outcome != tc.want {
			t.Fatalf("executeRevoke(%s) = %s, want %s", tc.token, res.Outcome, tc.want)
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res := executeRevoke(cctx, "http://"+closedAddr, "network-err-token-very-secret")
	if res.Outcome != "wait_for_network" {
		t.Fatalf("closed port outcome = %s, want wait_for_network", res.Outcome)
	}

	base := t.TempDir()
	s := &Server{stateDir: filepath.Join(base, ".state"), revWake: make(chan struct{}, 4), hub: newHub()}
	if err := os.MkdirAll(s.stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	plain, _ := json.Marshal([]pendingRevocation{{Server: "http://" + closedAddr, Token: "network-err-token-very-secret", AddedAt: nowMS()}})
	enc, err := protectSecret(plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(s.revocationsPath(), enc, 0600); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(s.revocationsPath())
	if runtime.GOOS == "windows" && bytes.Contains(raw, []byte("network-err-token-very-secret")) {
		t.Fatal("pending-revocations.dat leaks token in plaintext")
	}
	s.processRevocations(ctx)
	left := s.loadRevocations()
	if len(left) != 1 || left[0].Attempts != 1 || left[0].NextTryAt <= nowMS() {
		t.Fatalf("network-failed item must stay queued for retry, got %+v", left)
	}
	if s.consumeRevocationFailure() {
		t.Fatal("network failure must not be reported as permanent revocation failure")
	}

	s.enqueueRevocation(srv.URL, "bad-request-token")
	s.revMu.Lock()
	list := s.loadRevocations()
	for i := range list {
		if list[i].Server == srv.URL {
			list[i].NextTryAt = 0
		}
	}
	_ = s.saveRevocations(list)
	s.revMu.Unlock()
	s.processRevocations(ctx)
	if !s.consumeRevocationFailure() {
t.Fatal("expected permanent failure flag after HTTP 400")
	}
	if s.consumeRevocationFailure() {
		t.Fatal("revocation failure flag must be consumed once")
	}

	s.enqueueRevocation(srv.URL, "good-token")
	s.revMu.Lock()
	list = s.loadRevocations()
	for i := range list {
		if list[i].Server == srv.URL {
			list[i].NextTryAt = 0
		}
	}
	_ = s.saveRevocations(list)
	s.revMu.Unlock()
	s.processRevocations(ctx)
	remaining := s.loadRevocations()
	if len(remaining) != 1 || remaining[0].Token != "network-err-token-very-secret" || remaining[0].Attempts != 1 {
		t.Fatalf("done/failed tokens should be removed leaving only network-retry item, got: %+v", remaining)
	}
}

func TestTargetBlockingAndCancelOffline(t *testing.T) {
	dir := t.TempDir()
	st, err := openStore(filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: st, hub: newHub(), sessions: map[string]*deviceSession{}}
	dev := newDeviceSession(srv, "devX")

	o1, _ := st.addOffline(OfflineMessage{DeviceID: "devX", ThreadID: "A", Workspace: "w1", Text: "m1"})
	o2, _ := st.addOffline(OfflineMessage{DeviceID: "devX", ThreadID: "A", Workspace: "w1", Text: "m2"})
	o3, _ := st.addOffline(OfflineMessage{DeviceID: "devX", ThreadID: "B", Workspace: "w1", Text: "m3"})

	// Queued (not yet dispatched) items do not block others on their own.
	if dev.targetBlocked("A", "w1", o2.ID) {
		t.Fatal("queued items alone should not block target")
	}

	// A message currently being sent on target A blocks target A but NOT target B (per-target FIFO).
	st.updateOffline(o1.ID, func(m *OfflineMessage) { m.Status = "sending" })
	if !dev.targetBlocked("A", "w1", o2.ID) {
		t.Fatal("sending message on thread A must block thread A")
	}
	if dev.targetBlocked("B", "w1", o3.ID) {
		t.Fatal("thread A in-flight must NOT block thread B (nextOther non-blocking semantics)")
	}

	// Dispatched unconfirmed receipt (pending with OfflineID == "") blocks same target only.
	st.upsertReceipt(DeliveryReceipt{DeliveryID: "disp-1", ClientMsgID: "cm-disp", DeviceID: "devX", ThreadID: "C", Status: "pending", OfflineID: ""})
	if !dev.targetBlocked("C", "", "other-id") {
		t.Fatal("unconfirmed dispatched receipt must block same target")
	}
	if dev.targetBlocked("D", "", "other-id") {
		t.Fatal("unconfirmed receipt on C must not block D")
	}

	// Cancel queued offline message cancels its queued receipt; second cancel fails.
	oq, _ := st.addOffline(OfflineMessage{DeviceID: "devX", ThreadID: "C", Text: "cancel me"})
	st.upsertReceipt(DeliveryReceipt{DeliveryID: oq.DeliveryID, DeviceID: "devX", ThreadID: "C", Status: "queued"})
	cancelled, err := srv.cancelOffline(oq.ID)
	if err != nil || cancelled.Status != "cancelled" {
		t.Fatalf("cancelOffline failed: %+v %v", cancelled, err)
	}
	r, ok := st.getReceiptByDelivery(oq.DeliveryID)
	if !ok || r.Status != "cancelled" {
		t.Fatalf("receipt not cancelled with offline message: %+v", r)
	}
	if _, err := srv.cancelOffline(oq.ID); err == nil {
		t.Fatal("second cancelOffline should error for already cancelled item")
	}
}
