package desktopapp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/agent"
	"github.com/CyL-Cly/CodexRM/internal/agenthost"
	"github.com/CyL-Cly/CodexRM/internal/appserver"
	"github.com/CyL-Cly/CodexRM/internal/clientconfig"
	"github.com/CyL-Cly/CodexRM/internal/installation"
	"github.com/CyL-Cly/CodexRM/internal/release"
)

func desktopInstallDir(explicit, exe string) string {
	if explicit != "" {
		return filepath.Clean(explicit)
	}
	root := filepath.Dir(filepath.Dir(exe))
	if filepath.IsAbs(exe) && strings.EqualFold(filepath.Clean(exe), filepath.Join(root, "bin", "codexrm-agent.exe")) && installation.UsesSetup(root) {
		return root
	}
	return ""
}

func (s *server) configure() error {
	o := &s.opts
	if o.Mock {
		if o.Cwd == "" {
			for _, ws := range s.store.workspaces(nil) {
				if ws.Exists {
					o.Cwd = ws.Path
					break
				}
			}
			if o.Cwd == "" {
				o.Cwd = filepath.Join(o.StateDir, "Welcome")
				if err := os.MkdirAll(o.Cwd, 0700); err != nil {
					return err
				}
			}
		}
	} else {
		if o.ConfigPath == "" {
			o.ConfigPath = filepath.Join(o.StateDir, "connection.json")
		}
		// A fresh desktop installation is local until a relay is explicitly set.
		var cfg clientconfig.Connection
		if _, err := os.Stat(o.ConfigPath); !errors.Is(err, os.ErrNotExist) {
			cfg, err = clientconfig.Load(o.ConfigPath)
			if err != nil {
				return errors.New("cannot load the Agent configuration")
			}
		}
		if o.Server != "" {
			server, err := clientconfig.ServerURL(o.Server)
			if err != nil {
				return err
			}
			if server != cfg.Server {
				cfg.EnrollmentKey = ""
			}
			cfg.Server = server
		}
		if o.CodexPath != "" {
			cfg.CodexPath = o.CodexPath
		}
		if o.Cwd != "" {
			cfg.Workspace = o.Cwd
		}
		o.CodexPath, o.Cwd = cfg.CodexPath, cfg.Workspace
		exe, _ := os.Executable()
		o.InstallDir = desktopInstallDir(o.InstallDir, exe)
		base := agent.Config{SecureRelay: true, Name: o.Name, DataDir: o.DataDir, CodexPath: o.CodexPath, Cwd: o.Cwd, AllowFileManagement: cfg.AllowFileManagement}
		h, err := agenthost.New(o.ConfigPath, o.InstallDir, cfg, base)
		if err != nil {
			return err
		}
		h.DesktopRequireUpdateConfirmation()
		s.host = h
	}
	if o.Cwd != "" {
		path, err := filepath.Abs(o.Cwd)
		if err != nil {
			return err
		}
		o.Cwd = path
		if _, err := s.store.changeWorkspace(path, nil, false); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) current() (*session, codexInfo) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.session, s.codex
}

func (s *server) setSession(c *session, info codexInfo) {
	s.mu.Lock()
	s.session, s.codex = c, info
	s.mu.Unlock()
	s.events.send("codex.status", info)
}

func (s *server) stopCodex() {
	s.restartMu.Lock()
	defer s.restartMu.Unlock()
	if c, _ := s.current(); c != nil {
		c.close()
	}
}

func (s *server) restart() error {
	s.restartMu.Lock()
	defer s.restartMu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	old, _ := s.current()
	info := codexInfo{Path: s.opts.CodexPath, Status: "starting"}
	s.setSession(nil, info)
	if old != nil {
		old.close()
	}
	c := newSession(s)
	var err error
	if s.opts.Mock {
		s.store.Lock()
		clear(s.store.meta)
		s.store.Unlock()
		info.Path = "mock"
		c.mock, err = appserver.StartMock("127.0.0.1:0")
		if err == nil {
			c.client, err = appserver.Dial(c.ctx, "ws://"+c.mock.Addr)
		}
	} else {
		c.client, err = appserver.Launch(c.ctx, info.Path, s.opts.Cwd)
		if info.Path == "" {
			info.Path = "codex"
		}
		if path, e := exec.LookPath(info.Path); e == nil {
			info.Path = path
			info.Found = true
		}
	}
	if err == nil {
		info.Found = true
		c.client.OnNotification(c.notification)
		initCtx, cancel := context.WithTimeout(c.ctx, 12*time.Second)
		defer cancel()
		var raw json.RawMessage
		raw, err = c.client.Initialize(initCtx, "codexrm_desktop", release.VersionName)
		if err == nil {
			var result struct {
				UserAgent string `json:"userAgent"`
			}
			_ = json.Unmarshal(raw, &result)
			info.Version = result.UserAgent
			if fields := strings.Fields(info.Version); len(fields) > 0 {
				if _, version, ok := strings.Cut(fields[0], "/"); ok {
					info.Version = version
				}
			}
			if s.opts.Mock {
				_, err = c.start(initCtx, createRequest{Cwd: s.opts.Cwd, Title: "欢迎使用 CodexRM"})
			}
		}
	}
	if err != nil {
		c.close()
		info.Status = "error"
		info.Error = "Codex app-server could not start"
		if !info.Found {
			info.Status = "unavailable"
			info.Error = "Codex CLI not found"
		}
		s.setSession(nil, info)
		return errors.New(info.Error)
	}
	info.Status = "ready"
	s.setSession(c, info)
	go func() {
		select {
		case <-c.ctx.Done():
			return
		case <-c.client.Done():
			s.restartMu.Lock()
			defer s.restartMu.Unlock()
			if current, _ := s.current(); current == c && s.ctx.Err() == nil {
				info.Status = "disconnected"
				info.Error = "Codex app-server disconnected"
				s.setSession(nil, info)
				c.close()
			}
		}
	}()
	return nil
}
