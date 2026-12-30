package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/desktop"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/google/uuid"
)

func TestPhoneTransferSurvivesRestartAndIsScopedToPairedPhone(t *testing.T) {
	const alice, bob = "android-a", "android-b"
	const prefix = protocol.PhoneTransferPrefix
	ctx := context.Background()
	dir := t.TempDir()
	a := &Agent{cfg: Config{DataDir: dir}}
	path := filepath.Join(t.TempDir(), "test file.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	item, err := a.QueuePhoneFile(alice, path, "Alice 的手机")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	// A new Agent instance must be able to read the staging directory on disk.
	a = &Agent{cfg: Config{DataDir: dir}}
	items := func(owner string) []PhoneTransfer {
		t.Helper()
		value, err := a.phoneTransferRPC(ctx, owner, prefix+"list", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return value.(map[string]any)["files"].([]PhoneTransfer)
	}
	if got := items(alice); len(got) != 1 || got[0] != item {
		t.Fatalf("missing cached transfer: %#v", got)
	}
	if got := items(bob); len(got) != 0 {
		t.Fatalf("exposed another phone's queue: %#v", got)
	}
	params := map[string]any{"id": item.ID, "path": path, "owner": alice}
	for _, operation := range []string{"open", "read", "close", "ack", "finishBatch"} {
		if !protocol.RequiresDirectFileTransfer(prefix+operation, nil) {
			t.Fatalf("relay allowed %s", operation)
		}
		if _, err := a.phoneTransferRPC(ctx, alice, prefix+operation, params, nil); err == nil {
			t.Fatalf("relay allowed %s", operation)
		}
	}
	if protocol.RequiresDirectFileTransfer(prefix+"list", nil) {
		t.Fatal("relay rejected metadata")
	}
	session := &directSession{client: alice, ctx: ctx}
	other := &directSession{client: bob, ctx: ctx}
	defer session.phoneFiles.close()
	defer other.phoneFiles.close()
	if _, err := a.phoneTransferRPC(ctx, bob, prefix+"open", params, other); err == nil {
		t.Fatal("cross-phone file open succeeded")
	}
	if _, err := a.phoneTransferRPC(ctx, alice, prefix+"ack", params, other); err == nil {
		t.Fatal("unauthenticated ACK succeeded")
	}
	if _, err := a.phoneTransferRPC(ctx, alice, prefix+"open", map[string]any{"id": "../agent.json"}, session); err == nil {
		t.Fatal("path traversal succeeded")
	}
	value, err := a.phoneTransferRPC(ctx, alice, prefix+"open", params, session)
	if err != nil {
		t.Fatal(err)
	}
	header := value.(map[string]any)
	if header["name"] != "test file.txt" || header["size"] != int64(8) {
		t.Fatalf("wrong metadata: %#v", header)
	}
	value, err = a.phoneTransferRPC(ctx, alice, prefix+"read", map[string]any{"id": header["id"], "offset": float64(0)}, session)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(value.(map[string]any)["data"].(string))
	if err != nil || string(raw) != "original" {
		t.Fatalf("wrong snapshot %q: %v", raw, err)
	}
	for i := 0; i < 2; i++ {
		if _, err := a.phoneTransferRPC(ctx, alice, prefix+"ack", params, session); err != nil {
			t.Fatal(err)
		}
	}
	if got := items(alice); len(got) != 0 {
		t.Fatalf("acked file still queued: %#v", got)
	}
}

func TestPhoneOutboxHintsFollowExternalQueueAndDirectSession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &Agent{cfg: Config{DataDir: t.TempDir()}}
	shell := &Agent{cfg: a.cfg}
	d := &directSession{client: "alice", ctx: ctx, out: make(chan []byte, 8)}
	list := func(owner string, session *directSession, optIn, want bool) {
		t.Helper()
		value, err := a.phoneTransferRPC(ctx, owner, protocol.PhoneTransferPrefix+"list", map[string]any{"watch": optIn}, session)
		if err != nil {
			t.Fatal(err)
		}
		if watching, _ := value.(map[string]any)["watching"].(bool); watching != want {
			t.Fatalf("watching = %v, want %v", watching, want)
		}
	}
	list("alice", nil, true, false)
	list("bob", d, true, false)
	list("alice", d, false, false)
	list("alice", d, true, true)
	list("alice", d, true, true)
	path := filepath.Join(t.TempDir(), "private.txt")
	if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := shell.QueuePhoneFile("bob", path, "Bob"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(a.phoneTransferDir("alice", "outbox"), ".staging-test"), 0700); err != nil {
		t.Fatal(err)
	}
	quiet := func() {
		t.Helper()
		select {
		case raw := <-d.out:
			t.Fatalf("unexpected event: %s", raw)
		case <-time.After(600 * time.Millisecond):
		}
	}
	quiet()
	if _, err := shell.QueuePhoneFile("alice", path, "Alice"); err != nil {
		t.Fatal(err)
	}
	select {
	case raw := <-d.out:
		var env protocol.Envelope
		if json.Unmarshal(raw, &env) != nil || env.Type != protocol.TypeServerMessage || env.ClientID != d.client ||
			string(env.Message) != `{"method":"codexrm/phoneTransfer/changed"}` {
			t.Fatalf("invalid hint: %s", raw)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no notification after external enqueue")
	}
	quiet()
	cancel()
	if _, err := shell.QueuePhoneFile("alice", path, "Alice"); err != nil {
		t.Fatal(err)
	}
	quiet()
}

func TestPhoneUploadReceiptFailureRetriesWithoutDuplicate(t *testing.T) {
	if !desktop.ReceivesFiles {
		t.Skip("desktop file receiving not supported")
	}
	t.Run("reconnect", func(t *testing.T) { testPhoneUploadReceiptRetry(t, false) })
	t.Run("restart", func(t *testing.T) { testPhoneUploadReceiptRetry(t, true) })
}

func testPhoneUploadReceiptRetry(t *testing.T, restart bool) {
	downloads := t.TempDir()
	transferID := uuid.NewString()
	uploadID := uuid.NewString()
	batchID := uuid.NewString()
	part := filepath.Join(downloads, ".codexrm-incoming", uploadID, "file-report.txt")
	if err := os.MkdirAll(filepath.Dir(part), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part+".part", []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	upload := &attachmentUpload{
		File:  attachment{ID: uploadID, Name: "report.txt", Path: part, Size: 7},
		Owner: "mobile", Offset: 7, Updated: time.Now(), Downloads: downloads,
		Sender: "测试手机", DirectID: "session", TransferID: transferID, BatchID: batchID,
	}
	a := &Agent{cfg: Config{DataDir: t.TempDir(), AllowFileManagement: true}, uploads: map[string]*attachmentUpload{uploadID: upload}}
	batch := receiveBatchKey{owner: "mobile", id: batchID}
	direct := &directSession{id: "session", client: "mobile", ctx: context.Background()}

	// A regular file at the receipt directory reliably injects a local write
	// failure after the final move, without touching real user downloads.
	receiptDir := a.phoneTransferDir("mobile", "receipts")
	if err := os.MkdirAll(filepath.Dir(receiptDir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receiptDir, []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	finish := map[string]any{"id": uploadID}
	_, err := a.attachmentRPC("mobile", "codexrm/attachment/finish", finish, direct)
	if err == nil || !strings.Contains(err.Error(), "保存接收回执:") || strings.Contains(err.Error(), "????") {
		t.Fatalf("receipt failure was not explicit and wrapped: %v", err)
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("receipt error lost its cause: %v", err)
	}
	if upload.Saved == nil || a.uploads[uploadID] != upload {
		t.Fatal("completed upload was forgotten before its receipt became durable")
	}
	finalPath := filepath.Join(downloads, "report.txt")
	if raw, readErr := os.ReadFile(finalPath); readErr != nil || string(raw) != "payload" {
		t.Fatalf("final file missing after move: %q, %v", raw, readErr)
	}

	// Retrying finish, the phone's automatic abort, and a direct reconnect must
	// all preserve the completed destination instead of creating "report (1)".
	if _, retryErr := a.attachmentRPC("mobile", "codexrm/attachment/finish", finish, direct); retryErr == nil {
		t.Fatal("receipt retry unexpectedly succeeded while writes were blocked")
	}
	if _, abortErr := a.attachmentRPC("mobile", "codexrm/attachment/abort", finish, direct); abortErr != nil {
		t.Fatal(abortErr)
	}
	a.clearDirectShares(direct)
	if a.uploads[uploadID] != upload {
		t.Fatal("abort or reconnect discarded the completed upload")
	}
	replacement := &directSession{id: "replacement", client: "mobile", ctx: context.Background()}
	begin := map[string]any{"destination": protocol.DesktopShareDestination, "transferId": transferID}
	if _, beginErr := a.attachmentRPC("mobile", "codexrm/attachment/begin", begin, replacement); beginErr == nil {
		t.Fatal("retry began a fresh upload while receipt writes were blocked")
	}
	if len(a.uploads) != 1 {
		t.Fatalf("retry created another upload: %d", len(a.uploads))
	}

	if err := os.Remove(receiptDir); err != nil {
		t.Fatal(err)
	}
	if restart {
		a = &Agent{cfg: a.cfg}
	}
	defer a.receiveBatches.flush(batch, func(string, []desktop.ReceivedFile) {})
	value, err := a.attachmentRPC("mobile", "codexrm/attachment/begin", begin, replacement)
	if err != nil {
		t.Fatal(err)
	}
	receipt := value.(map[string]any)
	if receipt["alreadySaved"] != true || receipt["name"] != "report.txt" || receipt["size"] != int64(7) || receipt["id"] != nil || receipt["path"] != nil {
		t.Fatalf("retry did not recover the completed upload: %#v", receipt)
	}
	if len(a.uploads) != 0 {
		t.Fatal("completed upload remained pending after its receipt was saved")
	}
	if _, err := os.Stat(a.pendingPhoneReceipt("mobile", transferID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending receipt was not retired: %v", err)
	}
	var durable attachment
	if raw, err := os.ReadFile(a.phoneReceipt("mobile", transferID)); err != nil || json.Unmarshal(raw, &durable) != nil || durable.ID != uploadID || durable.Path != "" {
		t.Fatalf("unexpected durable receipt %q: %v", raw, err)
	}
	if batch := a.receiveBatches.pending[batch]; batch == nil || len(batch.files) != 1 {
		t.Fatalf("received-file notification was missing or duplicated: %#v", batch)
	}
	// A repeated begin now uses the durable receipt and still does not upload.
	value, err = a.attachmentRPC("mobile", "codexrm/attachment/begin", begin, replacement)
	if err != nil || value.(map[string]any)["alreadySaved"] != true {
		t.Fatalf("durable retry failed: %#v, %v", value, err)
	}
	entries, err := os.ReadDir(downloads)
	if err != nil {
		t.Fatal(err)
	}
	var saved []string
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			saved = append(saved, entry.Name())
		}
	}
	if len(saved) != 1 || saved[0] != "report.txt" {
		t.Fatalf("receipt retries duplicated the downloaded file: %v", saved)
	}
}

func TestPendingReceiptRequiresMatchingDestination(t *testing.T) {
	if !desktop.ReceivesFiles {
		t.Skip("desktop file receiving not supported")
	}
	a := &Agent{cfg: Config{DataDir: t.TempDir()}}
	downloads := t.TempDir()
	source := filepath.Join(downloads, "report.txt.part")
	if err := os.WriteFile(source, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	identity, err := desktop.ReceivedFileIdentity(source)
	if err != nil {
		t.Fatal(err)
	}
	file := attachment{ID: uuid.NewString(), Name: "report.txt", Path: filepath.Join(downloads, "report.txt"), Size: 3}
	id := uuid.NewString()
	path := a.pendingPhoneReceipt("mobile", id)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(pendingReceipt{File: file, Source: source, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	// A crash before MoveReceivedFile can leave the target absent, or a
	// concurrent writer may have created an unrelated file of the same size.
	checkUnconfirmed := func() {
		t.Helper()
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if pending, err := a.pendingDesktopShare("mobile", id); err != nil || pending != nil {
			t.Fatalf("unmoved upload recovered: %#v, %v", pending, err)
		}
	}
	if err := os.WriteFile(file.Path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	checkUnconfirmed()
	// Cleanup may already have removed an abandoned .part.
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(file.Path, old, old); err != nil {
		t.Fatal(err)
	}
	checkUnconfirmed()
	if err := os.Remove(file.Path); err != nil {
		t.Fatal(err)
	}
	checkUnconfirmed()
}

func TestExpiredSavedUploadsReleaseSlots(t *testing.T) {
	a := &Agent{cfg: Config{DataDir: t.TempDir()}, uploads: map[string]*attachmentUpload{}}
	for range 30 {
		id := uuid.NewString()
		a.uploads[id] = &attachmentUpload{
			TransferID: uuid.NewString(), Saved: &attachment{ID: id}, Updated: time.Now().Add(-31 * time.Minute),
		}
	}
	_, err := a.attachmentRPC("mobile", "codexrm/attachment/begin", map[string]any{"name": "new.txt", "size": float64(1)}, nil)
	if err != nil || len(a.uploads) != 1 {
		t.Fatalf("expired uploads blocked a new upload: count=%d, err=%v", len(a.uploads), err)
	}
}

func TestPhoneUploadRetryUsesDurableReceipt(t *testing.T) {
	if !desktop.ReceivesFiles {
		t.Skip("desktop file receiving not supported")
	}
	a := &Agent{cfg: Config{DataDir: t.TempDir(), AllowFileManagement: true}}
	id := uuid.NewString()
	file := attachment{ID: uuid.NewString(), Name: "collision (1).txt", Size: 7, Path: `not public`}
	if err := a.savePhoneReceipt("mobile", id, file); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"destination": protocol.DesktopShareDestination, "transferId": id}
	if _, err := a.attachmentRPC("mobile", "codexrm/attachment/begin", params, nil); err == nil {
		t.Fatal("relay accessed receipt")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &directSession{id: "retry", client: "mobile", ctx: ctx}
	value, err := a.attachmentRPC("mobile", "codexrm/attachment/begin", params, d)
	if err != nil {
		t.Fatal(err)
	}
	receipt := value.(map[string]any)
	if receipt["alreadySaved"] != true || receipt["name"] != file.Name || receipt["size"] != file.Size || receipt["path"] != nil {
		t.Fatalf("wrong receipt: %#v", receipt)
	}
}
