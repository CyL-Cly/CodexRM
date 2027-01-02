package remoteclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/CyL-Cly/CodexRM/p2p"
	"github.com/CyL-Cly/CodexRM/protocol"
	"github.com/google/uuid"
)

type InboxEntry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Created int64  `json:"created"`
}

type transferTrack struct {
	cancel     context.CancelFunc
	lastBytes  int64
	lastSample time.Time
	lastEmit   time.Time
	lastState  string
}

type transferManager struct {
	srv *Server

	mu             sync.Mutex
	items          map[string]*TransferItem
	order          []string
	cancels        map[string]*transferTrack
	inbox          map[string][]InboxEntry // deviceID -> remote pending inbox
	lastInboxList  map[string]time.Time
	recvInFlight   map[string]bool // deviceID + ":" + entryID
	staging        map[string]DraftFile
	cancelledInbox map[string]bool

	semMu      sync.Mutex
	fileSems   map[string]chan struct{}
	dirMu      sync.Mutex
	dirLocks   map[string]*sync.Mutex
	phoneMu    sync.Mutex
	phoneLocks map[string]*sync.Mutex
}

func newTransferManager(srv *Server) *transferManager {
	t := &transferManager{
		srv:            srv,
		items:          map[string]*TransferItem{},
		cancels:        map[string]*transferTrack{},
		inbox:          map[string][]InboxEntry{},
		lastInboxList:  map[string]time.Time{},
		recvInFlight:   map[string]bool{},
		staging:        map[string]DraftFile{},
		cancelledInbox: map[string]bool{},
		fileSems:       map[string]chan struct{}{},
		dirLocks:       map[string]*sync.Mutex{},
		phoneLocks:     map[string]*sync.Mutex{},
	}
	_ = readJSONFile(filepath.Join(srv.dataDir, "staging-index.json"), &t.staging)
	_ = readJSONFile(t.cancelledInboxPath(), &t.cancelledInbox)
	if t.cancelledInbox == nil {
		t.cancelledInbox = map[string]bool{}
	}
	return t
}

func (t *transferManager) cancelledInboxPath() string {
	return filepath.Join(t.srv.dataDir, "cancelled-inbox.json")
}

func (t *transferManager) persistCancelledInboxLocked() error {
	return writeJSONAtomic(t.cancelledInboxPath(), t.cancelledInbox)
}

// Agent QUIC config allows 3 incoming streams per link: 1 control + 2 file streams.
func (t *transferManager) acquireStreamSlot(ctx context.Context, deviceID string) (func(), error) {
	t.semMu.Lock()
	sem := t.fileSems[deviceID]
	if sem == nil {
		sem = make(chan struct{}, 2)
		t.fileSems[deviceID] = sem
	}
	t.semMu.Unlock()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (t *transferManager) directFileLock(deviceID string) *sync.Mutex {
	t.dirMu.Lock()
	defer t.dirMu.Unlock()
	m := t.dirLocks[deviceID]
	if m == nil {
		m = &sync.Mutex{}
		t.dirLocks[deviceID] = m
	}
	return m
}

func (t *transferManager) phoneFileLock(deviceID string) *sync.Mutex {
	t.phoneMu.Lock()
	defer t.phoneMu.Unlock()
	m := t.phoneLocks[deviceID]
	if m == nil {
		m = &sync.Mutex{}
		t.phoneLocks[deviceID] = m
	}
	return m
}

func (t *transferManager) broadcastList() {
	t.srv.hub.broadcast("transfers", t.list())
	t.srv.hub.broadcast("transfers.inbox", t.inboxSnapshot())
}

func (t *transferManager) list() []TransferItem {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]TransferItem, 0, len(t.order))
	for i := len(t.order) - 1; i >= 0 && len(out) < 300; i-- {
		if it := t.items[t.order[i]]; it != nil {
			out = append(out, *it)
		}
	}
	return out
}

func (t *transferManager) get(id string) (TransferItem, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	it := t.items[id]
	if it == nil {
		return TransferItem{}, false
	}
	return *it, true
}

func (t *transferManager) inboxSnapshot() map[string][]InboxEntry {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string][]InboxEntry{}
	for k, v := range t.inbox {
		out[k] = append([]InboxEntry(nil), v...)
	}
	return out
}

func (t *transferManager) createItem(item TransferItem, cancel context.CancelFunc) TransferItem {
	t.mu.Lock()
	if item.ID == "" {
		item.ID = uuid.NewString()
	}
	now := nowMS()
	if item.CreatedAt == 0 {
		item.CreatedAt = now
	}
	item.UpdatedAt = now
	if item.Status == "" {
		item.Status = "queued"
	}
	t.items[item.ID] = &item
	t.order = append(t.order, item.ID)
	if len(t.order) > 600 {
		drop := t.order[:len(t.order)-400]
		for _, id := range drop {
			if it := t.items[id]; it != nil && it.Status != "running" && it.Status != "queued" {
				delete(t.items, id)
			}
		}
		t.order = t.order[len(t.order)-400:]
	}
	if cancel != nil {
		t.cancels[item.ID] = &transferTrack{cancel: cancel, lastSample: time.Now(), lastState: item.Status}
	}
	t.mu.Unlock()
	t.srv.hub.broadcast("transfers", t.list())
	return item
}

