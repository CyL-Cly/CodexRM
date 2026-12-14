package agent

import (
	"context"
	"encoding/base64"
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

func TestPhoneUploadReceiptFailureRetriesWithoutDuplicate(t *testing.T) {
	if !desktop.ReceivesFiles {
		t.Skip("desktop file receiving not supported")
	}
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
	defer a.receiveBatches.flush(batch, func(string, []desktop.ReceivedFile) {})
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
	value, err := a.attachmentRPC("mobile", "codexrm/attachment/begin", begin, replacement)
	if err != nil {
		t.Fatal(err)
	}
	receipt := value.(map[string]any)
	if receipt["alreadySaved"] != true || receipt["name"] != "report.txt" || receipt["size"] != int64(7) || receipt["id"] != nil {
		t.Fatalf("retry did not recover the completed upload: %#v", receipt)
	}
	if len(a.uploads) != 0 {
		t.Fatal("completed upload remained pending after its receipt was saved")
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
