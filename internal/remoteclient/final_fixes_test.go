package remoteclient

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/CyL-Cly/CodexRM/securechannel"
	"github.com/google/uuid"
)

func newFinalFixesServer(t *testing.T) *Server {
	t.Helper()
	root := t.TempDir()
	st, err := openStore(filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	return &Server{
		stateDir: filepath.Join(root, "state"),
		dataDir:  filepath.Join(root, "data"),
		store:    st,
		hub:      newHub(),
		revWake:  make(chan struct{}, 1),
	}
}

func TestFinalFixesM8UpdateFeedBaseAndHTTPS(t *testing.T) {
	if got, err := resolveUpdateURL("https://updates.example.test/update.json", "packages/client.zip"); err != nil || got != "https://updates.example.test/packages/client.zip" {
		t.Fatalf("relative update URL = %q, %v", got, err)
	}
	old := allowInsecureUpdateFeedForTests
	t.Cleanup(func() { allowInsecureUpdateFeedForTests = old })
	allowInsecureUpdateFeedForTests = false
	if _, err := resolveUpdateURL("http://127.0.0.1:18080/update.json", "client.zip"); err == nil {
		t.Fatal("cleartext feed accepted without test flag")
	}
	allowInsecureUpdateFeedForTests = true
	if _, err := resolveUpdateURL("http://127.0.0.1:18080/update.json", "client.zip"); err != nil {
		t.Fatalf("loopback test feed rejected: %v", err)
	}
	if _, err := resolveUpdateURL("http://updates.example.test/update.json", "client.zip"); err == nil {
		t.Fatal("non-loopback cleartext feed accepted")
	}

	s := newFinalFixesServer(t)
	t.Setenv("CODEXRM_CLIENT_UPDATE_FEED_URL", "http://127.0.0.1:18080/update.json")
	um := newUpdateManager(s, Options{InstallDir: t.TempDir()})
	if !um.configured || um.manifestBaseURL != "http://127.0.0.1:18080/update.json" {
		t.Fatalf("manifest base not retained, configured=%v", um.configured)
	}
}

func TestFinalFixesM6ReceiptAndCapability(t *testing.T) {
	cur := DeliveryReceipt{Kind: "thread-start", Status: "pending"}
	got := applyRemoteDeliveryStatus(cur, "created", "thread-1", "")
	if got.Status != "pending" || got.RemoteStatus != "created" || got.ThreadID != "thread-1" {
		t.Fatalf("created receipt advanced too early: %+v", got)
	}
	if !deliveryReceiptsSupported(map[string]any{"deliveryReceipts": true}) {
		t.Fatal("agent capability key was not recognized")
	}
	if deliveryReceiptsSupported(map[string]any{"supportsDeliveryReceipts": true}) {
		t.Fatal("stale capability key was accepted")
	}
}

func TestFinalFixesCancelledIncomingSuppressionPersists(t *testing.T) {
	s := newFinalFixesServer(t)
	tm := newTransferManager(s)
	remoteID := uuid.NewString()
	item := tm.createItem(TransferItem{Direction: "receive", Kind: "assistant-recv", DeviceID: "dev", RemoteID: remoteID, Status: "running"}, func() {})
	if _, err := tm.cancel(item.ID); err != nil {
		t.Fatal(err)
	}
	tm.mu.Lock()
	suppressed := tm.hasSuppressedInboxLocked("dev", remoteID)
	tm.mu.Unlock()
	if !suppressed {
		t.Fatal("cancelled incoming transfer was not suppressed")
	}
	if _, err := os.Stat(filepath.Join(s.dataDir, "cancelled-inbox.json")); err != nil {
		t.Fatalf("suppression map was not persisted: %v", err)
	}
	tm2 := newTransferManager(s)
	tm2.mu.Lock()
	suppressed = tm2.hasSuppressedInboxLocked("dev", remoteID)
	tm2.mu.Unlock()
	if !suppressed {
		t.Fatal("persisted suppression was not reloaded")
	}
}

func TestFinalFixesH6RevocationQueueErrors(t *testing.T) {
	s := newFinalFixesServer(t)
	path := s.revocationsPath()
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.enqueueRevocation("https://relay.example.test", "opaque"); err == nil {
		t.Fatal("revocation read failure was silently accepted")
	}
	if !s.consumeRevocationFailure() {
		t.Fatal("revocation failure was not surfaced")
	}
}

func TestFinalFixesM1CookieCSRFRequiresBoth(t *testing.T) {
	g := guardConfig{host: "127.0.0.1:18080", token: "opaque"}
	request := func(origin, csrf string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18080/api/client/preferences", nil)
		r.Host = "127.0.0.1:18080"
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "opaque"})
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if csrf != "" {
			r.Header.Set("X-CodexRM-CSRF", csrf)
		}
		return r
	}
	if g.mutationAllowed(request("", "1")) {
		t.Fatal("cookie request without origin accepted")
	}
	if g.mutationAllowed(request("http://127.0.0.1:18080", "0")) {
		t.Fatal("cookie request with bad CSRF header accepted")
	}
	if !g.mutationAllowed(request("http://127.0.0.1:18080", "1")) {
		t.Fatal("cookie request with origin and CSRF header rejected")
	}
}

