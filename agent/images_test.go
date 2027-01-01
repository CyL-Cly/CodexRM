package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
)

func TestReadImageChunksAndRelativePaths(t *testing.T) {
	root := t.TempDir()
	a := &Agent{cfg: Config{Cwd: root}}
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aA3sAAAAASUVORK5CYII=")
	data := append(png, bytes.Repeat([]byte{0}, attachmentChunkSize+1)...)
	path := filepath.Join(root, "图片.png")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{path, "图片.png"} {
		var got []byte
		version := ""
		for offset := int64(0); offset < int64(len(data)); {
			result, err := a.readImage(map[string]any{"path": source, "offset": float64(offset), "version": version})
			if err != nil {
				t.Fatal(err)
			}
			value := result.(map[string]any)
			file := value["file"].(map[string]any)
			if file["mimeType"] != "image/png" || file["size"] != int64(len(data)) {
				t.Fatal(file)
			}
			version = file["version"].(string)
			chunk, err := base64.StdEncoding.DecodeString(value["data"].(string))
			if err != nil || len(chunk) > attachmentChunkSize {
				t.Fatal("invalid chunk", err)
			}
			got = append(got, chunk...)
			offset = value["offset"].(int64)
		}
		if !bytes.Equal(got, data) {
			t.Fatal("image changed in transit")
		}
	}
	if _, err := a.readImage(map[string]any{"path": path, "offset": float64(0), "version": "stale"}); err == nil {
		t.Fatal("accepted changed file")
	}
}