func (t *transferManager) updateProgress(id string, transferred, size int64) {
	t.mu.Lock()
	it := t.items[id]
	tr := t.cancels[id]
	if it == nil {
		t.mu.Unlock()
		return
	}
	now := time.Now()
	it.Transferred = transferred
	if size <= 0 {
		size = it.Size
	}
	if size > 0 {
		p := int(transferred * 100 / size)
		if p > 99 {
			p = 99
		}
		if p < 0 {
			p = 0
		}
		it.Progress = p
	}
	if tr != nil && now.Sub(tr.lastSample) >= 250*time.Millisecond {
		dt := now.Sub(tr.lastSample).Seconds()
		if dt > 0 && transferred >= tr.lastBytes {
			it.SpeedBPS = float64(transferred-tr.lastBytes) / dt
		}
		tr.lastBytes = transferred
		tr.lastSample = now
	}
	it.UpdatedAt = now.UnixMilli()
	status := it.Status
	shouldEmit := tr != nil && now.Sub(tr.lastEmit) >= 180*time.Millisecond
	if tr != nil {
		tr.lastEmit = now
	}
	t.mu.Unlock()
	if shouldEmit {
		_ = status
		t.srv.hub.broadcast("transfers", t.list())
	}
}

func (t *transferManager) setStatus(id, status string, errMsg string, localPath string) {
	t.mu.Lock()
	it := t.items[id]
	if it == nil {
		t.mu.Unlock()
		return
	}
	it.Status = status
	if errMsg != "" {
		it.Error = compactThreadError(errMsg)
	}
	if localPath != "" {
		it.LocalPath = localPath
	}
	if status == "done" {
		it.Progress = 100
		if it.Size > 0 {
			it.Transferred = it.Size
		}
	}
	if status != "running" && status != "queued" {
		it.SpeedBPS = 0
		if tr := t.cancels[id]; tr != nil && tr.cancel != nil {
			// Only clear cancel handle; context already done or about to finish.
			delete(t.cancels, id)
		}
	}
	it.UpdatedAt = nowMS()
	t.mu.Unlock()
	t.srv.hub.broadcast("transfers", t.list())
}

func (t *transferManager) cancel(id string) (TransferItem, error) {
	t.mu.Lock()
	it := t.items[id]
	if it == nil {
		t.mu.Unlock()
		return TransferItem{}, errors.New("传输记录不存在")
	}
	if it.Status == "done" || it.Status == "cancelled" || it.Status == "error" {
		t.mu.Unlock()
		return *it, nil
	}
	oldStatus, oldSpeed, oldUpdated := it.Status, it.SpeedBPS, it.UpdatedAt
	it.Status = "cancelled"
	it.SpeedBPS = 0
	it.UpdatedAt = nowMS()
	suppressKey := ""
	if it.Direction == "receive" && it.Kind == "assistant-recv" && it.DeviceID != "" && isCanonicalRemoteUUID(it.RemoteID) {
		suppressKey = it.DeviceID + "\x00" + it.RemoteID
		t.cancelledInbox[suppressKey] = true
		if err := t.persistCancelledInboxLocked(); err != nil {
			delete(t.cancelledInbox, suppressKey)
			it.Status, it.SpeedBPS, it.UpdatedAt = oldStatus, oldSpeed, oldUpdated
			t.mu.Unlock()
			return TransferItem{}, err
		}
	}
	tr := t.cancels[id]
	delete(t.cancels, id)
	out := *it
	t.mu.Unlock()
	if tr != nil && tr.cancel != nil {
		tr.cancel()
	}
	t.srv.hub.broadcast("transfers", t.list())
	return out, nil
}

// countWriter wraps io.Writer for progress reporting.
type countWriter struct {
	w      io.Writer
	onRead func(int64)
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 {
		c.onRead(int64(n))
	}
	return n, err
}

type countReader struct {
	r      io.Reader
	onRead func(int64)
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.onRead(int64(n))
	}
	return n, err
}

