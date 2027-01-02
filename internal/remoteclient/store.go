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
	s := &store{dir: dir, secrets: map[string]deviceSecrets{}, prefs: defaultPreferences(), drafts: map[string]Draft{}}
	for _, item := range []struct {
		name string
		dst  any
	}{
		{"devices.json", &s.devices},
		{"preferences.json", &s.prefs},
		{"drafts.json", &s.drafts},
		{"receipts.json", &s.receipts},
		{"offline.json", &s.offline},
	} {
		if err := readOptionalJSONFile(filepath.Join(dir, item.name), item.dst); err != nil {
			return nil, err
		}
	}
	if s.drafts == nil {
		s.drafts = map[string]Draft{}
	}
	s.normalizePrefs()
	rawEnc, err := os.ReadFile(filepath.Join(dir, "secrets.dat"))
	if err == nil {
		plain, derr := unprotectSecret(rawEnc)
		if derr != nil {
			return nil, derr
		}
		if derr := json.Unmarshal(plain, &s.secrets); derr != nil {
			return nil, derr
		}
	} else if errors.Is(err, os.ErrNotExist) {
		rawLegacy, lerr := os.ReadFile(filepath.Join(dir, "secrets.json"))
		if lerr == nil {
			if lerr = json.Unmarshal(rawLegacy, &s.secrets); lerr != nil {
				return nil, lerr
			}
			if lerr = s.saveSecretsLocked(); lerr != nil {
				return nil, lerr
			}
			verify, lerr := os.ReadFile(filepath.Join(dir, "secrets.dat"))
			if lerr != nil {
				return nil, lerr
			}
			plain, lerr := unprotectSecret(verify)
			if lerr != nil || json.Unmarshal(plain, &map[string]deviceSecrets{}) != nil {
				return nil, errors.New("protected storage migration verification failed")
			}
			if lerr = os.Remove(filepath.Join(dir, "secrets.json")); lerr != nil {
				return nil, lerr
			}
		} else if !errors.Is(lerr, os.ErrNotExist) {
			return nil, lerr
		}
	} else {
		return nil, err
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

func readOptionalJSONFile(path string, dst any) error {
	err := readJSONFile(path, dst)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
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
	out, _ := s.upsertReceiptDurable(r)
	return out
}

func (s *store) upsertReceiptDurable(r DeliveryReceipt) (DeliveryReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.UpdatedAt = nowMS()
	next := append([]*DeliveryReceipt(nil), s.receipts...)
	for i, cur := range next {
		if cur.DeliveryID == r.DeliveryID {
			next[i] = &r
			if err := writeJSONAtomic(filepath.Join(s.dir, "receipts.json"), next); err != nil {
				return DeliveryReceipt{}, err
			}
			s.receipts = next
			return r, nil
		}
	}
	copyR := r
	next = append([]*DeliveryReceipt{&copyR}, next...)
	if len(next) > 1000 {
		next = next[:1000]
	}
	if err := writeJSONAtomic(filepath.Join(s.dir, "receipts.json"), next); err != nil {
		return DeliveryReceipt{}, err
	}
	s.receipts = next
	return r, nil
}

func (s *store) reserveReceipt(r DeliveryReceipt) (DeliveryReceipt, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.ClientMsgID != "" {
		for _, cur := range s.receipts {
			if cur.DeviceID == r.DeviceID && cur.ClientMsgID == r.ClientMsgID {
				return *cur, true, nil
			}
		}
	}
	r.UpdatedAt = nowMS()
	if r.CreatedAt == 0 {
		r.CreatedAt = r.UpdatedAt
	}
	copyR := r
	next := append([]*DeliveryReceipt{&copyR}, s.receipts...)
	if len(next) > 1000 {
		next = next[:1000]
	}
	if err := writeJSONAtomic(filepath.Join(s.dir, "receipts.json"), next); err != nil {
		return DeliveryReceipt{}, false, err
	}
	s.receipts = next
	return r, false, nil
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
			return *cur, nil
		}
	}
	if m.Status == "" {
		m.Status = "queued"
	}
	old := s.offline
	next := append(append([]*OfflineMessage(nil), s.offline...), &m)
	if len(next) > 2000 {
		pruned := make([]*OfflineMessage, 0, len(next))
		toDrop := len(next) - 2000
		for _, item := range next {
			if toDrop > 0 && item.Status != "queued" && item.Status != "sending" {
				toDrop--
				continue
			}
			pruned = append(pruned, item)
		}
		next = pruned
	}
	if err := writeJSONAtomic(filepath.Join(s.dir, "offline.json"), next); err != nil {
		s.offline = old
		return OfflineMessage{}, err
	}
	s.offline = next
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
	out, ok, _ := s.updateOfflineDurable(id, fn)
	return out, ok
}

func (s *store) updateOfflineDurable(id string, fn func(*OfflineMessage)) (OfflineMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, m := range s.offline {
		if m.ID != id {
			continue
		}
		before := *m
		fn(m)
		m.UpdatedAt = nowMS()
		if err := writeJSONAtomic(filepath.Join(s.dir, "offline.json"), s.offline); err != nil {
			*m = before
			return OfflineMessage{}, false, err
		}
		return *s.offline[i], true, nil
	}
	return OfflineMessage{}, false, nil
}

func (s *store) claimOffline(id string) (OfflineMessage, bool, error) {
	var claimed OfflineMessage
	updated, ok, err := s.updateOfflineDurable(id, func(m *OfflineMessage) {
		if m.Status == "queued" {
			m.Status = "sending"
			claimed = *m
		}
	})
	if err != nil || !ok || updated.Status != "sending" || claimed.ID == "" {
		return OfflineMessage{}, false, err
	}
	return updated, true, nil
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