func TestFinalFixesM2OfferRoutingAndM3ParkGeneration(t *testing.T) {
	n := &negotiation{offerCh: make(chan protocol.P2PSignal, 1)}
	sig := protocol.P2P(protocol.P2PKindOffer, "neg-1")
	if n.routeSignal(*sig) {
		t.Fatal("offer matched before negotiation ID was assigned")
	}
	queued := n.setID("neg-1")
	if len(queued) != 1 || queued[0].ID != "neg-1" {
		t.Fatalf("early offer was not queued safely: %d", len(queued))
	}

	s := newFinalFixesServer(t)
	dev := newDeviceSession(s, "dev")
	d := dev.direct
	old := &activeLink{}
	d.mu.Lock()
	d.current = old
	d.linkGeneration = 7
	d.mode = "auto"
	d.mu.Unlock()
	if parked, _ := d.parkIfCurrent(&activeLink{}, 7, true); parked || dev.relay.isParked() {
		t.Fatal("stale detach generation parked the replacement link")
	}
	if parked, _ := d.parkIfCurrent(old, 7, true); !parked || !dev.relay.isParked() {
		t.Fatal("current detach generation did not park atomically")
	}
}

func TestFinalFixesM4OnlineTransitionInvalidatesChannel(t *testing.T) {
	s := newFinalFixesServer(t)
	dev := newDeviceSession(s, "dev")
	dev.relay.mu.Lock()
	dev.relay.agentOnline = true
	dev.relay.secureReady = true
	dev.relay.ch = &securechannel.Channel{}
	dev.relay.mu.Unlock()
	dev.relay.setAgentOnline(false)
	dev.relay.mu.RLock()
	ready, ch := dev.relay.secureReady, dev.relay.ch
	dev.relay.mu.RUnlock()
	if ready || ch != nil {
		t.Fatal("offline transition retained encrypted session")
	}
	if !dev.relay.setAgentOnline(true) {
		t.Fatal("offline-to-online transition was not detected")
	}
	dev.relay.mu.RLock()
	ready, ch = dev.relay.secureReady, dev.relay.ch
	dev.relay.mu.RUnlock()
	if ready || ch != nil {
		t.Fatal("online transition did not require a fresh handshake")
	}
}

func TestFinalFixesM5OfflineReplayPreflight(t *testing.T) {
	s := newFinalFixesServer(t)
	dev := newDeviceSession(s, "dev")
	if _, _, err := s.store.reserveReceipt(DeliveryReceipt{DeliveryID: "delivery-1", DeviceID: "dev", Status: "queued"}); err != nil {
		t.Fatal(err)
	}
	updated := OfflineMessage{
		ID: "offline-1", DeliveryID: "delivery-1", DeviceID: "dev", ThreadID: "thread-1", Workspace: "C:/workspace", Text: "queued", Model: "model", Effort: "high", Sandbox: "workspace-write", ApprovalPolicy: "on-request", ProviderID: "provider", Mode: "plan", CollaborationMode: map[string]any{"mode": "plan"}, QueueMode: "fifo", Raw: true, Steer: true, ExpectedTurnID: "turn-1", Queue: true, ClientMsgID: "client-1",
	}
	req, receipt, err := s.prepareOfflineDispatch(dev, updated)
	if err != nil {
		t.Fatal(err)
	}
	if req.Mode != updated.Mode || req.CollaborationMode == nil || req.QueueMode != updated.QueueMode || req.Raw != updated.Raw || !req.Steer || !req.Queue || req.ExpectedTurnID != updated.ExpectedTurnID {
		t.Fatalf("offline flags were not preserved: %+v", req)
	}
	if receipt.Status != "pending" || receipt.Kind != "offline-flush" {
		t.Fatalf("offline receipt was not persisted before dispatch: %+v", receipt)
	}
	if _, _, err := s.prepareOfflineDispatch(dev, OfflineMessage{ID: "missing", DeliveryID: "does-not-exist", DeviceID: "dev"}); err == nil {
		t.Fatal("missing offline receipt was dispatched")
	}
	badDir := filepath.Join(t.TempDir(), "receipts-dir")
	if err := os.WriteFile(badDir, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	s.store.dir = badDir
	if _, _, err := s.prepareOfflineDispatch(dev, updated); err == nil {
		t.Fatal("receipt persistence failure was ignored")
	}
}