// stageLocalFile saves a browser/picker file into private staging storage.
func (t *transferManager) stageLocalFile(name string, r io.Reader) (DraftFile, error) {
	name = sanitizeFileName(name)
	id := uuid.NewString()
	dir := filepath.Join(t.srv.dataDir, "staging")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return DraftFile{}, err
	}
	path := filepath.Join(dir, id+".bin")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return DraftFile{}, err
	}
	n, copyErr := io.Copy(f, io.LimitReader(r, StagingMaxSize+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n > StagingMaxSize {
		_ = os.Remove(path)
		return DraftFile{}, errors.New("文件过大或写入失败")
	}
	mt := mimeForName(name, path)
	info := DraftFile{StagingID: id, LocalPath: path, Name: name, Size: n, MimeType: mt}
	t.mu.Lock()
	t.staging[id] = info
	_ = writeJSONAtomic(filepath.Join(t.srv.dataDir, "staging-index.json"), t.staging)
	t.mu.Unlock()
	return info, nil
}

func (t *transferManager) resolveDraftFile(f DraftFile) (string, DraftFile, error) {
	if f.StagingID != "" {
		t.mu.Lock()
		st, ok := t.staging[f.StagingID]
		t.mu.Unlock()
		if !ok {
			return "", DraftFile{}, errors.New("暂存文件不存在或已过期")
		}
		if f.Name == "" {
			f.Name = st.Name
		}
		if f.Size == 0 {
			f.Size = st.Size
		}
		if f.MimeType == "" {
			f.MimeType = st.MimeType
		}
		f.LocalPath = st.LocalPath
	}
	if f.LocalPath == "" {
		return "", DraftFile{}, errors.New("缺少本地文件路径")
	}
	abs, err := filepath.Abs(f.LocalPath)
	if err != nil {
		return "", DraftFile{}, err
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.Mode().IsRegular() {
		return "", DraftFile{}, fmt.Errorf("无法读取本地文件 %s", sanitizeFileName(f.Name))
	}
	f.Size = fi.Size()
	if f.Name == "" {
		f.Name = fi.Name()
	}
	f.Name = sanitizeFileName(f.Name)
	if f.MimeType == "" {
		f.MimeType = mimeForName(f.Name, abs)
	}
	return abs, f, nil
}

func mimeForName(name, path string) string {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	if mt := mime.TypeByExtension(ext); mt != "" {
		return strings.Split(mt, ";")[0]
	}
	if f, err := os.Open(path); err == nil {
		defer f.Close()
		buf := make([]byte, 512)
		n, _ := f.Read(buf)
		if n > 0 {
			return strings.Split(http.DetectContentType(buf[:n]), ";")[0]
		}
	}
	return "application/octet-stream"
}

func isRelayImageType(name, mimeType string) bool {
	switch mimeType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	case "", "application/octet-stream":
		switch strings.ToLower(strings.TrimPrefix(filepath.Ext(name), ".")) {
		case "png", "jpg", "jpeg", "gif", "webp":
			return true
		}
	}
	return false
}

// uploadChatFiles uploads new local files and passes through already uploaded ones.
func (t *transferManager) uploadChatFiles(ctx context.Context, dev *deviceSession, files []DraftFile) ([]RemoteAttachment, error) {
	out := make([]RemoteAttachment, 0, len(files))
	for _, f := range files {
		if f.ID != "" && f.RemotePath != "" {
			out = append(out, RemoteAttachment{ID: f.ID, Name: f.Name, Path: f.RemotePath, Size: f.Size, MimeType: f.MimeType})
			continue
		}
		localPath, info, err := t.resolveDraftFile(f)
		if err != nil {
			return nil, err
		}
		if info.Size > AttachmentMaxSize {
			return nil, errors.New("单个聊天附件不能超过 20 MB")
		}
		usingDirect := dev.direct.active() != nil
		relayOK := true
		if m := dev.cachedInfoMap(); m != nil {
			if att, ok := m["attachments"].(map[string]any); ok {
				if v, exists := att["relayImages"]; exists {
					relayOK, _ = v.(bool)
				}
			}
		}
		relayImage := relayOK && !usingDirect && isRelayImageType(info.Name, info.MimeType)
		att, err := t.uploadOneChatFile(ctx, dev, localPath, info, relayImage)
		if err != nil {
			return nil, err
		}
		out = append(out, att)
	}
	return out, nil
}

func (t *transferManager) uploadOneChatFile(ctx context.Context, dev *deviceSession, localPath string, info DraftFile, relayImage bool) (RemoteAttachment, error) {
	kind := "chat-attachment"
	prefix := "codexrm/attachment/"
	if relayImage {
		kind = "chat-image"
		prefix = protocol.ChatImagePrefix // works over relay without P2P!
	}
	tctx, cancel := context.WithCancel(ctx)
	defer cancel()

	titem := t.createItem(TransferItem{
		Direction: "send", Kind: kind, DeviceID: dev.id, Name: info.Name, Size: info.Size, MimeType: info.MimeType,
	}, cancel)
	id := titem.ID
	fail := func(status, msg string) (RemoteAttachment, error) {
		t.setStatus(id, status, msg, "")
		return RemoteAttachment{}, errors.New(compactThreadError(msg))
	}

	f, err := os.Open(localPath)
	if err != nil {
		return fail("error", "无法打开本地文件")
	}
	defer f.Close()
	t.setStatus(id, "running", "", "")

	opts := rpcOptions{timeout: 60 * time.Second}
	if !relayImage {
		opts.requireDirect = true
	}

	raw, err := dev.callRPC(tctx, prefix+"begin", map[string]any{"name": info.Name, "size": info.Size}, opts)
	if err != nil {
		if errors.Is(err, errDirectRequired) {
			return fail("error", "发送非图片附件需要 P2P 直连；请先等待直连建立，或仅发送 PNG/JPEG/GIF/WebP 图片")
		}
		return fail("error", err.Error())
	}
	var begun struct {
		ID        string `json:"id"`
		ChunkSize int64  `json:"chunkSize"`
	}
	if json.Unmarshal(raw, &begun) != nil || begun.ID == "" {
		return fail("error", "附件上传初始化失败")
	}
	chunkSize := begun.ChunkSize
	if chunkSize <= 0 || chunkSize > AttachmentChunk {
		chunkSize = AttachmentChunk
	}

	abortRemote := func() {
		actx, acancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = dev.callRPC(actx, prefix+"abort", map[string]any{"id": begun.ID}, rpcOptions{timeout: 5 * time.Second})
		acancel()
	}

	buf := make([]byte, chunkSize)
	offset := int64(0)
	for offset < info.Size {
		if tctx.Err() != nil {
			abortRemote()
			t.setStatus(id, "cancelled", "", "")
			return RemoteAttachment{}, errors.New("发送已取消")
		}
		want := chunkSize
		if rem := info.Size - offset; rem < want {
			want = rem
		}
		n, rerr := io.ReadFull(f, buf[:want])
		if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
			abortRemote()
			return fail("error", "读取本地文件失败")
		}
		if n <= 0 {
			abortRemote()
			return fail("error", "附件内容不完整，请重新选择")
		}
		encoded := base64.StdEncoding.EncodeToString(buf[:n])
		cctx, ccancel := context.WithTimeout(tctx, 60*time.Second)
		chunkRaw, cerr := dev.callRPC(cctx, prefix+"chunk", map[string]any{
			"id": begun.ID, "offset": offset, "data": encoded,
		}, opts)
		ccancel()
		if cerr != nil {
			abortRemote()
			if tctx.Err() != nil {
				t.setStatus(id, "cancelled", "", "")
				return RemoteAttachment{}, errors.New("发送已取消")
			}
			if isOutcomeUnknown(cerr) {
				// Attachment chunk has exact offset validation on agent; check finish or abort safely.
				return fail("error", "上传连接中断，已中止本次附件上传")
			}
			return fail("error", cerr.Error())
		}
		var cres struct {
			Offset int64 `json:"offset"`
		}
		if json.Unmarshal(chunkRaw, &cres) != nil || cres.Offset != offset+int64(n) {
			abortRemote()
			return fail("error", "附件上传位置不匹配")
		}
		offset += int64(n)
		t.updateProgress(id, offset, info.Size)
	}

	finRaw, err := dev.callRPC(tctx, prefix+"finish", map[string]any{"id": begun.ID}, opts)
	if err != nil {
		abortRemote()
		return fail("error", err.Error())
	}
	var att RemoteAttachment
	if json.Unmarshal(finRaw, &att) != nil || att.ID == "" {
		return fail("error", "附件上传结果无效")
	}
	t.setStatus(id, "done", "", "")
	t.mu.Lock()
	if it := t.items[id]; it != nil {
		it.Attachment = &att
	}
	t.mu.Unlock()
	return att, nil
}

