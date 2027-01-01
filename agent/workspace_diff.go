package agent

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
)

const workspaceDiffLimit = 512 << 10

var errWorkspaceDiffTooLarge = errors.New("改动内容超过 512 KiB，请在电脑端查看")

type workspaceDiffFile struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Binary  bool   `json:"binary"`
}

type workspaceDiffSummary struct {
	Files     int `json:"files"`
	Added     int `json:"added"`
	Deleted   int `json:"deleted"`
	Untracked int `json:"untracked"`
}

// Git terminates paths with NUL under -z. Only the first two tabs are
// separators; tabs and newlines in the path are literal.
func parseWorkspaceNumstat(raw string) ([]workspaceDiffFile, error) {
	invalid := errors.New("无法解析 Git 改动统计")
	files := make([]workspaceDiffFile, 0)
	for raw != "" {
		record, rest, ok := strings.Cut(raw, "\x00")
		added, tail, hasAdded := strings.Cut(record, "\t")
		deleted, path, hasDeleted := strings.Cut(tail, "\t")
		if !ok || !hasAdded || !hasDeleted {
			return nil, invalid
		}
		raw = rest
		if path == "" {
			// Renames and copies carry two more paths. Show the destination.
			source, rest, ok := strings.Cut(raw, "\x00")
			if !ok || source == "" {
				return nil, invalid
			}
			path, raw, ok = strings.Cut(rest, "\x00")
			if !ok || path == "" {
				return nil, invalid
			}
		}
		file := workspaceDiffFile{Path: path, Binary: added == "-" && deleted == "-"}
		if !file.Binary {
			var err error
			if file.Added, err = strconv.Atoi(added); err != nil || file.Added < 0 {
				return nil, invalid
			}
			if file.Deleted, err = strconv.Atoi(deleted); err != nil || file.Deleted < 0 {
				return nil, invalid
			}
		}
		files = append(files, file)
	}
	return files, nil
}

type workspaceDiffBuffer struct {
	buffer         bytes.Buffer
	overflow       bool
	allowTruncated bool
}

func (b *workspaceDiffBuffer) Write(p []byte) (int, error) {
	remaining := workspaceDiffLimit - b.buffer.Len()
	if len(p) > remaining {
		b.overflow = true
		if !b.allowTruncated {
			return 0, errWorkspaceDiffTooLarge
		}
		// Drain the rest without retaining it so Git can report real errors.
		b.buffer.Write(p[:remaining])
		return len(p), nil
	}
	return b.buffer.Write(p)
}

func (a *Agent) workspaceDiff(ctx context.Context, app *appserver.Client, params map[string]any) (map[string]any, error) {
	if !a.supportsDirectFiles() {
		return nil, errors.New("Agent 与 Codex 不在同一设备")
	}
	path, err := a.directWorkspace(ctx, app, params)
	if err != nil {
		return nil, err
	}
	run := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false"}, args...)...)
		cmd.Dir = path
		return cmd
	}
	base, err := run("rev-parse", "--verify", "HEAD").Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Hash without writing any object. Git recognizes its empty tree for
		// either the SHA-1 or SHA-256 object format.
		base, err = run("hash-object", "-t", "tree", "--stdin").Output()
		if err != nil {
			return nil, errors.New("无法读取 Git 空树")
		}
	}
	diff := func(flags ...string) *exec.Cmd {
		args := []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--relative"}
		args = append(args, flags...)
		return run(append(args, strings.TrimSpace(string(base)), "--", ".")...)
	}
	result := make(map[string]any)
	summaryOnly, _ := params["summaryOnly"].(bool)
	if !summaryOnly {
		allowTruncated, _ := params["allowTruncated"].(bool)
		output := workspaceDiffBuffer{allowTruncated: allowTruncated}
		cmd := diff()
		cmd.Stdout = &output
		if err := cmd.Run(); err != nil {
			if output.overflow && !allowTruncated {
				return nil, errWorkspaceDiffTooLarge
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("无法读取 Git 改动，请检查此工作区及电脑上的 Git")
		}
		patch := output.buffer.String()
		if output.overflow {
			patch = strings.ToValidUTF8(patch[:strings.LastIndexByte(patch, '\n')+1], "?")
			result["truncated"] = true
		}
		result["diff"] = patch
	}
	stats, err := diff("--numstat", "-z").Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("无法读取 Git 改动统计，请检查此工作区及电脑上的 Git")
	}
	files, err := parseWorkspaceNumstat(string(stats))
	if err != nil {
		return nil, err
	}
	var untracked workspaceDiffBuffer
	cmd := run("ls-files", "--others", "--exclude-standard", "-z", "--", ".")
	cmd.Stdout = &untracked
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("无法读取未跟踪文件，或文件列表过大")
	}
	names := strings.Split(strings.TrimSuffix(untracked.buffer.String(), "\x00"), "\x00")
	if len(names) == 1 && names[0] == "" {
		names = nil
	}
	summary := workspaceDiffSummary{Files: len(files), Untracked: len(names)}
	for _, file := range files {
		summary.Added += file.Added
		summary.Deleted += file.Deleted
	}
	result["summary"] = summary
	result["files"] = files
	result["untracked"] = names
	return result, nil
}
