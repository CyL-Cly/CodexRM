package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agyhistory"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agymodels"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agyquota"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/codexrm"
)

func run() error {
	pair := flag.Bool("pair", false, "print a private, short-lived CodexRM pairing invitation")
	check := flag.Bool("check-agent", false, "check the Antigravity model catalog without sending a prompt")
	serveModels := flag.Bool("serve-models", false, "serve one model catalog probe on stdout")
	serveDelete := flag.Bool("serve-delete", false, "serve one workspace-scoped Antigravity deletion")
	serveHistory := flag.Bool("serve-history", false, "serve one read-only history request on stdin/stdout")
	checkHistory := flag.Bool("check-history", false, "count workspace conversations from local files")
	serveQuota := flag.Bool("serve-quota", false, "serve one read-only quota request on stdin/stdout")
	checkQuota := flag.Bool("check-quota", false, "verify AGY quota is available without printing account data")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *serveHistory || *checkHistory {
		store, err := historyStore(os.Getenv("AGY_WORKSPACE"))
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		if *serveHistory {
			return agyhistory.Serve(ctx, store, os.Stdin, os.Stdout)
		}
		entries, err := store.List(ctx)
		if err != nil {
			return err
		}
		log.Printf("Antigravity history: %d conversations in the configured workspace", len(entries))
		return nil
	}
	dataDir := strings.TrimSpace(os.Getenv("CODEXRM_DATA_DIR"))
	relay := strings.TrimSpace(os.Getenv("CODEXRM_SERVER_URL"))
	if *pair {
		ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		instructions, err := codexrm.PairingInstructions(ctx, dataDir, relay)
		if err != nil {
			return err
		}
		fmt.Println(instructions)
		return nil
	}
	cfg, err := agentConfig()
	if err != nil {
		return err
	}
	if *serveDelete {
		if cfg.Socket != "" {
			return errors.New("deletion worker requires direct mode")
		}
		store, err := historyStore(cfg.Workspace)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return agyhistory.ServeDelete(ctx, store.Deleter(cfg.Binary), os.Stdin, os.Stdout)
	}
	quota := agyquota.Command(cfg.Binary, cfg.Workspace)
	if *serveQuota || *checkQuota {
		ctx, cancel := context.WithTimeout(ctx, agyquota.QueryTimeout)
		defer cancel()
		if *serveQuota {
			return agyquota.Serve(ctx, quota, os.Stdout)
		}
		result, err := quota(ctx)
		if err != nil {
			return err
		}
		log.Printf("Antigravity quota: %d model groups", len(result.Groups))
		return nil
	}
	start := func(ctx context.Context) (codexrm.Session, error) {
		c, err := cfg.Start(ctx)
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	modelReader, err := modelCatalogReader(cfg)
	if err != nil {
		return err
	}
	if *serveModels || *check {
		ctx, cancel := context.WithTimeout(ctx, agymodels.Timeout)
		defer cancel()
		if *serveModels {
			if cfg.Socket != "" {
				return errors.New("the Antigravity models worker requires direct ACP mode")
			}
			return agymodels.Serve(ctx, modelReader, os.Stdout)
		}
		models, err := modelReader(ctx)
		if err != nil {
			return err
		}
		log.Printf("Antigravity ACP v1: %d models; current model: %s", len(models.Choices), models.CurrentModel)
		return nil
	}
	var history agyhistory.Reader
	var remove agyhistory.Deleter
	if cfg.Socket != "" {
		path, err := socketPath("CODEXRM_HISTORY_SOCKET", agyhistory.SocketPath)
		if err != nil {
			return err
		}
		history = agyhistory.Socket(path)
		path, err = socketPath("CODEXRM_DELETE_SOCKET", agyhistory.DeleteSocketPath)
		if err != nil {
			return err
		}
		remove = agyhistory.DeleteSocket(path)
		path, err = socketPath("CODEXRM_QUOTA_SOCKET", agyquota.SocketPath)
		if err != nil {
			return err
		}
		quota = agyquota.Socket(path)
	} else {
		store, err := historyStore(cfg.Workspace)
		if err != nil {
			return err
		}
		history = store
		remove = store.Deleter(cfg.Binary)
	}
	rm, err := codexrm.New(dataDir, relay, codexrm.Backend{
		Start: start, Delete: remove, List: history.Catalog, Read: history.Read, Usage: history.Usage, Quota: quota, ModelCatalog: modelReader,
		Fork: func(ctx context.Context, id string, point *acp.ForkPoint) (codexrm.Session, error) {
			// Re-check the source against the worker's current workspace. The
			// adapter catalog may have been cached before a move or deletion.
			if _, err := history.Read(ctx, id); err != nil {
				return nil, err
			}
			return cfg.Fork(ctx, id, point)
		},
		Resume: func(ctx context.Context, id string) (codexrm.Session, error) {
			c, err := cfg.Resume(ctx, id)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
	})
	if err != nil {
		return err
	}
	rm.Run(ctx)
	return nil
}

func modelCatalogReader(cfg acp.Config) (agymodels.Reader, error) {
	if cfg.Socket != "" {
		path, err := socketPath("CODEXRM_MODELS_SOCKET", agymodels.SocketPath)
		if err != nil {
			return nil, err
		}
		return agymodels.Socket(path), nil
	}
	store, err := historyStore(cfg.Workspace)
	if err != nil {
		return nil, err
	}
	return agymodels.Probe(cfg, store), nil
}

func socketPath(env, fallback string) (string, error) {
	path := strings.TrimSpace(os.Getenv(env))
	if path == "" {
		path = fallback
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s must be an absolute path", env)
	}
	return filepath.Clean(path), nil
}

func historyStore(workspace string) (*agyhistory.Store, error) {
	dir := strings.TrimSpace(os.Getenv("AGY_HISTORY_DIR"))
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(home, ".gemini", "antigravity", "conversations")
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			dir = filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
		}
	}
	return agyhistory.New(dir, strings.TrimSpace(workspace))
}

func agentConfig() (acp.Config, error) {
	workspace := strings.TrimSpace(os.Getenv("AGY_WORKSPACE"))
	if workspace == "" || !filepath.IsAbs(workspace) {
		return acp.Config{}, errors.New("AGY_WORKSPACE must be an absolute path")
	}

	skip := os.Getenv("AGY_AUTO_APPROVE") == "1"
	socket := strings.TrimSpace(os.Getenv("AGY_SOCKET"))
	if socket != "" && !filepath.IsAbs(socket) {
		return acp.Config{}, errors.New("AGY_SOCKET must be an absolute path")
	}
	if socket == "" {
		dir, err := os.Stat(workspace)
		if err != nil || !dir.IsDir() {
			return acp.Config{}, errors.New("AGY_WORKSPACE is not an accessible directory")
		}
	}
	sandbox := os.Getenv("AGY_SANDBOX") != "0"
	if skip && socket == "" && !sandbox {
		return acp.Config{}, errors.New("AGY_AUTO_APPROVE requires AGY_SANDBOX in direct mode")
	}
	bin := os.Getenv("AGY_BIN")
	if bin == "" {
		bin = "agy"
	}
	return acp.Config{Socket: socket, Binary: bin, Workspace: filepath.Clean(workspace), SkipPermissions: skip, Sandbox: sandbox}, nil
}

func main() {
	if err := run(); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}
