package remoteclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/clientconfig"
	"github.com/CyL-Cly/CodexRM/internal/release"
	"github.com/CyL-Cly/CodexRM/updater"
)

type updateManager struct {
	srv           *Server
	mu            sync.Mutex
	u             *updater.Updater
	configured    bool
	currentName   string
	currentCode   int64
	latest        *updater.Manifest
	phase         string // idle, checking, up-to-date, available, downloading, downloaded, applying, error, unconfigured
	progress      int
	localPath     string
	lastError     string
	lastCheckedMS int64
}

func newUpdateManager(srv *Server, opts Options) *updateManager {
	u := &updateManager{
		srv:         srv,
		currentName: opts.VersionName,
		currentCode: opts.VersionCode,
		phase:       "idle",
	}
	if u.currentName == "" {
		u.currentName = release.VersionName
	}
	if u.currentCode == 0 {
		u.currentCode = release.VersionCode
	}
	var base, manifestURL string
	var err error
	if custom := strings.TrimSpace(os.Getenv("CODEXRM_CLIENT_UPDATE_FEED_URL")); custom != "" {
		manifestURL = custom
		parsed, perr := url.Parse(custom)
		if perr != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			u.phase = "unconfigured"
			return u
		}
		base = parsed.Scheme + "://" + parsed.Host
	} else {
		base, manifestURL, err = clientconfig.UpdateFeed(false)
		if err != nil || base == "" {
			u.phase = "unconfigured"
			return u
		}
	}
	installDir := opts.InstallDir
	if installDir == "" {
		exe, eerr := os.Executable()
		if eerr == nil {
			installDir = filepath.Dir(exe)
			if strings.EqualFold(filepath.Base(installDir), "bin") {
				installDir = filepath.Dir(installDir)
			}
		} else {
			installDir = srv.dataDir
		}
	}
	up, nerr := updater.New(updater.Config{
		ServerURL:   base,
		ManifestURL: manifestURL,
		InstallDir:  installDir,
		StateDir:    filepath.Join(srv.stateDir, "updates"),
		VersionCode: u.currentCode,
	})
	if nerr != nil {
		u.phase = "unconfigured"
		return u
	}
	u.u = up
	u.configured = true
	return u
}

type updatePublicStatus struct {
	Configured         bool   `json:"configured"`
	CurrentVersionName string `json:"currentVersionName"`
	CurrentVersionCode int64  `json:"currentVersionCode"`
	Phase              string `json:"phase"`
	Available          bool   `json:"available"`
	TargetVersionName  string `json:"targetVersionName,omitempty"`
	TargetVersionCode  int64  `json:"targetVersionCode,omitempty"`
	ReleaseNotes       string `json:"releaseNotes,omitempty"`
	FileSize           int64  `json:"fileSize,omitempty"`
	Progress           int    `json:"progress"`
	Downloaded         bool   `json:"downloaded"`
	LastError          string `json:"lastError,omitempty"`
	LastCheckedMS      int64  `json:"lastCheckedMs,omitempty"`
}

func (u *updateManager) status() updatePublicStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := updatePublicStatus{
		Configured:         u.configured,
		CurrentVersionName: u.currentName,
		CurrentVersionCode: u.currentCode,
		Phase:              u.phase,
		Progress:           u.progress,
		Downloaded:         u.localPath != "" && fileExists(u.localPath),
		LastError:          u.lastError,
		LastCheckedMS:      u.lastCheckedMS,
	}
	if u.latest != nil {
		out.Available = u.latest.VersionCode > u.currentCode
		out.TargetVersionName = u.latest.VersionName
		out.TargetVersionCode = u.latest.VersionCode
		out.ReleaseNotes = u.latest.ReleaseNotes
		out.FileSize = u.latest.FileSize
	}
	return out
}

func (u *updateManager) broadcast() {
	u.srv.hub.broadcast("update", u.status())
}

