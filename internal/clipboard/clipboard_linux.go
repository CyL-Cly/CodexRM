package clipboard

import (
	"context"
	"crypto/sha256"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

type board struct {
	read, write []string
	seen        [32]byte
	initialized bool
}

func detect() *board {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		paste, err := exec.LookPath("wl-paste")
		copyPath, err2 := exec.LookPath("wl-copy")
		if err == nil && err2 == nil {
			return &board{read: []string{paste, "--no-newline", "--type", "text"}, write: []string{copyPath, "--type", "text/plain;charset=utf-8"}}
		}
	}
	if os.Getenv("DISPLAY") != "" {
		if path, err := exec.LookPath("xclip"); err == nil {
			return &board{read: []string{path, "-selection", "clipboard", "-out", "-target", "UTF8_STRING"}, write: []string{path, "-selection", "clipboard", "-in"}}
		}
	}
	return nil
}

func Available() bool { return detect() != nil }

func Open(ctx context.Context) Board {
	b := detect()
	if b == nil {
		return nil
	}
	b.Next(ctx) // Capture only a fingerprint of the current selection.
	return b
}

func (b *board) Next(parent context.Context) string {
	ctx, cancel := context.WithTimeout(parent, time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.read[0], b.read[1:]...)
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(out, MaxBytes+1))
	out.Close()
	if cmd.Wait() != nil || err != nil || len(data) > MaxBytes {
		// Selection owners return an error for empty/non-text selections.
		if ctx.Err() == nil {
			b.seen = [32]byte{}
			b.initialized = true
		}
		return ""
	}
	digest := sha256.Sum256(data)
	changed := b.initialized && b.seen != digest
	b.seen, b.initialized = digest, true
	if changed {
		return string(data)
	}
	return ""
}

func (b *board) Write(parent context.Context, text string) {
	ctx, cancel := context.WithTimeout(parent, time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.write[0], b.write[1:]...)
	cmd.Stdin = strings.NewReader(text)
	if cmd.Run() == nil {
		b.seen, b.initialized = sha256.Sum256([]byte(text)), true
	}
}