// sendFilesToComputer starts File Transfer Assistant uploads to remote Downloads.
// Uses streamed QUIC upload stream (uploadStream: true + OpenStream) matching Android.
func (t *transferManager) sendFilesToComputer(deviceID string, localPaths []string, batchID string) ([]TransferItem, error) {
	dev, err := t.srv.ensureSession(deviceID)
	if err != nil {
		return nil, err
	}
	if batchID == "" {
		batchID = uuid.NewString()
	} else if _, err := uuid.Parse(batchID); err != nil {
		return nil, errors.New("无效的文件批次 ID")
	}
	var out []TransferItem
	for _, p := range localPaths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		fi, err := os.Stat(abs)
		if err != nil || !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("文件不存在或不是普通文件: %s", sanitizeFileName(filepath.Base(p)))
		}
		if fi.Size() > protocol.DirectFileMaxSize {
			return nil, errors.New("文件超过 512 MB 上限")
		}
		item := TransferItem{
			Direction: "send", Kind: "assistant-send", DeviceID: deviceID,
			Name: sanitizeFileName(fi.Name()), Size: fi.Size(), LocalPath: abs,
			MimeType: mimeForName(fi.Name(), abs), RemoteID: batchID,
		}
		ctx, cancel := context.WithCancel(dev.ctx)
		created := t.createItem(item, cancel)
		out = append(out, created)
		go t.runDesktopShareUpload(ctx, dev, created.ID, abs, batchID)
	}
	return out, nil
}

