package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
	_ "modernc.org/sqlite"
)

const (
	maxGlobalStateBytes = 16 << 20
	maxExportedProjects = 500
	maxExportedThreads  = 10000
	maxExportedIDLen    = 256
	maxExportedNameLen  = 512
	maxExportedPathLen  = 4096
)

var allowedProjectColors = map[string]bool{
	"black": true, "blue": true, "green": true, "orange": true,
	"pink": true, "purple": true, "red": true, "yellow": true,
}

var allowedProjectIcons = map[string]bool{
	"folder": true, "currency-dollar": true, "book": true, "graduation-cap": true,
	"edit": true, "writing": true, "function": true, "terminal": true,
	"music": true, "popcorn": true, "customize": true, "palette": true,
	"stethoscope": true, "health": true, "lotus": true, "suitcase": true,
	"bar-chart": true, "kettlebell": true, "dumbbell": true, "logs": true,
	"scale": true, "desk-globe": true, "plane": true, "globe": true,
	"wrench": true, "paw": true, "flask": true, "brain": true,
	"heart": true, "plant": true,
}

var legacyProjectIconMap = map[string]string{
	"balancing-scale": "scale", "building": "folder", "bug": "folder",
	"cat": "paw", "code": "function", "code-brackets": "function",
	"cube": "folder", "gift": "folder", "globe-spin": "desk-globe",
	"graduation": "graduation-cap", "lightbulb": "brain", "lightning": "folder",
	"lite": "lotus", "network": "brain", "notebook": "logs",
	"openai": "folder", "pencil": "edit", "pens": "customize",
	"pointer": "folder", "presentation": "bar-chart", "puzzle": "customize",
	"search": "globe", "star": "folder", "target": "folder", "waveform": "music",
}

type rawGlobalStateProjects struct {
	LocalProjects                      map[string]rawLocalProject       `json:"local-projects"`
	ProjectOrder                       []string                         `json:"project-order"`
	PinnedProjectIDs                   []string                         `json:"pinned-project-ids"`
	ProjectAppearances                 map[string]rawProjectAppearance  `json:"project-appearances"`
	ThreadProjectAssignments           map[string]rawThreadAssignment   `json:"thread-project-assignments"`
	ProjectlessThreadIDs               []string                         `json:"projectless-thread-ids"`
	SidebarProjectThreadOrders         map[string]rawProjectThreadOrder `json:"sidebar-project-thread-orders"`
	RemoteProjects                     json.RawMessage                  `json:"remote-projects"`
	ThreadWorkspaceRootHints           map[string]string                `json:"thread-workspace-root-hints"`
	ThreadProjectlessOutputDirectories map[string]string                `json:"thread-projectless-output-directories"`
}

type rawLocalProject struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	RootPaths []string `json:"rootPaths"`
	CreatedAt float64  `json:"createdAt"`
	UpdatedAt float64  `json:"updatedAt"`
}

type rawProjectAppearance struct {
	Color  string           `json:"color"`
	Marker rawProjectMarker `json:"marker"`
}

type rawProjectMarker struct {
	Kind  string `json:"kind"`
	Icon  string `json:"icon,omitempty"`
	Emoji string `json:"emoji,omitempty"`
}

type rawThreadAssignment struct {
	ProjectKind string `json:"projectKind"`
	ProjectID   string `json:"projectId"`
}

type rawProjectThreadOrder struct {
	ThreadIDs []string `json:"threadIds"`
	SortKey   string   `json:"sortKey,omitempty"`
}

type exportedLocalProject struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	RootPaths []string `json:"rootPaths"`
	CreatedAt int64    `json:"createdAt"`
	UpdatedAt int64    `json:"updatedAt"`
}

type exportedProjectAppearance struct {
	Color  string           `json:"color"`
	Marker rawProjectMarker `json:"marker"`
}

type exportedThreadAssignment struct {
	ProjectKind string `json:"projectKind"`
	ProjectID   string `json:"projectId"`
}

type exportedProjectThreadOrder struct {
	ThreadIDs []string `json:"threadIds"`
	SortKey   string   `json:"sortKey,omitempty"`
}

type exportedProjectsSnapshot struct {
	Available                          bool                                  `json:"available"`
	LocalProjects                      map[string]exportedLocalProject       `json:"localProjects"`
	ProjectOrder                       []string                              `json:"projectOrder"`
	PinnedProjectIDs                   []string                              `json:"pinnedProjectIds"`
	ProjectAppearances                 map[string]exportedProjectAppearance  `json:"projectAppearances"`
	ThreadProjectAssignments           map[string]exportedThreadAssignment   `json:"threadProjectAssignments"`
	ProjectlessThreadIDs               []string                              `json:"projectlessThreadIds"`
	SidebarProjectThreadOrders         map[string]exportedProjectThreadOrder `json:"sidebarProjectThreadOrders"`
	ThreadWorkspaceRootHints           map[string]string                     `json:"threadWorkspaceRootHints"`
	ThreadProjectlessOutputDirectories map[string]string                     `json:"threadProjectlessOutputDirectories"`
}

