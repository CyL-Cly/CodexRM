package agent

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	_ "modernc.org/sqlite"
)

type WorkspaceUsage struct {
	Total    int64 `json:"totalTokens"`
	Archived int64 `json:"archivedTokens"`
}

func (a *Agent) supportsWorkspaceTokenUsage() bool {
	return a.cfg.WorkspaceTokenUsage != nil || a.usageDatabase() != ""
}

func (a *Agent) usageDatabase() string {
	// A remote app-server owns a different index, even if its cwd looks local.
	if a.cfg.Mock || a.cfg.AppServerURL != "" {
		return ""
	}
	home := os.Getenv("CODEX_SQLITE_HOME")
	if home == "" {
		home = localCodexHome()
	}
	if !filepath.IsAbs(home) || strings.HasPrefix(filepath.ToSlash(home), "//") {
		return ""
	}
	return filepath.Join(home, "state_5.sqlite")
}

// UsagePathKey normalizes workspace path aliases so usage lookups match UI groupings.
func UsagePathKey(path string) string {
	if runtime.GOOS == "windows" {
		// Codex stores extended-length paths while the picker uses drive letters.
		path = strings.ToLower(filepath.FromSlash(path))
		if strings.HasPrefix(path, "\\\\?\\unc\\") {
			path = "\\\\" + path[len("\\\\?\\unc\\"):]
		} else {
			path = strings.TrimPrefix(path, "\\\\?\\")
		}
	}
	return filepath.Clean(path)
}

func (a *Agent) workspaceTokenUsage(ctx context.Context, params map[string]any) (map[string]WorkspaceUsage, error) {
	if !a.supportsWorkspaceTokenUsage() {
		return nil, errors.New("当前设备不支持工作区 Token 统计")
	}
	paths, ok := params["paths"].([]any)
	if !ok || len(paths) == 0 || len(paths) > 4096 {
		return nil, &appserver.RPCError{Code: -32602, Message: "请提供工作区路径列表"}
	}
	requested := make(map[string]string, len(paths))
	for _, value := range paths {
		cwd, _ := value.(string)
		if cwd == "" {
			return nil, &appserver.RPCError{Code: -32602, Message: "工作区路径不能为空"}
		}
		requested[cwd] = UsagePathKey(cwd)
	}
	if a.cfg.WorkspaceTokenUsage != nil {
		ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
		defer cancel()
		unique := make([]string, 0, len(requested))
		for cwd := range requested {
			unique = append(unique, cwd)
		}
		totals, err := a.cfg.WorkspaceTokenUsage(ctx, unique)
		if err != nil {
			return nil, err
		}
		result := make(map[string]WorkspaceUsage, len(requested))
		for cwd := range requested {
			result[cwd] = totals[cwd]
		}
		return result, nil
	}
	path := a.usageDatabase()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	totals, err := readWorkspaceUsage(ctx, path)
	if err != nil {
		return nil, errors.New("暂时无法读取 Codex 的 Token 统计")
	}
	// Never return unrelated project paths from the index.
	result := make(map[string]WorkspaceUsage, len(requested))
	for cwd, key := range requested {
		result[cwd] = totals[key]
	}
	return result, nil
}

func readWorkspaceUsage(ctx context.Context, path string) (map[string]WorkspaceUsage, error) {
	uri := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/"), RawQuery: "mode=ro&_pragma=busy_timeout(500)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	// tokens_used is the cumulative counter per thread, including cached input.
	// Group before normalizing aliases so we only transfer one row per cwd.
	rows, err := db.QueryContext(ctx, `SELECT cwd, SUM(tokens_used),
		SUM(CASE WHEN archived <> 0 THEN tokens_used ELSE 0 END)
		FROM threads WHERE tokens_used > 0 AND cwd <> '' GROUP BY cwd`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]WorkspaceUsage)
	for rows.Next() {
		var cwd string
		var usage WorkspaceUsage
		if err := rows.Scan(&cwd, &usage.Total, &usage.Archived); err != nil {
			return nil, err
		}
		key := UsagePathKey(cwd)
		previous := result[key]
		result[key] = WorkspaceUsage{Total: previous.Total + usage.Total, Archived: previous.Archived + usage.Archived}
	}
	return result, rows.Err()
}
