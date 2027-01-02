package desktopapp

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/clientconfig"
)

func localDir(path string) (string, error) {
	// UNC and device paths may initiate network connections or address a device.
	if !filepath.IsAbs(path) || strings.HasPrefix(filepath.ToSlash(path), "//") || strings.ContainsRune(path, 0) {
		return "", errors.New("expected an absolute local directory")
	}
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", errors.New("directory not available")
	}
	return path, nil
}
func pathID(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}
func (st *store) changeWorkspace(path string, pin *bool, remove bool) (workspace, error) {
	if path == "" {
		return workspace{}, errors.New("missing workspace path")
	}
	if !remove {
		var err error
		path, err = localDir(path)
		if err != nil {
			return workspace{}, err
		}
	}
	st.Lock()
	defer st.Unlock()
	next := make([]workspace, 0, len(st.recent)+1)
	ws := workspace{Path: path, Name: filepath.Base(path), Exists: true, LastOpenedAt: time.Now().UnixMilli()}
	if ws.Name == string(filepath.Separator) {
		ws.Name = path
	}
	for _, old := range st.recent {
		if pathID(old.Path) == pathID(path) {
			ws.Pinned = old.Pinned
			continue
		}
		next = append(next, old)
	}
	if !remove {
		if pin != nil {
			ws.Pinned = *pin
		}
		next = append([]workspace{ws}, next...)
	}
	slices.SortStableFunc(next, func(a, b workspace) int {
		if a.Pinned == b.Pinned {
			return 0
		}
		if a.Pinned {
			return -1
		}
		return 1
	})
	if err := clientconfig.WriteJSON(filepath.Join(st.dir, recentFile), next); err != nil {
		return workspace{}, errors.New("cannot save recent workspaces")
	}
	st.recent = next
	return ws, nil
}
func (st *store) workspaces(threads []thread) []workspace {
	st.Lock()
	list := append([]workspace{}, st.recent...)
	st.Unlock()
	counts := make(map[string]int)
	for _, t := range threads {
		if !t.Archived {
			counts[pathID(t.Cwd)]++
		}
	}
	for i, ws := range list {
		_, err := localDir(ws.Path)
		list[i].Exists = err == nil
		list[i].ThreadCount = counts[pathID(ws.Path)]
	}
	return list
}

func (s *server) workspaceList(w http.ResponseWriter, r *http.Request) {
	var threads []thread
	if c, _ := s.current(); c != nil {
		threads, _ = c.list(r.Context(), false)
	}
	respond(w, object{"workspaces": s.store.workspaces(threads)})
}

func (s *server) changeWorkspace(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
		Pin  *bool  `json:"pin"`
	}
	remove := r.Method == "DELETE"
	if remove {
		in.Path = r.URL.Query().Get("path")
	} else if !decode(w, r, &in, 16<<10) {
		return
	}
	ws, err := s.store.changeWorkspace(in.Path, in.Pin, remove)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if remove {
		ok(w)
		return
	}
	respond(w, object{"workspace": ws, "ok": true})
}

func listFiles(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		respond(w, object{"path": "", "parent": "", "canGoUp": false, "entries": roots()})
		return
	}
	path, err := localDir(path)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	parent := filepath.Dir(path)
	if parent == path {
		parent = ""
	}
	dir, err := os.Open(path)
	if err != nil {
		fail(w, 403, "directory not readable")
		return
	}
	defer dir.Close()
	entries := []entry{}
	for {
		children, err := dir.ReadDir(256)
		for _, child := range children {
			if child.Type()&os.ModeSymlink != 0 {
				continue
			}
			info, e := child.Info()
			if e != nil || !(info.IsDir() || info.Mode().IsRegular()) {
				continue
			}
			entries = append(entries, entry{info.Name(), filepath.Join(path, info.Name()), info.IsDir(), info.Size(), info.ModTime().UnixMilli()})
		}
		if r.Context().Err() != nil {
			return
		}
		if err != nil {
			break
		}
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	// The empty parent of a drive root navigates to the drive list.
	respond(w, object{"path": path, "parent": parent, "canGoUp": true, "entries": entries})
}
