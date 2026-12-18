package agyhistory

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const DeleteSocketPath = "/run/codexrm-agy-agent/delete.sock"

type Deleter func(context.Context, string) error

var errDelete = errors.New("could not confirm Antigravity deletion; close any other active session and refresh history")

// The worker accepts a single full native ID. Never accept a prefix, path,
// workspace, command line or cleanup filter from a client.
func (s *Store) Deleter(binary string) Deleter {
	return func(ctx context.Context, id string) error {
		return s.delete(ctx, id, func() error {
			cmd := exec.CommandContext(ctx, binary, "conversations", "clean", "--yes", id)
			cmd.Dir = s.workspace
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

func (s *Store) delete(ctx context.Context, id string, clean func() error) error {
	if _, _, err := s.inspect(ctx, id, inspectIdentity); err != nil {
		return err
	}
	if clean() != nil {
		return errDelete
	}
	// The CLI may skip an active tree and still exit successfully.
	if _, err := os.Lstat(filepath.Join(s.dir, id+".db")); !errors.Is(err, os.ErrNotExist) {
		return errDelete
	}
	return nil
}

func DeleteSocket(path string) Deleter {
	return func(ctx context.Context, id string) error {
		if !sessionID.MatchString(id) {
			return ErrNotFound
		}
		r, err := Socket(path).call(ctx, "delete "+id)
		if err != nil || !r.Deleted {
			return errDelete
		}
		return nil
	}
}

// ServeDelete is deliberately separate from the read-only history endpoint.
func ServeDelete(ctx context.Context, remove Deleter, r io.Reader, w io.Writer) error {
	line, err := bufio.NewReaderSize(r, 128).ReadSlice('\n')
	if err != nil {
		return nil
	}
	id, ok := strings.CutPrefix(strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r"), "delete ")
	out := reply{Error: "unavailable"}
	if ok && sessionID.MatchString(id) && remove(ctx, id) == nil {
		out = reply{Deleted: true}
	}
	return json.NewEncoder(w).Encode(out)
}