func (u *updateManager) check(ctx context.Context) (updatePublicStatus, error) {
	u.mu.Lock()
	if !u.configured || u.u == nil {
		u.mu.Unlock()
		return u.status(), errors.New("未配置更新源")
	}
	u.phase = "checking"
	u.lastError = ""
	up := u.u
	u.mu.Unlock()
	u.broadcast()

	m, err := up.Inspect(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.lastCheckedMS = nowMS()
	if err != nil {
		u.phase = "error"
		u.lastError = err.Error()
		u.broadcast()
		return u.statusLocked(), err
	}
	u.latest = m
	if m == nil || m.VersionCode <= u.currentCode {
		u.phase = "up-to-date"
	} else {
		u.phase = "available"
	}
	u.broadcast()
	return u.statusLocked(), nil
}

func (u *updateManager) statusLocked() updatePublicStatus {
	out := updatePublicStatus{
		Configured:         u.configured,
		CurrentVersionName: u.currentName,
		CurrentVersionCode: u.currentCode,
		Phase:              u.phase,
		Progress:           u.progress,
		Downloaded:         u.localPath != "" && fileExists(u.localPath),
		LastError:          u.lastError,
		LastCheckedMS:      u.lastCheckedMS,
	}
	if u.latest != nil {
		out.Available = u.latest.VersionCode > u.currentCode
		out.TargetVersionName = u.latest.VersionName
		out.TargetVersionCode = u.latest.VersionCode
		out.ReleaseNotes = u.latest.ReleaseNotes
		out.FileSize = u.latest.FileSize
	}
	return out
}

func (u *updateManager) download(ctx context.Context) (updatePublicStatus, error) {
	u.mu.Lock()
	if !u.configured || u.u == nil {
		u.mu.Unlock()
		return u.status(), errors.New("未配置更新源")
	}
	if u.phase == "downloading" {
		u.mu.Unlock()
		return u.status(), nil
	}
	m := u.latest
	u.mu.Unlock()

	if m == nil {
		if _, err := u.check(ctx); err != nil {
			return u.status(), err
		}
		u.mu.Lock()
		m = u.latest
		u.mu.Unlock()
	}
	if m == nil || m.DownloadURL == "" {
		return u.status(), errors.New("更新清单中没有下载地址")
	}

	u.mu.Lock()
	u.phase = "downloading"
	u.progress = 0
	u.lastError = ""
	u.localPath = ""
	u.mu.Unlock()
	u.broadcast()

	destDir := filepath.Join(u.srv.stateDir, "updates")
	if err := os.MkdirAll(destDir, 0700); err != nil {
		u.failDownload(err)
		return u.status(), err
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(m.DownloadURL), "."))
	if ext == "json" || len(ext) > 4 || ext == "" {
		ext = "zip"
	}
	finalPath := filepath.Join(destDir, fmt.Sprintf("CodexRM-Update-%d.%s", m.VersionCode, ext))
	partPath := finalPath + ".part"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.DownloadURL, nil)
	if err != nil {
		u.failDownload(err)
		return u.status(), err
	}
	client := &http.Client{Timeout: 20 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		u.failDownload(err)
		return u.status(), err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("下载更新包失败 (HTTP %d)", resp.StatusCode)
		u.failDownload(err)
		return u.status(), err
	}
	size := m.FileSize
	if size <= 0 && resp.ContentLength > 0 {
		size = resp.ContentLength
	}
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		u.failDownload(err)
		return u.status(), err
	}
	h := sha256.New()
	buf := make([]byte, 256*1024)
	var written int64
	var lastEmit time.Time
	var writeErr error
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				writeErr = werr
				break
			}
			_, _ = h.Write(buf[:n])
			written += int64(n)
			if size > 0 && written > size+1024 {
				writeErr = errors.New("下载内容大小超出清单")
				break
			}
			if time.Since(lastEmit) > 400*time.Millisecond {
				lastEmit = time.Now()
				pct := 0
				if size > 0 {
					pct = int(written * 100 / size)
				}
				u.mu.Lock()
				u.progress = min(99, max(0, pct))
				u.mu.Unlock()
				u.broadcast()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			writeErr = rerr
			break
		}
	}
	closeErr := f.Close()
	if writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil || (size > 0 && written != size) || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), m.SHA256) {
		_ = os.Remove(partPath)
		err := writeErr
		if err == nil {
			err = errors.New("更新包大小或 SHA256 校验不匹配")
		}
		u.failDownload(err)
		return u.status(), err
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		_ = os.Remove(partPath)
		u.failDownload(err)
		return u.status(), err
	}
	u.mu.Lock()
	u.localPath = finalPath
	u.phase = "downloaded"
	u.progress = 100
	u.mu.Unlock()
	u.broadcast()
	return u.status(), nil
}

func (u *updateManager) failDownload(err error) {
	u.mu.Lock()
	u.phase = "error"
	u.lastError = err.Error()
	u.mu.Unlock()
	u.broadcast()
}

// apply launches the verified installer (.exe) or returns the verified package path for manual extraction.
func (u *updateManager) apply() (map[string]any, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.localPath == "" || !fileExists(u.localPath) {
		return nil, errors.New("请先下载并校验更新包")
	}
	if strings.EqualFold(filepath.Ext(u.localPath), ".exe") {
		cmd := exec.Command(u.localPath)
		if err := cmd.Start(); err != nil {
			u.phase = "error"
			u.lastError = err.Error()
			return nil, err
		}
		_ = cmd.Process.Release()
		u.phase = "applying"
		return map[string]any{"ok": true, "mode": "installer"}, nil
	}
	return map[string]any{"ok": true, "mode": "package", "localPath": u.localPath}, nil
}