func emptyProjectsSnapshot() exportedProjectsSnapshot {
	return exportedProjectsSnapshot{
		Available:                          false,
		LocalProjects:                      map[string]exportedLocalProject{},
		ProjectOrder:                       []string{},
		PinnedProjectIDs:                   []string{},
		ProjectAppearances:                 map[string]exportedProjectAppearance{},
		ThreadProjectAssignments:           map[string]exportedThreadAssignment{},
		ProjectlessThreadIDs:               []string{},
		SidebarProjectThreadOrders:         map[string]exportedProjectThreadOrder{},
		ThreadWorkspaceRootHints:           map[string]string{},
		ThreadProjectlessOutputDirectories: map[string]string{},
	}
}

func (a *Agent) codexGlobalStatePath() string {
	if home := strings.TrimSpace(os.Getenv("CODEX_HOME")); home != "" {
		return filepath.Join(home, ".codex-global-state.json")
	}
	if userHome, err := os.UserHomeDir(); err == nil && userHome != "" {
		return filepath.Join(userHome, ".codex", ".codex-global-state.json")
	}
	return ""
}

const (
	ownerWorkspaceRootHintsPrefix           = "electron-owner-value:thread-workspace-root-hints:"
	ownerProjectlessOutputDirectoriesPrefix = "electron-owner-value:thread-projectless-output-directories:"
	maxOwnerSettingRows                     = 64
)

var sqliteDirectProjectKeys = []string{
	"local-projects",
	"project-order",
	"pinned-project-ids",
	"project-appearances",
	"sidebar-project-thread-orders",
	"thread-project-assignments",
	"projectless-thread-ids",
	"remote-projects",
}

type sqliteProjectSettings struct {
	values         map[string]string
	workspaceHints map[string]string
	outputDirHints map[string]string
}

