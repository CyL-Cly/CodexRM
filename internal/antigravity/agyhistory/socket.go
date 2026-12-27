package agyhistory

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/CyL-Cly/CodexRM/internal/antigravity/acp"
)

const SocketPath = "/run/codexrm-agy-agent/history.sock"

// Reader is either a direct local store (development) or a Unix-socket client
// to a read-only store running under the isolated Antigravity account.
type Reader interface {
	Catalog(context.Context) ([]acp.SessionInfo, error)
	List(context.Context) ([]acp.SessionInfo, error)
	Read(context.Context, string) ([]acp.HistoryTurn, error)
	Usage(context.Context) (map[string]int64, error)
}

type Socket string

type reply struct {
	Deleted  bool              `json:"deleted,omitempty"`
	Sessions []acp.SessionInfo `json:"sessions,omitempty"`
	Turns    []acp.HistoryTurn `json:"turns,omitempty"`
	Usage    map[string]int64  `json:"usage,omitempty"`
	Error    string            `json:"error,omitempty"`
}

func (s Socket) Catalog(ctx context.Context) ([]acp.SessionInfo, error) {
	r, err := s.call(ctx, "catalog")
	return r.Sessions, err
}

func (s Socket) List(ctx context.Context) ([]acp.SessionInfo, error) {
	r, err := s.call(ctx, "list")
	return r.Sessions, err
}

func (s Socket) Read(ctx context.Context, id string) ([]acp.HistoryTurn, error) {
	if !sessionID.MatchString(id) {
		return nil, ErrNotFound
	}
	r, err := s.call(ctx, "read "+id)
	return r.Turns, err
}

func (s Socket) Usage(ctx context.Context) (map[string]int64, error) {
	r, err := s.call(ctx, "usage")
	if err != nil {
		return nil, err
	}
	if r.Usage == nil {
		return map[string]int64{}, nil
	}
	return r.Usage, nil
}

func (s Socket) call(ctx context.Context, cmd string) (reply, error) {
	var out reply
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", string(s))
	if err != nil {
		return out, errors.New("Antigravity history socket is unavailable")
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(deadline)
	}
	if _, err := fmt.Fprintln(c, cmd); err != nil {
		return out, ErrUnavailable
	}
	if err := json.NewDecoder(io.LimitReader(c, 16<<20)).Decode(&out); err != nil {
		return out, ErrUnavailable
	}
	switch out.Error {
	case "":
		return out, nil
	case "not_found":
		return out, ErrNotFound
	default:
		return out, ErrUnavailable
	}
}

// Serve handles one request on a systemd-accepted connection. The caller can
// supply only a command and UUID; the workspace and directory are never RPC inputs.
func Serve(ctx context.Context, store Reader, r io.Reader, w io.Writer) error {
	line, err := bufio.NewReaderSize(r, 128).ReadSlice('\n')
	if err != nil {
		return nil
	}
	var out reply
	cmd := strings.TrimSuffix(string(line), "\n")
	switch {
	case cmd == "catalog":
		out.Sessions, err = store.Catalog(ctx)
	case cmd == "list":
		out.Sessions, err = store.List(ctx)
	case cmd == "usage":
		out.Usage, err = store.Usage(ctx)
	case strings.HasPrefix(cmd, "read ") && sessionID.MatchString(cmd[5:]):
		out.Turns, err = store.Read(ctx, cmd[5:])
	default:
		err = ErrNotFound
	}
	if err != nil {
		code := "unavailable"
		if errors.Is(err, ErrNotFound) {
			code = "not_found"
		}
		out = reply{Error: code}
	}
	return json.NewEncoder(w).Encode(out)
}
