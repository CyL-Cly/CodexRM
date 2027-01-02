package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/google/uuid"
)

type workspace struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type directoryListing struct {
	Path        string      `json:"path"`
	Parent      string      `json:"parent"`
	Home        string      `json:"home"`
	Roots       []workspace `json:"roots"`
	Directories []workspace `json:"directories"`
	Truncated   bool        `json:"truncated"`
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func directoryPath(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, strings.TrimLeft(path[1:], `/\`))
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("请输入这台设备上的绝对目录路径")
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("无法打开目录 %s: %w", path, err)
	}
	if !info.IsDir() {
		return "", errors.New("所选路径不是文件夹")
	}
	return path, nil
}

// The list belongs to the local device, so paired browsers share the same projects.
// The mutex also prevents concurrent adds/removes from overwriting one another.
func (a *Agent) workspaceRPC(method string, params map[string]any) (any, error) {
	if method == "codexrm/projects/create-paths" {
		return a.projectCreatePaths(params)
	}
	path, _ := params["path"].(string)
	if method == "codexrm/fs/list" {
		if !a.allowsFileManagement() {
			return nil, errFileManagementDisabled
		}
		if rootsOnly, _ := params["rootsOnly"].(bool); rootsOnly {
			path = ""
		}
		hidden, _ := params["showHidden"].(bool)
		return listDirectories(path, hidden)
	}
	if method != "codexrm/workspace/list" && method != "codexrm/workspace/add" && method != "codexrm/workspace/remove" {
		return nil, &appserver.RPCError{Code: -32601, Message: "Unknown CodexRM method"}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	file := filepath.Join(a.cfg.DataDir, "workspaces.json")
	workspaces := []workspace{}
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		workspaces = append(workspaces, workspace{Name: filepath.Base(a.cfg.Cwd), Path: a.cfg.Cwd})
	} else if err != nil {
		return nil, err
	} else if err = json.Unmarshal(data, &workspaces); err != nil {
		return nil, fmt.Errorf("读取工作区列表失败: %w", err)
	}
	if method == "codexrm/workspace/add" {
		path, err = directoryPath(path)
		if err != nil {
			return nil, err
		}
		found := false
		for _, w := range workspaces {
			found = found || samePath(w.Path, path)
		}
		if !found {
			if len(workspaces) >= 200 {
				return nil, errors.New("最多保存 200 个工作区")
			}
			name := filepath.Base(path)
			if name == "." || name == string(filepath.Separator) || name == "" {
				name = path
			}
			workspaces = append(workspaces, workspace{Name: name, Path: path})
		}
	} else if method == "codexrm/workspace/remove" {
		// A deleted/moved directory can still be removed from the saved list.
		filtered := []workspace{}
		for _, w := range workspaces {
			if !samePath(w.Path, path) {
				filtered = append(filtered, w)
			}
		}
		workspaces = filtered
	}
	if method != "codexrm/workspace/list" || errors.Is(err, os.ErrNotExist) {
		if err := saveWorkspaceList(file, workspaces); err != nil {
			return nil, err
		}
	}
	result := map[string]any{"workspaces": workspaces}
	if method == "codexrm/workspace/add" {
		result["path"] = path
	}
	return result, nil
}

func saveWorkspaceList(file string, workspaces []workspace) error {
	raw, err := json.MarshalIndent(workspaces, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(file+".tmp", raw, 0600); err != nil {
		return err
	}
	return os.Rename(file+".tmp", file)
}

func listDirectories(path string, showHidden bool) (*directoryListing, error) {
	home, _ := os.UserHomeDir()
	out := &directoryListing{Home: home, Roots: []workspace{}, Directories: []workspace{}}
	roots, err := directFileRoots()
	if err != nil && path == "" {
		return nil, fmt.Errorf("无法读取电脑盘符: %w", err)
	}
	for _, root := range roots {
		out.Roots = append(out.Roots, workspace{Name: root, Path: root})
	}
	if path == "" {
		// The Windows drive list has no selectable path. Unix has one real root.
		if runtime.GOOS == "windows" {
			return out, nil
		}
		path = "/"
	}
	path, err = directoryPath(path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, fmt.Errorf("无法读取目录: %w", err)
	}
	out.Path, out.Parent = path, filepath.Dir(path)
	if samePath(out.Parent, path) {
		out.Parent = ""
	}
	for _, entry := range entries {
		if !showHidden && strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		isDir := entry.IsDir()
		child := filepath.Join(path, entry.Name())
		if entry.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(child)
			isDir = err == nil && info.IsDir()
		}
		if isDir {
			if len(out.Directories) == 500 {
				out.Truncated = true
				break
			}
			out.Directories = append(out.Directories, workspace{Name: entry.Name(), Path: child})
		}
	}
	sort.Slice(out.Directories, func(i, j int) bool {
		return strings.ToLower(out.Directories[i].Name) < strings.ToLower(out.Directories[j].Name)
	})
	return out, nil
}

type projectPathsResult struct {
	Cwd             string `json:"cwd"`
	OutputDirectory string `json:"outputDirectory"`
	WorkspaceRoot   string `json:"workspaceRoot"`
}

func invalidProjectPathError(msg string) error {
	return &appserver.RPCError{Code: -32602, Message: msg}
}

func cleanLocalDirPath(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		if rest, ok := strings.CutPrefix(p, `\\?\`); ok {
			if len(rest) >= 3 && rest[1] == ':' && (rest[2] == '\\' || rest[2] == '/') {
				p = rest
			}
		}
	}
	return filepath.Clean(p)
}

func isLocalNonUNCPath(p string) bool {
	return p != "" && filepath.IsAbs(p) && strings.IndexByte(p, 0) < 0 &&
		!strings.HasPrefix(p, `\\`) && !strings.HasPrefix(p, "//")
}

// sanitizeProjectDirectoryName returns "" for blank input so the caller can pick
// a fresh unique name, and rejects any non-empty unsafe single path segment.
func sanitizeProjectDirectoryName(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	name := raw
	invalid := invalidProjectPathError("无效的聊天目录名")
	if len(name) > 120 || strings.HasPrefix(name, ".") ||
		strings.ContainsAny(name, `/\<>:"|?*`) ||
		strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") ||
		strings.ContainsFunc(name, unicode.IsControl) ||
		filepath.IsAbs(name) || filepath.VolumeName(name) != "" || !filepath.IsLocal(name) {
		return "", invalid
	}
	base := strings.ToUpper(name)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CLOCK$",
		"COM¹", "COM²", "COM³", "LPT¹", "LPT²", "LPT³":
		return "", invalid
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) &&
		base[3] >= '1' && base[3] <= '9' {
		return "", invalid
	}
	return name, nil
}

// projectWorkspaceRoots resolves the default workspace and saved workspaces.
// Read the file without rewriting workspaces.json as a side effect of mkdir.
func (a *Agent) projectWorkspaceRoots() []string {
	var raw []string
	if strings.TrimSpace(a.cfg.Cwd) != "" {
		raw = append(raw, a.cfg.Cwd)
	}
	if a.cfg.DataDir != "" {
		a.mu.Lock()
		data, err := os.ReadFile(filepath.Join(a.cfg.DataDir, "workspaces.json"))
		a.mu.Unlock()
		if err == nil {
			var saved []workspace
			if json.Unmarshal(data, &saved) == nil {
				for _, w := range saved {
					if strings.TrimSpace(w.Path) != "" {
						raw = append(raw, w.Path)
					}
				}
			}
		}
	}
	var resolved []string
	for _, p := range raw {
		p = cleanLocalDirPath(strings.TrimSpace(p))
		if !isLocalNonUNCPath(p) {
			continue
		}
		r, err := filepath.EvalSymlinks(p)
		if err != nil {
			continue
		}
		r = cleanLocalDirPath(r)
		if !isLocalNonUNCPath(r) {
			continue
		}
		if st, err := os.Stat(r); err != nil || !st.IsDir() {
			continue
		}
		duplicate := false
		for _, existing := range resolved {
			if samePath(existing, r) {
				duplicate = true
				break
			}
		}
		if !duplicate {
			resolved = append(resolved, r)
		}
	}
	return resolved
}

func (a *Agent) projectCreatePaths(params map[string]any) (any, error) {
	directoryName := ""
	if raw, ok := params["directoryName"]; ok && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return nil, invalidProjectPathError("directoryName 必须是字符串")
		}
		directoryName = s
	}
	requestedPath := ""
	if raw, ok := params["path"]; ok && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return nil, invalidProjectPathError("path 必须是字符串")
		}
		requestedPath = strings.TrimSpace(s)
	}
	// hostId is routing metadata already resolved by remoteclient; paths are
	// always created on this Agent and hostId is never joined into a path.
	if raw, ok := params["hostId"]; ok && raw != nil {
		if _, ok := raw.(string); !ok {
			return nil, invalidProjectPathError("hostId 必须是字符串")
		}
	}

	name, err := sanitizeProjectDirectoryName(directoryName)
	if err != nil {
		return nil, err
	}

	// Creating a chat's own projectless directory is part of starting a chat,
	// not directory browsing. Like workspace/add, it stays allowed when remote
	// file management is off, confined to known workspace roots.
	allowedRoots := a.projectWorkspaceRoots()
	var parent string
	if requestedPath == "" {
		if strings.TrimSpace(a.cfg.Cwd) == "" {
			return nil, invalidProjectPathError("未配置默认工作区目录")
		}
		parent = cleanLocalDirPath(a.cfg.Cwd)
	} else {
		parent = cleanLocalDirPath(requestedPath)
	}
	if !isLocalNonUNCPath(parent) {
		return nil, invalidProjectPathError("请输入本机绝对工作区路径")
	}
	if st, err := os.Stat(parent); err != nil || !st.IsDir() {
		return nil, invalidProjectPathError("工作区目录不存在或不是文件夹")
	}
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return nil, invalidProjectPathError("无法解析工作区目录")
	}
	resolvedParent = cleanLocalDirPath(resolvedParent)
	if !isLocalNonUNCPath(resolvedParent) {
		return nil, invalidProjectPathError("不支持网络路径作为聊天工作区")
	}
	insideAllowed := false
	for _, r := range allowedRoots {
		if samePath(r, resolvedParent) || pathInside(r, resolvedParent) {
			insideAllowed = true
			break
		}
	}
	if !insideAllowed {
		return nil, invalidProjectPathError("聊天目录只能创建在已配置的工作区内")
	}
	private := ""
	if p := a.directPrivatePath(); p != "" {
		private = cleanLocalDirPath(p)
	}
	if private != "" && (samePath(private, resolvedParent) || pathInside(private, resolvedParent)) {
		return nil, errDirectFilePrivate
	}

	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, fmt.Errorf("无法打开工作区目录: %w", err)
	}
	defer root.Close()

	ensureDir := func(dirName string) (bool, error) {
		info, err := root.Lstat(dirName)
		if err == nil {
			if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
				return false, nil
			}
			return false, errors.New("同名路径已存在且不是普通文件夹")
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		if err := root.Mkdir(dirName, 0700); err != nil {
			if errors.Is(err, os.ErrExist) {
				if info, lerr := root.Lstat(dirName); lerr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
					return false, nil
				}
			}
			return false, err
		}
		return true, nil
	}

	if name == "" {
		created := false
		for i := 0; i < 32 && !created; i++ {
			candidate := "chat-" + strings.ReplaceAll(uuid.NewString(), "-", "")
			created, err = ensureDir(candidate)
			if err != nil {
				return nil, fmt.Errorf("无法创建聊天目录: %w", err)
			}
			if created {
				name = candidate
			}
		}
		if !created {
			return nil, errors.New("无法分配唯一的聊天目录")
		}
	} else if _, err := ensureDir(name); err != nil {
		return nil, fmt.Errorf("无法创建聊天目录: %w", err)
	}

	cwd := filepath.Join(parent, name)
	realCwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil, fmt.Errorf("无法确认聊天目录: %w", err)
	}
	realCwd = cleanLocalDirPath(realCwd)
	expectedCwd := cleanLocalDirPath(filepath.Join(resolvedParent, name))
	if !samePath(realCwd, expectedCwd) || !pathInside(resolvedParent, realCwd) {
		return nil, errors.New("聊天目录路径发生了链接跳转")
	}
	if private != "" && (samePath(private, realCwd) || pathInside(private, realCwd)) {
		return nil, errDirectFilePrivate
	}

	return &projectPathsResult{Cwd: cwd, OutputDirectory: cwd, WorkspaceRoot: parent}, nil
}
