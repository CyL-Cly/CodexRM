// Package agymodels probes the ACP selectors without sending a turn. In the
// split-account deployment the probe and cleanup both run as the AGY user.
package agymodels

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
	"github.com/CyL-Cly/CodexRM/internal/antigravity/agyhistory"
)

const (
	SocketPath = "/run/codexrm-agy-agent/models.sock"
	Timeout    = 35 * time.Second
	MaxOutput  = 256 << 10
)

var ErrUnavailable = errors.New("could not load Antigravity models; check the AGY connection")

type Reader func(context.Context) (acp.ModelState, error)

type probeSession interface {
	Models() acp.ModelState
	SessionID() string
	Close()
	WaitClosed(context.Context) error
}

func Probe(cfg acp.Config, store *agyhistory.Store) Reader {
	return func(ctx context.Context) (acp.ModelState, error) {
		// Never accept an ID from the remote client, or run cleanup on behalf of
		// an ACP service which may be using a different account or storage path.
		if cfg.Socket != "" {
			return acp.ModelState{}, ErrUnavailable
		}
		return probe(ctx, func(ctx context.Context) (probeSession, error) {
			return cfg.Start(ctx)
		}, store.EmptyProbe, func(ctx context.Context, id string) error {
			cmd := exec.CommandContext(ctx, cfg.Binary, "conversations", "clean", "--yes", id)
			cmd.Dir = cfg.Workspace
			cmd.WaitDelay = time.Second
			cmd.Env = []string{}
			for _, v := range os.Environ() {
				if !strings.HasPrefix(strings.ToUpper(v), "CODEXRM_") {
					cmd.Env = append(cmd.Env, v)
				}
			}
			return cmd.Run()
		})
	}
}

func probe(ctx context.Context, start func(context.Context) (probeSession, error), empty func(context.Context, string) (bool, error), clean func(context.Context, string) error) (acp.ModelState, error) {
	startCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	a, err := start(startCtx)
	cancel()
	if err != nil {
		return acp.ModelState{}, ErrUnavailable
	}
	state, id := a.Models(), a.SessionID()
	a.Close()
	cleanupCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if err := a.WaitClosed(cleanupCtx); err != nil {
		log.Print("Antigravity model probe cleanup skipped: ACP did not close")
	} else if ok, err := empty(cleanupCtx, id); errors.Is(err, agyhistory.ErrNotFound) {
		// A CLI version can return selectors without persisting a conversation.
	} else if err != nil || !ok {
		log.Print("Antigravity model probe cleanup skipped: could not verify an empty conversation")
	} else if err := clean(cleanupCtx, id); err != nil {
		log.Print("Antigravity model probe cleanup failed")
	} else if _, err := empty(cleanupCtx, id); !errors.Is(err, agyhistory.ErrNotFound) {
		log.Print("Antigravity model probe cleanup did not remove the conversation")
	}
	if len(state.Choices) == 0 {
		return acp.ModelState{}, ErrUnavailable
	}
	return state, nil
}

// Socket takes no input: a connection asks the local worker for a catalog,
// not for an arbitrary ACP operation or conversation deletion.
func Socket(path string) Reader {
	return func(ctx context.Context) (acp.ModelState, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if err != nil {
			return acp.ModelState{}, ErrUnavailable
		}
		defer c.Close()
		stop := context.AfterFunc(ctx, func() { _ = c.Close() })
		defer stop()
		data, err := io.ReadAll(io.LimitReader(c, MaxOutput+1))
		var state acp.ModelState
		if err != nil || len(data) > MaxOutput || json.Unmarshal(data, &state) != nil || len(state.Choices) == 0 {
			return acp.ModelState{}, ErrUnavailable
		}
		return state, nil
	}
}

func Serve(ctx context.Context, read Reader, w io.Writer) error {
	state, err := read(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(state)
}
