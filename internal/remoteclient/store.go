package remoteclient

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

type store struct {
	mu       sync.RWMutex
	dir      string
	devices  []PairedDevice
	secrets  map[string]deviceSecrets
	prefs    Preferences
	drafts   map[string]Draft
	receipts []*DeliveryReceipt
	offline  []*OfflineMessage
}

func openStore(dir string) (*store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := &store{
		dir:     dir,
		secrets: map[string]deviceSecrets{},
		prefs:   defaultPreferences(),
		drafts:  map[string]Draft{},
	}
	_ = readJSONFile(filepath.Join(dir, "devices.json"), &s.devices)
	s.prefs = defaultPreferences()
	_ = readJSONFile(filepath.Join(dir, "preferences.json"), &s.prefs)
	s.normalizePrefs()
	_ = readJSONFile(filepath.Join(dir, "drafts.json"), &s.drafts)
	_ = readJSONFile(filepath.Join(dir, "receipts.json"), &s.receipts)
	_ = readJSONFile(filepath.Join(dir, "offline-queue.json"), &s.offline)
	if s.drafts == nil {
		s.drafts = map[string]Draft{}
	}
	// Load DPAPI-protected secrets; fall back to legacy plaintext JSON only to migrate.
	rawEnc, err := os.ReadFile(filepath.Join(dir, "secrets.dat"))
	if err == nil {
		if plain, derr := unprotectSecret(rawEnc); derr == nil {
			_ = json.Unmarshal(plain, &s.secrets)
		}
	} else if rawLegacy, lerr := os.ReadFile(filepath.Join(dir, "secrets.json")); lerr == nil {
		if json.Unmarshal(rawLegacy, &s.secrets) == nil {
			_ = s.saveSecretsLocked()
			_ = os.Remove(filepath.Join(dir, "secrets.json"))
		}
	}
	if s.secrets == nil {
		s.secrets = map[string]deviceSecrets{}
	}
	return s, nil
}

func readJSONFile(path string, dst any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(path, perm)
	return nil
}

func writeJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, b, 0600)
}

func (s *store) normalizePrefs() {
	p := &s.prefs
	if p.Theme != "dark" && p.Theme != "light" && p.Theme != "system" {
		p.Theme = "dark"
	}
	if p.FontScale < 0.7 || p.FontScale > 1.8 {
		p.FontScale = 1
	}
	if p.WallpaperOpacity < 0 || p.WallpaperOpacity > 0.8 {
		p.WallpaperOpacity = 0.16
	}
	if p.SoundVolume < 0 || p.SoundVolume > 1 {
		p.SoundVolume = 0.7
	}
}

func (s *store) saveSecretsLocked() error {
	plain, err := json.Marshal(s.secrets)
	if err != nil {
		return err
	}
	enc, err := protectSecret(plain)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.dir, "secrets.dat"), enc, 0600)
}

func (s *store) listDevices() []PairedDevice {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PairedDevice, len(s.devices))
	copy(out, s.devices)
	return out
}

func (s *store) getDevice(id string) (PairedDevice, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.devices {
		if d.ID == id {
			return d, true
		}
	}
	return PairedDevice{}, false
}

func (s *store) getSecrets(id string) (deviceSecrets, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sec, ok := s.secrets[id]
	return sec, ok
}

func (s *store) saveDevice(d PairedDevice, sec *deviceSecrets) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	for i := range s.devices {
		if s.devices[i].ID == d.ID {
			s.devices[i] = d
			found = true
			break
		}
	}
	if !found {
		s.devices = append(s.devices, d)
	}
	if sec != nil {
		s.secrets[d.ID] = *sec
	}
	if err := writeJSONAtomic(filepath.Join(s.dir, "devices.json"), s.devices); err != nil {
		return err
	}
	return s.saveSecretsLocked()
}

func (s *store) updateDevice(id string, fn func(*PairedDevice)) (PairedDevice, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.devices {
		if s.devices[i].ID == id {
			fn(&s.devices[i])
			_ = writeJSONAtomic(filepath.Join(s.dir, "devices.json"), s.devices)
			return s.devices[i], true
		}
	}
	return PairedDevice{}, false
}

func (s *store) removeDevice(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	filtered := s.devices[:0]
	found := false
	for _, d := range s.devices {
		if d.ID == id {
			found = true
			continue
		}
		filtered = append(filtered, d)
	}
	if !found {
		return false
	}
	s.devices = filtered
	delete(s.secrets, id)
	_ = writeJSONAtomic(filepath.Join(s.dir, "devices.json"), s.devices)
	_ = s.saveSecretsLocked()
	return true
}

func (s *store) preferences() Preferences {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.prefs
}

func (s *store) putPreferences(p Preferences) Preferences {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prefs = p
	s.normalizePrefs()
	_ = writeJSONAtomic(filepath.Join(s.dir, "preferences.json"), s.prefs)
	return s.prefs
}

func draftKey(deviceID, workspace, threadID string) string {
	return deviceID + "\n" + workspace + "\n" + threadID
}