func readGlobalStateSQLiteSettings(dbPath string) (sqliteProjectSettings, bool) {
	if strings.TrimSpace(dbPath) == "" {
		return sqliteProjectSettings{}, false
	}
	info, err := os.Stat(dbPath)
	if err != nil || !info.Mode().IsRegular() {
		return sqliteProjectSettings{}, false
	}
	uri := url.URL{
		Scheme:   "file",
		Path:     "/" + strings.TrimPrefix(filepath.ToSlash(dbPath), "/"),
		RawQuery: "mode=ro&_pragma=busy_timeout(1000)&_pragma=query_only(1)",
	}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return sqliteProjectSettings{}, false
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	out := sqliteProjectSettings{
		values:         make(map[string]string, len(sqliteDirectProjectKeys)),
		workspaceHints: map[string]string{},
		outputDirHints: map[string]string{},
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(sqliteDirectProjectKeys)), ",")
	args := make([]any, 0, len(sqliteDirectProjectKeys))
	for _, key := range sqliteDirectProjectKeys {
		args = append(args, key)
	}
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM settings WHERE scope = 'global' AND key IN (`+placeholders+`)`, args...)
	if err != nil {
		return sqliteProjectSettings{}, false
	}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil || len(value) > maxGlobalStateBytes {
			_ = rows.Close()
			return sqliteProjectSettings{}, false
		}
		out.values[key] = value
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return sqliteProjectSettings{}, false
	}
	if err := rows.Close(); err != nil {
		return sqliteProjectSettings{}, false
	}

	ownerRows, err := db.QueryContext(ctx,
		`SELECT key, value FROM settings WHERE scope = 'global' AND (key LIKE ? OR key LIKE ?) ORDER BY key LIMIT ?`,
		ownerWorkspaceRootHintsPrefix+"%", ownerProjectlessOutputDirectoriesPrefix+"%", maxOwnerSettingRows)
	if err != nil {
		return sqliteProjectSettings{}, false
	}
	for ownerRows.Next() {
		var key, value string
		if err := ownerRows.Scan(&key, &value); err != nil || len(value) > maxGlobalStateBytes {
			_ = ownerRows.Close()
			return sqliteProjectSettings{}, false
		}
		dst := out.workspaceHints
		switch {
		case strings.HasPrefix(key, ownerWorkspaceRootHintsPrefix):
		case strings.HasPrefix(key, ownerProjectlessOutputDirectoriesPrefix):
			dst = out.outputDirHints
		default:
			continue
		}
		var rawMap map[string]any
		if json.Unmarshal([]byte(value), &rawMap) != nil {
			continue
		}
		parsed := make(map[string]string, len(rawMap))
		for threadID, rawValue := range rawMap {
			if s, ok := rawValue.(string); ok {
				parsed[threadID] = s
			}
		}
		mergeNonEmptyStrings(dst, parsed, maxExportedThreads)
	}
	if err := ownerRows.Err(); err != nil {
		_ = ownerRows.Close()
		return sqliteProjectSettings{}, false
	}
	if err := ownerRows.Close(); err != nil {
		return sqliteProjectSettings{}, false
	}
	return out, true
}

func mergeNonEmptyStrings(dst, src map[string]string, limit int) map[string]string {
	if dst == nil {
		dst = map[string]string{}
	}
	for key, value := range src {
		if value == "" {
			if _, exists := dst[key]; !exists && len(dst) < limit {
				dst[key] = ""
			}
			continue
		}
		if _, exists := dst[key]; !exists && len(dst) >= limit {
			continue
		}
		dst[key] = value
	}
	return dst
}

func applySQLiteDirectProjectValue(raw *rawGlobalStateProjects, key, value string) {
	data := []byte(value)
	switch key {
	case "local-projects":
		var v map[string]rawLocalProject
		if json.Unmarshal(data, &v) == nil {
			raw.LocalProjects = v
		}
	case "project-order":
		var v []string
		if json.Unmarshal(data, &v) == nil {
			raw.ProjectOrder = v
		}
	case "pinned-project-ids":
		var v []string
		if json.Unmarshal(data, &v) == nil {
			raw.PinnedProjectIDs = v
		}
	case "project-appearances":
		var v map[string]rawProjectAppearance
		if json.Unmarshal(data, &v) == nil {
			raw.ProjectAppearances = v
		}
	case "sidebar-project-thread-orders":
		var v map[string]rawProjectThreadOrder
		if json.Unmarshal(data, &v) == nil {
			raw.SidebarProjectThreadOrders = v
		}
	case "thread-project-assignments":
		var v map[string]rawThreadAssignment
		if json.Unmarshal(data, &v) == nil {
			raw.ThreadProjectAssignments = v
		}
	case "projectless-thread-ids":
		var v []string
		if json.Unmarshal(data, &v) == nil {
			raw.ProjectlessThreadIDs = v
		}
	case "remote-projects":
		if json.Valid(data) {
			raw.RemoteProjects = json.RawMessage(append([]byte(nil), data...))
		}
	}
}

func (a *Agent) readOfficialProjectsSnapshot(statePath string) exportedProjectsSnapshot {
	out := emptyProjectsSnapshot()
	if strings.TrimSpace(statePath) == "" {
		return out
	}
	var raw rawGlobalStateProjects
	jsonOK := false
	if f, err := os.Open(statePath); err == nil {
		data, readErr := io.ReadAll(io.LimitReader(f, maxGlobalStateBytes+1))
		_ = f.Close()
		if readErr == nil && len(data) > 0 && len(data) <= maxGlobalStateBytes {
			if err := json.Unmarshal(data, &raw); err == nil {
				jsonOK = true
			} else {
				raw = rawGlobalStateProjects{}
			}
		}
	}

	// Never export selected-project or owner hashes; only whitelisted keys merge.
	sqliteOK := false
	sqlitePath := filepath.Join(filepath.Dir(statePath), ".codex-global-state.sqlite")
	if settings, ok := readGlobalStateSQLiteSettings(sqlitePath); ok {
		sqliteOK = true
		for key, value := range settings.values {
			applySQLiteDirectProjectValue(&raw, key, value)
		}
		raw.ThreadWorkspaceRootHints = mergeNonEmptyStrings(raw.ThreadWorkspaceRootHints, settings.workspaceHints, maxExportedThreads)
		raw.ThreadProjectlessOutputDirectories = mergeNonEmptyStrings(raw.ThreadProjectlessOutputDirectories, settings.outputDirHints, maxExportedThreads)
	}
	if !jsonOK && !sqliteOK {
		return out
	}
	return sanitizeOfficialProjects(raw)
}

func sanitizeOfficialProjects(raw rawGlobalStateProjects) exportedProjectsSnapshot {
	out := emptyProjectsSnapshot()
	out.Available = true

	for key, p := range raw.LocalProjects {
		if len(out.LocalProjects) >= maxExportedProjects {
			break
		}
		id := strings.TrimSpace(p.ID)
		if id == "" || len(id) > maxExportedIDLen {
			id = strings.TrimSpace(key)
		}
		if id == "" || len(id) > maxExportedIDLen {
			continue
		}
		name := p.Name
		if len(name) > maxExportedNameLen {
			name = name[:maxExportedNameLen]
		}
		roots := make([]string, 0, len(p.RootPaths))
		for _, r := range p.RootPaths {
			r = strings.TrimSpace(r)
			if r == "" || len(r) > maxExportedPathLen || strings.IndexByte(r, 0) >= 0 {
				continue
			}
			roots = append(roots, r)
			if len(roots) >= 64 {
				break
			}
		}
		created := int64(p.CreatedAt)
		updated := int64(p.UpdatedAt)
		if created <= 0 {
			created = updated
		}
		if updated <= 0 {
			updated = created
		}
		out.LocalProjects[id] = exportedLocalProject{
			ID:        id,
			Name:      name,
			RootPaths: roots,
			CreatedAt: created,
			UpdatedAt: updated,
		}
	}

	out.ProjectOrder = sanitizeIDList(raw.ProjectOrder, maxExportedProjects)
	out.PinnedProjectIDs = sanitizeIDList(raw.PinnedProjectIDs, maxExportedProjects)

	for pid, app := range raw.ProjectAppearances {
		if len(out.ProjectAppearances) >= maxExportedProjects || pid == "" || len(pid) > maxExportedIDLen {
			continue
		}
		if !allowedProjectColors[app.Color] {
			continue
		}
		var marker rawProjectMarker
		switch app.Marker.Kind {
		case "icon":
			icon := app.Marker.Icon
			if mapped, ok := legacyProjectIconMap[icon]; ok {
				icon = mapped
			}
			if !allowedProjectIcons[icon] {
				continue
			}
			marker = rawProjectMarker{Kind: "icon", Icon: icon}
		case "emoji":
			if strings.TrimSpace(app.Marker.Emoji) == "" || len(app.Marker.Emoji) > 64 {
				continue
			}
			marker = rawProjectMarker{Kind: "emoji", Emoji: app.Marker.Emoji}
		default:
			continue
		}
		out.ProjectAppearances[pid] = exportedProjectAppearance{Color: app.Color, Marker: marker}
	}

	projectlessList := sanitizeIDList(raw.ProjectlessThreadIDs, maxExportedThreads)
	projectlessSet := make(map[string]bool, len(projectlessList))
	for _, tid := range projectlessList {
		projectlessSet[tid] = true
	}

	for tid, asgn := range raw.ThreadProjectAssignments {
		if len(out.ThreadProjectAssignments) >= maxExportedThreads {
			break
		}
		if tid == "" || len(tid) > maxExportedIDLen || projectlessSet[tid] {
			continue
		}
		if asgn.ProjectKind != "local" || asgn.ProjectID == "" || len(asgn.ProjectID) > maxExportedIDLen {
			continue
		}
		if _, ok := out.LocalProjects[asgn.ProjectID]; !ok {
			continue
		}
		out.ThreadProjectAssignments[tid] = exportedThreadAssignment{
			ProjectKind: "local",
			ProjectID:   asgn.ProjectID,
		}
	}

	out.ProjectlessThreadIDs = append(out.ProjectlessThreadIDs, projectlessList...)

	sanitizeHints := func(in map[string]string) map[string]string {
		result := map[string]string{}
		for k, v := range in {
			if len(result) >= maxExportedThreads {
				break
			}
			if k == "" || len(k) > maxExportedIDLen || strings.TrimSpace(v) == "" ||
				len(v) > maxExportedPathLen || strings.IndexByte(v, 0) >= 0 {
				continue
			}
			result[k] = v
		}
		return result
	}
	out.ThreadWorkspaceRootHints = sanitizeHints(raw.ThreadWorkspaceRootHints)
	out.ThreadProjectlessOutputDirectories = sanitizeHints(raw.ThreadProjectlessOutputDirectories)

	for pid, ord := range raw.SidebarProjectThreadOrders {
		if len(out.SidebarProjectThreadOrders) >= maxExportedProjects {
			break
		}
		if pid == "" || len(pid) > maxExportedIDLen || strings.HasPrefix(pid, "linked:") {
			continue
		}
		if ord.SortKey != "" && ord.SortKey != "created_at" && ord.SortKey != "updated_at" {
			continue
		}
		out.SidebarProjectThreadOrders[pid] = exportedProjectThreadOrder{
			ThreadIDs: sanitizeIDList(ord.ThreadIDs, maxExportedThreads),
			SortKey:   ord.SortKey,
		}
	}

	return out
}

func sanitizeIDList(raw []string, limit int) []string {
	if len(raw) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id == "" || len(id) > maxExportedIDLen || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (a *Agent) projectsRPC(method string) (any, error) {
	if method != "codexrm/projects/list" {
		return nil, &appserver.RPCError{Code: -32601, Message: "Unknown CodexRM method"}
	}
	return a.readOfficialProjectsSnapshot(a.codexGlobalStatePath()), nil
}
