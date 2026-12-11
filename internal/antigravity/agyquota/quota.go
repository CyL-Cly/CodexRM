package agyquota

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
)

const SocketPath = "/run/codexrm-agy-agent/quota.sock"
const maxOutput = 192 << 10
const QueryTimeout = 40 * time.Second

var ErrUnavailable = errors.New("Antigravity quota unavailable; confirm AGY is signed in and supports the usage command")

type Reader func(context.Context) (Snapshot, error)

type Snapshot struct {
	FetchedAt time.Time `json:"fetchedAt"`
	Groups    []Group   `json:"groups"`
}
type Group struct {
	Name    string   `json:"name"`
	Buckets []Bucket `json:"buckets"`
}
type Bucket struct {
	Name      string     `json:"name"`
	Window    string     `json:"window"`
	Remaining *float64   `json:"remaining,omitempty"`
	ResetAt   *time.Time `json:"resetAt,omitempty"`
}

type boundedOutput struct{ buffer bytes.Buffer }

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > maxOutput-b.buffer.Len() {
		return 0, ErrUnavailable
	}
	return b.buffer.Write(p)
}

// Use AGY's dedicated read-only quota command on 1.5.22+. An older CLI may
// support the equivalent print-mode slash command but not the subcommand.
func Command(binary, workspace string) Reader {
	return func(ctx context.Context) (Snapshot, error) {
		run := func(args ...string) (raw []byte, unknown bool, err error) {
			cmd := exec.CommandContext(ctx, binary, args...)
			cmd.Dir = workspace
			cmd.WaitDelay = time.Second
			cmd.Env = []string{}
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(strings.ToUpper(entry), "CODEXRM_") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			var out, diagnostic boundedOutput
			cmd.Stdout, cmd.Stderr = &out, &diagnostic
			err = cmd.Run()
			if err != nil && ctx.Err() == nil {
				// Retry only for an unrecognized subcommand, not an upstream quota or login error.
				d := strings.ToLower(diagnostic.buffer.String())
				unknown = strings.Contains(d, "unknown command") || strings.Contains(d, "unrecognized command") || strings.Contains(d, "unknown subcommand")
			}
			return out.buffer.Bytes(), unknown, err
		}
		raw, unknown, err := run("usage", "--output-format", "json")
		if unknown {
			raw, _, err = run("-p", "/usage", "--output-format", "json", "--disable-telemetry")
		}
		if err != nil {
			return Snapshot{}, ErrUnavailable
		}
		return parse(raw, time.Now().UTC())
	}
}

func parse(raw []byte, now time.Time) (Snapshot, error) {
	var response struct {
		Status  string `json:"status"`
		Command struct {
			Name string `json:"name"`
			Data struct {
				Groups []struct {
					Name    string `json:"name"`
					Buckets []struct {
						Name      string   `json:"name"`
						Window    string   `json:"window"`
						Remaining *float64 `json:"remaining_fraction"`
						Reset     string   `json:"reset_time"`
						Disabled  bool     `json:"disabled"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if json.Unmarshal(raw, &response) != nil || response.Status != "SUCCESS" || response.Command.Name != "usage" {
		return Snapshot{}, ErrUnavailable
	}
	snapshot := Snapshot{FetchedAt: now, Groups: []Group{}}
	for _, group := range response.Command.Data.Groups {
		g := Group{Name: label(group.Name, "Antigravity"), Buckets: []Bucket{}}
		for _, b := range group.Buckets {
			if b.Disabled || len(g.Buckets) >= 16 {
				continue
			}
			v := Bucket{Name: label(b.Name, "Quota"), Window: label(b.Window, ""), Remaining: b.Remaining}
			if v.Remaining != nil && (*v.Remaining < 0 || *v.Remaining > 1) {
				v.Remaining = nil
			}
			if reset, err := time.Parse(time.RFC3339Nano, b.Reset); err == nil {
				v.ResetAt = &reset
			}
			if v.Remaining == nil && v.ResetAt == nil {
				continue
			}
			g.Buckets = append(g.Buckets, v)
		}
		if len(g.Buckets) > 0 {
			snapshot.Groups = append(snapshot.Groups, g)
		}
		if len(snapshot.Groups) == 16 {
			break
		}
	}
	if len(snapshot.Groups) == 0 {
		return Snapshot{}, ErrUnavailable
	}
	return snapshot, nil
}

// The socket is fixed and permissioned by systemd. It accepts no caller-supplied command or path.
func Socket(path string) Reader {
	return func(ctx context.Context) (Snapshot, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if err != nil {
			return Snapshot{}, ErrUnavailable
		}
		defer c.Close()
		stop := context.AfterFunc(ctx, func() { _ = c.Close() })
		defer stop()
		data, err := io.ReadAll(io.LimitReader(c, maxOutput+1))
		var snapshot Snapshot
		if err != nil || len(data) > maxOutput || json.Unmarshal(data, &snapshot) != nil || snapshot.FetchedAt.IsZero() || len(snapshot.Groups) == 0 {
			return Snapshot{}, ErrUnavailable
		}
		return snapshot, nil
	}
}

func Serve(ctx context.Context, read Reader, w io.Writer) error {
	snapshot, err := read(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(snapshot)
}

func label(value, fallback string) string {
	r := []rune(strings.Join(strings.Fields(value), " "))
	if len(r) == 0 {
		return fallback
	}
	return string(r[:min(len(r), 120)])
}