func TestReadImageRejectsOtherFilesAndInvalidOffsets(t *testing.T) {
	root := t.TempDir()
	a := &Agent{cfg: Config{Cwd: root}}
	text := filepath.Join(root, "fake.png")
	if err := os.WriteFile(text, []byte("private text, not an image"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", text, root, "missing.png", `\\host\share\image.png`, "//host/share/image.png"} {
		if _, err := a.readImage(map[string]any{"path": path, "offset": float64(0)}); err == nil {
			t.Fatalf("accepted %q", path)
		}
	}
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aA3sAAAAASUVORK5CYII=")
	if err := os.WriteFile(text, png, 0600); err != nil {
		t.Fatal(err)
	}
	for _, offset := range []any{-1.0, 0.5, float64(len(png) + 1), "0"} {
		if _, err := a.readImage(map[string]any{"path": text, "offset": offset}); err == nil {
			t.Fatalf("accepted offset %v", offset)
		}
	}
	large := filepath.Join(root, "large.png")
	f, err := os.Create(large)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(attachmentMaxSize + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := a.readImage(map[string]any{"path": large, "offset": float64(0)}); err == nil {
		t.Fatal("accepted oversized image")
	}
}

func TestRelayHistoryImageScope(t *testing.T) {
	workspace, artifacts, outside := t.TempDir(), t.TempDir(), t.TempDir()
	artifacts, err := filepath.EvalSymlinks(artifacts)
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(workspace, "agent-state")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	const png64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aA3sAAAAASUVORK5CYII="
	png, _ := base64.StdEncoding.DecodeString(png64)
	qr := filepath.Join(artifacts, "agent pair.png")
	unrelated := filepath.Join(outside, "outside.png")
	for _, path := range []string{
		filepath.Join(workspace, "preview.png"), filepath.Join(workspace, "unlisted.png"), filepath.Join(workspace, "generated.png"),
		filepath.Join(private, "secret.png"), qr, unrelated,
	} {
		if err := os.WriteFile(path, png, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workspace, "fake.png"), []byte("not a picture"), 0600); err != nil {
		t.Fatal(err)
	}
	mock, err := appserver.StartMock("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app, err := appserver.Dial(ctx, "ws://"+mock.Addr)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	start := func(cwd string) string {
		t.Helper()
		result, err := app.Call(ctx, "thread/start", map[string]any{"cwd": cwd})
		var data struct{ Thread struct{ ID string } }
		if err != nil || json.Unmarshal(result, &data) != nil || data.Thread.ID == "" {
			t.Fatalf("thread/start: %s, %v", result, err)
		}
		return data.Thread.ID
	}
	thread, differentThread := start(workspace), start(outside)
	// Even when arbitrary direct file management is allowed, the relay is restricted.
	a := &Agent{cfg: Config{Cwd: workspace, DataDir: private, AllowFileManagement: true}}
	add := func(item assistantFileItem) { a.mentionedFiles.addItem(thread, item) }
	add(assistantFileItem{Type: "userMessage", Text: "![unlisted](unlisted.png)"})
	add(assistantFileItem{Type: "agentMessage", Text: "![preview](./preview.png)\n\n![QR](<sandbox:" + filepath.ToSlash(qr) + ">)\n\n" +
		"![outside](<" + filepath.ToSlash(unrelated) + ">)\n\n![not an image](fake.png)\n\n![state](agent-state/secret.png)"})
	add(assistantFileItem{Type: "imageGeneration", SavedPath: "generated.png"})
	if a.mentionedFiles.contains(thread, "generated.png") {
		t.Fatal("structured image metadata granted an ordinary file download")
	}
	request := func(thread, path, scope string) (any, error) {
		return a.readRelayHistoryImage(ctx, app, map[string]any{"threadId": thread, "path": path, "scope": scope, "cwd": outside, "offset": float64(0)}, artifacts)
	}
	for _, path := range []string{"./preview.png", qr, "generated.png"} {
		got, err := request(thread, path, "")
		if err != nil || got.(map[string]any)["data"] != png64 {
			t.Fatalf("read %s = %v, %v", path, got, err)
		}
	}
	for _, req := range []struct{ thread, path, scope string }{
		{thread, "unlisted.png", ""}, {thread, "preview.png", "computer"}, {differentThread, "preview.png", ""}, {differentThread, qr, ""},
		{thread, "fake.png", ""}, {thread, unrelated, ""}, {thread, "agent-state/secret.png", ""}, {thread, "a/../preview.png", ""},
	} {
		if got, err := request(req.thread, req.path, req.scope); err == nil || got != nil {
			t.Fatalf("relayed unauthorized image %+v: %v, %v", req, got, err)
		}
	}
	t.Run("symlink does not escape output root", func(t *testing.T) {
		alias := filepath.Join(artifacts, "alias.png")
		if err := os.Symlink(unrelated, alias); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		add(assistantFileItem{Type: "agentMessage", Text: "![alias](<sandbox:" + filepath.ToSlash(alias) + ">)"})
		if _, err := request(thread, alias, ""); err == nil {
			t.Fatal("relayed a symlink")
		}
	})
}

func TestHistoryImageToolPathsAndGeneratedOutputs(t *testing.T) {
	a, app, _ := queueTestAgent(t)
	ctx := t.Context()
	workspace, outside, home := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", home)
	a.cfg.DataDir = t.TempDir()
	thread := queueCall(t, app, "thread/start", map[string]any{"cwd": workspace})["thread"].(map[string]any)["id"].(string)
	const png64 = "iVBORw0KGgoAAAANSUhEUgAAACAAAAAgCAIAAAD8GO2jAAAANUlEQVR4nO3RQQ0AAAjDwIFypCOhr/16AkZSJpeq7c7HA8wfIBMhEyETIRMhEyETIRMhE4U8n4kAwL5zJ1AAAAAASUVORK5CYII="
	png, _ := base64.StdEncoding.DecodeString(png64)
	write := func(dir, name string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, png, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	viewed := write(outside, "截图 1.png")
	saved := write(outside, "render.png")
	literal := write(outside, "截图%201.png")
	failed := write(outside, "failed.png")
	urlOnly := write(outside, "url.png")
	other := write(outside, "other.png")
	generated := write(filepath.Join(home, "generated_images", thread), "output.png")
	foreign := write(filepath.Join(home, "generated_images", "another-thread"), "output.png")
	private := write(a.cfg.DataDir, "private.png")
	markdown := func(path string) string { return "![preview](<" + filepath.ToSlash(path) + ">)" }
	// Cover a live view_image notification and a history page after reconnect.
	a.forward(mustJSON(map[string]any{"method": "item/completed", "params": map[string]any{
		"threadId": thread, "item": map[string]string{"type": "imageView", "path": viewed},
	}}))
	a.mentionedFiles.addHistory("thread/turns/list", map[string]any{"threadId": thread}, mustJSON(map[string]any{
		"data": []any{map[string]any{"items": []any{
			map[string]string{"type": "imageGeneration", "savedPath": saved, "status": "completed"},
			map[string]string{"type": "imageGeneration", "savedPath": failed, "status": "failed"},
			map[string]string{"type": "imageView", "url": filepath.ToSlash(urlOnly)},
			map[string]string{"type": "imageView", "path": literal},
			map[string]string{"type": "agentMessage", "text": markdown(generated) + "\n" + markdown(foreign) + "\n" + markdown(other)},
			map[string]string{"type": "imageView", "path": foreign},
			map[string]string{"type": "imageView", "path": private},
		}}},
	}))
	for _, mode := range []string{"relay", "direct"} {
		t.Run(mode, func(t *testing.T) {
			read := func(id, path string) (any, error) {
				params := map[string]any{"threadId": id, "path": path, "offset": float64(0), "cwd": outside}
				if mode == "relay" {
					return a.readRelayHistoryImage(ctx, app, params, sandboxImageRoot)
				}
				return a.remoteImage(ctx, app, params)
			}
			for _, path := range []string{viewed, literal, saved, generated} {
				got, err := read(thread, path)
				if err != nil || got.(map[string]any)["data"] != png64 {
					t.Errorf("preview %s = %v, %v", path, got, err)
				}
				if _, err := read("other", path); err == nil {
					t.Errorf("another thread could read %s", path)
				}
			}
			for _, path := range []string{other, foreign, private, failed, urlOnly} {
				if _, err := read(thread, path); err == nil {
					t.Errorf("unexpected access to %s", path)
				}
			}
		})
	}
	if a.mentionedFiles.contains(thread, viewed) || a.mentionedFiles.contains(thread, saved) {
		t.Fatal("tool preview granted ordinary file download access")
	}
	a.mentionedFiles.addItem("unknown", assistantFileItem{Type: "imageView", Path: viewed})
	if _, err := a.readRelayHistoryImage(ctx, app, map[string]any{"threadId": "unknown", "path": viewed, "offset": float64(0)}, sandboxImageRoot); err == nil {
		t.Fatal("read an external file after thread lookup failed")
	}
	t.Run("tool path cannot follow a directory link", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(outside, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		alias := filepath.Join(link, filepath.Base(other))
		a.mentionedFiles.addItem(thread, assistantFileItem{Type: "imageView", Path: alias})
		if _, err := a.readRelayHistoryImage(ctx, app, map[string]any{"threadId": thread, "path": alias, "offset": float64(0)}, sandboxImageRoot); err == nil {
			t.Fatal("followed an external symlink")
		}
	})
}

func TestHistoryImageWindowsExtendedWorkspace(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows local drive paths only")
	}
	a, app, _ := queueTestAgent(t)
	workspace := t.TempDir()
	path := filepath.Join(workspace, "preview.png")
	if err := os.WriteFile(path, []byte("\x89PNG\r\n\x1a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	thread := queueCall(t, app, "thread/start", map[string]any{"cwd": `\\?\` + workspace})["thread"].(map[string]any)["id"].(string)
	a.mentionedFiles.addItem(thread, assistantFileItem{Type: "agentMessage", Text: "![preview](<" + filepath.ToSlash(path) + ">)"})
	if _, err := a.readRelayHistoryImage(t.Context(), app, map[string]any{"threadId": thread, "path": path, "offset": float64(0)}, sandboxImageRoot); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteImageAllowsStructuredAndSandboxImagesWithoutFileManagement(t *testing.T) {
	workspace, artifacts, outside := t.TempDir(), t.TempDir(), t.TempDir()
	artifacts, err := filepath.EvalSymlinks(artifacts)
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(workspace, "agent-state")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	const png64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aA3sAAAAASUVORK5CYII="
	png, _ := base64.StdEncoding.DecodeString(png64)
	sandboxImg := filepath.Join(artifacts, "chart.png")
	unrelated := filepath.Join(outside, "outside.png")
	for _, path := range []string{
		filepath.Join(workspace, "viewed.png"),
		filepath.Join(workspace, "generated.png"),
		filepath.Join(workspace, "unlisted.png"),
		sandboxImg,
		unrelated,
	} {
		if err := os.WriteFile(path, png, 0600); err != nil {
			t.Fatal(err)
		}
	}
	mock, err := appserver.StartMock("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	app, err := appserver.Dial(ctx, "ws://"+mock.Addr)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	raw, err := app.Call(ctx, "thread/start", map[string]any{"cwd": workspace})
	var started struct{ Thread struct{ ID string } }
	if err != nil || json.Unmarshal(raw, &started) != nil || started.Thread.ID == "" {
		t.Fatalf("thread/start: %s, %v", raw, err)
	}
	thread := started.Thread.ID
	a := &Agent{cfg: Config{Cwd: workspace, DataDir: private, AllowFileManagement: false}}
	a.mentionedFiles.addItem(thread, assistantFileItem{Type: "imageView", Path: "viewed.png"})
	a.mentionedFiles.addItem(thread, assistantFileItem{Type: "imageGeneration", SavedPath: "generated.png"})
	a.mentionedFiles.addItem(thread, assistantFileItem{Type: "agentMessage", Text: "![chart](<sandbox:" + filepath.ToSlash(sandboxImg) + ">)"})

	for _, path := range []string{"viewed.png", "generated.png"} {
		got, err := a.remoteImage(ctx, app, map[string]any{"threadId": thread, "path": path, "offset": float64(0)})
		if err != nil || got.(map[string]any)["data"] != png64 {
			t.Fatalf("remoteImage(%q) = %v, %v", path, got, err)
		}
	}
	if got, err := a.readMentionedImage(ctx, app, map[string]any{"threadId": thread, "path": sandboxImg, "offset": float64(0)}, artifacts); err != nil || got.(map[string]any)["data"] != png64 {
		t.Fatalf("readMentionedImage(sandbox) = %v, %v", got, err)
	}
	for _, params := range []map[string]any{
		{"threadId": thread, "path": "unlisted.png", "offset": float64(0)},
		{"threadId": thread, "path": "viewed.png", "scope": "computer", "offset": float64(0)},
		{"threadId": thread, "path": unrelated, "offset": float64(0)},
	} {
		if _, err := a.remoteImage(ctx, app, params); !errors.Is(err, errFileNotMentioned) {
			t.Fatalf("remoteImage(%v) = %v, want errFileNotMentioned", params, err)
		}
	}
}
