package agent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	// computerUseImageMethod serves screenshots that Codex produced through the
	// computer use MCP server. They have no file path, so the relay cannot use
	// codexrm/image/read for them.
	computerUseImageMethod = "codexrm/computerUse/image"

	computerUseImageMaxEntries = 64
	computerUseImageMaxBytes   = 96 << 20
)

// computerUseImage keeps one screenshot captured from an MCP tool result. The
// bytes stay in memory: they are short-lived previews, not workspace files.
type computerUseImage struct {
	ID       string
	Name     string
	MimeType string
	Data     []byte
	Version  string
	ThreadID string
	storedAt time.Time
}

type computerUseImageStore struct {
	mu     sync.Mutex
	images map[string]*computerUseImage
	order  []string
	total  int
}

func newComputerUseImageStore() *computerUseImageStore {
	return &computerUseImageStore{images: map[string]*computerUseImage{}}
}

func (s *computerUseImageStore) put(image *computerUseImage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.images[image.ID] = image
	s.order = append(s.order, image.ID)
	s.total += len(image.Data)
	for len(s.order) > computerUseImageMaxEntries || s.total > computerUseImageMaxBytes {
		if len(s.order) <= 1 {
			break
		}
		oldest := s.order[0]
		s.order = s.order[1:]
		if evicted, ok := s.images[oldest]; ok {
			s.total -= len(evicted.Data)
			delete(s.images, oldest)
		}
	}
}

func (s *computerUseImageStore) get(id string) (*computerUseImage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	image, ok := s.images[id]
	return image, ok
}

func (a *Agent) computerUseImages() *computerUseImageStore {
	a.computerUseMu.Lock()
	defer a.computerUseMu.Unlock()
	if a.computerUseImageStore == nil {
		a.computerUseImageStore = newComputerUseImageStore()
	}
	return a.computerUseImageStore
}

// captureComputerUseImages replaces inline screenshot payloads inside MCP tool
// call items with references. Codex sends them as base64 in the tool result,
// which the relay would otherwise strip without leaving a way to read them.
func (a *Agent) captureComputerUseImages(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || !bytes.Contains(raw, []byte("mcpToolCall")) || !bytes.Contains(raw, []byte("data")) {
		return raw
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return raw
	}
	if !a.captureInlineImages(value, "", false) {
		return raw
	}
	filtered, err := json.Marshal(value)
	if err != nil {
		return raw
	}
	return filtered
}

func (a *Agent) captureInlineImages(value any, threadID string, inside bool) bool {
	changed := false
	switch node := value.(type) {
	case []any:
		for _, item := range node {
			if a.captureInlineImages(item, threadID, inside) {
				changed = true
			}
		}
	case map[string]any:
		if id, ok := node["threadId"].(string); ok && id != "" {
			threadID = id
		}
		if kind, _ := node["type"].(string); kind == "mcpToolCall" {
			inside = true
		}
		if inside && a.captureImageFields(node, threadID) {
			changed = true
		}
		for _, item := range node {
			if a.captureInlineImages(item, threadID, inside) {
				changed = true
			}
		}
	}
	return changed
}

func (a *Agent) captureImageFields(node map[string]any, threadID string) bool {
	changed := false
	for _, key := range []string{"data", "url", "imageUrl", "image_url", "source"} {
		container := node
		field := key
		if nested, ok := node[key].(map[string]any); ok {
			container, field = nested, "url"
		}
		text, ok := container[field].(string)
		if !ok || text == "" {
			continue
		}
		mime, encoded, ok := splitInlineImage(text)
		if !ok {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(data) == 0 || len(data) > attachmentMaxSize {
			continue
		}
		if mime == "" {
			mime = http.DetectContentType(data)
		}
		if !strings.HasPrefix(mime, "image/") {
			continue
		}
		image := &computerUseImage{
			ID:       uuid.NewString(),
			Name:     "computer-use",
			MimeType: mime,
			Data:     data,
			Version:  fmt.Sprintf("%x-%x", len(data), time.Now().UnixNano()),
			ThreadID: threadID,
			storedAt: time.Now(),
		}
		a.computerUseImages().put(image)
		delete(container, field)
		container["codexrmImage"] = map[string]any{"id": image.ID, "size": len(data), "mimeType": mime}
		changed = true
	}
	return changed
}

func splitInlineImage(value string) (mime, encoded string, ok bool) {
	if strings.HasPrefix(strings.ToLower(value), "data:") {
		header, payload, found := strings.Cut(value, ",")
		if !found || !strings.HasSuffix(strings.ToLower(header), ";base64") {
			return "", "", false
		}
		mime = strings.TrimSuffix(strings.TrimPrefix(header[len("data:"):], ""), ";base64")
		return strings.ToLower(mime), payload, true
	}
	return "", value, true
}

func (a *Agent) computerUseImageRPC(params map[string]any) (any, error) {
	id, _ := params["imageId"].(string)
	if id == "" {
		return nil, fmt.Errorf("缺少截图编号")
	}
	image, ok := a.computerUseImages().get(id)
	if !ok {
		return nil, fmt.Errorf("截图已过期，请重新打开会话")
	}
	if expected, _ := params["version"].(string); expected != "" && expected != image.Version {
		return nil, fmt.Errorf("截图已变化，请重试")
	}
	size := int64(len(image.Data))
	offset, err := attachmentNumber(params, "offset", attachmentMaxSize)
	if err != nil || offset > size {
		return nil, fmt.Errorf("invalid image offset")
	}
	data := image.Data[offset:min(offset+int64(attachmentChunkSize), size)]
	return map[string]any{
		"file": map[string]any{"name": image.Name, "size": size, "mimeType": image.MimeType, "version": image.Version},
		"data": base64.StdEncoding.EncodeToString(data), "offset": offset + int64(len(data)),
	}, nil
}