func (t *transferManager) runDesktopShareUpload(ctx context.Context, dev *deviceSession, itemID, localPath, batchID string) {
	transferCtx, cancel := context.WithTimeout(ctx, protocol.DirectShareTimeout)
	defer cancel()
	defer func() {
		// Ensure cancel handle removed from map.
		t.mu.Lock()
		delete(t.cancels, itemID)
		t.mu.Unlock()
	}()

	item, ok := t.get(itemID)
	if !ok {
		return
	}
	f, err := os.Open(localPath)
	if err != nil {
		t.setStatus(itemID, "error", "无法打开本地文件", "")
		return
	}
	defer f.Close()

	t.setStatus(itemID, "running", "", "")
	opts := rpcOptions{requireDirect: true, timeout: 60 * time.Second}
	raw, err := dev.callRPC(transferCtx, "codexrm/attachment/begin", map[string]any{
		"name": item.Name, "size": item.Size,
		"destination":  protocol.DesktopShareDestination,
		"uploadStream": true,
		"transferId":   itemID,
		"batchId":      batchID,
		"sender":       t.srv.clientName,
	}, opts)
	if err != nil {
		if errors.Is(err, errDirectRequired) {
			t.setStatus(itemID, "error", protocol.DesktopShareDirectRequired+"（请确认 P2P/LAN 直连已建立）", "")
		} else {
			t.setStatus(itemID, "error", err.Error(), "")
		}
		return
	}
	var begun struct {
		ID           string `json:"id"`
		UploadStream bool   `json:"uploadStream"`
		AlreadySaved bool   `json:"alreadySaved"`
	}
	if json.Unmarshal(raw, &begun) != nil {
		t.setStatus(itemID, "error", "上传初始化失败", "")
		return
	}
	if begun.AlreadySaved {
		t.setStatus(itemID, "done", "", "")
		return
	}
	if begun.ID == "" {
		t.setStatus(itemID, "error", "未获得上传 ID", "")
		return
	}
	abortRemote := func() {
		actx, acancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = dev.callRPC(actx, "codexrm/attachment/abort", map[string]any{"id": begun.ID}, rpcOptions{requireDirect: true, timeout: 5 * time.Second})
		acancel()
	}

	releaseSlot, serr := t.acquireStreamSlot(transferCtx, dev.id)
	if serr != nil {
		abortRemote()
		t.setStatus(itemID, "cancelled", "", "")
		return
	}
	defer releaseSlot()

	al := dev.direct.active()
	if al == nil || len(begun.ID) != protocol.DirectShareIDSize {
		abortRemote()
		t.setStatus(itemID, "error", "P2P 直连已断开", "")
		return
	}
	stream, err := al.link.OpenStream(transferCtx)
	if err != nil {
		abortRemote()
		t.setStatus(itemID, "error", "无法建立文件传输流", "")
		return
	}
	defer stream.CancelRead(0)
	if deadline, ok := transferCtx.Deadline(); ok {
		_ = stream.SetDeadline(deadline)
	}
	stopWatch := context.AfterFunc(transferCtx, func() {
		stream.CancelRead(1)
		stream.CancelWrite(1)
	})
	defer stopWatch()

	if _, err := stream.Write([]byte(begun.ID)); err != nil {
		stream.CancelWrite(1)
		abortRemote()
		if transferCtx.Err() != nil {
			t.setStatus(itemID, "cancelled", "", "")
		} else {
			t.setStatus(itemID, "error", "文件流写入失败", "")
		}
		return
	}
	reader := &countReader{r: f, onRead: func(n int64) {
		cur, _ := t.get(itemID)
		t.updateProgress(itemID, cur.Transferred+n, cur.Size)
	}}
	if err := p2p.CopyFilePayload(stream, reader, item.Size); err != nil {
		stream.CancelWrite(1)
		abortRemote()
		if transferCtx.Err() != nil || ctx.Err() != nil {
			t.setStatus(itemID, "cancelled", "", "")
		} else {
			t.setStatus(itemID, "error", "文件流传输中断", "")
		}
		return
	}
	if err := stream.Close(); err != nil {
		abortRemote()
		t.setStatus(itemID, "error", "文件流结束失败", "")
		return
	}
	var ack [1]byte
	if _, err := io.ReadFull(stream, ack[:]); err != nil || ack[0] != protocol.DirectShareOK {
		abortRemote()
		if transferCtx.Err() != nil || ctx.Err() != nil {
			t.setStatus(itemID, "cancelled", "", "")
		} else {
			t.setStatus(itemID, "error", "电脑未确认文件流接收", "")
		}
		return
	}
	// Commit on agent into Downloads.
	if _, err := dev.callRPC(transferCtx, "codexrm/attachment/finish", map[string]any{"id": begun.ID}, opts); err != nil {
		if transferCtx.Err() != nil || ctx.Err() != nil {
			abortRemote()
			t.setStatus(itemID, "cancelled", "", "")
		} else {
			// Keep receipt for retry on same transferId (agent pendingDesktopShare handles it).
			t.setStatus(itemID, "error", err.Error(), "")
		}
		return
	}
	t.setStatus(itemID, "done", "", "")
}

func (t *transferManager) watchAndSyncInbox(dev *deviceSession) {
	t.mu.Lock()
	last := t.lastInboxList[dev.id]
	t.mu.Unlock()
	if time.Since(last) < 15*time.Second {
		return
	}
	ctx, cancel := context.WithTimeout(dev.ctx, 20*time.Second)
	defer cancel()
	_ = t.syncInbox(ctx, dev, false)
}

