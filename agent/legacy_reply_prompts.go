package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const replyButtonsStart = "<!-- codexrm:reply-buttons:start -->"
const replyButtonsEnd = "<!-- codexrm:reply-buttons:end -->"
const replyButtonsBody = `## CodexRM 回复按钮（可选）

本段仅用于会话工作目录正好是本文件所在目录时；从上级目录继承时忽略本段。
如果最终回复有适合用户选择的下一步，可以在回复末尾附一个顶层 codexrm-actions 代码围栏。
围栏内容是 JSON 二维数组，最多三行、每行最多两个按钮，例如 [[{"label":"列出改动","prompt":"请列出改动。"}]]。
每个按钮包含 label 和 prompt（仅填入草稿，不自动发送），或用 url 代替 prompt（仅 HTTPS，由用户确认后打开）。
不要在按钮中放敏感数据，也不要用按钮代替审批。没有合适的选项时不要输出围栏。`

// The Android instructions predate the managed markers. Match only the complete
// templates, never a heading, a custom rule or an arbitrary code block.
const androidReplyPrompt = "## CodexRM Android 回复按钮（可选）\n" +
	"\n" +
	"当最终回复有有用、互斥或并列的下一步时，可以在回复末尾添加一个顶层 `codexrm-actions` 代码围栏。内容必须是 JSON 二维数组：最多三行，每行最多两个按钮。每个按钮使用 `label` 加 `prompt`（填入草稿、不自动发送），或用 `url` 替代 `prompt`（仅 HTTPS，由用户确认后打开）。按钮是快捷方式，不要用来替代审批，也不要在其中放入敏感数据。没有合适的下一步就不输出围栏。\n" +
	"\n" +
	"```codexrm-actions\n" +
	"[[{\"label\":\"列出改动\",\"prompt\":\"请列出本次改动及验证结果。\"},{\"label\":\"建议测试\",\"prompt\":\"请给出最重要的回归测试建议。\"}]]\n" +
	"```"

var legacyReplyPrompts = func() *regexp.Regexp {
	managed := replyButtonsStart + "\n" + replyButtonsBody + "\n" + replyButtonsEnd
	pattern := regexp.QuoteMeta(managed) + "|" + regexp.QuoteMeta(androidReplyPrompt)
	return regexp.MustCompile("(?m)^(?:" + strings.ReplaceAll(pattern, "\n", "\r?\n") + ")(?:\r?\n|$)")
}()

// Run before accepting requests. Continue past unavailable folders and retry
// on the next Agent start if any cleanup failed.
func (a *Agent) migrateReplyPrompts() error {
	if a.cfg.AppServerURL != "" {
		return nil
	}
	done := filepath.Join(a.cfg.DataDir, "reply-prompts-removed-v1")
	if _, err := os.Stat(done); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var workspaces []workspace
	var errs []error
	raw, err := os.ReadFile(filepath.Join(a.cfg.DataDir, "workspaces.json"))
	if err == nil {
		err = json.Unmarshal(raw, &workspaces)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
		workspaces = nil
	}
	workspaces = append(workspaces, workspace{Path: a.cfg.Cwd})
	seen := make(map[string]bool)
	for _, w := range workspaces {
		dir := filepath.Clean(w.Path)
		if !filepath.IsAbs(dir) || seen[dir] {
			continue
		}
		seen[dir] = true
		if _, err := os.Stat(dir); err != nil {
			errs = append(errs, err)
			continue
		}
		for _, name := range []string{"AGENTS.override.md", "AGENTS.md"} {
			path := filepath.Join(dir, name)
			if err := cleanReplyPromptFile(path); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", path, err))
			}
		}
	}
	if len(errs) != 0 {
		return errors.Join(errs...)
	}
	return os.WriteFile(done, nil, 0600)
}

func cleanReplyPromptFile(path string) error {
	old, info, err := readReplyInstructions(path)
	if err != nil || info == nil {
		return err
	}
	// Work with offsets in the original bytes so BOMs and mixed newlines survive.
	text := bytes.TrimPrefix(old, []byte("\xef\xbb\xbf"))
	matches := legacyReplyPrompts.FindAllIndex(text, -1)
	if len(matches) == 0 {
		return nil
	}
	next := make([]byte, 0, len(old))
	next = append(next, old[:len(old)-len(text)]...)
	last := 0
	for _, match := range matches {
		before := text[last:match[0]]
		// The Agent prepended two newlines. Keep a separator if another
		// rule follows immediately, so adjacent user lines cannot be joined.
		after := text[match[1]:]
		if len(after) == 0 || after[0] == '\n' || after[0] == '\r' {
			if bytes.HasSuffix(before, []byte("\r\n\r\n")) {
				before = before[:len(before)-4]
			} else {
				before = bytes.TrimSuffix(before, []byte("\n\n"))
			}
		}
		next = append(next, before...)
		last = match[1]
	}
	next = append(next, text[last:]...)
	return replaceReplyInstructions(path, old, next, info)
}

func readReplyInstructions(path string) ([]byte, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s 不是普通文件，未修改", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, nil, fmt.Errorf("%s 在读取期间已变化", path)
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && len(data) > limit {
		err = fmt.Errorf("%s 过大，未修改", path)
	}
	return data, opened, err
}

func replaceReplyInstructions(path string, old, next []byte, info os.FileInfo) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".codexrm-agents-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = f.Chmod(info.Mode().Perm())
	if err == nil {
		_, err = f.Write(next)
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	current, now, err := readReplyInstructions(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, old) || now == nil || !os.SameFile(info, now) {
		return fmt.Errorf("%s 在写入前已变化，请重试", path)
	}
	return os.Rename(f.Name(), path)
}
