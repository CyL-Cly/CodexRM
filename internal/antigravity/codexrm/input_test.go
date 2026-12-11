package codexrm

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func fixturePNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.SetRGBA(0, 0, color.RGBA{R: 255, A: 255})
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeFixtureUpload(t *testing.T, root, mime string, data []byte) uploadedImage {
	t.Helper()
	id := uuid.NewString()
	base := filepath.Join(root, id)
	file := uploadedImage{ID: id, Name: "sample.png", Path: filepath.Join(base, "file-sample.png"), Size: int64(len(data)), MimeType: mime}
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file.Path, data, 0600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "metadata.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestParseTurnInput(t *testing.T) {
	dir := t.TempDir()
	png := fixturePNG(t)
	first := writeFixtureUpload(t, dir, "image/png", png)
	second := writeFixtureUpload(t, dir, "image/png", png)
	marker := func(path, id string) input {
		// The client cannot override the actual file name or MIME in the transcript.
		raw, _ := json.Marshal(uploadedImage{ID: id, Path: path, Name: "client.txt", MimeType: "text/plain"})
		return input{Type: "text", Text: attachmentMarker + string(raw)}
	}
	ref := func(file uploadedImage) input { return input{Type: "localImage", Path: file.Path} }
	prompt, err := parseTurnInput(dir, []input{{Type: "text", Text: " caption "}, marker(first.Path, first.ID), ref(first), ref(second)})
	if err != nil {
		t.Fatal(err)
	}
	if !prompt.hasImages || prompt.preview != "caption" || len(prompt.content) != 3 || *prompt.content[0].Text != "caption" || len(prompt.transcript) != 5 {
		t.Fatalf("incorrect image prompt: %+v", prompt)
	}
	for _, b := range prompt.content[1:] {
		if b.Type != "image" || b.MimeType != "image/png" || !bytes.Equal(b.Data, png) {
			t.Fatalf("incorrect image content: %+v", b)
		}
	}
	raw := strings.TrimPrefix(prompt.transcript[1].Text, attachmentMarker)
	var got uploadedImage
	if err := json.Unmarshal([]byte(raw), &got); err != nil || got != first {
		t.Fatalf("transcript metadata did not match the finalized upload: %+v, %v", got, err)
	}

	outside := writeFixtureUpload(t, t.TempDir(), "image/png", png)
	fake := writeFixtureUpload(t, dir, "image/png", []byte("not an image"))
	nonImage := writeFixtureUpload(t, dir, "text/plain", []byte("ordinary attachment"))
	unfinalized := writeFixtureUpload(t, dir, "image/png", png)
	if err := os.Remove(filepath.Join(dir, unfinalized.ID, "metadata.json")); err != nil {
		t.Fatal(err)
	}
	for name, blocks := range map[string][]input{
		"empty":                    {{Type: "text", Text: "  "}},
		"oversize caption":         {{Type: "text", Text: strings.Repeat("a", 12<<10+1)}},
		"inline or remote image":   {{Type: "image", Path: "https://example.org/image.png"}},
		"file outside uploads":     {ref(outside)},
		"unfinished upload":        {ref(unfinalized)},
		"not actually an image":    {ref(fake)},
		"not an image MIME":        {ref(nonImage)},
		"unmatched marker":         {marker(first.Path, first.ID)},
		"attachment ID mismatch":   {marker(first.Path, second.ID), ref(first)},
		"duplicated image":         {ref(first), ref(first)},
		"non-canonical image path": {{Type: "localImage", Path: first.Path + string(filepath.Separator) + ".."}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseTurnInput(dir, blocks); err == nil {
				t.Fatal("unsafe or invalid prompt should be refused")
			}
		})
	}
	t.Run("remaining byte budget", func(t *testing.T) {
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if _, _, err := readUploadedImage(root, first.Path, first.ID, int64(len(png)-1)); err == nil || !strings.Contains(err.Error(), "20 MiB") {
			t.Fatalf("missing aggregate size rejection: %v", err)
		}
	})
	t.Run("symlink cannot reference outside the upload root", func(t *testing.T) {
		if err := os.Remove(first.Path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside.Path, first.Path); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
		if _, err := parseTurnInput(dir, []input{ref(first)}); err == nil {
			t.Fatal("accepted a symlink to a file outside attachments")
		}
	})
}

func TestImageOnTextOnlySession(t *testing.T) {
	s := &appServer{}
	th := &thread{agent: &fakeSession{textOnly: true}}
	_, after, err := s.startTurn(th, turnInput{hasImages: true})
	if err == nil || !strings.Contains(err.Error(), "does not support image input") || after != nil || th.cancel != nil || len(th.turns) != 0 {
		t.Fatalf("unsupported image prompt must be rejected before starting: %v", err)
	}
}