func (t *transferManager) syncInbox(ctx context.Context, dev *deviceSession, manual bool) error {
	opts := rpcOptions{timeout: 20 * time.Second}
	raw, err := dev.callRPC(ctx, protocol.PhoneTransferPrefix+"list", map[string]any{"watch": dev.direct.active() != nil}, opts)
	if err != nil {
		return err
	}
	var res struct {
		Files []InboxEntry `json:"files"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return errors.New("收件箱列表格式无效")
	}
	if res.Files == nil {
		res.Files = []InboxEntry{}
	}
	valid := res.Files[:0]
	for _, entry := range res.Files {
		if isCanonicalRemoteUUID(entry.ID) {
			valid = append(valid, entry)
		}
	}
	res.Files = valid
	t.mu.Lock()
	t.inbox[dev.id] = res.Files
	t.lastInboxList[dev.id] = time.Now()
	t.mu.Unlock()
	t.srv.hub.broadcast("transfers.inbox", t.inboxSnapshot())

	auto := t.srv.store.preferences().AutoReceiveFiles
	if !auto && !manual {
		return nil
	}
	if dev.direct.active() == nil {
		// Files require P2P direct to download; retry when direct is established.
		return nil
	}
	for _, entry := range res.Files {
		key := dev.id + ":" + entry.ID
		t.mu.Lock()
		already := t.recvInFlight[key] || t.hasCompletedInboxLocked(dev.id, entry.ID) || t.hasSuppressedInboxLocked(dev.id, entry.ID)
		if !already {
			t.recvInFlight[key] = true
		}
		t.mu.Unlock()
		if already {
			continue
		}
		go func(e InboxEntry) {
			defer func() {
				t.mu.Lock()
				delete(t.recvInFlight, key)
				t.mu.Unlock()
			}()
			t.receiveInboxFile(dev, e)
		}(entry)
	}
	return nil
}

func (t *transferManager) hasCompletedInboxLocked(deviceID, remoteID string) bool {
	for _, id := range t.order {
		it := t.items[id]
		if it != nil && it.Kind == "assistant-recv" && it.DeviceID == deviceID && it.RemoteID == remoteID && it.Status == "done" {
			return true
		}
	}
	return false
}

func isCanonicalRemoteUUID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id
}

func (t *transferManager) hasSuppressedInboxLocked(deviceID, remoteID string) bool {
	return t.cancelledInbox[deviceID+"\x00"+remoteID]
}

func (t *transferManager) receiveInboxFile(dev *deviceSession, entry InboxEntry) {
	if !isCanonicalRemoteUUID(entry.ID) {
		return
	}
	ctx, cancel := context.WithCancel(dev.ctx)
	defer cancel()
	ctx, timeoutCancel := context.WithTimeout(ctx, protocol.DirectShareTimeout)
	defer timeoutCancel()

	titem := t.createItem(TransferItem{
		Direction: "receive", Kind: "assistant-recv", DeviceID: dev.id,
		Name: sanitizeFileName(entry.Name), Size: entry.Size, RemoteID: entry.ID,
		MimeType: mimeForName(entry.Name, entry.Name),
	}, cancel)
	id := titem.ID

	dir := filepath.Join(t.srv.dataDir, "received", dev.id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.setStatus(id, "error", "无法创建本地接收目录", "")
		return
	}
	localName := uuid.NewString() + "-" + titem.Name
	finalPath := filepath.Join(dir, localName)

	// One phoneTransfer read slot exists per direct session on the agent: serialize open+read.
	pmu := t.phoneFileLock(dev.id)
	pmu.Lock()
	defer pmu.Unlock()

	root, rootErr := os.OpenRoot(dir)
	if rootErr != nil {
		t.setStatus(id, "error", rootErr.Error(), "")
		return
	}
	defer root.Close()

	releaseSlot, serr := t.acquireStreamSlot(ctx, dev.id)
	if serr != nil {
		t.setStatus(id, "cancelled", "", "")
		return
	}
	defer releaseSlot()

	opts := rpcOptions{requireDirect: true, timeout: 60 * time.Second}
	raw, err := dev.callRPC(ctx, protocol.PhoneTransferPrefix+"open", map[string]any{"id": entry.ID, "downloadStream": true}, opts)
	if err != nil {
		if ctx.Err() != nil {
			t.setStatus(id, "cancelled", "", "")
		} else {
			t.setStatus(id, "error", err.Error(), "")
		}
		return
	}
	var opened struct {
		ID   string `json:"id"`
		Size int64  `json:"size"`
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &opened) != nil || opened.ID == "" {
		t.setStatus(id, "error", "电脑未授权该文件下载", "")
		return
	}
	closeRemote := func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer ccancel()
		_, _ = dev.callRPC(cctx, protocol.PhoneTransferPrefix+"close", map[string]any{"id": opened.ID}, rpcOptions{timeout: 3 * time.Second})
	}
	defer closeRemote()

	if opened.Size >= 0 {
		t.mu.Lock()
		if it := t.items[id]; it != nil {
			it.Size = opened.Size
		}
		t.mu.Unlock()
	}
	al := dev.direct.active()
	if al == nil {
		t.setStatus(id, "error", "P2P 直连已断开", "")
		return
	}
	partName := uuid.NewString() + ".part"
	f, err := root.OpenFile(partName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.setStatus(id, "error", "无法写入本地缓存", "")
		return
	}
	t.setStatus(id, "running", "", "")
	transferred := int64(0)
	w := &countWriter{w: f, onRead: func(n int64) {
		transferred += n
		t.updateProgress(id, transferred, opened.Size)
	}}
	dlErr := al.link.DownloadFile(ctx, protocol.PhoneFileDownload, opened.ID, opened.Size, w)
	closeErr := f.Close()
	if dlErr != nil || closeErr != nil || ctx.Err() != nil || (opened.Size >= 0 && transferred != opened.Size) {
		_ = root.Remove(partName)
		if ctx.Err() != nil {
			t.setStatus(id, "cancelled", "", "")
		} else {
			t.setStatus(id, "error", "接收文件流未完成", "")
		}
		return
	}
	if err := finalizeInboxFile(root, partName, localName); err != nil {
		_ = root.Remove(partName)
		t.setStatus(id, "error", "无法保存接收文件", "")
		return
	}
	_, _ = dev.callRPC(ctx, protocol.PhoneTransferPrefix+"ack", map[string]any{"id": entry.ID}, rpcOptions{requireDirect: true, timeout: 15 * time.Second})
	t.setStatus(id, "done", "", finalPath)

	prefs := t.srv.store.preferences()
	if prefs.NotificationsEnabled {
		t.srv.emitToast(map[string]any{
			"key": "recv-" + entry.ID, "kind": "file", "target": "transfers",
			"title": "收到电脑文件", "body": titem.Name,
			"deviceId": dev.id,
		})
	}
}

// Root.Rename was added in Go 1.25. Keep the Go 1.24 build fail-closed
// instead of falling back to an unconfined path-based rename.
func finalizeInboxFile(root *os.Root, partName, localName string) error {
	r, ok := any(root).(interface{ Rename(string, string) error })
	if !ok {
		return errors.New("接收文件需要 Go 1.25 或更高版本")
	}
	return r.Rename(partName, localName)
}

// downloadRemoteFile downloads via codexrm/directFile/open (downloadStream) + QUIC stream.
func (t *transferManager) downloadRemoteFile(deviceID string, params map[string]any, kind, savePath string) (TransferItem, error) {
	dev, err := t.srv.ensureSession(deviceID)
	if err != nil {
		return TransferItem{}, err
	}
	name := sanitizeFileName(filepath.Base(strParam(params, "path")))
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "download.bin"
	}
	dir := filepath.Join(t.srv.dataDir, "downloads")
	if savePath != "" {
		abs, err := filepath.Abs(savePath)
		if err != nil {
			return TransferItem{}, err
		}
		dir = filepath.Dir(abs)
		name = sanitizeFileName(filepath.Base(abs))
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return TransferItem{}, err
	}
	id := uuid.NewString()
	finalPath := filepath.Join(dir, name)
	if savePath == "" || fileExists(finalPath) {
		finalPath = filepath.Join(dir, id[:8]+"-"+name)
	}
	ctx, cancel := context.WithCancel(dev.ctx)
	item := TransferItem{
		ID: id, Direction: "download", Kind: kind, DeviceID: deviceID,
		Name: name, Status: "queued",
		RemotePath: strParam(params, "path"), MimeType: mimeForName(name, name),
	}
	created := t.createItem(item, cancel)
	go func() {
		defer func() {
			t.mu.Lock()
			delete(t.cancels, id)
			t.mu.Unlock()
		}()
		// Agent has one directFile read slot per direct session: serialize open+read.
		dmu := t.directFileLock(deviceID)
		dmu.Lock()
		defer dmu.Unlock()

		releaseSlot, serr := t.acquireStreamSlot(ctx, deviceID)
		if serr != nil {
			t.setStatus(id, "cancelled", "", "")
			return
		}
		defer releaseSlot()

		opts := rpcOptions{requireDirect: true, timeout: 60 * time.Second}
		openParams := make(map[string]any, len(params)+1)
		for k, v := range params {
			openParams[k] = v
		}
		openParams["downloadStream"] = true
		raw, oerr := dev.callRPC(ctx, protocol.DirectFilePrefix+"open", openParams, opts)
		if oerr != nil {
			if ctx.Err() != nil {
				t.setStatus(id, "cancelled", "", "")
			} else {
				t.setStatus(id, "error", oerr.Error(), "")
			}
			return
		}
		var opened struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Size int64  `json:"size"`
		}
		if json.Unmarshal(raw, &opened) != nil || opened.ID == "" || opened.Name == "" {
			t.setStatus(id, "error", "电脑未返回文件下载句柄", "")
			return
		}
		closeRemote := func() {
			cctx, ccancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer ccancel()
			_, _ = dev.callRPC(cctx, protocol.DirectFilePrefix+"close", map[string]any{"id": opened.ID}, rpcOptions{timeout: 3 * time.Second})
		}
		defer closeRemote()

		t.mu.Lock()
		if it := t.items[id]; it != nil {
			it.Name = sanitizeFileName(opened.Name)
			it.Size = opened.Size
			it.MimeType = mimeForName(it.Name, it.Name)
		}
		t.mu.Unlock()

		partPath := finalPath + ".part"
		f, err := os.OpenFile(partPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			t.setStatus(id, "error", "无法创建下载文件", "")
			return
		}
		t.setStatus(id, "running", "", "")
		al := dev.direct.active()
		if al == nil {
			f.Close()
			_ = os.Remove(partPath)
			if ctx.Err() != nil {
				t.setStatus(id, "cancelled", "", "")
			} else {
				t.setStatus(id, "error", "P2P 直连已断开", "")
			}
			return
		}
		var transferred int64
		w := &countWriter{w: f, onRead: func(n int64) {
			transferred += n
			t.updateProgress(id, transferred, opened.Size)
		}}
		dlErr := al.link.DownloadFile(ctx, protocol.DirectFileDownload, opened.ID, opened.Size, w)
		closeErr := f.Close()
		if dlErr != nil || closeErr != nil {
			_ = os.Remove(partPath)
			if ctx.Err() != nil {
				t.setStatus(id, "cancelled", "", "")
			} else {
				t.setStatus(id, "error", "文件下载中断", "")
			}
			return
		}
		if err := os.Rename(partPath, finalPath); err != nil {
			_ = os.Remove(partPath)
			t.setStatus(id, "error", "保存下载文件失败", "")
			return
		}
		t.setStatus(id, "done", "", finalPath)
	}()
	return created, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func strParam(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// saveTransferCopy copies a completed local transfer into a user-selected destination.
func (t *transferManager) saveTransferCopy(id, destPath string) (string, error) {
	item, ok := t.get(id)
	if !ok || item.Status != "done" || item.LocalPath == "" {
		return "", errors.New("文件尚未下载完成")
	}
	if destPath == "" {
		return item.LocalPath, nil
	}
	abs, err := filepath.Abs(destPath)
	if err != nil {
		return "", err
	}
	if strings.EqualFold(filepath.Clean(abs), filepath.Clean(item.LocalPath)) {
		return abs, nil
	}
	in, err := os.Open(item.LocalPath)
	if err != nil {
		return "", err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return "", err
	}
	tmp := abs + ".crm-part"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		return "", errors.New("另存文件失败")
	}
	// MoveFileEx replacement via remove fallback if target locked.
	if err := os.Rename(tmp, abs); err != nil {
		_ = os.Remove(abs)
		if err := os.Rename(tmp, abs); err != nil {
			_ = os.Remove(tmp)
			return "", errors.New("目标文件正被占用，无法覆盖")
		}
	}
	return abs, nil
}

// readRemoteImage loads inline chat images over RM relay (chatImage/readHistory) or
// direct image/read fallback, returning dataUrl. Works even with remote file mgmt off
// for images referenced in the conversation.
func (t *transferManager) readRemoteImage(ctx context.Context, dev *deviceSession, threadID, path, cwd string) (map[string]any, error) {
	readLoop := func(method string, opts rpcOptions) (map[string]any, error) {
		var buf bytes.Buffer
		offset := int64(0)
		var mimeType string
		var fileSize int64 = -1
		for step := 0; step < 200; step++ {
			p := map[string]any{"path": path, "offset": offset}
			if threadID != "" {
				p["threadId"] = threadID
			}
			if cwd != "" {
				p["cwd"] = cwd
			}
			raw, err := dev.callRPC(ctx, method, p, opts)
			if err != nil {
				return nil, err
			}
			var part struct {
				File struct {
					Size     int64  `json:"size"`
					MimeType string `json:"mimeType"`
					Version  string `json:"version"`
				} `json:"file"`
				Data   string `json:"data"`
				Offset int64  `json:"offset"`
			}
			if json.Unmarshal(raw, &part) != nil {
				return nil, errors.New("图片响应无效")
			}
			chunk, err := base64.StdEncoding.DecodeString(part.Data)
			if err != nil {
				return nil, errors.New("图片数据无效")
			}
			if part.File.MimeType != "" {
				mimeType = part.File.MimeType
			}
			if part.File.Size >= 0 {
				fileSize = part.File.Size
			}
			if buf.Len()+len(chunk) > int(RelayImageMaxSize) {
				return nil, errors.New("图片超过 20 MB")
			}
			buf.Write(chunk)
			offset = part.Offset
			if len(chunk) == 0 || (fileSize >= 0 && offset >= fileSize) {
				break
			}
		}
		if buf.Len() == 0 {
			return nil, errors.New("图片为空")
		}
		if mimeType == "" {
			mimeType = http.DetectContentType(buf.Bytes()[:min(512, buf.Len())])
		}
		return map[string]any{
			"mimeType": mimeType,
			"size":     buf.Len(),
			"dataUrl":  "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(buf.Bytes()),
		}, nil
	}

	res, err := readLoop(protocol.ChatImagePrefix+"readHistory", rpcOptions{timeout: 25 * time.Second})
	if err == nil {
		return res, nil
	}
	// Warm mentioned-image index from thread snapshot once if needed.
	if threadID != "" {
		wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, _ = dev.callRPC(wctx, "codexrm/thread/snapshot", map[string]any{"threadId": threadID}, rpcOptions{timeout: 15 * time.Second})
		cancel()
		res, err = readLoop(protocol.ChatImagePrefix+"readHistory", rpcOptions{timeout: 25 * time.Second})
		if err == nil {
			return res, nil
		}
	}
	// Fallback to direct-only image/read when P2P direct is up.
	if dev.direct.active() != nil {
		res, derr := readLoop("codexrm/image/read", rpcOptions{requireDirect: true, timeout: 30 * time.Second})
		if derr == nil {
			return res, nil
		}
	}
	return nil, err
}

// readVisualization returns inline HTML chart source (rendered in an opaque
// sandboxed iframe on the client). Works without remote file management enabled.
func (t *transferManager) readVisualization(ctx context.Context, dev *deviceSession, threadID, path string) (string, error) {
	if threadID == "" || path == "" {
		return "", errors.New("threadId 和 path 不能为空")
	}
	raw, err := dev.callRPC(ctx, "codexrm/visualization/read", map[string]any{"threadId": threadID, "path": path}, rpcOptions{timeout: 25 * time.Second})
	if err != nil && ctx.Err() == nil {
		// Populate mentioned visualization index via thread snapshot and retry once.
		wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, _ = dev.callRPC(wctx, "codexrm/thread/snapshot", map[string]any{"threadId": threadID}, rpcOptions{timeout: 15 * time.Second})
		cancel()
		raw, err = dev.callRPC(ctx, "codexrm/visualization/read", map[string]any{"threadId": threadID, "path": path}, rpcOptions{timeout: 25 * time.Second})
	}
	if err != nil {
		return "", err
	}
	var res struct {
		HTML string `json:"html"`
	}
	if json.Unmarshal(raw, &res) != nil || res.HTML == "" {
		return "", errors.New("互动图表内容为空")
	}
	return res.HTML, nil
}