func (s *store) listDrafts(deviceID string) []Draft {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []Draft{}
	for _, d := range s.drafts {
		if deviceID == "" || d.DeviceID == deviceID {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out
}

func (s *store) putDraft(d Draft) Draft {
	s.mu.Lock()
	defer s.mu.Unlock()
	d.UpdatedAt = nowMS()
	k := draftKey(d.DeviceID, d.Workspace, d.ThreadID)
	if d.Text == "" && len(d.Attachments) == 0 {
		delete(s.drafts, k)
	} else {
		s.drafts[k] = d
	}
	_ = writeJSONAtomic(filepath.Join(s.dir, "drafts.json"), s.drafts)
	return d
}

func (s *store) deleteDraft(deviceID, workspace, threadID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.drafts, draftKey(deviceID, workspace, threadID))
	_ = writeJSONAtomic(filepath.Join(s.dir, "drafts.json"), s.drafts)
}

func (s *store) upsertReceipt(r DeliveryReceipt) DeliveryReceipt {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.UpdatedAt = nowMS()
	for i := range s.receipts {
		if s.receipts[i].DeliveryID == r.DeliveryID {
			s.receipts[i] = &r
			_ = writeJSONAtomic(filepath.Join(s.dir, "receipts.json"), s.receipts)
			return r
		}
	}
	copyR := r
	s.receipts = append([]*DeliveryReceipt{&copyR}, s.receipts...)
	if len(s.receipts) > 1000 {
		s.receipts = s.receipts[:1000]
	}
	_ = writeJSONAtomic(filepath.Join(s.dir, "receipts.json"), s.receipts)
	return r
}

func (s *store) getReceiptByDelivery(deliveryID string) (DeliveryReceipt, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.receipts {
		if r.DeliveryID == deliveryID {
			return *r, true
		}
	}
	return DeliveryReceipt{}, false
}

func (s *store) getReceiptByClientMsg(deviceID, clientMsgID string) (DeliveryReceipt, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if clientMsgID == "" {
		return DeliveryReceipt{}, false
	}
	for _, r := range s.receipts {
		if r.DeviceID == deviceID && r.ClientMsgID == clientMsgID {
			return *r, true
		}
	}
	return DeliveryReceipt{}, false
}

func (s *store) listReceipts(deviceID string, limit int) []DeliveryReceipt {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []DeliveryReceipt{}
	for _, r := range s.receipts {
		if deviceID == "" || r.DeviceID == deviceID {
			out = append(out, *r)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out
}

func (s *store) addOffline(m OfflineMessage) (OfflineMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.ID == "" {
		m.ID = newLocalID()
	}
	if m.DeliveryID == "" {
		m.DeliveryID = newLocalID()
	}
	if m.CreatedAt == 0 {
		m.CreatedAt = nowMS()
	}
	m.UpdatedAt = nowMS()
	for _, cur := range s.offline {
		if cur.DeliveryID != "" && cur.DeliveryID == m.DeliveryID && (cur.Status == "queued" || cur.Status == "sending") {
			return *cur, nil // idempotent by non-empty delivery ID
		}
	}
	if m.Status == "" {
		m.Status = "queued"
	}
	s.offline = append(s.offline, &m)
	// Keep history bounded without dropping pending messages.
	if len(s.offline) > 2000 {
		// Drop oldest completed/cancelled first.
		var pruned []*OfflineMessage
		toDrop := len(s.offline) - 2000
		for _, item := range s.offline {
			if toDrop > 0 && item.Status != "queued" && item.Status != "sending" {
				toDrop--
				continue
			}
			pruned = append(pruned, item)
		}
		s.offline = pruned
	}
	if err := writeJSONAtomic(filepath.Join(s.dir, "offline-queue.json"), s.offline); err != nil {
		return OfflineMessage{}, err
	}
	return m, nil
}

func (s *store) listOffline(deviceID string) []OfflineMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []OfflineMessage{}
	for _, m := range s.offline {
		if deviceID == "" || m.DeviceID == deviceID {
			out = append(out, *m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	return out
}

func (s *store) getOffline(id string) (OfflineMessage, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.offline {
		if m.ID == id {
			return *m, true
		}
	}
	return OfflineMessage{}, false
}

func (s *store) updateOffline(id string, fn func(*OfflineMessage)) (OfflineMessage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, m := range s.offline {
		if m.ID == id {
			fn(m)
			m.UpdatedAt = nowMS()
			_ = writeJSONAtomic(filepath.Join(s.dir, "offline-queue.json"), s.offline)
			return *s.offline[i], true
		}
	}
	return OfflineMessage{}, false
}

func (s *store) nextQueuedOffline(deviceID string) (OfflineMessage, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var best *OfflineMessage
	for _, m := range s.offline {
		if m.DeviceID == deviceID && m.Status == "queued" {
			if best == nil || m.CreatedAt < best.CreatedAt {
				best = m
			}
		}
	}
	if best == nil {
		return OfflineMessage{}, false
	}
	return *best, true
}

func sanitizeFileName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, " .")
	if name == "" {
		name = "file"
	}
	runes := []rune(name)
	if len(runes) > 120 {
		name = string(runes[:120])
	}
	return name
}

var errNotFound = errors.New("not found")
