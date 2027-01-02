package desktopapp

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/CyL-Cly/CodexRM/internal/clientconfig"
)

type threadMeta struct {
	threadOptions
	Pinned bool `json:"pinned"`
}

type store struct {
	sync.Mutex
	dir    string
	prefs  preferences
	recent []workspace
	meta   map[string]threadMeta
	mock   bool
}

const (
	prefsFile  = "desktop-prefs.json"
	recentFile = "desktop-workspaces.json"
	metaFile   = "desktop-threads.json"
)

func defaultPrefs() preferences {
	return preferences{Theme: "system", Language: "zh-CN", SoundVolume: 0.5, SidebarWidth: 280, InspectorTab: "diff", DefaultEffort: "medium", DefaultSandbox: "workspace-write", FontScale: 1}
}

func validSandbox(value string) bool {
	return value == "workspace-write" || value == "read-only" || value == "danger-full-access"
}

func (p preferences) valid() bool {
	return slices.Contains([]string{"dark", "light", "system"}, p.Theme) &&
		(p.Language == "zh-CN" || p.Language == "en-US") &&
		slices.Contains([]string{"files", "activity", "diff"}, p.InspectorTab) &&
		validSandbox(p.DefaultSandbox) && p.SoundVolume >= 0 && p.SoundVolume <= 1 &&
		p.SidebarWidth >= 160 && p.SidebarWidth <= 800 && p.FontScale >= 0.5 && p.FontScale <= 2 &&
		len(p.DefaultModel) <= 256 && len(p.DefaultEffort) <= 32
}

func loadJSON(dir, name string, value any) bool {
	data, err := os.ReadFile(filepath.Join(dir, name))
	return err == nil && json.Unmarshal(data, value) == nil
}

func openStore(dir string, mock bool) *store {
	st := &store{dir: dir, mock: mock, prefs: defaultPrefs()}
	if !loadJSON(dir, prefsFile, &st.prefs) || !st.prefs.valid() {
		st.prefs = defaultPrefs()
	}
	if !loadJSON(dir, recentFile, &st.recent) {
		st.recent = nil
	}
	// Mock IDs are reused across processes and must never override real thread settings.
	if mock || !loadJSON(dir, metaFile, &st.meta) || st.meta == nil {
		st.meta = make(map[string]threadMeta)
	}
	return st
}

func (st *store) preferences() preferences {
	st.Lock()
	defer st.Unlock()
	return st.prefs
}
func (st *store) putPrefs(w http.ResponseWriter, r *http.Request) {
	var patch json.RawMessage
	if !decode(w, r, &patch, 16<<10) {
		return
	}
	st.Lock()
	defer st.Unlock()
	next := st.prefs
	if len(patch) == 0 || patch[0] != '{' || json.Unmarshal(patch, &next) != nil || !next.valid() {
		fail(w, 400, "invalid preferences")
		return
	}
	if err := clientconfig.WriteJSON(filepath.Join(st.dir, prefsFile), next); err != nil {
		fail(w, 500, "cannot save preferences")
		return
	}
	st.prefs = next
	respond(w, next)
}

func (st *store) metadata(id string) threadMeta {
	st.Lock()
	defer st.Unlock()
	return st.meta[id]
}
func (st *store) setMeta(id string, value threadMeta) error {
	st.Lock()
	defer st.Unlock()
	old, existed := st.meta[id]
	if old == value {
		return nil
	}
	if value == (threadMeta{}) {
		delete(st.meta, id)
	} else {
		st.meta[id] = value
	}
	if !st.mock {
		if err := clientconfig.WriteJSON(filepath.Join(st.dir, metaFile), st.meta); err != nil {
			if existed {
				st.meta[id] = old
			} else {
				delete(st.meta, id)
			}
			return err
		}
	}
	return nil
}
