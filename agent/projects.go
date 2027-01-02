package agent

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/CyL-Cly/CodexRM/internal/appserver"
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
	LocalProjects              map[string]rawLocalProject         `json:"local-projects"`
	ProjectOrder               []string                           `json:"project-order"`
	PinnedProjectIDs           []string                           `json:"pinned-project-ids"`
	ProjectAppearances         map[string]rawProjectAppearance    `json:"project-appearances"`
	ThreadProjectAssignments   map[string]rawThreadAssignment     `json:"thread-project-assignments"`
	ProjectlessThreadIDs       []string                           `json:"projectless-thread-ids"`
	SidebarProjectThreadOrders map[string]rawProjectThreadOrder   `json:"sidebar-project-thread-orders"`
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
	Available                  bool                                  `json:"available"`
	LocalProjects              map[string]exportedLocalProject       `json:"localProjects"`
	ProjectOrder               []string                              `json:"projectOrder"`
	PinnedProjectIDs           []string                              `json:"pinnedProjectIds"`
	ProjectAppearances         map[string]exportedProjectAppearance  `json:"projectAppearances"`
	ThreadProjectAssignments   map[string]exportedThreadAssignment   `json:"threadProjectAssignments"`
	ProjectlessThreadIDs       []string                              `json:"projectlessThreadIds"`
	SidebarProjectThreadOrders map[string]exportedProjectThreadOrder `json:"sidebarProjectThreadOrders"`
}

func emptyProjectsSnapshot() exportedProjectsSnapshot {
	return exportedProjectsSnapshot{
		Available:                  false,
		LocalProjects:              map[string]exportedLocalProject{},
		ProjectOrder:               []string{},
		PinnedProjectIDs:           []string{},
		ProjectAppearances:         map[string]exportedProjectAppearance{},
		ThreadProjectAssignments:   map[string]exportedThreadAssignment{},
		ProjectlessThreadIDs:       []string{},
		SidebarProjectThreadOrders: map[string]exportedProjectThreadOrder{},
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

func (a *Agent) readOfficialProjectsSnapshot(statePath string) exportedProjectsSnapshot {
	out := emptyProjectsSnapshot()
	if strings.TrimSpace(statePath) == "" {
		return out
	}
	f, err := os.Open(statePath)
	if err != nil {
		return out
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxGlobalStateBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxGlobalStateBytes {
		return out
	}
	// Strict typed decode: unrelated account/owner/settings keys are ignored completely.
	var raw rawGlobalStateProjects
	if err := json.Unmarshal(data, &raw); err != nil {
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

	for tid, asgn := range raw.ThreadProjectAssignments {
		if len(out.ThreadProjectAssignments) >= maxExportedThreads {
			break
		}
		if tid == "" || len(tid) > maxExportedIDLen {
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

	for _, tid := range sanitizeIDList(raw.ProjectlessThreadIDs, maxExportedThreads) {
		if _, assigned := out.ThreadProjectAssignments[tid]; assigned {
			continue
		}
		out.ProjectlessThreadIDs = append(out.ProjectlessThreadIDs, tid)
	}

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
