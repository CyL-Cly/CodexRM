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
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/clientconfig"
	"github.com/CyL-Cly/CodexRM/internal/release"
	"github.com/CyL-Cly/CodexRM/updater"
)

var allowInsecureUpdateFeedForTests bool

type updateManager struct {
	srv             *Server
	mu              sync.Mutex
	u               *updater.Updater
	configured      bool
	currentName     string
	currentCode     int64
	latest          *updater.Manifest
	phase           string // idle, checking, up-to-date, available, downloading, downloaded, applying, error, unconfigured
	progress        int
	localPath       string
	lastError       string
	lastCheckedMS   int64
	manifestBaseURL string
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
		if perr != nil || !updateURLAllowed(parsed) {
			u.phase = "unconfigured"
			return u
		}
		base = parsed.Scheme + "://" + parsed.Host
	} else {
		base, manifestURL, err = clientconfig.UpdateFeed(runtime.GOOS == "linux")
		if err != nil || base == "" {
			u.phase = "unconfigured"
			return u
		}
	}
	baseURL, berr := url.Parse(base)
	manifestBaseURL, merr := url.Parse(manifestURL)
	if berr != nil || merr != nil || !updateURLAllowed(baseURL) || !updateURLAllowed(manifestBaseURL) {
		u.phase = "unconfigured"
		return u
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
	u.manifestBaseURL = manifestURL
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

func isLoopbackHost(host string) bool {
	host = strings.Trim(host, "[]")
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}

func updateURLAllowed(u *url.URL) bool {
	if u == nil || u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	return u.Scheme == "http" && allowInsecureUpdateFeedForTests && isLoopbackHost(u.Hostname())
}

func resolveUpdateURL(base, raw string) (string, error) {
	b, err := url.Parse(base)
	if err != nil || !updateURLAllowed(b) {
		return "", errors.New("update feed must use HTTPS")
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" {
		return "", errors.New("invalid update package URL")
	}
	resolved := b.ResolveReference(u)
	if !updateURLAllowed(resolved) {
		return "", errors.New("update package URL must use HTTPS")
	}
	return resolved.String(), nil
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
		return u.status(), errors.New("updates are not configured")
	}
	u.phase, u.lastError = "checking", ""
	up := u.u
	u.mu.Unlock()
	u.broadcast()
	m, err := up.Inspect(ctx)
	u.mu.Lock()
	u.lastCheckedMS = nowMS()
	if err != nil {
		u.phase, u.lastError = "error", err.Error()
	} else {
		u.latest = m
		if m == nil || m.VersionCode <= u.currentCode {
			u.phase = "up-to-date"
		} else {
			u.phase = "available"
		}
	}
	out := u.statusLocked()
	u.mu.Unlock()
	u.broadcast()
	return out, err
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
	downloadURL, err := resolveUpdateURL(u.manifestBaseURL, m.DownloadURL)
	if err != nil {
		u.failDownload(err)
		return u.status(), err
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
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(downloadURL), "."))
	if ext == "json" || len(ext) > 4 || ext == "" {
		ext = "zip"
	}
	finalPath := filepath.Join(destDir, fmt.Sprintf("CodexRM-Update-%d.%s", m.VersionCode, ext))
	partPath := finalPath + ".part"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		u.failDownload(err)
		return u.status(), err
	}
	client := &http.Client{Timeout: 20 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" && !(req.URL.Scheme == "http" && allowInsecureUpdateFeedForTests && isLoopbackHost(req.URL.Hostname())) {
			return errors.New("insecure update redirect")
		}
		return nil
	}}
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
	path, manifest := u.localPath, u.latest
	u.mu.Unlock()
	if path == "" || !fileExists(path) || manifest == nil {
		return nil, errors.New("downloaded update is missing")
	}
	if err := verifyUpdatePackage(path, *manifest); err != nil {
		u.failDownload(err)
		return nil, err
	}
	if strings.EqualFold(filepath.Ext(path), ".exe") {
		cmd := exec.Command(path)
		if err := cmd.Start(); err != nil {
			u.failDownload(err)
			return nil, err
		}
		_ = cmd.Process.Release()
		u.mu.Lock()
		u.phase = "applying"
		u.mu.Unlock()
		u.broadcast()
		return map[string]any{"started": true, "path": path}, nil
	}
	return map[string]any{"started": true, "manual": true, "path": path}, nil
}

func verifyUpdatePackage(path string, m updater.Manifest) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if m.FileSize > 0 && st.Size() != m.FileSize {
		return errors.New("downloaded update size changed")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), m.SHA256) {
		return errors.New("downloaded update checksum changed")
	}
	return nil
}
