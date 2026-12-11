package codexrm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
	"github.com/google/uuid"
)

const (
	attachmentMarker = "[CodexRM attachment] " // CodexRM Web and Android wire format
	maxPromptImages  = 10
	maxImageBytes    = 20 << 20 // Per prompt, before base64 encoding for ACP.
)

var errImageNotUploaded = errors.New("image must be a finalized CodexRM upload; select and upload it again")

type uploadedImage struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	MimeType string `json:"mimeType"`
}

type turnInput struct {
	content    []acp.ContentBlock
	transcript []input
	preview    string
	hasImages  bool
}

// Translate only caption text and CodexRM's finalized upload references. The
// client marker is presentation metadata, not text for the model or authority
// to read a path. No URLs, inline payloads, ordinary files or tool inputs.
func parseTurnInput(dir string, blocks []input) (turnInput, error) {
	var result turnInput
	var text strings.Builder
	var paths []string
	markers := map[string]string{}
	seen := map[string]bool{}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if raw, ok := strings.CutPrefix(b.Text, attachmentMarker); ok {
				var marker uploadedImage
				if json.Unmarshal([]byte(raw), &marker) != nil || marker.Path == "" || marker.ID == "" || markers[marker.Path] != "" {
					return turnInput{}, errors.New("invalid CodexRM attachment metadata")
				}
				markers[marker.Path] = marker.ID
				continue
			}
			if text.Len() > 0 {
				text.WriteByte('\n')
			}
			text.WriteString(b.Text)
			if text.Len() > 12<<10 {
				return turnInput{}, errors.New("Antigravity prompt is too long")
			}
		case "localImage":
			if len(paths) >= maxPromptImages {
				return turnInput{}, fmt.Errorf("Antigravity accepts up to %d images per message", maxPromptImages)
			}
			if seen[b.Path] {
				return turnInput{}, errors.New("duplicate CodexRM image attachment")
			}
			seen[b.Path] = true
			paths = append(paths, b.Path)
		default:
			return turnInput{}, errors.New("Antigravity accepts only text and uploaded CodexRM images")
		}
	}
	for path := range markers {
		if !seen[path] {
			return turnInput{}, errors.New("Antigravity accepts only image attachments (PNG, JPEG, GIF, WebP)")
		}
	}
	caption := strings.TrimSpace(text.String())
	if caption != "" {
		result.preview = caption
		result.content = append(result.content, acp.ContentBlock{Type: "text", Text: &caption})
		result.transcript = append(result.transcript, input{Type: "text", Text: caption})
	}
	if len(paths) == 0 {
		if caption == "" {
			return turnInput{}, errors.New("a text prompt or image is required")
		}
		return result, nil
	}
	if !filepath.IsAbs(dir) {
		return turnInput{}, errImageNotUploaded
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return turnInput{}, errImageNotUploaded
	}
	defer root.Close()
	var total int64
	for _, path := range paths {
		meta, data, err := readUploadedImage(root, path, markers[path], maxImageBytes-total)
		if err != nil {
			return turnInput{}, err
		}
		total += int64(len(data))
		result.content = append(result.content, acp.ContentBlock{Type: "image", MimeType: meta.MimeType, Data: data})
		raw, err := json.Marshal(meta)
		if err != nil {
			return turnInput{}, err
		}
		result.transcript = append(result.transcript, input{Type: "text", Text: attachmentMarker + string(raw)}, input{Type: "localImage", Path: meta.Path})
	}
	result.hasImages = true
	if result.preview == "" {
		result.preview = "[\u56fe\u7247]"
	}
	return result, nil
}

func readUploadedImage(root *os.Root, path, markerID string, remaining int64) (uploadedImage, []byte, error) {
	var meta uploadedImage
	rel, err := filepath.Rel(root.Name(), path)
	if err != nil || !filepath.IsAbs(path) || path != filepath.Join(root.Name(), rel) {
		return meta, nil, errImageNotUploaded
	}
	id, file, _ := strings.Cut(rel, string(filepath.Separator))
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id || (markerID != "" && markerID != id) ||
		!strings.HasPrefix(file, "file-") || strings.ContainsAny(file, `/\:`) {
		return meta, nil, errImageNotUploaded
	}
	// OpenRoot keeps filesystem access under attachments, even if a symlink is present.
	raw, err := readRegularFile(root, filepath.Join(id, "metadata.json"), 8<<10)
	if err != nil || json.Unmarshal(raw, &meta) != nil || meta.ID != id || meta.Path != path ||
		file != "file-"+meta.Name || meta.Name == "" || meta.Size <= 0 {
		return meta, nil, errImageNotUploaded
	}
	switch meta.MimeType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return meta, nil, errors.New("unsupported image format; use PNG, JPEG, GIF or WebP")
	}
	if meta.Size > remaining {
		return meta, nil, errors.New("image attachments exceed 20 MiB per message")
	}
	data, err := readRegularFile(root, rel, meta.Size)
	if err != nil || int64(len(data)) != meta.Size || http.DetectContentType(data) != meta.MimeType {
		return meta, nil, errors.New("uploaded image is missing or invalid; select and upload it again")
	}
	return meta, data, nil
}

func readRegularFile(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errImageNotUploaded
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errImageNotUploaded
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errImageNotUploaded
	}
	return data, err
}

func hasImageTurns(turns []turn) bool {
	for _, turn := range turns {
		for _, item := range turn.Items {
			for _, part := range item.Content {
				if part.Type == "localImage" {
					return true
				}
			}
		}
	}
	return false
}
