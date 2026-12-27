package codexrm

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	rmagent "github.com/CyL-Cly/CodexRM/agent"
)

const ServerURL = "https://codexrm.ooth.tech/"

type Runtime struct {
	agent *rmagent.Agent
	app   *appServer
}

func New(dataDir, relay string, backend Backend) (*Runtime, error) {
	return newRuntime(dataDir, relay, backend)
}

func agentConfig(dataDir, relay string) (rmagent.Config, error) {
	if !filepath.IsAbs(dataDir) {
		return rmagent.Config{}, errors.New("CODEXRM_DATA_DIR must be an absolute path")
	}
	if relay == "" {
		relay = ServerURL
	}
	return rmagent.Config{Name: "Antigravity", ServerURL: relay, EnrollmentKey: strings.TrimSpace(os.Getenv("CODEXRM_ENROLLMENT_KEY")), DataDir: dataDir, SecureRelay: true, NoAutoPair: true}, nil
}

func PairingInstructions(ctx context.Context, dataDir, relay string) (string, error) {
	cfg, err := agentConfig(dataDir, relay)
	if err != nil {
		return "", err
	}
	a, err := rmagent.New(cfg)
	if err != nil {
		return "", err
	}
	p, err := a.Pair(ctx)
	if err != nil {
		return "", err
	}
	return a.PairingInstructions(p)
}

func newRuntime(dataDir, relay string, backend Backend) (*Runtime, error) {
	cfg, err := agentConfig(dataDir, relay)
	if err != nil {
		return nil, err
	}
	app, err := newAppServer(filepath.Join(dataDir, "workspace"), filepath.Join(dataDir, "attachments"), backend)
	if err != nil {
		return nil, err
	}
	cfg.ThreadDelete, cfg.ThreadFork = backend.Delete != nil, backend.Fork != nil
	if backend.Usage != nil {
		cfg.WorkspaceTokenUsage = app.workspaceTokenUsage
	}
	cfg.Cwd, cfg.AppServerURL, cfg.AppServerToken = app.workspace, app.url(), app.token
	a, err := rmagent.New(cfg)
	if err != nil {
		app.close()
		return nil, err
	}
	return &Runtime{agent: a, app: app}, nil
}

func (r *Runtime) Run(ctx context.Context) {
	defer r.app.close()
	for ctx.Err() == nil {
		err := r.agent.Run(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Print("Antigravity CodexRM Agent unavailable; retrying")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}
